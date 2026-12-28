// 与 Varmail 服务端的通信：SSE 新邮件事件流长连接（断线自动重连）、
// 一次性自动登录令牌换取、跨平台浏览器打开、连接探测与未读账号拉取。
package notifiercore

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"varmail/internal/version"
)

// UnreadPollInterval 是托盘菜单未读数的轮询间隔。
const UnreadPollInterval = 30 * time.Second

// MailMessage 是服务端 SSE 推送的新邮件事件（与 api.mailEvent 对应）。
type MailMessage struct {
	Type         string `json:"type"`
	AccountID    int64  `json:"accountId"`
	AccountEmail string `json:"accountEmail"`
	Folder       string `json:"folder"`
	UID          uint32 `json:"uid"`
	From         string `json:"from"`
	FromAddr     string `json:"fromAddr"`
	Subject      string `json:"subject"`
}

// AccountUnread 是服务端 /api/notifier/accounts 返回的单账号未读摘要。
type AccountUnread struct {
	AccountID int64  `json:"accountId"`
	Email     string `json:"email"`
	Remark    string `json:"remarkName"`
	Unread    int    `json:"unread"`
}

var (
	// noTimeoutClient 用于 SSE 长连接，不设整体超时。
	noTimeoutClient = &http.Client{}
	defaultClient   = &http.Client{Timeout: 15 * time.Second}
)

// RunStream 在 ctx 生命周期内维持 SSE 连接，断线指数退避重连。
// onStatus(connected, detail) 汇报连接状态；onMail 处理新邮件。
// 事件水位（服务端自增 ID）在本地持久化：重连/重启后通过 Last-Event-ID
// 请求服务端补发离线期间的新邮件。
func RunStream(ctx context.Context, c *Config, onStatus func(bool, string), onMail func(MailMessage)) {
	backoff := time.Second

	var lastID atomic.Int64
	lastID.Store(c.LastEvent)
	// onID 收到更大的事件 ID 时推进水位并落盘（跨连接共享，仅单调递增）
	onID := func(id int64) {
		for {
			old := lastID.Load()
			if id <= old {
				return
			}
			if lastID.CompareAndSwap(old, id) {
				break
			}
		}
		c.SetLastEventID(id)
	}

	for {
		ok, err := connectStream(ctx, c, &lastID, onID, onStatus, onMail)
		if ctx.Err() != nil {
			return
		}
		if ok {
			backoff = time.Second // 正常连接过，重置退避
		}
		detail := "等待重连"
		if err != nil {
			detail = err.Error()
		}
		onStatus(false, detail)

		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > 30*time.Second {
			backoff = 30 * time.Second
		}
	}
}

// connectStream 建立并读取一次 SSE 连接。
// 返回 ok 表示曾成功连接并收到问候。
func connectStream(ctx context.Context, c *Config, lastID *atomic.Int64, onID func(int64), onStatus func(bool, string), onMail func(MailMessage)) (bool, error) {
	pass, err := c.Password()
	if err != nil {
		return false, err
	}

	endpoint := fmt.Sprintf("%s/api/notifier/stream?v=%s", strings.TrimRight(c.Server, "/"), url.QueryEscape(version.Notifier))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return false, err
	}
	req.SetBasicAuth(c.Username, pass)
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Cache-Control", "no-cache")
	// 上报已收到的最大事件 ID，服务端补发离线期间的事件
	if v := lastID.Load(); v > 0 {
		req.Header.Set("Last-Event-ID", strconv.FormatInt(v, 10))
	}

	resp, err := noTimeoutClient.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return false, fmt.Errorf("服务端拒绝连接（%d）：%s", resp.StatusCode, strings.TrimSpace(string(b)))
	}

	// 连接已被服务端接受，进入长连接读取前先上报已连接。
	onStatus(true, "")

	return readEvents(resp.Body, onMail, onID), nil
}

// readEvents 解析 SSE 帧；返回 true 表示至少收到一次问候（连接被服务端认可）。
func readEvents(r io.Reader, onMail func(MailMessage), onID func(int64)) bool {
	scanner := bufio.NewScanner(r)
	// 单行可能较长，放大缓冲
	scanner.Buffer(make([]byte, 0, 1024), 1<<20)

	var (
		data    strings.Builder
		event   string
		frameID int64
		heloed  bool
	)
	dispatch := func() {
		defer func() { data.Reset(); event = ""; frameID = 0 }()
		if frameID > 0 {
			onID(frameID)
		}
		if data.Len() == 0 {
			return
		}
		payload := strings.TrimRight(data.String(), "\n")
		if event == "mail" {
			var m MailMessage
			if err := json.Unmarshal([]byte(payload), &m); err == nil {
				onMail(m)
			}
		}
		if event == "hello" {
			heloed = true
		}
	}

	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case line == "":
			dispatch()
		case strings.HasPrefix(line, ":"): // 注释/心跳
			continue
		default:
			field, value, found := strings.Cut(line, ":")
			if found {
				value = strings.TrimPrefix(value, " ")
			}
			switch field {
			case "event":
				event = value
			case "id":
				if n, err := strconv.ParseInt(value, 10, 64); err == nil && n > 0 {
					frameID = n
				}
			case "data":
				if data.Len() > 0 {
					data.WriteByte('\n')
				}
				data.WriteString(value)
			}
		}
	}
	dispatch()
	return heloed
}

