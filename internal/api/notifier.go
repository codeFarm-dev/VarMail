// 邮件提醒客户端配套接口：
//   - GET  /api/notifier/stream      SSE 新邮件推送（HTTP Basic 认证）
//   - POST /api/notifier/auto-login  换取一次性登录令牌（HTTP Basic 认证）
//   - GET  /auto-login?token=xxx     消费令牌、种会话并跳转（AutoLogin 处理器，由 main 注册）
package api

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"varmail/internal/mailbox"
	"varmail/internal/store"
	"varmail/internal/version"
)

var (
	errBasicRequired       = errors.New("需要提醒客户端认证")
	errBasicInvalid        = errors.New("用户名或密码错误")
	errStreamingUnsupported = errors.New("服务器不支持流式响应")
)

// ---------------- SSE 推送 broker ----------------

// notifierReplayLimit 单次连接最多补发的离线事件条数。
const notifierReplayLimit = 200

// sseMsg 是订阅者通道里流转的一条事件：id 为持久化事件 ID（0 表示未落库，
// 不参与去重与水位），data 为事件 JSON。
type sseMsg struct {
	id   int64
	data []byte
}

type sseBroker struct {
	mu   sync.Mutex
	subs map[int64]map[chan sseMsg]struct{} // userID → 订阅者集合
}

func newSSEBroker() *sseBroker {
	return &sseBroker{subs: map[int64]map[chan sseMsg]struct{}{}}
}

// subscribe 订阅某用户的事件流，返回事件通道与取消函数。
func (b *sseBroker) subscribe(userID int64) (chan sseMsg, func()) {
	ch := make(chan sseMsg, 16)

	b.mu.Lock()
	set := b.subs[userID]
	if set == nil {
		set = map[chan sseMsg]struct{}{}
		b.subs[userID] = set
	}
	set[ch] = struct{}{}
	b.mu.Unlock()

	return ch, func() {
		b.mu.Lock()
		if set := b.subs[userID]; set != nil {
			delete(set, ch)
			if len(set) == 0 {
				delete(b.subs, userID)
			}
		}
		b.mu.Unlock()
		close(ch)
	}
}

// publish 向某用户的全部订阅者推送一条事件（非阻塞，慢消费者丢弃）。
func (b *sseBroker) publish(userID int64, evID int64, data []byte) {
	b.mu.Lock()
	set := b.subs[userID]
	chans := make([]chan sseMsg, 0, len(set))
	for ch := range set {
		chans = append(chans, ch)
	}
	b.mu.Unlock()

	msg := sseMsg{id: evID, data: data}
	for _, ch := range chans {
		select {
		case ch <- msg:
		default:
		}
	}
}

// ---------------- 一次性自动登录令牌 ----------------

const autoLoginTTL = 60 * time.Second

type loginToken struct {
	userID int64
	exp    time.Time
}

type tokenStore struct {
	mu     sync.Mutex
	tokens map[string]loginToken
}

func newTokenStore() *tokenStore {
	return &tokenStore{tokens: map[string]loginToken{}}
}

func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func (t *tokenStore) create(userID int64) (string, error) {
	tok, err := randomToken()
	if err != nil {
		return "", err
	}
	t.mu.Lock()
	t.tokens[tok] = loginToken{userID: userID, exp: time.Now().Add(autoLoginTTL)}
	t.mu.Unlock()
	return tok, nil
}

// consume 取出并删除令牌；过期或不存在返回 false。
func (t *tokenStore) consume(tok string) (loginToken, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()

	// 顺手清理过期令牌
	now := time.Now()
	for k, v := range t.tokens {
		if now.After(v.exp) {
			delete(t.tokens, k)
		}
	}

	v, ok := t.tokens[tok]
	if ok {
		delete(t.tokens, tok)
	}
	return v, ok
}

// ---------------- Server 集成 ----------------

// mailEvent 是推送给提醒客户端的事件载荷。
type mailEvent struct {
	Type         string `json:"type"`
	AccountID    int64  `json:"accountId"`
	AccountEmail string `json:"accountEmail"`
	Folder       string `json:"folder"`
	UID          uint32 `json:"uid"`
	From         string `json:"from"`
	FromAddr     string `json:"fromAddr"`
	Subject      string `json:"subject"`
}

