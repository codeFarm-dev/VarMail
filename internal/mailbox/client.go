// Package mailbox 封装 IMAP/SMTP 通信：账号连接管理、邮件同步、
// 列表/正文/附件读取、标记、移动、删除与发信。
package mailbox

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-message/charset"

	"varmail/internal/cryptox"
	xoauth2 "varmail/internal/mailbox/sasl"
	varmailoauth2 "varmail/internal/oauth2"
	"varmail/internal/preset"
	"varmail/internal/store"
	"varmail/internal/version"
)

// Manager 管理全部账号的 IMAP 连接与邮件操作。
type Manager struct {
	store  *store.Store
	cipher *cryptox.Cipher

	mu      sync.Mutex
	entries map[int64]*connEntry

	// 每账号同步锁：首次收取可能持续数分钟，期间后台定时同步/手动同步需跳过，
	// 避免两个连接并发写同一账号。
	lockMu   sync.Mutex
	locks    map[int64]*sync.Mutex
	progMu   sync.Mutex
	progress map[int64]*SyncProgress

	// 每账号最近一次 IMAP 连接结果（同步/用户操作/主动检测都会更新）。
	healthMu sync.RWMutex
	health   map[int64]*store.AccountHealth

	// 防风控节流状态：账号失败退避、文件夹 LIST 缓存时间、文件夹深度对齐时间。
	throttleMu   sync.Mutex
	backoffs     map[int64]*accountBackoff
	lastListAt   map[int64]time.Time
	lastDeepSync map[deepSyncKey]time.Time

	// OnNewMail 在增量同步发现新邮件时触发（由上层注入，可为 nil）。
	// 仅在常规增量同步（非首次/非异常回退）时、针对未读邮件触发。
	OnNewMail func(NewMailEvent)

	// OnSyncEvent 在同步过程中（文件夹落库、邮件批次入库、进度推进/结束）触发，
	// 供 Web 前端通过 SSE 实时刷新界面（由上层注入，可为 nil）。
	OnSyncEvent func(SyncEvent)
}

// SyncEvent 描述一次同步过程中的实时增量事件（供 Web 前端 SSE 实时推送）。
type SyncEvent struct {
	UserID    int64         `json:"-"`
	AccountID int64         `json:"accountId"`
	Kind      string        `json:"kind"` // "folders" | "messages" | "progress" | "done"
	Folder    string        `json:"folder,omitempty"`
	Fetched   int           `json:"fetched,omitempty"`
	Progress  *SyncProgress `json:"progress,omitempty"`
}

// NewMailEvent 描述一封新到邮件，用于实时提醒。
type NewMailEvent struct {
	UserID    int64
	AccountID int64
	Folder    string
	UID       uint32
	FromName  string
	FromAddr  string
	Subject   string
}

// NewManager 创建 Manager。
func NewManager(st *store.Store, c *cryptox.Cipher) *Manager {
	return &Manager{
		store:        st,
		cipher:       c,
		entries:      map[int64]*connEntry{},
		locks:        map[int64]*sync.Mutex{},
		progress:     map[int64]*SyncProgress{},
		health:       map[int64]*store.AccountHealth{},
		backoffs:     map[int64]*accountBackoff{},
		lastListAt:   map[int64]time.Time{},
		lastDeepSync: map[deepSyncKey]time.Time{},
	}
}

// emitNewMail 安全地触发新邮件回调。
func (m *Manager) emitNewMail(a *store.Account, folder string, msg *store.Message) {
	if m.OnNewMail == nil {
		return
	}
	defer func() { _ = recover() }()
	m.OnNewMail(NewMailEvent{
		UserID:    a.UserID,
		AccountID: a.ID,
		Folder:    folder,
		UID:       msg.UID,
		FromName:  msg.FromName,
		FromAddr:  msg.FromAddr,
		Subject:   msg.Subject,
	})
}

// emitSyncEvent 安全地触发同步实时事件回调。
func (m *Manager) emitSyncEvent(ev SyncEvent) {
	if m.OnSyncEvent == nil {
		return
	}
	defer func() { _ = recover() }()
	m.OnSyncEvent(ev)
}

// progressSnapshot 返回账号当前进度副本（无记录时返回 nil）。
func (m *Manager) progressSnapshot(id int64) *SyncProgress {
	m.progMu.Lock()
	defer m.progMu.Unlock()
	if p := m.progress[id]; p != nil {
		cp := *p
		return &cp
	}
	return nil
}

// connEntry 是单账号的持久化 IMAP 连接（串行使用）。
type connEntry struct {
	mu sync.Mutex
	c  *imapclient.Client
	// oauthFails 记录 OAuth2 账号 IMAP 认证连续失败次数（e.mu 保护）。
	// 微软个人账号（outlook.com）的 IMAP 后端集群会间歇性拒绝有效 token
	// （"User is authenticated but not connected"，与后端路由相关），
	// 连续失败达到阈值后强制刷新 token 再重试。
	oauthFails int
}

const (
	// imapDialTimeout  建立 TCP/TLS 连接的超时。
	imapDialTimeout = 20 * time.Second
	// imapIdleTimeout：连接上两次成功读/写之间允许的最大静默时长。
	// 每次收到/发出数据都会续期，持续传输中的 FETCH 不受影响；
	// 仅当连接被中间设备或服务器静默丢弃（无 FIN、命令永不返回）时，
	// 等待中的操作会因 deadline 失败，从而触发关闭与重连。
	imapIdleTimeout = 120 * time.Second
	// syncOpTimeout 限制一轮后台同步（LIST + 全部文件夹）的墙钟时长。
	syncOpTimeout = 5 * time.Minute
	// initialSyncTimeout 限制添加账号后的首次历史邮件收取（邮件可能很多）。
	initialSyncTimeout = 20 * time.Minute
	// userOpTimeout 限制单次用户操作（打开邮件/附件/标记/移动/发信）。
	userOpTimeout = 90 * time.Second
)

// idleTimeoutConn 在每次读/写前刷新 socket deadline，把“静默无响应”
// 转化为可恢复的 I/O 超时错误，避免命令永久挂起、账号锁被长期占用。
type idleTimeoutConn struct {
	net.Conn
}

func (c *idleTimeoutConn) Read(b []byte) (int, error) {
	_ = c.Conn.SetReadDeadline(time.Now().Add(imapIdleTimeout))
	return c.Conn.Read(b)
}

func (c *idleTimeoutConn) Write(b []byte) (int, error) {
	_ = c.Conn.SetWriteDeadline(time.Now().Add(imapIdleTimeout))
	return c.Conn.Write(b)
}

func (m *Manager) getEntry(id int64) *connEntry {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.entries[id]
	if e == nil {
		e = &connEntry{}
		m.entries[id] = e
	}
	return e
}

func (m *Manager) password(a *store.Account) (string, error) {
	pw, err := m.cipher.Decrypt(a.PasswordEnc)
	if err != nil {
		return "", err
	}
	return string(pw), nil
}

// credential 返回用于登录的凭据：密码账号为密码，OAuth2 账号为有效 access token。
func (m *Manager) credential(a *store.Account) (string, error) {
	if a.AuthMethod == "oauth2" {
		return m.ensureOAuthToken(a, false)
	}
	return m.password(a)
}

// credentialForce 与 credential 相同，但强制跳过未过期的缓存 access token，
// 用 refresh token 重新向微软换取新 token（认证连续失败后换签发重试）。
func (m *Manager) credentialForce(a *store.Account) (string, error) {
	return m.ensureOAuthToken(a, true)
}