// FetchAutoLoginURL 用账号密码换取一次性令牌，返回完整的自动登录 URL。
func FetchAutoLoginURL(c *Config) (string, error) {
	pass, err := c.Password()
	if err != nil {
		return "", err
	}

	endpoint := strings.TrimRight(c.Server, "/") + "/api/notifier/auto-login"
	req, err := http.NewRequest(http.MethodPost, endpoint, nil)
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(c.Username, pass)

	resp, err := defaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("无法连接服务端：%w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", fmt.Errorf("服务端返回错误（%d）：%s", resp.StatusCode, strings.TrimSpace(string(b)))
	}

	var out struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1024)).Decode(&out); err != nil {
		return "", err
	}
	if out.Token == "" {
		return "", fmt.Errorf("服务端未返回登录令牌")
	}

	return strings.TrimRight(c.Server, "/") + "/auto-login?token=" + url.QueryEscape(out.Token), nil
}

// OpenURL 调用当前操作系统的默认浏览器打开指定链接。
func OpenURL(target string) error {
	switch runtime.GOOS {
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", target).Start()
	case "darwin":
		return exec.Command("open", target).Start()
	default:
		return exec.Command("xdg-open", target).Start()
	}
}

// OpenInBrowser 用账号密码换取一次性令牌，再调默认浏览器打开自动登录链接。
func OpenInBrowser(c *Config) error {
	return OpenInBrowserNext(c, "")
}

// OpenInBrowserNext 换取一次性令牌后，跳转到指定的站内路径（如 /?open_acc=1&open_mb=INBOX&open_uid=55）。
func OpenInBrowserNext(c *Config, next string) error {
	target, err := FetchAutoLoginURL(c)
	if err != nil {
		return err
	}
	if strings.HasPrefix(next, "/") && !strings.HasPrefix(next, "//") {
		target += "&next=" + url.QueryEscape(next)
	}
	return OpenURL(target)
}

// MarkMessageRead 通知服务端将指定邮件标为已读（供 Toast 按钮直接操作）。
func MarkMessageRead(c *Config, accountID int64, mailbox string, uid uint32) error {
	pass, err := c.Password()
	if err != nil {
		return err
	}
	payload, _ := json.Marshal(map[string]any{
		"accountId": accountID,
		"mailbox":   mailbox,
		"uid":       uid,
	})
	endpoint := strings.TrimRight(c.Server, "/") + "/api/notifier/mark-read"
	req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(string(payload)))
	if err != nil {
		return err
	}
	req.SetBasicAuth(c.Username, pass)
	req.Header.Set("Content-Type", "application/json")
	resp, err := defaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("标记已读失败（%d）：%s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

// TriggerSync 触发服务端立即同步当前用户的所有邮箱，并返回最新未读摘要。
func TriggerSync(c *Config) ([]AccountUnread, error) {
	pass, err := c.Password()
	if err != nil {
		return nil, err
	}
	endpoint := strings.TrimRight(c.Server, "/") + "/api/notifier/sync"
	req, err := http.NewRequest(http.MethodPost, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(c.Username, pass)
	resp, err := defaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("同步失败（%d）", resp.StatusCode)
	}
	var out []AccountUnread
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

// CheckClientUpdate 向服务端查询 GitHub 最新客户端版本号及当前平台下载地址。
func CheckClientUpdate(c *Config) (latest, downloadURL string, err error) {
	pass, err := c.Password()
	if err != nil {
		return "", "", err
	}
	endpoint := fmt.Sprintf("%s/api/notifier/version?os=%s&arch=%s",
		strings.TrimRight(c.Server, "/"), url.QueryEscape(runtime.GOOS), url.QueryEscape(runtime.GOARCH))
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return "", "", err
	}
	req.SetBasicAuth(c.Username, pass)
	resp, err := defaultClient.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("version check %d", resp.StatusCode)
	}
	var res struct {
		Latest      string `json:"latest"`
		DownloadURL string `json:"download_url"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&res); err != nil {
		return "", "", err
	}
	return res.Latest, res.DownloadURL, nil
}

// TestServer 用当前配置请求一次性令牌接口，验证服务器可达且账号密码正确。
func TestServer(c *Config) error {
	pass, err := c.Password()
	if err != nil {
		return err
	}
	endpoint := strings.TrimRight(c.Server, "/") + "/api/notifier/auto-login"
	req, err := http.NewRequest(http.MethodPost, endpoint, nil)
	if err != nil {
		return err
	}
	req.SetBasicAuth(c.Username, pass)

	resp, err := defaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("无法连接服务器：%w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("服务器返回 %d：%s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

// FetchAccounts 拉取当前用户全部邮箱的备注名与未读数合计。
func FetchAccounts(c *Config) ([]AccountUnread, error) {
	pass, err := c.Password()
	if err != nil {
		return nil, err
	}
	endpoint := strings.TrimRight(c.Server, "/") + "/api/notifier/accounts"
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(c.Username, pass)

	resp, err := defaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("无法连接服务器：%w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("服务器返回 %d：%s", resp.StatusCode, strings.TrimSpace(string(b)))
	}

	var out []AccountUnread
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}
