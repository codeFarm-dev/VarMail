package api

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"varmail/internal/mailbox"
	"varmail/internal/store"
)

// TestNotifierFlow 端到端验证提醒客户端接口：
// 未认证 401 → SSE 建立 → 新邮件事件推送 → 一次性令牌 → /auto-login 种会话跳转；
// 错误密码 401；令牌重放失败。
func TestNotifierFlow(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "varmail.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	s := &Server{
		st:          st,
		broker:      newSSEBroker(),
		loginTokens: newTokenStore(),
		restartCh:   make(chan struct{}, 1),
	}

	const password = "secret123"
	u := &store.User{
		Username:     "notifier_tester",
		DisplayName:  "测试员",
		PasswordHash: mustHash(t, password),
		CreatedAt:    time.Now(),
	}
	if err := st.CreateUser(u); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/notifier/stream", s.notifierStream)
	mux.HandleFunc("/api/notifier/auto-login", s.issueAutoLoginToken)
	mux.HandleFunc("/auto-login", s.AutoLogin)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// 1) 未认证：401 且带 WWW-Authenticate
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/notifier/stream", nil)
	s.notifierStream(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("未认证应 401，实际 %d", rec.Code)
	}
	if rec.Header().Get("WWW-Authenticate") == "" {
		t.Fatal("401 应包含 WWW-Authenticate 头")
	}

	// 2) 错误密码：401
	badReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/notifier/stream", nil)
	badReq.SetBasicAuth(u.Username, "wrong-pass")
	badResp, err := http.DefaultClient.Do(badReq)
	if err != nil {
		t.Fatal(err)
	}
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("错误密码应 401，实际 %d", badResp.StatusCode)
	}

	// 3) 正确账号密码建立 SSE
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	sseReq, _ := http.NewRequestWithContext(ctx, http.MethodGet,
		srv.URL+"/api/notifier/stream", nil)
	sseReq.SetBasicAuth(u.Username, password)
	resp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SSE 应 200，实际 %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type 应为 text/event-stream，实际 %q", ct)
	}

	reader := bufio.NewReader(resp.Body)

	// 问候帧：event: hello / data: {"ok":true}（累积读取直到完整）
	hello := ""
	deadlineHello := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadlineHello) {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		hello += line
		if strings.Contains(hello, `"ok":true`) {
			break
		}
	}
	if !strings.Contains(hello, `"ok":true`) {
		t.Fatalf("未收到问候帧：%q", hello)
	}

	// 4) 推送新邮件事件
	s.PublishNewMail(mailbox.NewMailEvent{
		UserID: u.ID, FromName: "张三", FromAddr: "zs@example.com",
		Subject: "周末聚会", AccountID: 9, Folder: "INBOX", UID: 55,
	})

	// 读取事件帧（可能以空行分隔）
	got := ""
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		got += line
		if strings.Contains(got, "event: mail") && strings.Contains(got, "周末聚会") {
			break
		}
	}
	for _, want := range []string{"event: mail", "周末聚会", "张三", "zs@example.com"} {
		if !strings.Contains(got, want) {
			t.Fatalf("事件帧缺少 %q：%s", want, got)
		}
	}

	// 5) 换取一次性自动登录令牌
	tokReq, _ := http.NewRequest(http.MethodPost,
		srv.URL+"/api/notifier/auto-login", nil)
	tokReq.SetBasicAuth(u.Username, password)
	tokResp, err := http.DefaultClient.Do(tokReq)
	if err != nil {
		t.Fatal(err)
	}
	if tokResp.StatusCode != http.StatusOK {
		t.Fatalf("令牌接口应 200，实际 %d", tokResp.StatusCode)
	}
	tokBody := readLimited(t, tokResp)
	tokResp.Body.Close()
	token := jsonStringField(tokBody, "token")
	if token == "" {
		t.Fatalf("未返回 token：%s", tokBody)
	}

	// 6) /auto-login：不跟随重定向，校验 303 + 会话 cookie
	noRedirect := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	alResp, err := noRedirect.Get(srv.URL + "/auto-login?token=" + token)
	if err != nil {
		t.Fatal(err)
	}
	alResp.Body.Close()
	if alResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("自动登录应 303，实际 %d", alResp.StatusCode)
	}
	var sid string
	for _, c := range alResp.Cookies() {
		if c.Name == sessionCookie && c.Value != "" {
			sid = c.Value
		}
	}
	if sid == "" {
		t.Fatal("自动登录未种下会话 cookie")
	}
	if cu, err := st.GetSessionUser(sid); err != nil || cu.ID != u.ID {
		t.Fatal("会话 cookie 无效")
	}

	// 7) 令牌一次性：重放失败
	replay, err := noRedirect.Get(srv.URL + "/auto-login?token=" + token)
	if err != nil {
		t.Fatal(err)
	}
	replay.Body.Close()
	if replay.StatusCode != http.StatusBadRequest {
		t.Fatalf("重放令牌应 400，实际 %d", replay.StatusCode)
	}
}

