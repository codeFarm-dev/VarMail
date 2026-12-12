package mailbox

import (
	"errors"
	"testing"
	"time"
)

func TestClassifyHealthError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		code string
	}{
		{"拨号失败", errors.New("连接邮件服务器失败（imap.qq.com:993）：dial tcp: i/o timeout"), "timeout"},
		{"无网络", errors.New("连接邮件服务器失败（imap.example.com:993）：dial tcp: no such host"), "network"},
		{"加密失败", errors.New("与邮件服务器建立加密连接失败（imap.qq.com:993）：tls: handshake failure"), "tls"},
		{"授权码错误", errors.New("登录失败，请检查邮箱地址与授权码/密码：AUTHENTICATE failed"), "auth"},
		{"登录超时", errors.New("登录失败，请检查邮箱地址与授权码/密码：read tcp: i/o timeout"), "timeout"},
		{"命令超时", errors.New("邮箱服务器响应超时（1m30s），连接已重置，请稍后重试"), "timeout"},
		{"OAuth 微软瞬态路由", errors.New("OAuth2 登录失败：imap: NO User is authenticated but not connected."), "server"},
		{"OAuth 失效", errors.New("OAuth2 登录失败：invalid_token"), "auth"},
		{"其他", errors.New("Unexpected EOF"), "other"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, reason, hint := classifyHealthError(tc.err)
			if code != tc.code {
				t.Fatalf("code = %q, want %q", code, tc.code)
			}
			if reason == "" || hint == "" {
				t.Fatalf("reason/hint 不应为空: %q / %q", reason, hint)
			}
		})
	}
}

func TestClassifyHealthErrorNil(t *testing.T) {
	if code, _, _ := classifyHealthError(nil); code != "" {
		t.Fatalf("nil error should have empty code, got %q", code)
	}
}

func TestBoundedConnClamp(t *testing.T) {
	deadline := time.Now().Add(5 * time.Second)
	c := &boundedConn{deadline: deadline}
	future := deadline.Add(time.Hour)
	past := deadline.Add(-time.Hour)
	if got := c.clamp(time.Time{}); !got.Equal(deadline) {
		t.Fatalf("zero deadline should clamp to %v, got %v", deadline, got)
	}
	if got := c.clamp(future); !got.Equal(deadline) {
		t.Fatalf("future deadline should clamp to %v, got %v", deadline, got)
	}
	if got := c.clamp(past); !got.Equal(past) {
		t.Fatalf("earlier deadline should be kept, got %v", got)
	}
}
