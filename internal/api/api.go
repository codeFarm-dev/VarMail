// Package api 实现 Varmail 的 REST API，连接前端与邮件/存储层。
package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/skip2/go-qrcode"
	"golang.org/x/oauth2"

	"varmail/internal/cryptox"
	"varmail/internal/mailbox"
	varmailoauth2 "varmail/internal/oauth2"
	"varmail/internal/preset"
	"varmail/internal/store"
)

// Server 持有 API 依赖。
type Server struct {
	st        *store.Store
	mgr       *mailbox.Manager
	cipher    *cryptox.Cipher
	http      *http.Client
	dataDir   string
	restartCh chan struct{}

	// notifierVers 按 userID 记录当前在线的提醒客户端连接及其上报的版本号，
	// 仅在该用户有客户端在线且版本低于最新版时才在网页端提示升级。
	notifierMu   sync.Mutex
	notifierVers map[int64]map[int64]string // userID -> connID -> version
	notifierSeq  atomic.Int64

	broker      *sseBroker
	webBroker   *sseBroker
	loginTokens *tokenStore
	pushFan     *pushFan

	// oauthTokens 暂存 OAuth2 授权完成的 token，key 为 state。
	oauthMu     sync.Mutex
	oauthTokens map[string]*oauth2.Token
}

// NewServer 创建 API 服务。
func NewServer(st *store.Store, mgr *mailbox.Manager, c *cryptox.Cipher, dataDir string) *Server {
	return &Server{
		st: st, mgr: mgr, cipher: c, dataDir: dataDir,
		http:         &http.Client{Timeout: 15 * time.Second},
		restartCh:    make(chan struct{}, 1),
		notifierVers: make(map[int64]map[int64]string),
		broker:       newSSEBroker(),
		webBroker:    newSSEBroker(),
		loginTokens:  newTokenStore(),
		pushFan:      newPushFan(st, c),
		oauthTokens:  make(map[string]*oauth2.Token),
	}
}

// RegisterRestart 返回重启信号通道（由 main 监听）。
func (s *Server) RegisterRestart() chan struct{} { return s.restartCh }