func mustHash(t *testing.T, password string) string {
	t.Helper()
	h, err := hashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// TestNotifierOfflineReplay 验证离线补推：客户端离线期间产生的事件落库，
// 重连时带上次收到的最大事件 ID（Last-Event-ID），服务端只补发其之后的事件。
func TestNotifierOfflineReplay(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "varmail.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	s := &Server{
		st:          st,
		broker:      newSSEBroker(),
		loginTokens: newTokenStore(),
		restartCh:   make(chan struct{}, 1),
	}

	const password = "secret123"
	u := &store.User{
		Username:     "replay_tester",
		DisplayName:  "补推测试",
		PasswordHash: mustHash(t, password),
		CreatedAt:    time.Now(),
	}
	if err := st.CreateUser(u); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/notifier/stream", s.notifierStream)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// 1) 客户端离线（无订阅者）时产生两条事件，应落库（新库自增 ID 为 1、2）
	s.PublishNewMail(mailbox.NewMailEvent{
		UserID: u.ID, FromName: "离线甲", FromAddr: "a@example.com",
		Subject: "第一条", AccountID: 1, Folder: "INBOX", UID: 1,
	})
	s.PublishNewMail(mailbox.NewMailEvent{
		UserID: u.ID, FromName: "离线乙", FromAddr: "b@example.com",
		Subject: "第二条", AccountID: 1, Folder: "INBOX", UID: 2,
	})

	// 2) 重连，上报已收到 ID=1 → 应只补发第二条，不重发第一条
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/notifier/stream", nil)
	req.SetBasicAuth(u.Username, password)
	req.Header.Set("Last-Event-ID", "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	reader := bufio.NewReader(resp.Body)
	got := ""
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		line, err := reader.ReadString('\n')
		if err != nil {
			break
		}
		got += line
		if strings.Contains(got, "第二条") {
			break
		}
	}
	if !strings.Contains(got, "第二条") {
		t.Fatalf("未补发离线事件：%q", got)
	}
	if !strings.Contains(got, "id: 2") {
		t.Fatalf("补发帧应携带事件 id: 2：%q", got)
	}
	if strings.Contains(got, "第一条") {
		t.Fatalf("不应重发水位之前的事件：%q", got)
	}
}

func readLimited(t *testing.T, resp *http.Response) string {
	t.Helper()
	out := make([]byte, 2048)
	n, _ := resp.Body.Read(out)
	return string(out[:n])
}

// jsonStringField 从扁平 JSON 中提取字符串字段（测试辅助，避免额外引 encoding/json）。
func jsonStringField(body, field string) string {
	marker := `"` + field + `":"`
	i := strings.Index(body, marker)
	if i < 0 {
		return ""
	}
	start := i + len(marker)
	end := strings.IndexByte(body[start:], '"')
	if end < 0 {
		return ""
	}
	return body[start : start+end]
}

// TestWebEventStream 验证 Web 前端实时事件流 /api/events：
// 未登录返回 401；登录后建立 SSE，收到问候帧与 PublishSyncEvent 推送的 folders/messages 事件。
func TestWebEventStream(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "varmail.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	s := &Server{
		st:        st,
		broker:    newSSEBroker(),
		webBroker: newSSEBroker(),
		restartCh: make(chan struct{}, 1),
	}

	u := &store.User{
		Username:     "web_sse_tester",
		DisplayName:  "前端测试",
		PasswordHash: mustHash(t, "pass1234"),
		CreatedAt:    time.Now(),
	}
	if err := st.CreateUser(u); err != nil {
		t.Fatal(err)
	}
	const tok = "tok_web_sse_test"
	if err := st.CreateSession(tok, u.ID, time.Hour); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/events", s.requireAuth(s.webEventStream))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// 未登录：401
	unauthResp, err := http.Get(srv.URL + "/api/events")
	if err != nil {
		t.Fatal(err)
	}
	unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("未登录应返回 401，实际 %d", unauthResp.StatusCode)
	}

	// 已登录：建立 SSE 连接
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/events", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("已登录应返回 200，实际 %d", resp.StatusCode)
	}

	reader := bufio.NewReader(resp.Body)
	hello := ""
	for !strings.Contains(hello, `"ok":true`) {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("读取问候帧失败：%v", err)
		}
		hello += line
	}

	// 推送 folders 与 messages 事件
	s.PublishSyncEvent(mailbox.SyncEvent{
		UserID: u.ID, AccountID: 7, Kind: "folders",
		Progress: &mailbox.SyncProgress{Running: true, FoldersTotal: 6},
	})
	s.PublishSyncEvent(mailbox.SyncEvent{
		UserID: u.ID, AccountID: 7, Kind: "messages", Folder: "INBOX", Fetched: 10,
		Progress: &mailbox.SyncProgress{Running: true, Total: 20, Done: 10, Percent: 50, FoldersTotal: 6},
	})

	buf := ""
	for !strings.Contains(buf, `"kind":"messages"`) {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("读取同步事件失败：%v", err)
		}
		buf += line
	}
	if !strings.Contains(buf, `"kind":"folders"`) || !strings.Contains(buf, `"foldersTotal":6`) {
		t.Fatalf("缺少 folders 事件：%q", buf)
	}
	if !strings.Contains(buf, `"folder":"INBOX"`) || !strings.Contains(buf, `"fetched":10`) {
		t.Fatalf("缺少 messages 事件细节：%q", buf)
	}
}

