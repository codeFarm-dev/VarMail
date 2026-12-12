// 邮箱账号连接健康状态：把 IMAP 操作中的连接错误归类记录，
// 供 API 返回给前端在侧栏标记异常账号，并给出原因与处理建议。
package mailbox

import (
	"crypto/tls"
	"fmt"
	"mime"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-message/charset"

	"varmail/internal/mailbox/sasl"
	"varmail/internal/preset"
	"varmail/internal/store"
	"varmail/internal/version"
)

const (
	// healthProbeDial 主动检测时建立 TCP 连接的超时。
	healthProbeDial = 6 * time.Second
	// healthCheckTimeout 主动检测的总时长上限（含登录），到点强制断开连接。
	healthCheckTimeout = 15 * time.Second
)

// Health 返回账号最近一次的连接检测结果；未检测过返回 unknown。
func (m *Manager) Health(id int64) store.AccountHealth {
	m.healthMu.RLock()
	defer m.healthMu.RUnlock()
	if h := m.health[id]; h != nil {
		return *h
	}
	return store.AccountHealth{Status: "unknown"}
}

// recordHealth 记录一次连接结果。err 为 nil 表示连接与操作正常。
func (m *Manager) recordHealth(id int64, err error) {
	if id <= 0 {
		return
	}
	h := &store.AccountHealth{Status: "ok", CheckedAt: time.Now()}
	if err != nil {
		h.Status = "error"
		h.Code, h.Reason, h.Hint = classifyHealthError(err)
		h.Detail = err.Error()
	}
	m.healthMu.Lock()
	m.health[id] = h
	m.healthMu.Unlock()
}

// classifyHealthError 把底层 IMAP 错误转成用户能看懂的原因与建议。
func classifyHealthError(err error) (code, reason, hint string) {
	if err == nil {
		return "", "", ""
	}
	s := err.Error()
	lower := strings.ToLower(s)
	timedOut := strings.Contains(lower, "i/o timeout") ||
		strings.Contains(lower, "timeout") ||
		strings.Contains(lower, "deadline exceeded") ||
		strings.Contains(s, "响应超时")

	switch {
	case isTransientOAuth2Error(err):
		return "server", "Microsoft 邮箱服务器临时拒绝连接",
			"微软 Outlook 服务器偶发路由抖动（并非授权失效），后台会自动重试恢复，也可点击「重新检测」立即重试。"
	case strings.Contains(s, "OAuth2 登录失败"):
		return "auth", "Microsoft 账号授权已失效或被拒绝",
			"到「设置 → 该邮箱」重新用 Microsoft 账户授权登录，再重试。"
	case strings.Contains(s, "建立加密连接失败"):
		return "tls", "与邮件服务器的加密连接失败",
			"检查 IMAP 端口与加密方式是否正确（通常是 993 / SSL）；若一直失败，可能是服务商风控或网络拦截，请换网络或稍后重试。"
	case strings.Contains(s, "登录失败") && timedOut:
		return "timeout", "登录邮箱服务器超时",
			"邮箱服务器没有响应登录请求，可能临时故障或被风控；稍后点「重新检测」重试，持续超时请换网络出口。"
	case strings.Contains(s, "登录失败"):
		return "auth", "邮箱登录失败：授权码/密码错误或已过期",
			"QQ / Foxmail / 163 等邮箱需在网页版开启 IMAP/SMTP 并生成「客户端授权码」，不要用日常登录密码；可在「设置 → 该邮箱」检查账号配置。"
	case timedOut:
		return "timeout", "邮箱服务器长时间无响应",
			"服务商服务器可能临时故障或限速；稍后点「重新检测」重试，若持续超时请换网络出口或走代理。"
	case strings.Contains(s, "连接邮件服务器失败") || strings.Contains(lower, "dial tcp") || strings.Contains(lower, "no such host"):
		return "network", "无法连接邮件服务器",
			"检查服务器网络、防火墙与 DNS；QQ / Foxmail 这类邮箱可能对服务器出口 IP 做风控，可换出口 IP 或走代理后重试。"
	case strings.Contains(s, "IMAP 身份注册失败"):
		return "server", "邮箱服务器拒绝客户端身份注册",
			"该服务商（网易系）可能有风控限制，稍后重试或更换网络。"
	default:
		return "other", "邮件连接失败",
			"查看下方详细错误，或到「设置 → 该邮箱」检查服务器参数后重试。"
	}
}

// CheckConnection 对账号做一次独立的 IMAP 登录探测（有总时长上限），
// 并把结果记入健康状态后返回。探测不影响已有的持久连接。
func (m *Manager) CheckConnection(a *store.Account) store.AccountHealth {
	cred, err := m.credential(a)
	if err == nil {
		err = m.probeConnection(a, cred, healthProbeDial, healthCheckTimeout)
		if a.AuthMethod == "oauth2" && isTransientOAuth2Error(err) {
			if oauth2RetryDelay > 0 {
				time.Sleep(oauth2RetryDelay)
			}
			if cred2, err2 := m.credentialForce(a); err2 == nil {
				cred = cred2
			}
			err = m.probeConnection(a, cred, healthProbeDial, healthCheckTimeout)
		}
	}
	m.recordHealth(a.ID, err)
	if err == nil {
		m.resetBackoff(a.ID)
	}
	return m.Health(a.ID)
}

