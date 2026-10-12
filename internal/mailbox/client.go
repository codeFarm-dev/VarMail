// Package mailbox 封装 IMAP/SMTP 通信：账号连接管理、邮件同步、
// 列表/正文/附件读取、标记、移动、删除与发信。
package mailbox

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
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
)

// Manager 管理全部账号的 IMAP 连接与邮件操作。
type Manager struct {
	store  *store.Store
	cipher *cryptox.Cipher

	mu      sync.Mutex
	entries map[int64]*connEntry

	// OnNewMail 在增量同步发现新邮件时触发（由上层注入，可为 nil）。
	// 仅在常规增量同步（非首次/非异常回退）时、针对未读邮件触发。
	OnNewMail func(NewMailEvent)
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
	return &Manager{store: st, cipher: c, entries: map[int64]*connEntry{}}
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

// connEntry 是单账号的持久化 IMAP 连接（串行使用）。
type connEntry struct {
	mu sync.Mutex
	c  *imapclient.Client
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
		return m.ensureOAuthToken(a)
	}
	return m.password(a)
}

// ensureOAuthToken 返回有效的 access token，过期则用 refresh token 刷新并回存。
func (m *Manager) ensureOAuthToken(a *store.Account) (string, error) {
	if time.Now().Before(a.OAuthExpiry.Add(-1 * time.Minute)) {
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
func (m *Manager) withClient(a *store.Account, fn func(c *imapclient.Client) error) error {
	e := m.getEntry(a.ID)
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.c == nil {
		cred, err := m.credential(a)
		if err != nil {
			return err
		}
		if err := e.connect(a, cred); err != nil {
			return err
		}
	}
	if err := fn(e.c); err != nil {
		// 连接可能已中断：关闭、重连、重试一次
		if e.c != nil {
			e.c.Close()
		}
		e.c = nil
		cred, credErr := m.credential(a)
		if credErr != nil {
			return credErr
		}
		if err := e.connect(a, cred); err != nil {
			return err
		}
		return fn(e.c)
	}
	return nil
}

// connect 建立 IMAP 连接并完成登录。
func (e *connEntry) connect(a *store.Account, password string) error {
	opts := &imapclient.Options{
		Dialer:      &net.Dialer{Timeout: 20 * time.Second},
		WordDecoder: &mime.WordDecoder{CharsetReader: charset.Reader},
	}
	addr := net.JoinHostPort(a.IMAPHost, strconv.Itoa(a.IMAPPort))

	var (
		c   *imapclient.Client
		err error
	)
	switch preset.Security(a.IMAPSecurity) {
	case preset.SecuritySSL:
		c, err = imapclient.DialTLS(addr, opts)
	case preset.SecurityStartTLS:
		c, err = imapclient.DialStartTLS(addr, opts)
	default:
		c, err = imapclient.DialInsecure(addr, opts)
	}
	if err != nil {
		return fmt.Errorf("连接邮件服务器失败（%s）：%w", addr, err)
	}

	username := a.Username
	if username == "" {
		username = a.Email
	}

	if a.AuthMethod == "oauth2" {
		// password 参数在 OAuth2 下承载 access token
		if err := c.Authenticate(&xoauth2.Xoauth2Client{Username: username, Token: password}); err != nil {
			c.Close()
			return fmt.Errorf("OAuth2 登录失败：%w", err)
		}
	} else {
		if err := c.Login(username, password).Wait(); err != nil {
			c.Close()
			return fmt.Errorf("登录失败，请检查邮箱地址与授权码/密码：%w", err)
		}
	}
	e.c = c
	return nil
}

// TestConnection 测试账号的 IMAP 连接参数是否可用（用于添加账号时校验）。
func (m *Manager) TestConnection(a *store.Account) error {
	cred, err := m.credential(a)
	if err != nil {
		return err
	}
	e := &connEntry{}
	if err := e.connect(a, cred); err != nil {
		return err
	}
	defer e.c.Close()
	return e.c.Logout().Wait()
}

// CloseAll 关闭全部持久连接。
func (m *Manager) CloseAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.entries {
		e.mu.Lock()
		if e.c != nil {
			e.c.Close()
			e.c = nil
		}
		e.mu.Unlock()
	}
}

// ---------------- Sync ----------------

const (
	fullFetchCount = 60  // 首次同步取全文的邮件数
	metaFetchCount = 300 // 首次同步取元数据的邮件总数
	maxSyncFolders  = 40
)

// FullMetaLimit 为"可完整缓存元数据"的文件夹邮件数上限：
// 不超过该值的文件夹会拉取全部邮件元数据，列表条数与服务器总数一致。
const FullMetaLimit = metaFetchCount

// SyncResult 汇总一次同步的结果。
type SyncResult struct {
	Fetched int
	Errors  []string
}

// SyncAccount 同步账号：刷新文件夹列表、各文件夹邮件与未读数。
func (m *Manager) SyncAccount(a *store.Account) (*SyncResult, error) {
	res := &SyncResult{}
	err := m.withClient(a, func(c *imapclient.Client) error {
		mailboxes, err := c.List("", "*", nil).Collect()
		if err != nil {
			return fmt.Errorf("获取文件夹列表失败：%w", err)
		}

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

		count := 0
		for _, mb := range mailboxes {
			if hasAttr(mb.Attrs, imap.MailboxAttrNoSelect) {
				continue
			}
			count++
			if count > maxSyncFolders {
				break
			}
			if err := m.syncFolder(c, a, mb.Mailbox, res); err != nil {
				res.Errors = append(res.Errors, decodeUTF7(mb.Mailbox)+": "+err.Error())
			}
		}
		return nil
	})
	return res, err
}

func (m *Manager) syncFolder(c *imapclient.Client, a *store.Account, rawName string, res *SyncResult) error {
	if _, err := c.Select(rawName, nil).Wait(); err != nil {
		return err
	}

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

	if st.UIDNext <= 1 {
		return m.store.UpdateFolderStatus(f)
	}
	highest := uint32(st.UIDNext - 1)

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
		msgs, err := m.fetchFull(c, a, rawName, fullStart, highest)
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

		// 常规增量同步：对收件箱的未读新邮件触发提醒事件。
		if incremental && strings.EqualFold(rawName, "INBOX") {
			for _, msg := range msgs {
				if msg.Seen {
					continue
				}
				m.emitNewMail(a, rawName, msg)
			}
		}
	}

	// 小文件夹全量元数据补漏：只补本地缺失的邮件（不覆盖已有行，避免抹掉预览）。
	// 解决回收站等 UID 稀疏文件夹里旧邮件从未进入最近 UID 窗口、
	// 文件夹灰色总数与列表实际条数不一致的问题。
	if numMsg > 0 && numMsg <= metaFetchCount {
		if cached, cerr := m.store.CountMessages(a.ID, rawName); cerr == nil && int(numMsg) > cached {
			if all, ferr := m.fetchMeta(c, a, rawName, 1, highest); ferr == nil {
				uids := make([]uint32, 0, len(all))
				for _, mm := range all {
					uids = append(uids, mm.UID)
				}
				if existing, eerr := m.store.ExistingUIDs(a.ID, rawName, uids); eerr == nil {
					missing := make([]*store.Message, 0, len(all))
					for _, mm := range all {
						if !existing[mm.UID] {
							missing = append(missing, mm)
						}
					}
					if len(missing) > 0 {
						trashFixed += m.normalizeTrashSeen(c, a.ID, rawName, missing, isTrash)
						if err := m.store.UpsertMessages(missing); err != nil {
							return err
						}
						if err := m.store.CollectAuto(a.UserID, contactsFromMessages(missing, isSent)); err != nil {
							res.Errors = append(res.Errors, rawName+": 联系人采集失败")
						}
						res.Fetched += len(missing)
					}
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
	err := m.withClient(a, func(c *imapclient.Client) error {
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

	var data []byte
	err = m.withClient(a, func(c *imapclient.Client) error {
		if _, err := c.Select(mailboxName, nil).Wait(); err != nil {
			return err
		}
		item := &imap.FetchItemBodySection{Part: parts, Peek: true}
		bufs, err := c.Fetch(imap.UIDSetNum(imap.UID(uid)),
			&imap.FetchOptions{UID: true, BodySection: []*imap.FetchItemBodySection{item}}).Collect()
		if err != nil {
			return err
		}
		if len(bufs) == 0 {
			return errors.New("附件所在邮件不存在")
		}
		data = bufs[0].FindBodySection(item)
		return nil
	})
	if err != nil {
		return "", "", nil, err
	}
	if data == nil {
		return "", "", nil, errors.New("附件内容为空或无法获取")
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

	err := m.withClient(a, func(c *imapclient.Client) error {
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
	err := m.withClient(a, func(c *imapclient.Client) error {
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
	err := m.withClient(a, func(c *imapclient.Client) error {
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

		// 移动完成后，在目标文件夹为原本已读的邮件补设 \Seen。
		// COPYUID 响应里源/目标 UID 列表按相同顺序一一对应。
		if srcFlat && md != nil {
			if dstSet, ok := md.DestUIDs.(imap.UIDSet); ok {
				if dstUIDs, dstFlat := dstSet.Nums(); dstFlat && len(dstUIDs) == len(srcUIDs) {
					mark := imap.UIDSet{}
					for i, su := range srcUIDs {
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
	return m.store.DeleteMessages(a.ID, mailboxName, uids)
}

// DeleteMessages 删除邮件：非垃圾箱/回收站中的邮件移动到回收站；
// 在回收站/垃圾邮件中则彻底删除。
func (m *Manager) DeleteMessages(a *store.Account, mailboxName string, uids []uint32) error {
	trash := m.findSpecial(a, imap.MailboxAttrTrash)

	if trash != "" && mailboxName != trash && !m.folderHasAttr(a, mailboxName, imap.MailboxAttrJunk) {
		return m.MoveMessages(a, mailboxName, uids, trash)
	}

	err := m.withClient(a, func(c *imapclient.Client) error {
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
	return m.withClient(a, func(c *imapclient.Client) error {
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