// PublishNewMail 将一封新邮件推送给该用户的提醒客户端。
// 事件先落库（供客户端离线后重连补推），再实时广播。
func (s *Server) PublishNewMail(e mailbox.NewMailEvent) {
	from := e.FromName
	if from == "" {
		from = e.FromAddr
	}
	var accountEmail string
	if a, err := s.st.GetAccount(e.AccountID); err == nil {
		accountEmail = a.Email
	}
	data, err := json.Marshal(mailEvent{
		Type:         "mail",
		AccountID:    e.AccountID,
		AccountEmail: accountEmail,
		Folder:    e.Folder,
		UID:       e.UID,
		From:      from,
		FromAddr:  e.FromAddr,
		Subject:   e.Subject,
	})
	if err != nil {
		return
	}
	// 落库失败不阻断实时推送，只是该事件不参与离线补推
	evID, err := s.st.AppendNotifierEvent(e.UserID, string(data))
	if err != nil {
		evID = 0
	}
	s.broker.publish(e.UserID, evID, data)

	// 同步通知已登录的 Web 前端实时刷新列表与未读角标
	s.PublishSyncEvent(mailbox.SyncEvent{
		UserID:    e.UserID,
		AccountID: e.AccountID,
		Kind:      "messages",
		Folder:    e.Folder,
		Fetched:   1,
	})

	// 手机微信提醒：并入该用户的聚合批次（内部按窗口合并、读配置、异步发送）。
	s.pushFan.Enqueue(e, accountEmail)
}

// PublishSyncEvent 将后台同步进展（文件夹落库、邮件入库、进度更新/完成）实时推送给该用户的 Web 前端。
func (s *Server) PublishSyncEvent(e mailbox.SyncEvent) {
	if s.webBroker == nil || e.UserID == 0 {
		return
	}
	data, err := json.Marshal(e)
	if err != nil {
		return
	}
	s.webBroker.publish(e.UserID, 0, data)
}

// webEventStream 为已登录的 Web 前端提供 SSE 实时事件流（/api/events）。
func (s *Server) webEventStream(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	if u == nil {
		writeError(w, http.StatusUnauthorized, errors.New("未登录"))
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, errStreamingUnsupported)
		return
	}

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")

	ch, cancel := s.webBroker.subscribe(u.ID)
	defer cancel()

	_, _ = fmt.Fprintf(w, "event: hello\ndata: {\"ok\":true}\n\n")
	flusher.Flush()

	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case msg, open := <-ch:
			if !open {
				return
			}
			_, _ = fmt.Fprintf(w, "event: sync\ndata: %s\n\n", msg.data)
			flusher.Flush()
		case <-ping.C:
			_, _ = fmt.Fprintf(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

// authBasic 用 HTTP Basic Auth 校验用户名密码，返回用户。
func (s *Server) authBasic(w http.ResponseWriter, r *http.Request) (*store.User, bool) {
	user, pass, ok := r.BasicAuth()
	if !ok {
		w.Header().Set("WWW-Authenticate", `Basic realm="Varmail"`)
		writeError(w, http.StatusUnauthorized, errBasicRequired)
		return nil, false
	}
	u, err := s.st.GetUserByUsername(user)
	if err != nil || !verifyPassword(pass, u.PasswordHash) {
		w.Header().Set("WWW-Authenticate", `Basic realm="Varmail"`)
		writeError(w, http.StatusUnauthorized, errBasicInvalid)
		return nil, false
	}
	return u, true
}

// notifierStream 处理 SSE 长连接。
func (s *Server) notifierStream(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authBasic(w, r)
	if !ok {
		return
	}

	// 记录当前用户的在线客户端版本，断开时自动清理，避免未运行客户端或跨用户误报。
	if v := parseClientVersion(r); v != "" {
		unreg := s.registerNotifierVersion(u.ID, v)
		defer unreg()
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, errStreamingUnsupported)
		return
	}

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")

	ch, cancel := s.broker.subscribe(u.ID)
	defer cancel()

	// 连接成功问候
	_, _ = fmt.Fprintf(w, "event: hello\ndata: {\"ok\":true}\n\n")
	flusher.Flush()

	// 离线补推：客户端带上次收到的最大事件 ID（SSE Last-Event-ID），
	// 服务端补发该 ID 之后落库的事件。先订阅再补发：补发期间到达的实时
	// 事件已在通道中缓冲，主循环按 ID 去重，既不漏发也不重发。
	after := parseLastEventID(r)
	if after > 0 {
		if events, err := s.st.NotifierEventsAfter(u.ID, after, notifierReplayLimit); err == nil {
			for _, ev := range events {
				_, _ = fmt.Fprintf(w, "id: %d\nevent: mail\ndata: %s\n\n", ev.ID, ev.Payload)
				if ev.ID > after {
					after = ev.ID
				}
			}
			if len(events) > 0 {
				flusher.Flush()
			}
		}
	}

	heartbeat := time.NewTicker(25 * time.Second)
	defer heartbeat.Stop()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case <-heartbeat.C:
			_, _ = fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		case msg := <-ch:
			if msg.id > 0 {
				if msg.id <= after {
					continue // 补发阶段已覆盖
				}
				after = msg.id
				_, _ = fmt.Fprintf(w, "id: %d\nevent: mail\ndata: %s\n\n", msg.id, msg.data)
			} else {
				_, _ = fmt.Fprintf(w, "event: mail\ndata: %s\n\n", msg.data)
			}
			flusher.Flush()
		}
	}
}