// Routes 注册全部 API 路由（Go 1.22 方法+通配符模式）。
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()

	// 公开：认证与服务商预设
	mux.HandleFunc("GET /api/auth/status", s.authStatus)
	mux.HandleFunc("POST /api/auth/register", s.register)
	mux.HandleFunc("POST /api/auth/login", s.login)
	mux.HandleFunc("POST /api/auth/logout", s.logout)
	mux.HandleFunc("GET /api/presets", s.listPresets)

	// 邮件提醒客户端（Basic 认证）
	mux.HandleFunc("GET /api/notifier/stream", s.notifierStream)
	mux.HandleFunc("POST /api/notifier/auto-login", s.issueAutoLoginToken)
	mux.HandleFunc("GET /api/notifier/accounts", s.notifierAccounts)
	mux.HandleFunc("POST /api/notifier/mark-read", s.notifierMarkRead)
	mux.HandleFunc("POST /api/notifier/sync", s.notifierSync)
	mux.HandleFunc("GET /api/notifier/version", s.notifierVersion)
	mux.HandleFunc("GET /api/notifier/client-version", s.requireAuth(s.clientVersion))

	// 需登录
	mux.HandleFunc("GET /api/auth/me", s.requireAuth(s.me))
	mux.HandleFunc("POST /api/auth/password", s.requireAuth(s.changePassword))
	mux.HandleFunc("GET /api/events", s.requireAuth(s.webEventStream))
	mux.HandleFunc("GET /api/unified/{kind}", s.requireAuth(s.listUnifiedMessages))
	mux.HandleFunc("GET /api/accounts", s.requireAuth(s.listAccounts))
	mux.HandleFunc("POST /api/accounts", s.requireAuth(s.addAccount))
	mux.HandleFunc("PUT /api/accounts/{id}/config", s.requireAuth(s.updateAccountConfig))
	mux.HandleFunc("GET /api/oauth/start", s.requireAuth(s.oauthStart))
	mux.HandleFunc("GET /api/oauth/status", s.requireAuth(s.oauthStatus))
	mux.HandleFunc("DELETE /api/accounts/{id}", s.requireAuth(s.deleteAccount))
	mux.HandleFunc("PUT /api/accounts/order", s.requireAuth(s.reorderAccounts))
	mux.HandleFunc("POST /api/accounts/{id}/sync", s.requireAuth(s.syncAccount))
	mux.HandleFunc("POST /api/accounts/{id}/health-check", s.requireAuth(s.checkAccountHealth))
	mux.HandleFunc("POST /api/accounts/{id}/history-sync", s.requireAuth(s.historySync))
	mux.HandleFunc("GET /api/accounts/{id}/sync-progress", s.requireAuth(s.syncProgress))
	mux.HandleFunc("GET /api/accounts/{id}/folders", s.requireAuth(s.listFolders))
	mux.HandleFunc("POST /api/accounts/{id}/folders", s.requireAuth(s.createFolder))
	mux.HandleFunc("PUT /api/accounts/{id}/folders", s.requireAuth(s.renameFolder))
	mux.HandleFunc("DELETE /api/accounts/{id}/folders", s.requireAuth(s.deleteFolder))
	mux.HandleFunc("POST /api/accounts/{id}/folders/empty", s.requireAuth(s.emptyFolder))
	mux.HandleFunc("GET /api/accounts/{id}/messages", s.requireAuth(s.listMessages))
	mux.HandleFunc("GET /api/accounts/{id}/message", s.requireAuth(s.getMessage))
	mux.HandleFunc("GET /api/accounts/{id}/thread", s.requireAuth(s.getThread))
	mux.HandleFunc("GET /api/accounts/{id}/raw", s.requireAuth(s.getRawMessage))
	mux.HandleFunc("GET /api/accounts/{id}/attachment", s.requireAuth(s.getAttachment))
	mux.HandleFunc("GET /api/accounts/{id}/attachments.zip", s.requireAuth(s.downloadAttachmentsZip))
	mux.HandleFunc("POST /api/accounts/{id}/flags", s.requireAuth(s.setFlags))
	mux.HandleFunc("POST /api/accounts/{id}/read-all", s.requireAuth(s.markAllRead))
	mux.HandleFunc("POST /api/accounts/{id}/signature", s.requireAuth(s.setSignature))
	mux.HandleFunc("POST /api/accounts/{id}/naming", s.requireAuth(s.setNaming))
	mux.HandleFunc("POST /api/accounts/{id}/move", s.requireAuth(s.moveMessages))
	mux.HandleFunc("POST /api/accounts/{id}/move-sender", s.requireAuth(s.moveSenderMessages))
	mux.HandleFunc("POST /api/accounts/{id}/delete", s.requireAuth(s.deleteMessages))
	mux.HandleFunc("POST /api/accounts/{id}/send", s.requireAuth(s.send))
	mux.HandleFunc("POST /api/accounts/{id}/draft", s.requireAuth(s.saveDraft))
	mux.HandleFunc("GET /api/search", s.requireAuth(s.search))
	mux.HandleFunc("GET /api/accounts/{id}/starred", s.requireAuth(s.starred))
	mux.HandleFunc("GET /api/proxy", s.requireAuth(s.proxyImage))

	// 手机微信提醒（PushPlus / Server酱 / WxPusher）
	mux.HandleFunc("GET /api/push/config", s.requireAuth(s.getPushConfig))
	mux.HandleFunc("PUT /api/push/config", s.requireAuth(s.savePushConfig))
	mux.HandleFunc("POST /api/push/test", s.requireAuth(s.testPush))

	// 系统：数据目录、重启、系统设置
	mux.HandleFunc("GET /api/system/data-dir", s.requireAuth(s.getDataDir))
	mux.HandleFunc("POST /api/system/data-dir", s.requireAuth(s.setDataDir))
	mux.HandleFunc("POST /api/system/restart", s.requireAuth(s.restart))
	mux.HandleFunc("GET /api/system/settings", s.requireAuth(s.getSystemSettings))
	mux.HandleFunc("PUT /api/system/settings", s.requireAuth(s.saveSystemSettings))

	// 收信规则
	mux.HandleFunc("GET /api/rules", s.requireAuth(s.listRules))
	mux.HandleFunc("POST /api/rules", s.requireAuth(s.createRule))
	mux.HandleFunc("PUT /api/rules/{id}", s.requireAuth(s.updateRule))
	mux.HandleFunc("DELETE /api/rules/{id}", s.requireAuth(s.deleteRule))

	// 联系人
	mux.HandleFunc("GET /api/contacts", s.requireAuth(s.listContacts))
	mux.HandleFunc("GET /api/contacts/exists", s.requireAuth(s.contactExists))
	mux.HandleFunc("GET /api/contacts/suggest", s.requireAuth(s.suggestContacts))
	mux.HandleFunc("POST /api/contacts", s.requireAuth(s.createContact))
	mux.HandleFunc("PUT /api/contacts/{id}", s.requireAuth(s.updateContact))
	mux.HandleFunc("DELETE /api/contacts/{id}", s.requireAuth(s.deleteContact))
	mux.HandleFunc("POST /api/accounts/{id}/contacts/sync", s.requireAuth(s.syncContacts))

	return mux
}

// ---------------- helpers ----------------

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func decodeJSON(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 2<<20))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

func (s *Server) accountFromRequest(w http.ResponseWriter, r *http.Request) *store.Account {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, errors.New("账号 ID 非法"))
		return nil
	}
	a, err := s.st.GetAccount(id)
	if err != nil {
		writeError(w, http.StatusNotFound, errors.New("账号不存在"))
		return nil
	}
	// 归属校验：只能操作当前登录用户名下的邮箱
	if u := userFrom(r); u == nil || a.UserID != u.ID {
		writeError(w, http.StatusNotFound, errors.New("账号不存在"))
		return nil
	}
	return a
}

func parseUID(r *http.Request) (uint32, error) {
	v, err := strconv.ParseUint(strings.TrimSpace(r.URL.Query().Get("uid")), 10, 32)
	return uint32(v), err
}

// ---------------- accounts ----------------