// ensureOAuthToken 返回有效的 access token，过期则用 refresh token 刷新并回存。
// force 为 true 时无视缓存直接刷新。
func (m *Manager) ensureOAuthToken(a *store.Account, force bool) (string, error) {
	if !force && time.Now().Before(a.OAuthExpiry.Add(-1*time.Minute)) {
		// 未过期，直接解密返回
		access, err := m.cipher.Decrypt(a.OAuthAccess)
		if err != nil {
			return "", err
		}
		return string(access), nil
	}

	// 已过期或即将过期，刷新
	refresh, err := m.cipher.Decrypt(a.OAuthRefresh)
	if err != nil {
		return "", fmt.Errorf("解密 refresh token 失败：%w", err)
	}

	// 手动 POST 刷新端点：x/oauth2 库不暴露响应里的 scope 字段，
	// 无法校验回显 scope 是否含 IMAP.AccessAsUser.All；手动解析可
	// 在微软缩小 scope 时给出明确错误，而非 IMAP 的模糊提示。
	form := url.Values{
		"client_id":     {varmailoauth2.ClientID},
		"grant_type":    {"refresh_token"},
		"refresh_token": {string(refresh)},
		"scope":         {varmailoauth2.Scopes},
	}
	resp, err := http.PostForm(varmailoauth2.TokenURL(), form)
	if err != nil {
		return "", fmt.Errorf("请求刷新 token 失败：%w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("刷新 token 失败（%d）：%s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var wire struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		TokenType    string `json:"token_type"`
		ExpiresIn    int64  `json:"expires_in"`
		Scope        string `json:"scope"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		return "", fmt.Errorf("解析刷新响应失败：%w", err)
	}
	if wire.AccessToken == "" {
		return "", fmt.Errorf("刷新响应缺少 access_token：%s", body)
	}
	// 校验回显 scope 含 IMAP 权限
	if wire.Scope != "" && !strings.Contains(wire.Scope, "IMAP.AccessAsUser.All") {
		return "", fmt.Errorf("刷新后的 token 缺少 IMAP 权限（实际 scope：%s），请删除账号重新授权", wire.Scope)
	}

	expiry := time.Now()
	if wire.ExpiresIn > 0 {
		expiry = expiry.Add(time.Duration(wire.ExpiresIn) * time.Second)
	}

	// 回存新 token
	accessEnc, _ := m.cipher.Encrypt([]byte(wire.AccessToken))
	refreshEnc, _ := m.cipher.Encrypt([]byte(wire.RefreshToken))
	if err := m.store.SetOAuthTokens(a.ID, accessEnc, refreshEnc, expiry); err != nil {
		return "", fmt.Errorf("保存新 token 失败：%w", err)
	}
	// 更新内存对象
	a.OAuthAccess = accessEnc
	a.OAuthRefresh = refreshEnc
	a.OAuthExpiry = expiry

	return wire.AccessToken, nil
}

// withClient 在账号的持久连接上执行操作；出错时自动重连并重试一次。
// 不设墙钟超时（仅限内部确信会快速返回的场景）。
func (m *Manager) withClient(a *store.Account, fn func(c *imapclient.Client) error) error {
	return m.withClientTimeout(a, 0, fn)
}

// withClientTimeout 与 withClient 相同，但整段操作（含等待连接锁）最长耗时
// 不超过 total（total<=0 表示不限）。超时后强制关闭连接、中断卡住的命令，
// 让重连逻辑在下一轮恢复，避免永久占用账号锁。
func (m *Manager) withClientTimeout(a *store.Account, total time.Duration, fn func(c *imapclient.Client) error) (err error) {
	// 同步、打开邮件、标记等操作共用此入口：无论在哪里失败，都更新账号健康状态，
	// 前端据此在侧栏标出连不上服务器的邮箱；成功时顺便清除该账号的失败退避。
	defer func() {
		m.recordHealth(a.ID, err)
		if err == nil {
			m.resetBackoff(a.ID)
		}
	}()

	e := m.getEntry(a.ID)
	e.mu.Lock()
	defer e.mu.Unlock()

	run := func(c *imapclient.Client) error {
		if total <= 0 {
			return fn(c)
		}
		done := make(chan error, 1)
		go func() { done <- fn(c) }()
		t := time.NewTimer(total)
		defer t.Stop()
		select {
		case err := <-done:
			return err
		case <-t.C:
			// 强断连接会解除所有等待中的命令，工作 goroutine 随即退出。
			c.Close()
			<-done
			return fmt.Errorf("邮箱服务器响应超时（%v），连接已重置，请稍后重试", total)
		}
	}

	justConnected := false
	if e.c == nil {
		justConnected = true
		if err := m.connectEntry(e, a); err != nil {
			return err
		}
	}
	if err := run(e.c); err != nil {
		// 先释放异常连接。
		if e.c != nil {
			e.c.Close()
		}
		e.c = nil
		// 仅在复用旧持久连接且非超时错误时自动重连重试一次；
		// 刚建连就失败或服务端超时（可能是限流/静默丢包）时不再立即二次重连，避免加重风控。
		if justConnected || isTimeoutError(err) {
			return err
		}
		if err := m.connectEntry(e, a); err != nil {
			return err
		}
		return run(e.c)
	}
	return nil
}

// oauth2RetryDelay 是 OAuth2 IMAP 认证遇到后端拒绝后，重试前的短暂等待时长。
// 定义为包级变量便于单元测试缩短等待时间。
var oauth2RetryDelay = 1500 * time.Millisecond

// connectEntry 为账号建立 IMAP 连接；对 OAuth2 账号内置连续失败强制刷新与
// 认证被拒后的短暂延迟重试（覆盖首次建连与旧持久连接断开后的重连两条路径）。
// 调用方必须已持有 e.mu。
func (m *Manager) connectEntry(e *connEntry, a *store.Account) error {
	var (
		cred    string
		credErr error
	)
	// OAuth2 连续认证失败：大概率缓存的 token 被微软后端间歇拒绝，
	// 直接强制换新 token 建连。
	if a.AuthMethod == "oauth2" && e.oauthFails >= 2 {
		cred, credErr = m.credentialForce(a)
	} else {
		cred, credErr = m.credential(a)
	}
	if credErr != nil {
		return credErr
	}
	err := e.connect(a, cred)
	if err == nil {
		return nil
	}
	if a.AuthMethod != "oauth2" || !isOAuth2AuthError(err) {
		return err
	}

	// OAuth2 认证被拒：稍作等待避开微软后端瞬时路由抖动，强制刷新 token 后重试。
	// 若刷新本身失败，则回退用原 token 重试一次新连接。
	if oauth2RetryDelay > 0 {
		time.Sleep(oauth2RetryDelay)
	}
	retryCred := cred
	if cred2, err2 := m.credentialForce(a); err2 == nil {
		retryCred = cred2
	}
	err2 := e.connect(a, retryCred)
	if err2 == nil {
		return nil
	}
	// 微软偶发连续两次命中异常后端节点，对瞬态路由错误再短暂等待做最后一次重试。
	if isTransientOAuth2Error(err2) {
		if oauth2RetryDelay > 0 {
			time.Sleep(oauth2RetryDelay)
		}
		if err3 := e.connect(a, retryCred); err3 == nil {
			return nil
		} else {
			return err3
		}
	}
	return err2
}

// connect 建立 IMAP 连接并完成登录。
func (e *connEntry) connect(a *store.Account, password string) error {
	opts := &imapclient.Options{
		WordDecoder: &mime.WordDecoder{CharsetReader: charset.Reader},
	}
	addr := net.JoinHostPort(a.IMAPHost, strconv.Itoa(a.IMAPPort))
	host := a.IMAPHost

	dialer := &net.Dialer{Timeout: imapDialTimeout}
	rawConn, err := dialer.Dial("tcp", addr)
	if err != nil {
		return fmt.Errorf("连接邮件服务器失败（%s）：%w", addr, err)
	}

	var c *imapclient.Client
	switch preset.Security(a.IMAPSecurity) {
	case preset.SecuritySSL:
		// 自建 TLS 以便把连接包进 idleTimeoutConn：go-imap 的 DialTLS
		// 不接受外部 net.Conn。
		tlsConn := tls.Client(rawConn, &tls.Config{
			ServerName: host, NextProtos: []string{"imap"}, MinVersion: tls.VersionTLS12,
		})
		_ = rawConn.SetDeadline(time.Now().Add(imapDialTimeout))
		if err := tlsConn.Handshake(); err != nil {
			rawConn.Close()
			return fmt.Errorf("与邮件服务器建立加密连接失败（%s）：%w", addr, err)
		}
		_ = tlsConn.SetDeadline(time.Time{})
		c = imapclient.New(&idleTimeoutConn{Conn: tlsConn}, opts)
	case preset.SecurityStartTLS:
		opts.TLSConfig = &tls.Config{
			ServerName: host, MinVersion: tls.VersionTLS12,
		}
		// STARTTLS 升级后 TLS 层仍包在 idleTimeoutConn 之外，超时继续生效。
		c, err = imapclient.NewStartTLS(&idleTimeoutConn{Conn: rawConn}, opts)
		if err != nil {
			rawConn.Close()
			return fmt.Errorf("连接邮件服务器失败（%s）：%w", addr, err)
		}
	default:
		c = imapclient.New(&idleTimeoutConn{Conn: rawConn}, opts)
	}

	// imapclient.New 不会自动等待服务端 greeting（* OK ...）；
	// QQ/Foxmail 等服务端启用了防抢跑保护（early-talker），在收到 greeting 前发出的
	// LOGIN 会被直接静默丢弃导致连接挂起超时。必须在发任何命令前显式 WaitGreeting。
	if err := c.WaitGreeting(); err != nil {
		c.Close()
		return fmt.Errorf("等待邮件服务器响应失败（%s）：%w", addr, err)
	}

	username := a.Username
	if username == "" {
		username = a.Email
	}

	if a.AuthMethod == "oauth2" {
		// password 参数在 OAuth2 下承载 access token
		if err := c.Authenticate(&xoauth2.Xoauth2Client{Username: username, Token: password}); err != nil {
			c.Close()
			e.oauthFails++
			return fmt.Errorf("OAuth2 登录失败：%w", err)
		}
		e.oauthFails = 0
	} else {
		if err := c.Login(username, password).Wait(); err != nil {
			c.Close()
			return fmt.Errorf("登录失败，请检查邮箱地址与授权码/密码：%w", err)
		}
	}

	// 网易系（163/126/yeah/188）风控：登录后必须先发送 IMAP ID（RFC 2971）
	// 声明客户端身份，否则后续任何 SELECT/EXAMINE 都会被拒：
	// "SELECT Unsafe Login. Please contact kefu@188.com for help"。
	if needsIMAPID(a.IMAPHost) {
		if _, err := c.ID(&imap.IDData{
			Name:    "Varmail",
			Version: version.Server,
			Vendor:  "Varmail",
		}).Wait(); err != nil {
			c.Close()
			return fmt.Errorf("IMAP 身份注册失败：%w", err)
		}
	} else if supportsOptionalIMAPID(a.IMAPHost) && c.Caps().Has(imap.CapID) {
		// QQ / Foxmail 等在支持 ID 扩展时主动声明客户端身份，失败不影响连接。
		_, _ = c.ID(&imap.IDData{
			Name:    "Varmail",
			Version: version.Server,
			Vendor:  "Varmail",
		}).Wait()
	}

	e.c = c
	return nil
}

// isOAuth2AuthError 判断错误是否为 OAuth2 IMAP 认证被拒（区别于网络/超时错误）。
func isOAuth2AuthError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "OAuth2 登录失败")
}

// isTransientOAuth2Error 判断错误是否为微软 Outlook/Exchange Online IMAP 后端
// 常见的瞬态路由/会话错误（"User is authenticated but not connected"）。
// 这类错误并非授权失效，短暂等待后重连或换新 token 重试通常即可恢复。
func isTransientOAuth2Error(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "user is authenticated but not connected")
}

// needsIMAPID 判断 IMAP 主机是否要求登录后先发 IMAP ID（网易系邮箱的风控策略）。
func needsIMAPID(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	for _, suffix := range []string{"163.com", "126.com", "yeah.net", "188.com"} {
		if strings.HasSuffix(h, suffix) {
			return true
		}
	}
	return false
}

// testConnectionTimeout 添加账号时验证连接的总时长上限。
// 连不上服务器（如 foxmail 的 imap.qq.com 静默丢包）时，
// 必须在这个时间内返回错误，否则前端「正在验证并连接…」会一直转圈。
const testConnectionTimeout = 30 * time.Second

// TestConnection 测试账号的 IMAP 连接参数是否可用（用于添加账号时校验）。
// 复用 health 探测的 boundedConn 路径：所有 deadline 被钳制到同一个绝对截止时间，
// 不受 go-imap 内部 SetReadDeadline(0) 覆盖，保证一定在超时内返回。
func (m *Manager) TestConnection(a *store.Account) error {
	cred, err := m.credential(a)
	if err != nil {
		return err
	}
	err = m.probeConnection(a, cred, imapDialTimeout, testConnectionTimeout)
	if err != nil {
		msg := strings.ToLower(err.Error())
		if strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline exceeded") {
			return fmt.Errorf("连接邮箱服务器超时（%v）：服务器未响应，请检查服务器参数或稍后重试", testConnectionTimeout)
		}
	}
	return err
}

// CloseAccount 关闭指定账号的持久连接并清理该账号的内存状态。
// 若连接正被 IMAP 操作占用（例如卡住的自动同步可能持有锁数分钟），
// 关闭动作转到后台等待锁释放后执行，避免阻塞调用方（删除账号请求）。
func (m *Manager) CloseAccount(id int64) {
	m.mu.Lock()
	e := m.entries[id]
	delete(m.entries, id)
	m.mu.Unlock()

	// 健康状态、同步进度与节流状态都以账号 ID 索引，账号删除后不再需要。
	m.healthMu.Lock()
	delete(m.health, id)
	m.healthMu.Unlock()
	m.progMu.Lock()
	delete(m.progress, id)
	m.progMu.Unlock()
	m.clearThrottleState(id)

	if e == nil {
		return
	}
	// 注意：此处不能同步等 e.mu，否则删除请求会被卡住的账号拖住。
	go func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.c != nil {
			_ = e.c.Close()
			e.c = nil
		}
	}()
}

// CloseAll 关闭全部持久连接（进程退出时使用）。
func (m *Manager) CloseAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.entries {
		e.mu.Lock()
		if e.c != nil {
			_ = e.c.Close()
			e.c = nil
		}
		e.mu.Unlock()
	}
}

// ---------------- Sync ----------------

const (
	fullFetchCount = 60  // 首次同步取全文的邮件数
	metaFetchCount = 300 // 首次同步取元数据的邮件总数
	maxSyncFolders = 40
)

// FullMetaLimit 为"可完整缓存元数据"的文件夹邮件数上限：
// 不超过该值的文件夹会拉取全部邮件元数据，列表条数与服务器总数一致。
const FullMetaLimit = metaFetchCount

// SyncResult 汇总一次同步的结果。
type SyncResult struct {
	Fetched int
	Errors  []string
}

// syncAccountLocked 同步账号：刷新文件夹列表、各文件夹邮件与未读数。
// prog 非 nil 时按文件夹维度汇报进度（用于“收取所有”的首次同步）。
// opTimeout 限制整轮同步的墙钟时长；fullSync 为 false 时启用后台节流策略
// （复用短期 LIST 缓存、非 INBOX 降频、STATUS 无变化快速跳过），手动/首次同步传 true。
// 调用方必须持有该账号的同步锁。
func (m *Manager) syncAccountLocked(a *store.Account, prog *SyncProgress, opTimeout time.Duration, fullSync bool) (*SyncResult, error) {
	res := &SyncResult{}
	err := m.withClientTimeout(a, opTimeout, func(c *imapclient.Client) error {
		now := time.Now()
		var syncable []string
		cachedMap := map[string]*store.Folder{}

		if cached, cerr := m.store.ListFolders(a.ID); cerr == nil {
			for _, f := range cached {
				cachedMap[f.Name] = f
			}
			// 后台定时同步：文件夹列表在缓存有效期内直接复用，省去每轮 LIST "" "*"。
			if !fullSync && len(cached) > 0 && m.isListFresh(a.ID, now) {
				for _, f := range cached {
					if folderAttrsContain(f.Attrs, imap.MailboxAttrNoSelect) {
						continue
					}
					syncable = append(syncable, f.Name)
					if len(syncable) >= maxSyncFolders {
						break
					}
				}
			}
		}

		if len(syncable) == 0 {
			mailboxes, err := c.List("", "*", nil).Collect()
			if err != nil {
				return fmt.Errorf("获取文件夹列表失败：%w", err)
			}
			m.markListFresh(a.ID, time.Now())

			for i, mb := range mailboxes {
				delim := ""
				if mb.Delim != 0 {
					delim = string(mb.Delim)
				}
				f := &store.Folder{
					AccountID: a.ID, Name: mb.Mailbox,
					Attrs: joinAttrs(mb.Attrs), Delim: delim, SortOrder: i,
				}
				if err := m.store.UpsertFolder(f); err != nil {
					res.Errors = append(res.Errors, mb.Mailbox+": "+err.Error())
				}
			}

			syncable = make([]string, 0, len(mailboxes))
			for _, mb := range mailboxes {
				if hasAttr(mb.Attrs, imap.MailboxAttrNoSelect) {
					continue
				}
				syncable = append(syncable, mb.Mailbox)
				if len(syncable) >= maxSyncFolders {
					break
				}
			}
		}

		prioritizeInboxNames(syncable)

		if prog != nil {
			m.progMu.Lock()
			prog.setTotals(0, len(syncable))
			m.progMu.Unlock()
		}
		if len(syncable) > 0 {
			m.emitSyncEvent(SyncEvent{
				UserID:    a.UserID,
				AccountID: a.ID,
				Kind:      "folders",
				Progress:  m.progressSnapshot(a.ID),
			})
		}

		attempted := 0
		failed := 0
		for _, rawName := range syncable {
			if !fullSync && shouldSkipFolderInBackground(cachedMap[rawName], now) {
				continue
			}
			attempted++
			prevFetched := res.Fetched
			if err := m.syncFolder(c, a, rawName, res, fullSync); err != nil {
				failed++
				res.Errors = append(res.Errors, decodeUTF7(rawName)+": "+err.Error())
			}
			if prog != nil {
				m.progMu.Lock()
				prog.folderDone()
				m.progMu.Unlock()
			}
			if res.Fetched > prevFetched {
				m.emitSyncEvent(SyncEvent{
					UserID:    a.UserID,
					AccountID: a.ID,
					Kind:      "messages",
					Folder:    rawName,
					Fetched:   res.Fetched - prevFetched,
					Progress:  m.progressSnapshot(a.ID),
				})
			} else if prog != nil {
				m.emitSyncEvent(SyncEvent{
					UserID:    a.UserID,
					AccountID: a.ID,
					Kind:      "progress",
					Folder:    rawName,
					Progress:  m.progressSnapshot(a.ID),
				})
			}
		}
		if attempted > 0 && failed >= attempted {
			return fmt.Errorf("同步文件夹失败：%s", summarizeSyncErrors(res.Errors))
		}
		return nil
	})
	return res, err
}

func prioritizeInboxNames(names []string) {
	for i, name := range names {
		if strings.EqualFold(name, "INBOX") {
			if i > 0 {
				copy(names[1:i+1], names[0:i])
				names[0] = name
			}
			return
		}
	}
}

func folderAttrsContain(attrs string, want imap.MailboxAttr) bool {
	for _, field := range strings.Fields(attrs) {
		if strings.EqualFold(field, string(want)) {
			return true
		}
	}
	return false
}

func (m *Manager) syncFolder(c *imapclient.Client, a *store.Account, rawName string, res *SyncResult, fullSync bool) error {
	// 先查 STATUS：后台常规同步若 UIDVALIDITY/UIDNEXT/Total/Unread 均无变化
	// 且仍在深度对齐有效期内，直接跳过 SELECT / UID SEARCH / FETCH，大幅降低请求量。
	st, err := c.Status(rawName, &imap.StatusOptions{
		NumMessages: true, NumUnseen: true, UIDValidity: true, UIDNext: true,
	}).Wait()
	if err != nil {
		return err
	}

	f, _ := m.store.GetFolder(a.ID, rawName)
	if f == nil {
		f = &store.Folder{AccountID: a.ID, Name: rawName}
	}

	if canQuickSkipFolder(f, st, fullSync, m.isDeepSyncFresh(a.ID, rawName, time.Now())) {
		return m.store.UpdateFolderStatus(f)
	}

	if _, err := c.Select(rawName, nil).Wait(); err != nil {
		return err
	}

	// 判断是否为已发送文件夹（决定采集联系人的地址方向）
	isSent := false
	for _, attr := range strings.Fields(f.Attrs) {
		if strings.EqualFold(attr, string(imap.MailboxAttrSent)) {
			isSent = true
		}
	}
	if !isSent {
		// 属性缺失时按显示名回退
		d := strings.ToLower(decodeUTF7(rawName))
		for _, n := range nameFallbacks["sent"] {
			if d == strings.ToLower(n) {
				isSent = true
				break
			}
		}
	}

	// 判断是否为回收站：同步时对移入后丢失 \Seen 的已读邮件做兜底
	isTrash := false
	for _, attr := range strings.Fields(f.Attrs) {
		if strings.EqualFold(attr, string(imap.MailboxAttrTrash)) {
			isTrash = true
		}
	}
	if !isTrash {
		d := strings.ToLower(decodeUTF7(rawName))
		for _, n := range nameFallbacks["trash"] {
			if d == strings.ToLower(n) {
				isTrash = true
				break
			}
		}
	}

	if f.UIDValidity != 0 && f.UIDValidity != st.UIDValidity {
		// 服务器 UID 重置，清空本地缓存
		if err := m.store.DeleteFolderCache(a.ID, rawName); err != nil {
			return err
		}
		f.LastUID = 0
	}

	// 选择了时间范围的账号：从未同步过的文件夹（含首收失败后的后台重试）
	// 必须按 SINCE 时间范围拉取，不能走下面的最近 UID 窗口，否则会绕过范围限制。
	// 注意不能用 STATUS UIDNEXT 判空：网易 Coremail 的 STATUS 不返回 UIDNEXT，
	// 需要用 highestFromStatus（内部 UID SEARCH ALL 兜底）得到真实最高 UID。
	rangeLimited := a.SyncRange != "" && a.SyncRange != store.SyncRangeAll
	if rangeLimited && f.LastUID == 0 {
		highest := highestFromStatus(c, st)
		if highest == 0 {
			// 空文件夹：仅更新统计信息后结束。
			f.UIDValidity = st.UIDValidity
			f.Total = 0
			f.Unread = 0
			return m.store.UpdateFolderStatus(f)
		}
		cutoff, _ := SyncCutoff(a.SyncRange)
		uids, serr := m.searchSince(c, rawName, cutoff)
		if serr != nil {
			return serr
		}
		return m.initialSyncFolderRange(c, a, rawName, uids, res, nil, highest)
	}

	var numMsg, numUnseen uint32
	if st.NumMessages != nil {
		numMsg = *st.NumMessages
	}
	if st.NumUnseen != nil {
		numUnseen = *st.NumUnseen
	}

	f.UIDValidity = st.UIDValidity
	f.Total = int(numMsg)
	// 优先用 SEARCH UNSEAN 获取真实未读数：
	// 部分 IMAP 服务器（如阿里企业邮箱 imap.mxhichina.com）的 STATUS NumUnseen 有缓存延迟，
	// 会导致用户已读的邮件仍计入未读数。SEARCH UNSEAN 实时查询，更准确。
	if sd, err := c.UIDSearch(&imap.SearchCriteria{
		NotFlag: []imap.Flag{imap.FlagSeen},
	}, nil).Wait(); err == nil && sd != nil {
		f.Unread = len(sd.AllUIDs())
	} else {
		f.Unread = int(numUnseen) // 回退到 STATUS NumUnseen
	}

	// 最高 UID：优先 UIDNEXT-1；网易等不返回 UIDNEXT 的服务器用 SEARCH ALL 兜底。
	// serverUIDs 闭包缓存全量 UID，供兜底与补漏复用（避免重复 SEARCH ALL）。
	var serverUIDs []uint32
	allUIDs := func() ([]uint32, error) {
		if serverUIDs != nil {
			return serverUIDs, nil
		}
		sd, err := c.UIDSearch(&imap.SearchCriteria{}, nil).Wait()
		if err != nil {
			return nil, err
		}
		raw := sd.AllUIDs()
		serverUIDs = make([]uint32, 0, len(raw))
		for _, u := range raw {
			serverUIDs = append(serverUIDs, uint32(u))
		}
		sort.Slice(serverUIDs, func(i, j int) bool { return serverUIDs[i] < serverUIDs[j] })
		return serverUIDs, nil
	}
	highest := uint32(0)
	if st.UIDNext > 1 {
		highest = uint32(st.UIDNext - 1)
	} else if uids, aerr := allUIDs(); aerr == nil && len(uids) > 0 {
		highest = uids[len(uids)-1]
	}
	if highest == 0 {
		// 空文件夹：仅落统计信息。
		return m.store.UpdateFolderStatus(f)
	}

	trashFixed := 0

	fullStart := uint32(1)
	incremental := false
	switch {
	case f.LastUID == 0:
		fullStart = maxU32(1, highest-fullFetchCount+1)
		metaStart := maxU32(1, highest-metaFetchCount+1)
		// 小文件夹首次同步直接拉全量元数据：UID 稀疏（如回收站）时
		// 最近 UID 窗口可能漏掉旧邮件，导致列表条数与文件夹总数不一致。
		if numMsg > 0 && numMsg <= metaFetchCount {
			metaStart = 1
		}
		if metaStart < fullStart {
			metas, err := m.fetchMeta(c, a, rawName, metaStart, fullStart-1)
			if err != nil {
				return err
			}
			trashFixed += m.normalizeTrashSeen(c, a.ID, rawName, metas, isTrash)
			if err := m.store.UpsertMessages(metas); err != nil {
				return err
			}
			if err := m.store.CollectAuto(a.UserID, contactsFromMessages(metas, isSent)); err != nil {
				res.Errors = append(res.Errors, rawName+": 联系人采集失败")
			}
		}
	case highest-f.LastUID > 300:
		// 增量异常（可能长期未同步），退回最近策略
		fullStart = maxU32(1, highest-fullFetchCount+1)
	default:
		fullStart = f.LastUID + 1
		incremental = true
	}

	if fullStart <= highest {
		msgs, err := m.fetchSmart(c, a, rawName, fullStart, highest)
		if err != nil {
			return err
		}
		trashFixed += m.normalizeTrashSeen(c, a.ID, rawName, msgs, isTrash)
		if err := m.store.UpsertMessages(msgs); err != nil {
			return err
		}
		if err := m.store.CollectAuto(a.UserID, contactsFromMessages(msgs, isSent)); err != nil {
			res.Errors = append(res.Errors, rawName+": 联系人采集失败")
		}
		res.Fetched += len(msgs)

		// 常规增量同步：对收件箱的未读新邮件触发提醒事件，并异步应用收信规则。
		if incremental && strings.EqualFold(rawName, "INBOX") {
			for _, msg := range msgs {
				if msg.Seen {
					continue
				}
				m.emitNewMail(a, rawName, msg)
			}
			if len(msgs) > 0 {
				cp := make([]*store.Message, len(msgs))
				copy(cp, msgs)
				go m.ApplyRulesForNewMessages(a, rawName, cp)
			}
		}
	}

	// 元数据补漏：用「服务器 UID 全集 − 本地已缓存」的差集补齐缺失邮件（只补元数据，
	// 正文点开时懒加载）。解决两类问题：
	//  1. 老邮件 UID 低于 lastUid 水位线，增量路径（UID > lastUid）永远拉不到；
	//     典型场景：网易改「收取全部」后一次性暴露数百历史邮件，其 UID 均小于已同步的最新 UID。
	//  2. 回收站等 UID 稀疏文件夹里旧邮件从未进入最近 UID 窗口，灰色总数与列表条数不一致。
	// 选择了时间范围的账号只在 SINCE 范围内补，避免把范围外历史拉回本地。
	if numMsg > 0 {
		if cached, cerr := m.store.CachedUIDSet(a.ID, rawName); cerr == nil && len(cached) < int(numMsg) {
			if all, aerr := allUIDs(); aerr == nil {
				missing := make([]uint32, 0, int(numMsg)-len(cached))
				for _, u := range all {
					if cached[u] {
						continue
					}
					missing = append(missing, u)
				}
				if rangeLimited && len(missing) > 0 {
					cutoff, _ := SyncCutoff(a.SyncRange)
					if inRange, serr := m.searchSince(c, rawName, cutoff); serr == nil {
						set := make(map[uint32]bool, len(inRange))
						for _, u := range inRange {
							set[u] = true
						}
						filtered := missing[:0]
						for _, u := range missing {
							if set[u] {
								filtered = append(filtered, u)
							}
						}
						missing = filtered
					}
				}
				if len(missing) > 0 {
					sort.Slice(missing, func(i, j int) bool { return missing[i] < missing[j] })
					err := m.fetchInBatches(missing, false, c, a, rawName, nil, func(batch []*store.Message) error {
						trashFixed += m.normalizeTrashSeen(c, a.ID, rawName, batch, isTrash)
						if err := m.store.UpsertMessages(batch); err != nil {
							return err
						}
						if err := m.store.CollectAuto(a.UserID, contactsFromMessages(batch, isSent)); err != nil {
							res.Errors = append(res.Errors, rawName+": 联系人采集失败")
						}
						res.Fetched += len(batch)
						return nil
					})
					if err != nil {
						res.Errors = append(res.Errors, decodeUTF7(rawName)+": 补漏失败")
					}
				}
			}
		}
	}

	// 删除检测：本地有、服务器已没有的 UID 从本地缓存清掉。
	// 场景：用户在其他客户端删除/移出该文件夹的邮件后，Varmail 只向上补漏
	// 而从不向下清理，导致被删邮件一直留在列表里。
	// 注意：一定要等「补漏」执行完再删——cached 在补漏前是旧值，
	// 直接按旧 cached 删会把刚补进来的邮件又删掉（等价于白补）。
	if cached, cerr := m.store.CachedUIDSet(a.ID, rawName); cerr == nil && len(cached) > 0 {
		if all, aerr := allUIDs(); aerr == nil {
			server := make(map[uint32]bool, len(all))
			for _, u := range all {
				server[u] = true
			}
			extra := make([]uint32, 0, 8)
			for u := range cached {
				if !server[u] {
					extra = append(extra, u)
				}
			}
			if len(extra) > 0 {
				if err := m.store.DeleteMessages(a.ID, rawName, extra); err != nil {
					res.Errors = append(res.Errors, decodeUTF7(rawName)+": 清理已删邮件失败")
				}
			}
		}
	}

	// 已缓存邮件的标记（已读/星标）全量对齐，兼容在其他客户端的改动
	if uids, err := m.store.FlagRefreshUIDs(a.ID, rawName); err == nil && len(uids) > 0 && len(uids) <= 500 {
		if err := m.refreshFlags(c, a, rawName, uids); err != nil {
			res.Errors = append(res.Errors, rawName+": 标记同步失败")
		}
	}

	// 回收站兜底补设已读后，重新统计未读数
	if trashFixed > 0 {
		if sd, err := c.UIDSearch(&imap.SearchCriteria{
			NotFlag: []imap.Flag{imap.FlagSeen},
		}, nil).Wait(); err == nil && sd != nil {
			f.Unread = len(sd.AllUIDs())
		}
	}

	f.LastUID = highest
	m.markDeepSyncFresh(a.ID, rawName, time.Now())
	return m.store.UpdateFolderStatus(f)
}

// normalizeTrashSeen 回收站已读兜底：当邮件从其他文件夹移入回收站后 \Seen 丢失
// （实测 Outlook.com 持续存在该行为，且移动可能发生在其他客户端），
// 依据 Message-ID 在本地缓存中找到同邮件的已读副本时，补设 \Seen 并修正本地状态。
// 返回被修正的邮件数。
func (m *Manager) normalizeTrashSeen(c *imapclient.Client, accountID int64, name string, msgs []*store.Message, isTrash bool) int {
	if !isTrash {
		return 0
	}
	mark := imap.UIDSet{}
	for _, msg := range msgs {
		if msg.Seen || msg.MessageID == "" {
			continue
		}
		if m.store.HasSeenTwin(accountID, msg.MessageID, name) {
			msg.Seen = true
			mark.AddNum(imap.UID(msg.UID))
		}
	}
	if len(mark) == 0 {
		return 0
	}
	if err := c.Store(mark, &imap.StoreFlags{
		Op: imap.StoreFlagsAdd, Silent: true,
		Flags: []imap.Flag{imap.FlagSeen},
	}, nil).Close(); err != nil {
		return 0
	}
	return len(mark)
}

func fullFetchOptions(withBody bool) *imap.FetchOptions {
	o := &imap.FetchOptions{
		UID:           true,
		Flags:         true,
		Envelope:      true,
		InternalDate:  true,
		RFC822Size:    true,
		BodyStructure: &imap.FetchItemBodyStructure{Extended: true},
	}
	if withBody {
		o.BodySection = []*imap.FetchItemBodySection{{Peek: true}}
	}
	return o
}

// metaFallbackOptions 在服务器返回非标准 BODYSTRUCTURE 导致解析失败时的元数据降级选项。
func metaFallbackOptions() *imap.FetchOptions {
	return &imap.FetchOptions{
		UID:          true,
		Flags:        true,
		Envelope:     true,
		InternalDate: true,
		RFC822Size:   true,
	}
}

// fetchSmart 先拉取区间内邮件的轻量元数据，仅对体积不超过 maxAutoFullFetchBytes 的
// 小邮件预拉全文；含大附件的大邮件仅缓存元数据，待用户点开时由 OpenMessage 懒加载，
// 避免后台同步产生突发大流量触发邮箱服务商风控。
func (m *Manager) fetchSmart(c *imapclient.Client, a *store.Account, name string, start, end uint32) ([]*store.Message, error) {
	metas, err := m.fetchMeta(c, a, name, start, end)
	if err != nil {
		return nil, err
	}
	if len(metas) == 0 {
		return metas, nil
	}

	smallUIDs := selectAutoFullUIDs(metas)
	if len(smallUIDs) == 0 {
		return metas, nil
	}

	fullByUID := make(map[uint32]*store.Message, len(smallUIDs))
	fullMsgs, ferr := m.fetchFullUIDs(c, a, name, smallUIDs)
	if ferr != nil {
		// 元数据已成功拉回：全文预拉失败时降级保留元数据（点开可再拉），不中断整轮同步。
		return metas, nil
	}
	for _, fm := range fullMsgs {
		fullByUID[fm.UID] = fm
	}
	for i, meta := range metas {
		if fm, ok := fullByUID[meta.UID]; ok {
			metas[i] = fm
		}
	}
	return metas, nil
}

// selectAutoFullUIDs 从元数据中筛出适合后台自动预拉全文的小邮件 UID（Size <= 256KB）。
func selectAutoFullUIDs(metas []*store.Message) []uint32 {
	out := make([]uint32, 0, len(metas))
	for _, msg := range metas {
		if msg.Size > 0 && msg.Size <= maxAutoFullFetchBytes {
			out = append(out, msg.UID)
		}
	}
	return out
}

func (m *Manager) fetchFullUIDs(c *imapclient.Client, a *store.Account, name string, uids []uint32) ([]*store.Message, error) {
	set := uidSetFrom(uids)
	bufs, err := c.Fetch(set, fullFetchOptions(true)).Collect()
	if err != nil {
		return nil, err
	}

	out := make([]*store.Message, 0, len(bufs))
	for _, buf := range bufs {
		raw := buf.FindBodySection(&imap.FetchItemBodySection{})
		if raw == nil {
			continue
		}
		pm, err := ParseMessage(raw, a.ID, name, uint32(buf.UID))
		if err != nil {
			continue
		}
		applyFlags(pm, buf.Flags)
		out = append(out, pm)
	}
	return out, nil
}

func (m *Manager) fetchFull(c *imapclient.Client, a *store.Account, name string, start, end uint32) ([]*store.Message, error) {
	set := imap.UIDSet{}
	set.AddRange(imap.UID(start), imap.UID(end))

	bufs, err := c.Fetch(set, fullFetchOptions(true)).Collect()
	if err != nil {
		return nil, err
	}

	out := make([]*store.Message, 0, len(bufs))
	for _, buf := range bufs {
		raw := buf.FindBodySection(&imap.FetchItemBodySection{})
		if raw == nil {
			continue
		}
		pm, err := ParseMessage(raw, a.ID, name, uint32(buf.UID))
		if err != nil {
			continue
		}
		applyFlags(pm, buf.Flags)
		out = append(out, pm)
	}
	return out, nil
}

func (m *Manager) fetchMeta(c *imapclient.Client, a *store.Account, name string, start, end uint32) ([]*store.Message, error) {
	set := imap.UIDSet{}
	set.AddRange(imap.UID(start), imap.UID(end))

	bufs, err := c.Fetch(set, fullFetchOptions(false)).Collect()
	if err != nil {
		if fallbackBufs, ferr := c.Fetch(set, metaFallbackOptions()).Collect(); ferr == nil {
			bufs, err = fallbackBufs, nil
		}
	}
	if err != nil {
		return nil, err
	}

	out := make([]*store.Message, 0, len(bufs))
	for _, buf := range bufs {
		out = append(out, messageFromFetch(buf, a.ID, name))
	}
	return out, nil
}

// contactsFromMessages 从同步到的邮件中提取联系人：
// 已发送文件夹取 To/Cc，其他文件夹取 From。
func contactsFromMessages(msgs []*store.Message, isSent bool) []store.Contact {
	seen := map[string]bool{}
	out := make([]store.Contact, 0)
	add := func(name, addr string) {
		addr = strings.ToLower(strings.TrimSpace(addr))
		if addr == "" || seen[addr] {
			return
		}
		seen[addr] = true
		out = append(out, store.Contact{Name: decodeWord(name), Email: addr})
	}
	for _, mm := range msgs {
		if isSent {
			for _, a := range mm.ToList {
				add(a.Name, a.Addr)
			}
			for _, a := range mm.CcList {
				add(a.Name, a.Addr)
			}
		} else {
			add(mm.FromName, mm.FromAddr)
		}
	}
	return out
}

// contactDecoder 解码联系人姓名中的 MIME encoded-word（如 =?UTF-8?B?...?=）。
var contactDecoder = mime.WordDecoder{CharsetReader: charset.Reader}

// decodeWord 尽力解码 encoded-word；失败或无需解码时原样返回。
func decodeWord(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || !strings.Contains(s, "=?") {
		return s
	}
	if d, err := contactDecoder.DecodeHeader(s); err == nil {
		return strings.TrimSpace(d)
	}
	return s
}

func messageFromFetch(buf *imapclient.FetchMessageBuffer, accountID int64, name string) *store.Message {
	m := &store.Message{
		AccountID:   accountID,
		Mailbox:     name,
		UID:         uint32(buf.UID),
		ToList:      []store.Address{},
		CcList:      []store.Address{},
		Attachments: []store.Attachment{},
		Date:        buf.InternalDate,
		Size:        buf.RFC822Size,
		UpdatedAt:   time.Now(),
	}
	if env := buf.Envelope; env != nil {
		if m.Date.IsZero() {
			m.Date = env.Date
		}
		m.Subject = decodeWord(env.Subject)
		m.MessageID = env.MessageID
		if len(env.InReplyTo) > 0 {
			m.InReplyTo = env.InReplyTo[0]
		}
		if len(env.From) > 0 {
			m.FromName = decodeWord(env.From[0].Name)
			m.FromAddr = env.From[0].Addr()
		}
		m.ToList = convertAddresses(env.To)
		m.CcList = convertAddresses(env.Cc)
	}
	if bs := buf.BodyStructure; bs != nil {
		bs.Walk(func(path []int, part imap.BodyStructure) bool {
			sp, ok := part.(*imap.BodyStructureSinglePart)
			if !ok {
				return true
			}
			disp := sp.Disposition()
			isAtt := disp != nil && strings.EqualFold(disp.Value, "attachment")
			filename := sp.Filename()
			if isAtt || (filename != "" && !strings.HasPrefix(sp.MediaType(), "text/")) {
				if filename == "" {
					filename = "attachment-" + pathString(path)
				}
				m.Attachments = append(m.Attachments, store.Attachment{
					Filename: filename, ContentType: sp.MediaType(),
					Size: int64(sp.Size), Part: pathString(path),
				})
				m.HasAttach = true
			}
			return true
		})
	}
	applyFlags(m, buf.Flags)
	return m
}

func (m *Manager) refreshFlags(c *imapclient.Client, a *store.Account, name string, uids []uint32) error {
	set := imap.UIDSet{}
	for _, u := range uids {
		set.AddNum(imap.UID(u))
	}
	bufs, err := c.Fetch(set, &imap.FetchOptions{UID: true, Flags: true}).Collect()
	if err != nil {
		return err
	}
	updates := make([]*store.FlagUpdate, 0, len(bufs))
	for _, b := range bufs {
		u := &store.FlagUpdate{UID: uint32(b.UID)}
		for _, f := range b.Flags {
			switch f {
			case imap.FlagSeen:
				u.Seen = true
			case imap.FlagFlagged:
				u.Flagged = true
			case imap.FlagAnswered:
				u.Answered = true
			case imap.FlagDraft:
				u.Draft = true
			}
		}
		updates = append(updates, u)
	}
	return m.store.UpdateFlags(a.ID, name, updates)
}

// ---------------- Open / read ----------------

// OpenMessage 返回单封邮件全文。本地未缓存时即时从服务器拉取，并标记为已读。
func (m *Manager) OpenMessage(a *store.Account, mailboxName string, uid uint32) (*store.Message, error) {
	if cached, err := m.store.GetMessage(a.ID, mailboxName, uid); err == nil && cached.BodyLoaded {
		if !cached.Seen {
			cached.Seen = true
			_ = m.SetMessageFlags(a, mailboxName, []uint32{uid}, "read")
		}
		return cached, nil
	}

	var parsed *store.Message
	err := m.withClientTimeout(a, userOpTimeout, func(c *imapclient.Client) error {
		if _, err := c.Select(mailboxName, nil).Wait(); err != nil {
			return err
		}
		set := imap.UIDSetNum(imap.UID(uid))
		bufs, err := c.Fetch(set, fullFetchOptions(true)).Collect()
		if err != nil {
			return err
		}
		if len(bufs) == 0 {
			return errors.New("邮件不存在或已被移除")
		}
		buf := bufs[0]
		raw := buf.FindBodySection(&imap.FetchItemBodySection{})
		if raw == nil {
			return errors.New("无法读取邮件正文")
		}
		pm, err := ParseMessage(raw, a.ID, mailboxName, uid)
		if err != nil {
			return err
		}
		applyFlags(pm, buf.Flags)
		pm.Seen = true // 打开即已读
		parsed = pm

		if err := m.store.UpsertMessages([]*store.Message{pm}); err != nil {
			return err
		}
		return c.Store(set, &imap.StoreFlags{
			Op: imap.StoreFlagsAdd, Silent: true, Flags: []imap.Flag{imap.FlagSeen},
		}, nil).Close()
	})
	return parsed, err
}

// FetchAttachment 下载指定邮件的某个附件部分。
// 返回文件名、内容类型与文件内容。
func (m *Manager) FetchAttachment(a *store.Account, mailboxName string, uid uint32, part string) (string, string, []byte, error) {
	parts, err := parsePartPath(part)
	if err != nil {
		return "", "", nil, err
	}

	var data, mimeHdr []byte
	err = m.withClientTimeout(a, 5*time.Minute, func(c *imapclient.Client) error {
		if _, err := c.Select(mailboxName, nil).Wait(); err != nil {
			return err
		}
		item := &imap.FetchItemBodySection{Part: parts, Peek: true}
		// 同步拉取该 part 的 MIME 头，取 Content-Transfer-Encoding 用于解码
		mimeItem := &imap.FetchItemBodySection{Specifier: imap.PartSpecifierMIME, Part: parts, Peek: true}
		bufs, err := c.Fetch(imap.UIDSetNum(imap.UID(uid)),
			&imap.FetchOptions{UID: true, BodySection: []*imap.FetchItemBodySection{item, mimeItem}}).Collect()
		if err != nil {
			return err
		}
		if len(bufs) == 0 {
			return errors.New("附件所在邮件不存在")
		}
		data = bufs[0].FindBodySection(item)
		mimeHdr = bufs[0].FindBodySection(mimeItem)
		return nil
	})
	if err != nil {
		return "", "", nil, err
	}
	if data == nil {
		return "", "", nil, errors.New("附件内容为空或无法获取")
	}

	// BODY[part] 返回的是 MIME 编码态原文，须按 Content-Transfer-Encoding 解码
	if dec, err := decodePartData(data, mimeHdr); err == nil {
		data = dec
	} else {
		log.Printf("attachment decode failed uid=%d part=%s: %v", uid, part, err)
	}
	if len(mimeHdr) == 0 {
		log.Printf("attachment mime header empty uid=%d part=%s（服务器不支持 BODY[part.MIME]?）", uid, part)
	}

	filename, contentType := "attachment", "application/octet-stream"
	if cached, e := m.store.GetMessage(a.ID, mailboxName, uid); e == nil {
		for _, att := range cached.Attachments {
			if att.Part == part {
				if att.Filename != "" {
					filename = att.Filename
				}
				if att.ContentType != "" {
					contentType = att.ContentType
				}
				break
			}
		}
	}
	return filename, contentType, data, nil
}

// decodePartData 按 part MIME 头中的 Content-Transfer-Encoding 解码 BODY[part]
// 返回的编码态原文（base64 / quoted-printable）。编码缺失或非编码态时原样返回。
func decodePartData(data, mimeHdr []byte) ([]byte, error) {
	enc := ""
	if len(mimeHdr) > 0 {
		tp := textproto.NewReader(bufio.NewReader(bytes.NewReader(mimeHdr)))
		if h, err := tp.ReadMIMEHeader(); err == nil {
			enc = h.Get("Content-Transfer-Encoding")
		}
	}
	switch strings.ToLower(strings.TrimSpace(enc)) {
	case "base64":
		// MIME base64 按 76 字符 CRLF 折行，解码前剔除空白
		cleaned := make([]byte, 0, len(data))
		for _, b := range data {
			if b != '\r' && b != '\n' && b != ' ' && b != '\t' {
				cleaned = append(cleaned, b)
			}
		}
		out := make([]byte, base64.StdEncoding.DecodedLen(len(cleaned)))
		n, err := base64.StdEncoding.Decode(out, cleaned)
		if err != nil {
			return nil, err
		}
		return out[:n], nil
	case "quoted-printable":
		return io.ReadAll(quotedprintable.NewReader(bytes.NewReader(data)))
	default:
		return data, nil
	}
}

// ---------------- Flag / move / delete ----------------

// SetMessageFlags 设置邮件标记：op 为 read/unread/star/unstar。
func (m *Manager) SetMessageFlags(a *store.Account, mailboxName string, uids []uint32, op string) error {
	var (
		flag     imap.Flag
		add      bool
		field    string
		newValue bool
	)
	switch op {
	case "read":
		flag, add, field, newValue = imap.FlagSeen, true, "seen", true
	case "unread":
		flag, add, field, newValue = imap.FlagSeen, false, "seen", false
	case "star":
		flag, add, field, newValue = imap.FlagFlagged, true, "flagged", true
	case "unstar":
		flag, add, field, newValue = imap.FlagFlagged, false, "flagged", false
	default:
		return fmt.Errorf("未知标记操作 %q", op)
	}

	storeOp := imap.StoreFlagsAdd
	if !add {
		storeOp = imap.StoreFlagsDel
	}

	err := m.withClientTimeout(a, userOpTimeout, func(c *imapclient.Client) error {
		if _, err := c.Select(mailboxName, nil).Wait(); err != nil {
			return err
		}
		set := imap.UIDSet{}
		for _, u := range uids {
			set.AddNum(imap.UID(u))
		}
		return c.Store(set, &imap.StoreFlags{
			Op: storeOp, Silent: true, Flags: []imap.Flag{flag},
		}, nil).Close()
	})
	if err != nil {
		return err
	}
	for _, u := range uids {
		_ = m.store.SetFlag(a.ID, mailboxName, u, field, newValue)
	}
	if field == "seen" {
		_ = m.store.RefreshUnread(a.ID, mailboxName)
	}
	return nil
}

// MarkAllRead 把指定文件夹中的全部未读邮件标为已读，返回被标记的邮件数。
func (m *Manager) MarkAllRead(a *store.Account, mailboxName string) (int, error) {
	var uids []uint32
	err := m.withClientTimeout(a, userOpTimeout, func(c *imapclient.Client) error {
		if _, err := c.Select(mailboxName, nil).Wait(); err != nil {
			return err
		}
		data, err := c.UIDSearch(&imap.SearchCriteria{
			NotFlag: []imap.Flag{imap.FlagSeen},
		}, nil).Wait()
		if err != nil {
			return err
		}
		ids := data.AllUIDs()
		uids = make([]uint32, 0, len(ids))
		for _, u := range ids {
			uids = append(uids, uint32(u))
		}
		if len(uids) == 0 {
			return nil
		}
		set := imap.UIDSet{}
		for _, u := range uids {
			set.AddNum(imap.UID(u))
		}
		return c.Store(set, &imap.StoreFlags{
			Op: imap.StoreFlagsAdd, Silent: true, Flags: []imap.Flag{imap.FlagSeen},
		}, nil).Close()
	})
	if err != nil {
		return 0, err
	}
	if len(uids) > 0 {
		if _, err := m.store.MarkFolderSeen(a.ID, mailboxName); err != nil {
			return len(uids), err
		}
	}
	if err := m.store.RefreshUnread(a.ID, mailboxName); err != nil {
		return len(uids), err
	}
	return len(uids), nil
}

// MoveMessages 把邮件移动到目标文件夹。
func (m *Manager) MoveMessages(a *store.Account, mailboxName string, uids []uint32, dest string) error {
	if strings.TrimSpace(dest) == "" {
		return errors.New("目标文件夹不能为空")
	}
	var dstUIDBySrc map[uint32]uint32
	var dstUIDValidity uint32
	err := m.withClientTimeout(a, userOpTimeout, func(c *imapclient.Client) error {
		if _, err := c.Select(mailboxName, nil).Wait(); err != nil {
			return err
		}
		set := imap.UIDSet{}
		for _, u := range uids {
			set.AddNum(imap.UID(u))
		}

		// 移动前记录各邮件的已读状态：部分 IMAP 服务器（实测 Outlook.com）
		// 在 MOVE 到已删除等文件夹后会短暂甚至持续丢失 \Seen 标志，
		// 导致已读邮件在目标文件夹显示为未读。
		srcUIDs, srcFlat := set.Nums()
		seenSet := map[uint32]bool{}
		if srcFlat {
			if bufs, ferr := c.Fetch(set, &imap.FetchOptions{UID: true, Flags: true}).Collect(); ferr == nil {
				for _, b := range bufs {
					for _, f := range b.Flags {
						if f == imap.FlagSeen {
							seenSet[uint32(b.UID)] = true
						}
					}
				}
			}
		}

		md, err := c.Move(set, dest).Wait()
		if err != nil {
			return err
		}

		// 移动完成后，在目标文件夹为原本已读的邮件补设 \Seen，并记录源→目标 UID 映射。
		// COPYUID 响应里源/目标 UID 列表按相同顺序一一对应。
		if srcFlat && md != nil {
			dstUIDValidity = md.UIDValidity
			if dstSet, ok := md.DestUIDs.(imap.UIDSet); ok {
				if dstUIDs, dstFlat := dstSet.Nums(); dstFlat && len(dstUIDs) == len(srcUIDs) {
					dstUIDBySrc = make(map[uint32]uint32, len(srcUIDs))
					mark := imap.UIDSet{}
					for i, su := range srcUIDs {
						dstUIDBySrc[uint32(su)] = uint32(dstUIDs[i])
						if seenSet[uint32(su)] {
							mark.AddNum(dstUIDs[i])
						}
					}
					if len(mark) > 0 {
						if _, serr := c.Select(dest, nil).Wait(); serr == nil {
							_ = c.Store(mark, &imap.StoreFlags{
								Op: imap.StoreFlagsAdd, Silent: true,
								Flags: []imap.Flag{imap.FlagSeen},
							}, nil).Close()
						}
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}

	// 若本地目标文件夹已有不同的 UIDVALIDITY，则不写入新 UID 映射，避免错位。
	if len(dstUIDBySrc) > 0 && dstUIDValidity != 0 {
		if df, ferr := m.store.GetFolder(a.ID, dest); ferr == nil && df.UIDValidity != 0 && df.UIDValidity != dstUIDValidity {
			dstUIDBySrc = nil
		}
	}

	if err := m.store.MoveMessages(a.ID, mailboxName, dest, uids, dstUIDBySrc); err != nil {
		return err
	}
	_ = m.store.RefreshUnread(a.ID, mailboxName)
	if len(dstUIDBySrc) > 0 {
		_ = m.store.RefreshUnread(a.ID, dest)
	}
	return nil
}

// senderUIDsFromEnvelopes 从 FETCH 结果中精确筛选发件人地址匹配的 UID（忽略大小写）。
// IMAP 的 FROM/HEADER 搜索可能返回地址包含该字符串的近似结果，这里再按 Envelope
// 中的 From 地址做精确比对，避免误移其他发件人的邮件。
func senderUIDsFromEnvelopes(bufs []*imapclient.FetchMessageBuffer, fromAddr string) []uint32 {
	want := strings.ToLower(strings.TrimSpace(fromAddr))
	if want == "" {
		return nil
	}
	uids := make([]uint32, 0, len(bufs))
	for _, b := range bufs {
		if b == nil || b.Envelope == nil {
			continue
		}
		matched := false
		for _, addr := range b.Envelope.From {
			if strings.EqualFold(strings.TrimSpace(addr.Addr()), want) {
				matched = true
				break
			}
		}
		if matched {
			uids = append(uids, uint32(b.UID))
		}
	}
	return uids
}

// MoveSenderMessages 把指定文件夹中某发件人的全部邮件移动到目标文件夹，返回移动数量。
// 先由服务端搜索 From 头得到候选 UID，再用 Envelope 精确比对发件人地址，
// 最后复用 MoveMessages 完成 IMAP 移动与本地缓存同步。
func (m *Manager) MoveSenderMessages(a *store.Account, mailboxName, fromAddr, dest string) (int, error) {
	fromAddr = strings.TrimSpace(fromAddr)
	if fromAddr == "" {
		return 0, errors.New("发件人地址不能为空")
	}
	if strings.TrimSpace(mailboxName) == "" {
		return 0, errors.New("源文件夹不能为空")
	}
	if strings.TrimSpace(dest) == "" {
		return 0, errors.New("目标文件夹不能为空")
	}
	if strings.EqualFold(strings.TrimSpace(mailboxName), strings.TrimSpace(dest)) {
		return 0, errors.New("目标文件夹不能与当前文件夹相同")
	}

	var uids []uint32
	err := m.withClientTimeout(a, userOpTimeout, func(c *imapclient.Client) error {
		if _, err := c.Select(mailboxName, nil).Wait(); err != nil {
			return err
		}
		data, err := c.UIDSearch(&imap.SearchCriteria{
			Header: []imap.SearchCriteriaHeaderField{{Key: "From", Value: fromAddr}},
		}, nil).Wait()
		if err != nil {
			return err
		}
		ids := data.AllUIDs()
		if len(ids) == 0 {
			return nil
		}
		set := imap.UIDSet{}
		for _, u := range ids {
			set.AddNum(u)
		}
		bufs, err := c.Fetch(set, &imap.FetchOptions{UID: true, Envelope: true}).Collect()
		if err != nil {
			return err
		}
		uids = senderUIDsFromEnvelopes(bufs, fromAddr)
		return nil
	})
	if err != nil {
		return 0, err
	}
	if len(uids) == 0 {
		return 0, nil
	}
	if err := m.MoveMessages(a, mailboxName, uids, dest); err != nil {
		return 0, err
	}
	return len(uids), nil
}

// DeleteMessages 删除邮件：非垃圾箱/回收站中的邮件移动到回收站；
// 在回收站/垃圾邮件中则彻底删除。
func (m *Manager) DeleteMessages(a *store.Account, mailboxName string, uids []uint32) error {
	trash := m.findSpecial(a, imap.MailboxAttrTrash)

	if trash != "" && mailboxName != trash && !m.folderHasAttr(a, mailboxName, imap.MailboxAttrJunk) {
		return m.MoveMessages(a, mailboxName, uids, trash)
	}

	err := m.withClientTimeout(a, userOpTimeout, func(c *imapclient.Client) error {
		if _, err := c.Select(mailboxName, nil).Wait(); err != nil {
			return err
		}
		set := imap.UIDSet{}
		for _, u := range uids {
			set.AddNum(imap.UID(u))
		}
		if err := c.Store(set, &imap.StoreFlags{
			Op: imap.StoreFlagsAdd, Silent: true, Flags: []imap.Flag{imap.FlagDeleted},
		}, nil).Close(); err != nil {
			return err
		}
		return c.UIDExpunge(set).Close()
	})
	if err != nil {
		return err
	}
	return m.store.DeleteMessages(a.ID, mailboxName, uids)
}

// AppendMessage 通过 IMAP APPEND 保存邮件到指定文件夹（如已发送/草稿）。
func (m *Manager) AppendMessage(a *store.Account, folderName string, raw []byte, seen bool) error {
	if folderName == "" {
		return errors.New("目标文件夹未知")
	}
	var flags []imap.Flag
	if seen {
		flags = append(flags, imap.FlagSeen)
	}
	return m.appendFlags(a, folderName, raw, flags)
}

func (m *Manager) appendFlags(a *store.Account, folderName string, raw []byte, flags []imap.Flag) error {
	return m.withClientTimeout(a, userOpTimeout, func(c *imapclient.Client) error {
		cmd := c.Append(folderName, int64(len(raw)), &imap.AppendOptions{
			Time: time.Now(), Flags: flags,
		})
		if _, err := io.Copy(cmd, bytes.NewReader(raw)); err != nil {
			return err
		}
		if err := cmd.Close(); err != nil {
			return err
		}
		_, err := cmd.Wait()
		return err
	})
}

func (m *Manager) findSpecial(a *store.Account, attr imap.MailboxAttr) string {
	folders, err := m.store.ListFolders(a.ID)
	if err != nil {
		return ""
	}
	for _, f := range folders {
		for _, a2 := range strings.Fields(f.Attrs) {
			if strings.EqualFold(a2, string(attr)) {
				return f.Name
			}
		}
	}
	return ""
}

func (m *Manager) folderHasAttr(a *store.Account, name string, attr imap.MailboxAttr) bool {
	f, err := m.store.GetFolder(a.ID, name)
	if err != nil {
		return false
	}
	for _, a2 := range strings.Fields(f.Attrs) {
		if strings.EqualFold(a2, string(attr)) {
			return true
		}
	}
	return false
}

// ---------------- helpers ----------------

func applyFlags(m *store.Message, flags []imap.Flag) {
	for _, f := range flags {
		switch f {
		case imap.FlagSeen:
			m.Seen = true
		case imap.FlagFlagged:
			m.Flagged = true
		case imap.FlagAnswered:
			m.Answered = true
		case imap.FlagDraft:
			m.Draft = true
		}
	}
}

func convertAddresses(in []imap.Address) []store.Address {
	out := make([]store.Address, 0, len(in))
	for _, a := range in {
		out = append(out, store.Address{Name: decodeWord(a.Name), Addr: a.Addr()})
	}
	return out
}

func joinAttrs(attrs []imap.MailboxAttr) string {
	parts := make([]string, 0, len(attrs))
	for _, a := range attrs {
		parts = append(parts, string(a))
	}
	return strings.Join(parts, " ")
}

func parsePartPath(part string) ([]int, error) {
	part = strings.TrimSpace(part)
	if part == "" {
		return nil, errors.New("附件部分路径为空")
	}
	segs := strings.Split(part, ".")
	out := make([]int, 0, len(segs))
	for _, s := range segs {
		n, err := strconv.Atoi(s)
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("非法附件部分路径 %q", part)
		}
		out = append(out, n)
	}
	return out, nil
}

func maxU32(a, b uint32) uint32 {
	if a > b {
		return a
	}
	return b
}
