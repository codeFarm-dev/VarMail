package api

import (
	"bufio"
	"context"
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