// TestAuthStatus 验证 /api/auth/status：空库返回 hasUsers=false，有账号后返回 hasUsers=true。
func TestAuthStatus(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "varmail.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	s := &Server{st: st}

	rec := httptest.NewRecorder()
	s.authStatus(rec, httptest.NewRequest(http.MethodGet, "/api/auth/status", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"hasUsers":false`) {
		t.Fatalf("空库应返回 hasUsers=false，实际 %d %s", rec.Code, rec.Body.String())
	}

	u := &store.User{
		Username:     "first_user",
		DisplayName:  "首个用户",
		PasswordHash: mustHash(t, "pass1234"),
		CreatedAt:    time.Now(),
	}
	if err := st.CreateUser(u); err != nil {
		t.Fatal(err)
	}

	rec2 := httptest.NewRecorder()
	s.authStatus(rec2, httptest.NewRequest(http.MethodGet, "/api/auth/status", nil))
	if rec2.Code != http.StatusOK || !strings.Contains(rec2.Body.String(), `"hasUsers":true`) {
		t.Fatalf("有账号后应返回 hasUsers=true，实际 %d %s", rec2.Code, rec2.Body.String())
	}
}

// TestNotifierAccountsExcludesJunkUnread 验证 /api/notifier/accounts 统计未读数时
// 排除垃圾邮件文件夹（支持 \Junk 属性、英文 Junk/Spam 与 IMAP UTF-7 编码的「垃圾邮件」）。
func TestNotifierAccountsExcludesJunkUnread(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "varmail.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	const password = "secret123"
	u := &store.User{
		Username:     "junk_tester",
		DisplayName:  "垃圾邮件未读测试",
		PasswordHash: mustHash(t, password),
		CreatedAt:    time.Now(),
	}
	if err := st.CreateUser(u); err != nil {
		t.Fatal(err)
	}

	acc1 := &store.Account{UserID: u.ID, Email: "a@outlook.com", Remark: "主力"}
	if err := st.CreateAccount(acc1); err != nil {
		t.Fatal(err)
	}
	acc2 := &store.Account{UserID: u.ID, Email: "b@126.com", Remark: "备用"}
	if err := st.CreateAccount(acc2); err != nil {
		t.Fatal(err)
	}

	folders := []*store.Folder{
		{AccountID: acc1.ID, Name: "INBOX", Attrs: `\HasNoChildren`, Unread: 3},
		{AccountID: acc1.ID, Name: "Work", Attrs: `\HasNoChildren`, Unread: 2},
		{AccountID: acc1.ID, Name: "Junk", Attrs: `\HasNoChildren \Junk`, Unread: 8},
		{AccountID: acc2.ID, Name: "INBOX", Attrs: `\HasNoChildren`, Unread: 0},
		// &V4NXPpCuTvY- 是「垃圾邮件」的 IMAP 修改版 UTF-7 编码（无 \Junk 属性）
		{AccountID: acc2.ID, Name: "&V4NXPpCuTvY-", Attrs: `\HasNoChildren`, Unread: 18},
		{AccountID: acc2.ID, Name: "Spam", Attrs: "", Unread: 4},
	}
	for _, f := range folders {
		if err := st.UpsertFolder(f); err != nil {
			t.Fatal(err)
		}
		if err := st.UpdateFolderStatus(f); err != nil {
			t.Fatal(err)
		}
	}

	s := &Server{st: st}
	req := httptest.NewRequest(http.MethodGet, "/api/notifier/accounts", nil)
	req.SetBasicAuth(u.Username, password)
	rec := httptest.NewRecorder()
	s.notifierAccounts(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var got []store.AccountUnreadSummary
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("want 2 accounts, got %d: %+v", len(got), got)
	}
	if got[0].AccountID != acc1.ID || got[0].Unread != 5 {
		t.Fatalf("acc1 unread = %d, want 5 (INBOX 3 + Work 2, excluding Junk 8)", got[0].Unread)
	}
	if got[1].AccountID != acc2.ID || got[1].Unread != 0 {
		t.Fatalf("acc2 unread = %d, want 0 (excluding UTF-7 垃圾邮件 18 and Spam 4)", got[1].Unread)
	}
}