// parseLastEventID 解析客户端上报的补推水位：SSE 标准的 Last-Event-ID 头，
// 兼容 ?after= 查询参数。缺失或非法时返回 0（不补发）。
func parseLastEventID(r *http.Request) int64 {
	v := strings.TrimSpace(r.Header.Get("Last-Event-ID"))
	if v == "" {
		v = strings.TrimSpace(r.URL.Query().Get("after"))
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// parseClientVersion 解析 SSE 请求中的客户端版本号（?v=a.b.c.d）。
// 仅接受数字与点号构成的版本串（兼容旧版三段式与单数字格式），非法时返回空串。
func parseClientVersion(r *http.Request) string {
	v := strings.TrimSpace(r.URL.Query().Get("v"))
	if v == "" || len(v) > 32 {
		return ""
	}
	for _, c := range v {
		if (c < '0' || c > '9') && c != '.' {
			return ""
		}
	}
	return v
}

// registerNotifierVersion 记录当前用户一条在线客户端连接的版本，返回注销函数。
func (s *Server) registerNotifierVersion(userID int64, v string) func() {
	connID := s.notifierSeq.Add(1)
	s.notifierMu.Lock()
	if s.notifierVers == nil {
		s.notifierVers = make(map[int64]map[int64]string)
	}
	if s.notifierVers[userID] == nil {
		s.notifierVers[userID] = make(map[int64]string)
	}
	s.notifierVers[userID][connID] = v
	s.notifierMu.Unlock()
	return func() {
		s.notifierMu.Lock()
		if m := s.notifierVers[userID]; m != nil {
			delete(m, connID)
			if len(m) == 0 {
				delete(s.notifierVers, userID)
			}
		}
		s.notifierMu.Unlock()
	}
}

// activeNotifierVersion 返回指定用户当前在线客户端的版本号（未连接返回空串）。
func (s *Server) activeNotifierVersion(userID int64) string {
	s.notifierMu.Lock()
	defer s.notifierMu.Unlock()
	for _, v := range s.notifierVers[userID] {
		if v != "" {
			return v
		}
	}
	return ""
}

// clientVersion 返回服务端版本、GitHub 最新客户端版本与当前用户在线的本机客户端版本
// （client 为空串表示当前用户未运行桌面客户端）。
func (s *Server) clientVersion(w http.ResponseWriter, r *http.Request) {
	client := ""
	if u := userFrom(r); u != nil {
		client = s.activeNotifierVersion(u.ID)
	}
	m := getLatestClientManifest()
	latest := strings.TrimSpace(m.Version)
	if latest == "" {
		latest = version.Notifier
	}
	goos, goarch := detectClientPlatform(r)
	key, rawAsset := selectAssetURL(m.Assets, goos, goarch)
	writeJSON(w, http.StatusOK, map[string]any{
		"server":        version.Server,
		"latest":        latest,
		"client":        client,
		"notes":         m.Notes,
		"detected_os":   goos,
		"detected_arch": goarch,
		"detected_key":  key,
		"available":     rawAsset != "",
		"download_url":  "/download/notifier?os=" + goos + "&arch=" + goarch,
		"release_url":   "https://github.com/codeFarm-dev/VarMail/releases/latest",
	})
}

// issueAutoLoginToken 校验账号密码并签发一次性登录令牌。
func (s *Server) issueAutoLoginToken(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authBasic(w, r)
	if !ok {
		return
	}
	tok, err := s.loginTokens.create(u.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"token": tok})
}

// notifierAccounts 返回当前用户全部邮箱的备注名与未读邮件数合计（默认排除垃圾邮件文件夹），供托盘客户端菜单展示。
func (s *Server) notifierAccounts(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authBasic(w, r)
	if !ok {
		return
	}
	summary, err := s.st.UnreadSummaryByUser(u.ID, mailbox.IsJunkFolder)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if summary == nil {
		summary = []store.AccountUnreadSummary{}
	}
	writeJSON(w, http.StatusOK, summary)
}

// AutoLogin 消费一次性令牌：创建会话、种 cookie、跳转首页。
// 注册在顶层 mux（GET /auto-login）。
func (s *Server) AutoLogin(w http.ResponseWriter, r *http.Request) {
	tok := r.URL.Query().Get("token")
	v, ok := s.loginTokens.consume(tok)
	if !ok {
		http.Error(w, "登录链接已失效或已使用，请重新点击邮件提醒。", http.StatusBadRequest)
		return
	}

	sid, err := newToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if err := s.st.CreateSession(sid, v.userID, sessionTTL); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	s.setSessionCookie(w, sid)
	dest := "/"
	if next := strings.TrimSpace(r.URL.Query().Get("next")); strings.HasPrefix(next, "/") && !strings.HasPrefix(next, "//") {
		dest = next
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}

// notifierVersion 为提醒客户端提供 Basic 认证的版本检测接口。
func (s *Server) notifierVersion(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.authBasic(w, r); !ok {
		return
	}
	s.clientVersion(w, r)
}

// notifierMarkRead 允许提醒客户端通过 Toast 操作按钮直接将指定邮件标为已读。
func (s *Server) notifierMarkRead(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authBasic(w, r)
	if !ok {
		return
	}
	var req struct {
		AccountID int64  `json:"accountId"`
		Mailbox   string `json:"mailbox"`
		UID       uint32 `json:"uid"`
	}
	if err := decodeJSON(r, &req); err != nil || req.AccountID <= 0 || req.UID == 0 {
		writeError(w, http.StatusBadRequest, errors.New("参数无效"))
		return
	}
	if strings.TrimSpace(req.Mailbox) == "" {
		req.Mailbox = "INBOX"
	}
	a, err := s.st.GetAccount(req.AccountID)
	if err != nil || a.UserID != u.ID {
		writeError(w, http.StatusNotFound, errors.New("账号不存在"))
		return
	}
	if err := s.mgr.SetMessageFlags(a, req.Mailbox, []uint32{req.UID}, "read"); err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// notifierSync 触发该用户全部账号的即时增量同步并返回最新未读摘要。
func (s *Server) notifierSync(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authBasic(w, r)
	if !ok {
		return
	}
	accounts, err := s.st.ListAccounts(u.ID)
	if err == nil {
		for _, a := range accounts {
			acc := a
			go func() {
				_, _, _ = s.mgr.TrySyncAccount(acc)
			}()
		}
	}
	summary, err := s.st.UnreadSummaryByUser(u.ID, mailbox.IsJunkFolder)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if summary == nil {
		summary = []store.AccountUnreadSummary{}
	}
	writeJSON(w, http.StatusOK, summary)
}
