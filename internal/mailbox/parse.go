package mailbox

import (
	"bytes"
	"fmt"
	"html"
	"io"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/emersion/go-message"
	"github.com/emersion/go-message/charset"
	"github.com/emersion/go-message/mail"
	"varmail/internal/store"
)

// ParseMessage 解析一封 RFC822 原始邮件，提取正文、附件等信息。
func ParseMessage(raw []byte, accountID int64, mailboxName string, uid uint32) (m *store.Message, err error) {
	// 单封异常邮件的解析 panic 不应击垮整个服务
	defer func() {
		if r := recover(); r != nil {
			m = nil
			err = fmt.Errorf("解析邮件失败(uid=%d): %v", uid, r)
		}
	}()

	m = &store.Message{
		AccountID:   accountID,
		Mailbox:     mailboxName,
		UID:         uid,
		ToList:      []store.Address{},
		CcList:      []store.Address{},
		Attachments: []store.Attachment{},
		UpdatedAt:   time.Now(),
	}

	entity, err := message.Read(bytes.NewReader(raw))
	if err != nil && !message.IsUnknownCharset(err) {
		return nil, err
	}

	if entity != nil {
		h := mail.Header{Header: entity.Header}
		fillHeaderFields(m, &h)
		walkEntity(entity, nil, m)
	}

	if m.Date.IsZero() {
		m.Date = time.Now()
	}
	m.BodyLoaded = true
	m.Preview = makePreview(m.BodyText, m.BodyHTML)
	return m, nil
}

func fillHeaderFields(m *store.Message, h *mail.Header) {
	if subj, err := h.Subject(); err == nil {
		m.Subject = strings.TrimSpace(subj)
	}
	if d, err := h.Date(); err == nil && !d.IsZero() {
		m.Date = d
	}
	if mid, err := h.MessageID(); err == nil {
		m.MessageID = mid
	}
	if irt, err := h.MsgIDList("In-Reply-To"); err == nil && len(irt) > 0 {
		m.InReplyTo = irt[0]
	}
	if refs, err := h.MsgIDList("References"); err == nil && len(refs) > 0 {
		m.References = refs
	}
	m.ToList = readAddressHeader(h, "To")
	m.CcList = readAddressHeader(h, "Cc")
	if from := readAddressHeader(h, "From"); len(from) > 0 {
		m.FromName = from[0].Name
		m.FromAddr = from[0].Addr
	}
}

func readAddressHeader(h *mail.Header, key string) []store.Address {
	list, err := h.AddressList(key)
	if err != nil || len(list) == 0 {
		return []store.Address{}
	}
	out := make([]store.Address, 0, len(list))
	for _, a := range list {
		// net/mail.ParseAddressList 不解码 RFC 2047 encoded-word，
		// From/To/Cc 中的中文名会是 =?UTF-8?B?...?=，需手动解码。
		out = append(out, store.Address{Name: decodeWord(a.Name), Addr: a.Address})
	}
	return out
}

// walkEntity 递归遍历 MIME 树，path 为当前 IMAP 部分路径（根的叶子部分记为 1）。
func walkEntity(e *message.Entity, path []int, m *store.Message) {
	if mr := e.MultipartReader(); mr != nil {
		i := 0
		for {
			child, err := mr.NextPart()
			if err == io.EOF {
				return
			}
			i++
			if err != nil && !message.IsUnknownCharset(err) {
				continue
			}
			walkEntity(child, appendPath(path, i), m)
		}
	}

	partPath := path
	if len(partPath) == 0 {
		partPath = []int{1} // 单部分邮件
	}
	processLeaf(e, partPath, m)
}

