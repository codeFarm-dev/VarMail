// Package api 实现 Varmail 的 REST API，连接前端与邮件/存储层。
package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"varmail/internal/cryptox"
	"varmail/internal/mailbox"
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
}

// NewServer 创建 API 服务。
func NewServer(st *store.Store, mgr *mailbox.Manager, c *cryptox.Cipher, dataDir string) *Server {
	return &Server{
		st: st, mgr: mgr, cipher: c, dataDir: dataDir,
		http:      &http.Client{Timeout: 15 * time.Second},
		restartCh: make(chan struct{}, 1),
	}
}

// RegisterRestart 返回重启信号通道（由 main 监听）。
func (s *Server) RegisterRestart() chan struct{} { return s.restartCh }

// Routes 注册全部 API 路由（Go 1.22 方法+通配符模式）。
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()

	// 公开：认证与服务商预设
	mux.HandleFunc("POST /api/auth/register", s.register)
	mux.HandleFunc("POST /api/auth/login", s.login)
	mux.HandleFunc("POST /api/auth/logout", s.logout)
	mux.HandleFunc("GET /api/presets", s.listPresets)

	// 需登录
	mux.HandleFunc("GET /api/auth/me", s.requireAuth(s.me))
	mux.HandleFunc("GET /api/accounts", s.requireAuth(s.listAccounts))
	mux.HandleFunc("POST /api/accounts", s.requireAuth(s.addAccount))
	mux.HandleFunc("DELETE /api/accounts/{id}", s.requireAuth(s.deleteAccount))
	mux.HandleFunc("POST /api/accounts/{id}/sync", s.requireAuth(s.syncAccount))
	mux.HandleFunc("GET /api/accounts/{id}/folders", s.requireAuth(s.listFolders))
	mux.HandleFunc("GET /api/accounts/{id}/messages", s.requireAuth(s.listMessages))
	mux.HandleFunc("GET /api/accounts/{id}/message", s.requireAuth(s.getMessage))
	mux.HandleFunc("GET /api/accounts/{id}/attachment", s.requireAuth(s.getAttachment))
	mux.HandleFunc("POST /api/accounts/{id}/flags", s.requireAuth(s.setFlags))
	mux.HandleFunc("POST /api/accounts/{id}/read-all", s.requireAuth(s.markAllRead))
	mux.HandleFunc("POST /api/accounts/{id}/signature", s.requireAuth(s.setSignature))
	mux.HandleFunc("POST /api/accounts/{id}/move", s.requireAuth(s.moveMessages))
	mux.HandleFunc("POST /api/accounts/{id}/delete", s.requireAuth(s.deleteMessages))
	mux.HandleFunc("POST /api/accounts/{id}/send", s.requireAuth(s.send))
	mux.HandleFunc("POST /api/accounts/{id}/draft", s.requireAuth(s.saveDraft))
	mux.HandleFunc("GET /api/accounts/{id}/search", s.requireAuth(s.search))
	mux.HandleFunc("GET /api/accounts/{id}/starred", s.requireAuth(s.starred))
	mux.HandleFunc("GET /api/proxy", s.requireAuth(s.proxyImage))

	// 系统：数据目录、重启
	mux.HandleFunc("GET /api/system/data-dir", s.requireAuth(s.getDataDir))
	mux.HandleFunc("POST /api/system/data-dir", s.requireAuth(s.setDataDir))
	mux.HandleFunc("POST /api/system/restart", s.requireAuth(s.restart))

	// 联系人
	mux.HandleFunc("GET /api/contacts", s.requireAuth(s.listContacts))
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
	writeJSON(w, http.StatusOK, list)
}

type addAccountReq struct {
	DisplayName  string `json:"displayName"`
	Email        string `json:"email"`
	Password     string `json:"password"`
	Username     string `json:"username"`
	IMAPHost     string `json:"imapHost"`
	IMAPPort     int    `json:"imapPort"`
	IMAPSecurity string `json:"imapSecurity"`
	SMTPHost     string `json:"smtpHost"`
	SMTPPort     int    `json:"smtpPort"`
	SMTPSecurity string `json:"smtpSecurity"`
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

	a := &store.Account{
		UserID:      userFrom(r).ID,
		DisplayName: name, Email: email, Username: strings.TrimSpace(req.Username),
		IMAPHost: imapHost, IMAPPort: imapPort, IMAPSecurity: imapSec,
		SMTPHost: smtpHost, SMTPPort: smtpPort, SMTPSecurity: smtpSec,
		PasswordEnc: enc, CreatedAt: time.Now(),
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

	// 后台开始首次同步
	go func() {
		defer func() { _ = recover() }()
		_, _ = s.mgr.SyncAccount(a)
	}()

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

func (s *Server) deleteAccount(w http.ResponseWriter, r *http.Request) {
	a := s.accountFromRequest(w, r)
	if a == nil {
		return
	}
	s.mgr.CloseAll() // 关闭持久连接（后续操作自动重连）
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
	if len(req.Signature) > 2000 {
		writeError(w, http.StatusBadRequest, errors.New("签名过长，请控制在 2000 字符以内"))
		return
	}
	if err := s.st.SetSignature(a.ID, req.Signature); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	a.Signature = req.Signature
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "signature": req.Signature})
}

func (s *Server) syncAccount(w http.ResponseWriter, r *http.Request) {
	a := s.accountFromRequest(w, r)
	if a == nil {
		return
	}
	res, err := s.mgr.SyncAccount(a)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) listPresets(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, preset.List())
}

// ---------------- folders / messages ----------------

type folderView struct {
	*store.Folder
	DisplayName string `json:"displayName"`
	Special     string `json:"special"`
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
			Folder: f, DisplayName: mailbox.DisplayName(f.Name), Special: specialKind(f),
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

	msgs, err := s.st.ListMessages(a.ID, mailboxName, limit, offset)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if msgs == nil {
		msgs = []*store.Message{}
	}
	writeJSON(w, http.StatusOK, msgs)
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
	if m.BodyHTML != "" {
		m.BodyHTML = `<base target="_blank">` + m.BodyHTML
	}
	writeJSON(w, http.StatusOK, m)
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
	w.Header().Set("Content-Disposition",
		fmt.Sprintf(`attachment; filename*=UTF-8''%s`, url.PathEscape(filename)))
	w.Header().Set("Cache-Control", "private, max-age=3600")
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
	writeJSON(w, http.StatusOK, msgs)
}

func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	a := s.accountFromRequest(w, r)
	if a == nil {
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeJSON(w, http.StatusOK, []*store.Message{})
		return
	}
	msgs, err := s.st.SearchMessages(a.ID, q, 50)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, msgs)
}

// ---------------- send ----------------

type composeReq struct {
	To         []string `json:"to"`
	Cc         []string `json:"cc"`
	Bcc        []string `json:"bcc"`
	Subject    string   `json:"subject"`
	Text       string   `json:"text"`
	HTML       string   `json:"html"`
	InReplyTo  string   `json:"inReplyTo"`
	References []string `json:"references"`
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
