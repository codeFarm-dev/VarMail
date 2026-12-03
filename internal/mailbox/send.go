package mailbox

import (
	"bytes"
	"errors"
	"fmt"
	"mime"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
	gomail "github.com/emersion/go-message/mail"
	"github.com/emersion/go-sasl"
	"github.com/emersion/go-smtp"
	xoauth2 "varmail/internal/mailbox/sasl"
	"varmail/internal/preset"
	"varmail/internal/store"
)

// AttachmentInput 是待发送邮件的附件数据。
type AttachmentInput struct {
	Filename    string
	ContentType string
	Data        []byte
}

// SendParams 是一封待发送邮件的全部参数。
type SendParams struct {
	To          []string
	Cc          []string
	Bcc         []string
	Subject     string
	Text        string
	HTML        string
	InReplyTo   string
	References  []string
	Attachments []*AttachmentInput
}

// Send 通过 SMTP 发送邮件；服务商不自动保存已发送时，追加到"已发送"文件夹。
func (m *Manager) Send(a *store.Account, p *SendParams) error {
	toAddrs := parseInputAddresses(p.To)
	ccAddrs := parseInputAddresses(p.Cc)
	bccAddrs := parseInputAddresses(p.Bcc)

	if len(toAddrs)+len(ccAddrs)+len(bccAddrs) == 0 {
		return fmt.Errorf("请至少填写一个收件人")
	}

	raw, err := buildMIME(a, p, toAddrs, ccAddrs, bccAddrs)
	if err != nil {
		return err
	}

	cred, err := m.credential(a)
	if err != nil {
		return err
	}
	if err := m.deliver(a, cred, raw, toAddrs, ccAddrs, bccAddrs); err != nil {
		return err
	}

	// 保存到"已发送"（Gmail/Outlook 等会自动保存，跳过以免重复）
	if !preset.Detect(a.Email).AutoSaveSent {
		if sent := m.findSpecial(a, imap.MailboxAttrSent); sent != "" {
			if err := m.AppendMessage(a, sent, raw, true); err != nil {
				// 已发送保存失败不影响发信结果
				_ = err
			}
		}
	}
	return nil
}

// SaveDraft 将邮件以 \Draft 标记追加到"草稿箱"文件夹（不发送）。
func (m *Manager) SaveDraft(a *store.Account, p *SendParams) error {
	raw, err := buildMIME(a, p,
		parseInputAddresses(p.To), parseInputAddresses(p.Cc), parseInputAddresses(p.Bcc))
	if err != nil {
		return err
	}
	dest := m.findSpecial(a, imap.MailboxAttrDrafts)
	if dest == "" {
		return errors.New("未找到草稿箱文件夹")
	}
	return m.appendFlags(a, dest, raw, []imap.Flag{imap.FlagDraft})
}