// probeConnection 用绝对 deadline 完成一次完整登录探测，
// 所有网络操作都在当前 goroutine 内，到点由 net.Conn 的 deadline 强制中断。
// 添加账号的 TestConnection 也复用此路径，避免无响应的服务器让界面一直等待。
func (m *Manager) probeConnection(a *store.Account, cred string, dialTimeout, totalTimeout time.Duration) error {
	addr := net.JoinHostPort(a.IMAPHost, strconv.Itoa(a.IMAPPort))
	dialer := &net.Dialer{Timeout: dialTimeout}
	conn, err := dialer.Dial("tcp", addr)
	if err != nil {
		return fmt.Errorf("连接邮件服务器失败（%s）：%w", addr, err)
	}
	defer conn.Close()
	// go-imap 会自行调用 SetReadDeadline(30s / 0)，覆盖外部设置的绝对 deadline。
	// 用包装连接把所有 deadline 钳制到同一个截止时间，保证探测一定在 totalTimeout 内结束。
	bounded := &boundedConn{Conn: conn, deadline: time.Now().Add(totalTimeout)}

	opts := &imapclient.Options{
		WordDecoder: &mime.WordDecoder{CharsetReader: charset.Reader},
	}
	var c *imapclient.Client
	switch preset.Security(a.IMAPSecurity) {
	case preset.SecuritySSL:
		tlsConn := tls.Client(bounded, &tls.Config{
			ServerName: a.IMAPHost, NextProtos: []string{"imap"}, MinVersion: tls.VersionTLS12,
		})
		if err := tlsConn.Handshake(); err != nil {
			return fmt.Errorf("与邮件服务器建立加密连接失败（%s）：%w", addr, err)
		}
		c = imapclient.New(tlsConn, opts)
	case preset.SecurityStartTLS:
		opts.TLSConfig = &tls.Config{ServerName: a.IMAPHost, MinVersion: tls.VersionTLS12}
		c, err = imapclient.NewStartTLS(bounded, opts)
		if err != nil {
			return fmt.Errorf("连接邮件服务器失败（%s）：%w", addr, err)
		}
	default:
		c = imapclient.New(bounded, opts)
	}
	defer c.Close()

	// 必须先等待服务端 greeting（* OK ...）再发送 LOGIN，
	// 否则 QQ/Foxmail 等防抢跑服务端会静默丢弃提前发出的 LOGIN 导致超时。
	if err := c.WaitGreeting(); err != nil {
		return fmt.Errorf("等待邮件服务器响应失败（%s）：%w", addr, err)
	}

	username := a.Username
	if username == "" {
		username = a.Email
	}
	if a.AuthMethod == "oauth2" {
		if err := c.Authenticate(&sasl.Xoauth2Client{Username: username, Token: cred}); err != nil {
			return fmt.Errorf("OAuth2 登录失败：%w", err)
		}
	} else {
		if err := c.Login(username, cred).Wait(); err != nil {
			return fmt.Errorf("登录失败，请检查邮箱地址与授权码/密码：%w", err)
		}
	}
	if needsIMAPID(a.IMAPHost) {
		if _, err := c.ID(&imap.IDData{Name: "Varmail", Version: version.Server, Vendor: "Varmail"}).Wait(); err != nil {
			return fmt.Errorf("IMAP 身份注册失败：%w", err)
		}
	} else if supportsOptionalIMAPID(a.IMAPHost) && c.Caps().Has(imap.CapID) {
		_, _ = c.ID(&imap.IDData{Name: "Varmail", Version: version.Server, Vendor: "Varmail"}).Wait()
	}
	_ = c.Logout().Wait()
	return nil
}

// boundedConn 把所有 deadline 设置钳制到同一个绝对截止时间。
// go-imap 内部会调用 SetReadDeadline(30s) 或 SetReadDeadline(0)，
// 直接把外部设置的 deadline 覆盖掉，导致无响应的服务器让探测无限挂起。
type boundedConn struct {
	net.Conn
	deadline time.Time
}

func (c *boundedConn) clamp(t time.Time) time.Time {
	if t.IsZero() || t.After(c.deadline) {
		return c.deadline
	}
	return t
}

func (c *boundedConn) SetDeadline(t time.Time) error {
	return c.Conn.SetDeadline(c.clamp(t))
}

func (c *boundedConn) SetReadDeadline(t time.Time) error {
	return c.Conn.SetReadDeadline(c.clamp(t))
}

func (c *boundedConn) SetWriteDeadline(t time.Time) error {
	return c.Conn.SetWriteDeadline(c.clamp(t))
}