func processLeaf(e *message.Entity, path []int, m *store.Message) {
	ct, params, _ := e.Header.ContentType()
	mediaType := strings.ToLower(strings.TrimSpace(ct))
	if mediaType == "" {
		mediaType = "application/octet-stream"
	}

	disp, dispParams, _ := e.Header.ContentDisposition()
	disp = strings.ToLower(disp)

	body, err := io.ReadAll(e.Body)
	if err != nil {
		return
	}

	// 嵌套的 message/rfc822（转发邮件）：记录附件并继续向内遍历
	if mediaType == "message/rfc822" {
		filename := firstNonEmpty(dispParams["filename"], params["name"], "forwarded message.eml")
		m.Attachments = append(m.Attachments, store.Attachment{
			Filename: filename, ContentType: "message/rfc822",
			Size: int64(len(body)), Part: pathString(path),
		})
		m.HasAttach = true
		if nested, nerr := message.Read(bytes.NewReader(body)); nerr == nil || message.IsUnknownCharset(nerr) {
			walkEntity(nested, path, m)
		}
		return
	}

	isAttachment := disp == "attachment"
	hasContentID := e.Header.Get("Content-Id") != ""

	switch {
	case mediaType == "text/plain" && !isAttachment:
		decoded := decodeBody(body, params["charset"])
		if len(m.BodyText) == 0 || len(decoded) > len(m.BodyText) {
			m.BodyText = string(decoded)
		}
	case mediaType == "text/html" && !isAttachment:
		decoded := decodeBody(body, params["charset"])
		if len(m.BodyHTML) == 0 || len(decoded) > len(m.BodyHTML) {
			m.BodyHTML = rewriteProxyImages(string(decoded))
		}
	default:
		filename := firstNonEmpty(dispParams["filename"], params["name"])
		if filename == "" && !isAttachment {
			// 无文件名的内联资源（如内嵌图片），仅在可下载列表中展示
			filename = "inline-" + pathString(path)
		}
		m.Attachments = append(m.Attachments, store.Attachment{
			Filename: filename, ContentType: mediaType,
			Size: int64(len(body)), Part: pathString(path),
		})
		if isAttachment || !hasContentID {
			m.HasAttach = true
		}
	}
}

func decodeBody(body []byte, charsetName string) []byte {
	cs := strings.ToLower(strings.TrimSpace(charsetName))
	if cs == "" || cs == "utf-8" || cs == "us-ascii" || cs == "ascii" || cs == "utf8" {
		return body
	}
	r, err := charset.Reader(cs, bytes.NewReader(body))
	if err != nil {
		return body
	}
	out, err := io.ReadAll(r)
	if err != nil {
		return body
	}
	return out
}

func appendPath(path []int, n int) []int {
	out := make([]int, 0, len(path)+1)
	out = append(out, path...)
	return append(out, n)
}

func pathString(path []int) string {
	parts := make([]string, 0, len(path))
	for _, p := range path {
		parts = append(parts, strconv.Itoa(p))
	}
	return strings.Join(parts, ".")
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// ---------------- preview / html helpers ----------------

var (
	imgSrcRe  = regexp.MustCompile(`(?i)(<img\b[^>]*?\bsrc\s*=\s*)(?:"([^"]*)"|'([^']*)'|([^\s>]+))`)
	tagRe     = regexp.MustCompile(`<[^>]*>`)
	spaceRe   = regexp.MustCompile(`\s+`)
	scriptRe  = regexp.MustCompile(`(?is)<script\b[^>]*>.*?</script>`)
	styleRe   = regexp.MustCompile(`(?is)<style\b[^>]*>.*?</style>`)
	brRe      = regexp.MustCompile(`(?i)<br\s*/?>`)
	blockEndRe = regexp.MustCompile(`(?i)</(p|div|tr|li|h\d)>`)
)

// rewriteProxyImages 把 HTML 中 <img src=http...> 重写为后端图片代理地址，
// 避免邮件客户端 IP/Referer 泄露，并统一在阅读区加载。
func rewriteProxyImages(s string) string {
	return imgSrcRe.ReplaceAllStringFunc(s, func(match string) string {
		sub := imgSrcRe.FindStringSubmatch(match)
		raw := firstNonEmpty(sub[2], sub[3], sub[4])
		raw = strings.TrimSpace(raw)
		if raw == "" || strings.HasPrefix(strings.ToLower(raw), "cid:") ||
			!strings.HasPrefix(strings.ToLower(raw), "http") {
			return match
		}
		return sub[1] + `"/api/proxy?u=` + url.QueryEscape(raw) + `"`
	})
}

func makePreview(text, htmlBody string) string {
	s := text
	if strings.TrimSpace(s) == "" {
		s = htmlToText(htmlBody)
	}
	s = strings.TrimSpace(spaceRe.ReplaceAllString(s, " "))
	runes := []rune(s)
	if len(runes) > 220 {
		return string(runes[:220])
	}
	return s
}

func htmlToText(s string) string {
	// 移除 script/style 内容（Go RE2 不支持反向引用，分两个正则处理）
	s = scriptRe.ReplaceAllString(s, "")
	s = styleRe.ReplaceAllString(s, "")
	s = brRe.ReplaceAllString(s, "\n")
	s = blockEndRe.ReplaceAllString(s, "\n")
	s = tagRe.ReplaceAllString(s, "")
	return html.UnescapeString(s)
}