func buildMIME(a *store.Account, p *SendParams, toAddrs, ccAddrs, bccAddrs []*gomail.Address) ([]byte, error) {
	var header gomail.Header
	header.SetAddressList("From", []*gomail.Address{{Name: a.DisplayName, Address: a.Email}})
	header.SetAddressList("To", toAddrs)
	header.SetAddressList("Cc", ccAddrs)
	if len(bccAddrs) > 0 {
		header.SetAddressList("Bcc", bccAddrs)
	}
	header.SetSubject(p.Subject)
	header.SetDate(time.Now())
	header.Set("MIME-Version", "1.0")
	header.Set("X-Mailer", "Varmail")

	domain := preset.Detect(a.Email).Domains
	host := "varmail.local"
	if len(domain) > 0 && domain[0] != "" {
		host = domain[0]
	}
	if err := header.GenerateMessageIDWithHostname(host); err != nil {
		return nil, err
	}
	if p.InReplyTo != "" {
		header.SetMsgIDList("In-Reply-To", []string{p.InReplyTo})
	}
	if len(p.References) > 0 {
		header.SetMsgIDList("References", p.References)
	}

	var buf bytes.Buffer
	mw, err := gomail.CreateWriter(&buf, header)
	if err != nil {
		return nil, err
	}

	iw, err := mw.CreateInline()
	if err != nil {
		return nil, err
	}

	var th gomail.InlineHeader
	th.SetContentType("text/plain", map[string]string{"charset": "utf-8"})
	wc, err := iw.CreatePart(th)
	if err != nil {
		return nil, err
	}
	if _, err := wc.Write([]byte(p.Text)); err != nil {
		return nil, err
	}
	if err := wc.Close(); err != nil {
		return nil, err
	}

	if strings.TrimSpace(p.HTML) != "" {
		var hh gomail.InlineHeader
		hh.SetContentType("text/html", map[string]string{"charset": "utf-8"})
		hw, err := iw.CreatePart(hh)
		if err != nil {
			return nil, err
		}
		if _, err := hw.Write([]byte(wrapHTML(p.HTML))); err != nil {
			return nil, err
		}
		if err := hw.Close(); err != nil {
			return nil, err
		}
	}

	if err := iw.Close(); err != nil {
		return nil, err
	}

	for _, att := range p.Attachments {
		ct := strings.TrimSpace(att.ContentType)
		if ct == "" {
			ct = "application/octet-stream"
		}
		filename := att.Filename
		if filename == "" {
			filename = "attachment"
		}
		encodedName := mime.QEncoding.Encode("utf-8", filename)

		var ah gomail.AttachmentHeader
		ah.SetContentType(ct, map[string]string{"name": encodedName})
		ah.Set("Content-Disposition",
			mime.FormatMediaType("attachment", map[string]string{"filename": encodedName}))

		aw, err := mw.CreateAttachment(ah)
		if err != nil {
			return nil, err
		}
		if _, err := aw.Write(att.Data); err != nil {
			return nil, err
		}
		if err := aw.Close(); err != nil {
			return nil, err
		}
	}

	if err := mw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (m *Manager) deliver(a *store.Account, cred string, raw []byte, groups ...[]*gomail.Address) error {
	addr := net.JoinHostPort(a.SMTPHost, strconv.Itoa(a.SMTPPort))

	var (
		c   *smtp.Client
		err error
	)
	switch preset.Security(a.SMTPSecurity) {
	case preset.SecuritySSL:
		c, err = smtp.DialTLS(addr, nil)
	case preset.SecurityStartTLS:
		c, err = smtp.DialStartTLS(addr, nil)
	default:
		c, err = smtp.Dial(addr)
	}
	if err != nil {
		return fmt.Errorf("连接 SMTP 服务器失败（%s）：%w", addr, err)
	}
	defer c.Close()

	username := a.Username
	if username == "" {
		username = a.Email
	}

	if a.AuthMethod == "oauth2" {
		token, err := m.ensureOAuthToken(a, false)
		if err != nil {
			return fmt.Errorf("OAuth2 令牌刷新失败：%w", err)
		}
		if err := c.Auth(&xoauth2.Xoauth2Client{Username: username, Token: token}); err != nil {
			return fmt.Errorf("SMTP OAuth2 认证失败：%w", err)
		}
	} else {
		if err := c.Auth(sasl.NewPlainClient("", username, cred)); err != nil {
			return fmt.Errorf("SMTP 认证失败：%w", err)
		}
	}

	rcptSet := map[string]bool{}
	for _, group := range groups {
		for _, r := range group {
			if r.Address != "" {
				rcptSet[strings.ToLower(r.Address)] = true
			}
		}
	}
	rcpts := make([]string, 0, len(rcptSet))
	for r := range rcptSet {
		rcpts = append(rcpts, r)
	}

	if err := c.SendMail(a.Email, rcpts, bytes.NewReader(raw)); err != nil {
		return fmt.Errorf("发送失败：%w", err)
	}
	_ = c.Quit()
	return nil
}

func parseInputAddresses(raw []string) []*gomail.Address {
	out := []*gomail.Address{}
	for _, s := range raw {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if addr, err := gomail.ParseAddress(s); err == nil {
			out = append(out, addr)
		}
	}
	return out
}

func wrapHTML(body string) string {
	trimmed := strings.ToLower(strings.TrimSpace(body))
	if strings.HasPrefix(trimmed, "<html") || strings.HasPrefix(trimmed, "<!doctype") {
		return body
	}
	return `<!DOCTYPE html>
<html><head><meta charset="utf-8"><style>body{margin:0;padding:0;}p{margin:0;}img{max-width:100%;height:auto;}</style></head>
<body style="margin:0;padding:0;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI','PingFang SC','Hiragino Sans GB','Microsoft YaHei','Helvetica Neue',Helvetica,Arial,sans-serif;font-size:14.5px;line-height:1.75;color:#1f2a36;word-break:break-word;">` + body + `</body></html>`
}