func (s *Server) listAccounts(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.ListAccounts(userFrom(r).ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if list == nil {
		list = []*store.Account{}
	}
	// 附带最近一次连接检测结果，前端据此在侧栏标记异常邮箱。
	for _, a := range list {
		h := s.mgr.Health(a.ID)
		a.Health = &h
	}
	writeJSON(w, http.StatusOK, list)
}

// checkAccountHealth 主动探测账号的 IMAP 连接（有总时长上限），返回最新状态。
func (s *Server) checkAccountHealth(w http.ResponseWriter, r *http.Request) {
	a := s.accountFromRequest(w, r)
	if a == nil {
		return
	}
	writeJSON(w, http.StatusOK, s.mgr.CheckConnection(a))
}

// reorderAccounts 保存用户拖拽后的侧边栏邮箱排序。
func (s *Server) reorderAccounts(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs []int64 `json:"ids"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, errors.New("请求数据无效"))
		return
	}
	if err := s.st.ReorderAccounts(userFrom(r).ID, req.IDs); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

type addAccountReq struct {
	DisplayName  string `json:"displayName"`
	Remark       string `json:"remark"`
	SyncRange    string `json:"syncRange"`
	Email        string `json:"email"`
	Password     string `json:"password"`
	Username     string `json:"username"`
	IMAPHost     string `json:"imapHost"`
	IMAPPort     int    `json:"imapPort"`
	IMAPSecurity string `json:"imapSecurity"`
	SMTPHost     string `json:"smtpHost"`
	SMTPPort     int    `json:"smtpPort"`
	SMTPSecurity string `json:"smtpSecurity"`
	// Color 为主题色序号（0-6），nil 或越界表示按名称哈希自动配色。
	Color *int `json:"color"`
}

// normalizeColor 校验主题色序号：nil 或越界返回 -1（自动配色）。
func normalizeColor(c *int) int {
	if c == nil || *c < 0 || *c > 6 {
		return -1
	}
	return *c
}

// normalizeSyncRange 校验首次收取历史邮件的范围，非法值默认最近一个月。
func normalizeSyncRange(v string) string {
	switch strings.TrimSpace(v) {
	case store.SyncRange1Week, store.SyncRange1Month, store.SyncRange3Month, store.SyncRangeAll:
		return v
	default:
		return store.SyncRange1Month
	}
}

func (s *Server) addAccount(w http.ResponseWriter, r *http.Request) {
	var req addAccountReq
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("请求数据无效：%w", err))
		return
	}

	email := strings.TrimSpace(req.Email)
	password := req.Password
	if !strings.Contains(email, "@") || password == "" {
		writeError(w, http.StatusBadRequest, errors.New("请填写有效的邮箱地址与密码/授权码"))
		return
	}

	// 未手动指定服务器时，使用内置服务商预设
	p := preset.Detect(email)
	imapHost := orDefault(req.IMAPHost, p.IMAPHost)
	smtpHost := orDefault(req.SMTPHost, p.SMTPHost)
	imapPort := req.IMAPPort
	if imapPort == 0 {
		imapPort = p.IMAPPort
	}
	smtpPort := req.SMTPPort
	if smtpPort == 0 {
		smtpPort = p.SMTPPort
	}
	imapSec := orDefault(req.IMAPSecurity, string(p.IMAPSecurity))
	smtpSec := orDefault(req.SMTPSecurity, string(p.SMTPSecurity))

	enc, err := s.cipher.Encrypt([]byte(password))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}

	name := strings.TrimSpace(req.DisplayName)
	if name == "" {
		name = strings.Split(email, "@")[0]
	}
	remark := strings.TrimSpace(req.Remark)
	if len([]rune(remark)) > 100 {
		writeError(w, http.StatusBadRequest, errors.New("邮箱备注不能超过 100 个字"))
		return
	}

	a := &store.Account{
		UserID:      userFrom(r).ID,
		DisplayName: name,
		Remark:      remark,
		SyncRange:   normalizeSyncRange(req.SyncRange),
		Email:       email, Username: strings.TrimSpace(req.Username),
		IMAPHost: imapHost, IMAPPort: imapPort, IMAPSecurity: imapSec,
		SMTPHost: smtpHost, SMTPPort: smtpPort, SMTPSecurity: smtpSec,
		PasswordEnc: enc, CreatedAt: time.Now(), Color: normalizeColor(req.Color),
	}

	// 保存前先验证连接可用
	if err := s.mgr.TestConnection(a); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}

	if err := s.st.CreateAccount(a); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			s.reportEmailConflict(w, r, email)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}

	// 后台开始首次收取（先同步标记进度为运行中，避免前端首轮查询误判已结束）
	s.mgr.StartInitialSync(a)

	writeJSON(w, http.StatusCreated, a)
}

// reportEmailConflict 在邮箱已被占用时给出可理解的提示。
func (s *Server) reportEmailConflict(w http.ResponseWriter, r *http.Request, email string) {
	existing, err := s.st.GetAccountByEmail(email)
	if err != nil {
		writeError(w, http.StatusConflict, errors.New("该邮箱账号已添加，无需重复添加"))
		return
	}
	if existing.UserID == userFrom(r).ID {
		writeError(w, http.StatusConflict, errors.New("该邮箱你已经添加过了，无需重复添加"))
		return
	}
	owner, err := s.st.GetUser(existing.UserID)
	ownerName := "另一个 Varmail 账号"
	if err == nil {
		ownerName = "Varmail 账号「" + owner.DisplayName + "」"
	}
	writeError(w, http.StatusConflict, fmt.Errorf(
		"该邮箱已被%s添加。请退出当前账号，用该账号登录；或先在其设置中移除该邮箱", ownerName))
}

// oauthStart 启动 Device Code Flow，返回用户码和验证地址。
func (s *Server) oauthStart(w http.ResponseWriter, r *http.Request) {
	flow, err := varmailoauth2.Start()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}

	// 生成一个会话 ID 标识本次授权
	sessionID := fmt.Sprintf("%d", time.Now().UnixNano())

	// 后台轮询 token
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		token, err := flow.Poll(ctx)
		if err != nil {
			log.Printf("oauth2 device flow failed: %v", err)
			return
		}
		s.saveOAuthToken(sessionID, token)
	}()

	// 生成二维码（手机扫码直达授权页）
	var qrDataURL string
	if png, err := qrcode.Encode(flow.VerifyURL, qrcode.Medium, 256); err == nil {
		qrDataURL = "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
	}

	writeJSON(w, http.StatusOK, map[string]string{
		"sessionId": sessionID,
		"userCode":  flow.UserCode,
		"verifyUrl": flow.VerifyURL,
		"qrCode":    qrDataURL,
	})
}

// oauthStatus 查询某个会话是否已完成授权，完成则创建账号。
func (s *Server) oauthStatus(w http.ResponseWriter, r *http.Request) {
	sessionID := r.URL.Query().Get("sessionId")
	token, ok := s.getOAuthToken(sessionID)
	if !ok {
		writeJSON(w, http.StatusOK, map[string]bool{"done": false})
		return
	}

	// token 已拿到，创建 Outlook 账号
	displayName := r.URL.Query().Get("displayName")
	email := r.URL.Query().Get("email")
	if email == "" {
		writeError(w, http.StatusBadRequest, errors.New("缺少 email 参数"))
		return
	}
	if displayName == "" {
		displayName = strings.Split(email, "@")[0]
	}
	remark := strings.TrimSpace(r.URL.Query().Get("remark"))
	syncRange := normalizeSyncRange(r.URL.Query().Get("range"))

	// 主题色：query 参数携带 0-6 的序号，缺省或非法时自动配色
	color := -1
	if v, err := strconv.Atoi(r.URL.Query().Get("color")); err == nil && v >= 0 && v <= 6 {
		color = v
	}

	p := preset.Detect(email)
	a := &store.Account{
		UserID:       userFrom(r).ID,
		DisplayName:  displayName,
		Remark:       remark,
		SyncRange:    syncRange,
		Color:        color,
		Email:        email,
		IMAPHost:     p.IMAPHost,
		IMAPPort:     p.IMAPPort,
		IMAPSecurity: string(p.IMAPSecurity),
		SMTPHost:     p.SMTPHost,
		SMTPPort:     p.SMTPPort,
		SMTPSecurity: string(p.SMTPSecurity),
		AuthMethod:   "oauth2",
		CreatedAt:    time.Now(),
	}

	accessEnc, err := s.cipher.Encrypt([]byte(token.AccessToken))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	refreshEnc, err := s.cipher.Encrypt([]byte(token.RefreshToken))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	a.OAuthAccess = accessEnc
	a.OAuthRefresh = refreshEnc
	a.OAuthExpiry = token.Expiry

	// 先验证连接
	if err := s.mgr.TestConnection(a); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}

	if err := s.st.CreateAccount(a); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			s.reportEmailConflict(w, r, email)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}

	// 后台开始首次收取（先同步标记进度为运行中，避免前端首轮查询误判已结束）
	s.mgr.StartInitialSync(a)

	writeJSON(w, http.StatusCreated, a)
}

// saveOAuthToken 暂存授权完成的 token。
func (s *Server) saveOAuthToken(state string, token *oauth2.Token) {
	s.oauthMu.Lock()
	defer s.oauthMu.Unlock()
	s.oauthTokens[state] = token
}

// getOAuthToken 查询并删除暂存的 token（一次性读取）。
func (s *Server) getOAuthToken(state string) (*oauth2.Token, bool) {
	s.oauthMu.Lock()
	defer s.oauthMu.Unlock()
	token, ok := s.oauthTokens[state]
	if ok {
		delete(s.oauthTokens, state)
	}
	return token, ok
}

func (s *Server) deleteAccount(w http.ResponseWriter, r *http.Request) {
	a := s.accountFromRequest(w, r)
	if a == nil {
		return
	}
	// 只关闭被删账号的连接；连接被卡住的 IMAP 操作占用时转后台关闭，
	// 不再因等待其他账号的连接锁而让删除请求长时间挂起。
	s.mgr.CloseAccount(a.ID)
	if err := s.st.DeleteAccount(a.ID); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

type setSignatureReq struct {
	Signature string `json:"signature"`
}

func (s *Server) setSignature(w http.ResponseWriter, r *http.Request) {
	a := s.accountFromRequest(w, r)
	if a == nil {
		return
	}
	var req setSignatureReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	req.Signature = strings.TrimSpace(req.Signature)
	if len(req.Signature) > 16000 {
		writeError(w, http.StatusBadRequest, errors.New("签名过长，请控制在 16000 字符以内"))
		return
	}
	if err := s.st.SetSignature(a.ID, req.Signature); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	a.Signature = req.Signature
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "signature": req.Signature})
}

type setNamingReq struct {
	Remark      string `json:"remark"`
	DisplayName string `json:"displayName"`
	// Color 为主题色序号（0-6），nil 表示本次不修改主题色。
	Color *int `json:"color"`
}

func (s *Server) setNaming(w http.ResponseWriter, r *http.Request) {
	a := s.accountFromRequest(w, r)
	if a == nil {
		return
	}
	var req setNamingReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	req.Remark = strings.TrimSpace(req.Remark)
	req.DisplayName = strings.TrimSpace(req.DisplayName)
	if len(req.Remark) > 100 {
		writeError(w, http.StatusBadRequest, errors.New("备注名过长，请控制在 100 字符以内"))
		return
	}
	if len(req.DisplayName) > 100 {
		writeError(w, http.StatusBadRequest, errors.New("发件人昵称过长，请控制在 100 字符以内"))
		return
	}
	resp := map[string]any{"ok": true}
	// 仅携带 color 字段时只更新主题色，避免把空备注/昵称覆盖进库
	if req.Color != nil {
		color := normalizeColor(req.Color)
		if err := s.st.SetAccountColor(a.ID, color); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		a.Color = color
		resp["color"] = color
		writeJSON(w, http.StatusOK, resp)
		return
	}
	if err := s.st.SetAccountNaming(a.ID, req.Remark, req.DisplayName); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	a.Remark = req.Remark
	a.DisplayName = req.DisplayName
	resp["remark"] = req.Remark
	resp["displayName"] = req.DisplayName
	writeJSON(w, http.StatusOK, resp)
}

// NotifierDownload 返回托盘提醒客户端下载处理器（由 main.go 在根 mux 注册 /download/notifier）。
func (s *Server) NotifierDownload() http.Handler {
	return http.HandlerFunc(s.requireAuth(s.downloadNotifier))
}

func (s *Server) syncAccount(w http.ResponseWriter, r *http.Request) {
	a := s.accountFromRequest(w, r)
	if a == nil {
		return
	}
	if s.mgr.IsSyncing(a.ID) {
		writeError(w, http.StatusConflict, errors.New("该邮箱正在后台收取邮件，请稍后再试"))
		return
	}
	res, err := s.mgr.SyncAccount(a)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// syncProgress 返回账号当前后台收取进度（设置界面进度条用）。
func (s *Server) syncProgress(w http.ResponseWriter, r *http.Request) {
	a := s.accountFromRequest(w, r)
	if a == nil {
		return
	}
	writeJSON(w, http.StatusOK, s.mgr.GetSyncProgress(a.ID))
}

type historySyncReq struct {
	Range string `json:"range"`
}

// historySync 设置界面「收取历史邮件」：按所选时间段后台补收。
// 若账号实际已收取的范围已覆盖所选范围（maxSyncedRange >= range）则不再收取。
func (s *Server) historySync(w http.ResponseWriter, r *http.Request) {
	a := s.accountFromRequest(w, r)
	if a == nil {
		return
	}
	var req historySyncReq
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("请求数据无效：%w", err))
		return
	}
	rang := normalizeSyncRange(req.Range)

	// 已收取范围覆盖所选范围：无需重复收取（只更新期望范围，便于补漏过滤）。
	if store.RangeRank(a.MaxSyncedRange) >= store.RangeRank(rang) {
		if a.SyncRange != rang {
			_ = s.st.SetAccountSyncRange(a.ID, rang)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"started": false, "reason": "covered", "maxSyncedRange": a.MaxSyncedRange,
		})
		return
	}
	if s.mgr.IsSyncing(a.ID) {
		writeError(w, http.StatusConflict, errors.New("该邮箱正在后台收取邮件，请稍后再试"))
		return
	}
	if err := s.st.SetAccountSyncRange(a.ID, rang); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	a.SyncRange = rang

	// 后台按新范围收取（先同步标记进度为运行中）
	s.mgr.StartInitialSync(a)

	writeJSON(w, http.StatusOK, map[string]any{"started": true})
}

func (s *Server) listPresets(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, preset.List())
}

// ---------------- folders / messages ----------------

type folderView struct {
	*store.Folder
	DisplayName string `json:"displayName"`
	Special     string `json:"special"`
	// Complete 表示本地已缓存该文件夹的全部邮件元数据，
	// 此时灰色总数才与列表条数一致；大文件夹只缓存近期邮件，不显示总数。
	Complete bool `json:"complete"`
}

func (s *Server) listFolders(w http.ResponseWriter, r *http.Request) {
	a := s.accountFromRequest(w, r)
	if a == nil {
		return
	}
	folders, err := s.st.ListFolders(a.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}

	out := make([]folderView, 0, len(folders))
	for _, f := range folders {
		out = append(out, folderView{
			Folder:      f,
			DisplayName: mailbox.DisplayName(f.Name),
			Special:     specialKind(f),
			Complete:    f.Total <= mailbox.FullMetaLimit,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func specialKind(f *store.Folder) string {
	if strings.EqualFold(f.Name, "INBOX") {
		return "inbox"
	}
	fields := strings.Fields(f.Attrs)
	for _, attr := range fields {
		switch strings.ToLower(attr) {
		case `\sent`:
			return "sent"
		case `\drafts`:
			return "drafts"
		case `\trash`:
			return "trash"
		case `\junk`:
			return "junk"
		}
	}
	if mailbox.IsJunkFolder(f.Name, f.Attrs) {
		return "junk"
	}
	return ""
}

func (s *Server) listMessages(w http.ResponseWriter, r *http.Request) {
	a := s.accountFromRequest(w, r)
	if a == nil {
		return
	}
	mailboxName := strings.TrimSpace(r.URL.Query().Get("mailbox"))
	if mailboxName == "" {
		mailboxName = "INBOX"
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	filter := strings.TrimSpace(r.URL.Query().Get("filter"))

	msgs, err := s.st.ListMessagesFiltered(a.ID, mailboxName, filter, limit, offset)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if msgs == nil {
		msgs = []*store.Message{}
	}
	if r.URL.Query().Get("thread") == "1" {
		_ = s.st.FillThreadCounts(msgs)
	}
	s.applyContactNames(userFrom(r).ID, msgs...)
	writeJSON(w, http.StatusOK, msgs)
}

func (s *Server) enrichMessageForView(a *store.Account, m *store.Message) {
	if m == nil {
		return
	}
	if m.BodyHTML != "" && !strings.HasPrefix(m.BodyHTML, `<base target="_blank">`) {
		m.BodyHTML = `<base target="_blank">` + m.BodyHTML
	}
	// 若邮件附带 .ics 日历邀请，尝试解析首个 VEVENT 摘要供前端展示会议卡片。
	for _, att := range m.Attachments {
		ct := strings.ToLower(att.ContentType)
		fn := strings.ToLower(att.Filename)
		if strings.Contains(ct, "calendar") || strings.HasSuffix(fn, ".ics") {
			if _, _, data, ferr := s.mgr.FetchAttachment(a, m.Mailbox, m.UID, att.Part); ferr == nil {
				if inv := mailbox.ParseICS(data); inv != nil {
					m.ICSInvite = inv
					break
				}
			}
		}
	}
}

func (s *Server) getMessage(w http.ResponseWriter, r *http.Request) {
	a := s.accountFromRequest(w, r)
	if a == nil {
		return
	}
	mailboxName := strings.TrimSpace(r.URL.Query().Get("mailbox"))
	uid, err := parseUID(r)
	if mailboxName == "" || err != nil {
		writeError(w, http.StatusBadRequest, errors.New("mailbox 与 uid 参数必填"))
		return
	}

	m, err := s.mgr.OpenMessage(a, mailboxName, uint32(uid))
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	s.enrichMessageForView(a, m)
	s.applyContactNames(userFrom(r).ID, m)
	writeJSON(w, http.StatusOK, m)
}

// getThread 返回与指定邮件属于同一往来会话的全部本地缓存邮件（跨文件夹，按时间正序旧 → 新）。
// 最新一封（及锚点邮件若尚未缓存正文）会按需拉取正文；其余历史邮件若本地已缓存正文则一并返回，
// 未缓存正文的在前端用户点击展开时再按需加载。
func (s *Server) getThread(w http.ResponseWriter, r *http.Request) {
	a := s.accountFromRequest(w, r)
	if a == nil {
		return
	}
	mailboxName := strings.TrimSpace(r.URL.Query().Get("mailbox"))
	uid, err := parseUID(r)
	if mailboxName == "" || err != nil {
		writeError(w, http.StatusBadRequest, errors.New("mailbox 与 uid 参数必填"))
		return
	}

	msgs, err := s.st.ListThreadMessages(a.ID, mailboxName, uint32(uid))
	if err != nil {
		// 本地未命中时回退打开单封
		m, oerr := s.mgr.OpenMessage(a, mailboxName, uint32(uid))
		if oerr != nil {
			writeError(w, http.StatusBadGateway, oerr)
			return
		}
		msgs = []*store.Message{m}
	}
	if len(msgs) == 0 {
		writeError(w, http.StatusNotFound, errors.New("未找到该邮件"))
		return
	}

	// 确保最新一封邮件的正文已加载，便于右侧会话视图直接展开阅读
	lastIdx := len(msgs) - 1
	if !msgs[lastIdx].BodyLoaded {
		if loaded, lerr := s.mgr.OpenMessage(a, msgs[lastIdx].Mailbox, msgs[lastIdx].UID); lerr == nil && loaded != nil {
			msgs[lastIdx] = loaded
		}
	}
	// 对已缓存正文的邮件补全 HTML base 标签与 .ics 解析
	for _, m := range msgs {
		if m.BodyLoaded {
			s.enrichMessageForView(a, m)
		}
	}
	s.applyContactNames(userFrom(r).ID, msgs...)
	writeJSON(w, http.StatusOK, map[string]any{
		"messages": msgs,
	})
}

// applyContactNames 用通讯录姓名覆盖消息地址的显示名（仅展示层，不回写库存的原始值）。
// 通讯录中的姓名优先于邮件头原始显示名——用户修改联系人姓名后，历史邮件立即显示新名。
func (s *Server) applyContactNames(userID int64, msgs ...*store.Message) {
	names, err := s.st.ContactNames(userID)
	if err != nil || len(names) == 0 {
		return
	}
	for _, m := range msgs {
		if m == nil {
			continue
		}
		if n := names[strings.ToLower(m.FromAddr)]; n != "" {
			m.FromName = n
		}
		for i := range m.ToList {
			if n := names[strings.ToLower(m.ToList[i].Addr)]; n != "" {
				m.ToList[i].Name = n
			}
		}
		for i := range m.CcList {
			if n := names[strings.ToLower(m.CcList[i].Addr)]; n != "" {
				m.CcList[i].Name = n
			}
		}
	}
}

func (s *Server) getAttachment(w http.ResponseWriter, r *http.Request) {
	a := s.accountFromRequest(w, r)
	if a == nil {
		return
	}
	mailboxName := strings.TrimSpace(r.URL.Query().Get("mailbox"))
	uid, err := parseUID(r)
	part := strings.TrimSpace(r.URL.Query().Get("part"))
	if mailboxName == "" || err != nil || part == "" {
		writeError(w, http.StatusBadRequest, errors.New("mailbox、uid、part 参数必填"))
		return
	}

	filename, contentType, data, err := s.mgr.FetchAttachment(a, mailboxName, uint32(uid), part)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}

	w.Header().Set("Content-Type", contentType)
	disp := "attachment"
	if r.URL.Query().Get("inline") == "1" {
		disp = "inline"
	}
	w.Header().Set("Content-Disposition",
		fmt.Sprintf(`%s; filename*=UTF-8''%s`, disp, url.PathEscape(filename)))
	w.Header().Set("Cache-Control", "private, no-cache")
	_, _ = w.Write(data)
}

// ---------------- flags / move / delete ----------------

type uidOpReq struct {
	Mailbox string   `json:"mailbox"`
	UIDs    []uint32 `json:"uids"`
	Op      string   `json:"op"`
	Dest    string   `json:"dest"`
}

func (s *Server) setFlags(w http.ResponseWriter, r *http.Request) {
	a := s.accountFromRequest(w, r)
	if a == nil {
		return
	}
	var req uidOpReq
	if err := decodeJSON(r, &req); err != nil || len(req.UIDs) == 0 {
		writeError(w, http.StatusBadRequest, errors.New("请求数据无效"))
		return
	}
	if err := s.mgr.SetMessageFlags(a, req.Mailbox, req.UIDs, req.Op); err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// markAllRead 一键把某个文件夹中的所有未读邮件标为已读。
func (s *Server) markAllRead(w http.ResponseWriter, r *http.Request) {
	a := s.accountFromRequest(w, r)
	if a == nil {
		return
	}
	var req struct {
		Mailbox string `json:"mailbox"`
	}
	if err := decodeJSON(r, &req); err != nil || strings.TrimSpace(req.Mailbox) == "" {
		writeError(w, http.StatusBadRequest, errors.New("请求数据无效"))
		return
	}
	n, err := s.mgr.MarkAllRead(a, req.Mailbox)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"marked": n})
}

func (s *Server) moveMessages(w http.ResponseWriter, r *http.Request) {
	a := s.accountFromRequest(w, r)
	if a == nil {
		return
	}
	var req uidOpReq
	if err := decodeJSON(r, &req); err != nil || len(req.UIDs) == 0 {
		writeError(w, http.StatusBadRequest, errors.New("请求数据无效"))
		return
	}
	if err := s.mgr.MoveMessages(a, req.Mailbox, req.UIDs, req.Dest); err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

type moveSenderReq struct {
	Mailbox  string `json:"mailbox"`
	FromAddr string `json:"fromAddr"`
	Dest     string `json:"dest"`
}

// moveSenderMessages 把指定文件夹中某发件人的全部邮件移动到目标文件夹。
func (s *Server) moveSenderMessages(w http.ResponseWriter, r *http.Request) {
	a := s.accountFromRequest(w, r)
	if a == nil {
		return
	}
	var req moveSenderReq
	if err := decodeJSON(r, &req); err != nil ||
		strings.TrimSpace(req.Mailbox) == "" ||
		strings.TrimSpace(req.FromAddr) == "" ||
		strings.TrimSpace(req.Dest) == "" {
		writeError(w, http.StatusBadRequest, errors.New("请求数据无效"))
		return
	}
	n, err := s.mgr.MoveSenderMessages(a, req.Mailbox, req.FromAddr, req.Dest)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"moved": n})
}

func (s *Server) deleteMessages(w http.ResponseWriter, r *http.Request) {
	a := s.accountFromRequest(w, r)
	if a == nil {
		return
	}
	var req uidOpReq
	if err := decodeJSON(r, &req); err != nil || len(req.UIDs) == 0 {
		writeError(w, http.StatusBadRequest, errors.New("请求数据无效"))
		return
	}
	if err := s.mgr.DeleteMessages(a, req.Mailbox, req.UIDs); err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) starred(w http.ResponseWriter, r *http.Request) {
	a := s.accountFromRequest(w, r)
	if a == nil {
		return
	}
	msgs, err := s.st.ListStarred(a.ID, 100)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if msgs == nil {
		msgs = []*store.Message{}
	}
	if r.URL.Query().Get("thread") == "1" {
		_ = s.st.FillThreadCounts(msgs)
	}
	s.applyContactNames(userFrom(r).ID, msgs...)
	writeJSON(w, http.StatusOK, msgs)
}

// search 跨账号全局搜索：在当前用户名下所有邮箱账号的全部文件夹中按关键词搜索。
func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeJSON(w, http.StatusOK, []*store.Message{})
		return
	}
	// scope 可重复传参（?scope=subject&scope=body）；不传=全部范围。
	var scopes []string
	for _, sc := range r.URL.Query()["scope"] {
		sc = strings.TrimSpace(sc)
		switch sc {
		case store.ScopeSubject, store.ScopeFrom, store.ScopeTo, store.ScopeBody, store.ScopeAttach:
			scopes = append(scopes, sc)
		}
	}
	msgs, err := s.st.SearchMessages(userFrom(r).ID, q, scopes, 100)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	s.applyContactNames(userFrom(r).ID, msgs...)
	writeJSON(w, http.StatusOK, msgs)
}

// ---------------- send ----------------

type composeReq struct {
	To             []string `json:"to"`
	Cc             []string `json:"cc"`
	Bcc            []string `json:"bcc"`
	Subject        string   `json:"subject"`
	Text           string   `json:"text"`
	HTML           string   `json:"html"`
	InReplyTo      string   `json:"inReplyTo"`
	References     []string `json:"references"`
	ReplaceMailbox string   `json:"replaceMailbox,omitempty"`
	ReplaceUID     uint32   `json:"replaceUid,omitempty"`
}

func (s *Server) send(w http.ResponseWriter, r *http.Request) {
	a := s.accountFromRequest(w, r)
	if a == nil {
		return
	}

	meta, atts, err := parseCompose(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}

	params := &mailbox.SendParams{
		To: meta.To, Cc: meta.Cc, Bcc: meta.Bcc,
		Subject: meta.Subject, Text: meta.Text, HTML: meta.HTML,
		InReplyTo: meta.InReplyTo, References: meta.References,
		Attachments: atts,
	}

	if err := s.mgr.Send(a, params); err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	if meta.ReplaceMailbox != "" && meta.ReplaceUID > 0 {
		go func() {
			_ = s.mgr.DeleteMessages(a, meta.ReplaceMailbox, []uint32{meta.ReplaceUID})
		}()
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) saveDraft(w http.ResponseWriter, r *http.Request) {
	a := s.accountFromRequest(w, r)
	if a == nil {
		return
	}

	meta, atts, err := parseCompose(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}

	params := &mailbox.SendParams{
		To: meta.To, Cc: meta.Cc, Bcc: meta.Bcc,
		Subject: meta.Subject, Text: meta.Text, HTML: meta.HTML,
		InReplyTo: meta.InReplyTo, References: meta.References,
		Attachments: atts,
	}

	if err := s.mgr.SaveDraft(a, params); err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	if meta.ReplaceMailbox != "" && meta.ReplaceUID > 0 {
		go func() {
			_ = s.mgr.DeleteMessages(a, meta.ReplaceMailbox, []uint32{meta.ReplaceUID})
		}()
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// parseCompose 解析 JSON 或 multipart 写信请求，返回元数据与附件。
func parseCompose(r *http.Request) (*composeReq, []*mailbox.AttachmentInput, error) {
	var (
		meta composeReq
		atts []*mailbox.AttachmentInput
	)

	contentType := r.Header.Get("Content-Type")
	if strings.HasPrefix(contentType, "multipart/form-data") {
		if err := r.ParseMultipartForm(35 << 20); err != nil {
			return nil, nil, errors.New("表单解析失败")
		}
		if err := json.Unmarshal([]byte(r.FormValue("meta")), &meta); err != nil {
			return nil, nil, errors.New("meta 数据无效")
		}
		files := r.MultipartForm.File["attachment"]
		for _, fh := range files {
			f, err := fh.Open()
			if err != nil {
				continue
			}
			data, err := io.ReadAll(f)
			f.Close()
			if err != nil {
				continue
			}
			ct := fh.Header.Get("Content-Type")
			atts = append(atts, &mailbox.AttachmentInput{
				Filename: fh.Filename, ContentType: ct, Data: data,
			})
		}
	} else {
		if err := decodeJSON(r, &meta); err != nil {
			return nil, nil, errors.New("请求数据无效")
		}
	}
	return &meta, atts, nil
}

// ---------------- image proxy ----------------

func (s *Server) proxyImage(w http.ResponseWriter, r *http.Request) {
	raw := strings.TrimSpace(r.URL.Query().Get("u"))
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		writeError(w, http.StatusBadRequest, errors.New("图片 URL 无效"))
		return
	}

	resp, err := s.http.Get(u.String())
	if err != nil {
		writeError(w, http.StatusBadGateway, errors.New("图片获取失败"))
		return
	}
	defer resp.Body.Close()

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	ext := strings.ToLower(path.Ext(u.Path))
	imageExt := map[string]bool{".jpg": true, ".jpeg": true, ".png": true, ".gif": true,
		".webp": true, ".bmp": true, ".svg": true, ".ico": true}

	if !strings.HasPrefix(ct, "image/") && !(ct == "application/octet-stream" && imageExt[ext]) {
		writeError(w, http.StatusUnsupportedMediaType, errors.New("仅允许代理图片资源"))
		return
	}

	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = io.Copy(w, io.LimitReader(resp.Body, 10<<20))
}

func orDefault(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}
