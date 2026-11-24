// Package push 把新邮件通知投递到第三方微信推送渠道。
// 三个渠道（PushPlus / Server酱 / WxPusher）对外暴露统一接口，
// 各自的请求格式与返回错误码差异在本包内归一化为 Result。
package push

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"varmail/internal/store"
)

// 渠道端点（常量便于排查与未来替换）。
const (
	endpointPushPlus = "https://www.pushplus.plus/send"
	endpointWxPusher = "https://wxpusher.zjiebox.com/api/send/message"
)

// httpTimeout 限制单次渠道请求时长，避免渠道慢响应拖住聚合发送协程。
const httpTimeout = 10 * time.Second

// maxDetailMails 聚合通知正文中最多列出的邮件条数，其余折叠为「等 N 封」。
const maxDetailMails = 10

// Config 是一次发送所需的渠道配置（token 已由上层解密为明文）。
type Config struct {
	Channel string // store.PushChannel*
	Token   string // PushPlus token / Server酱 SendKey / WxPusher AppToken
	Target  string // WxPusher UID（UID_ 开头，多个以逗号/空白分隔）
}

// Mail 是通知中的一封邮件摘要。
type Mail struct {
	AccountEmail string // 收件邮箱（多账号区分）
	From         string // 发件人显示名（已回退为地址）
	Subject      string
}

// Result 是渠道返回的归一化结果。
type Result struct {
	OK      bool
	Code    int
	Message string
}

var httpClient = &http.Client{Timeout: httpTimeout}

// Validate 校验渠道凭证格式；启用推送与发送测试前调用。
func Validate(cfg Config) error {
	token := strings.TrimSpace(cfg.Token)
	switch cfg.Channel {
	case store.PushChannelPushPlus:
		if len(token) < 8 {
			return errors.New("请填写有效的 PushPlus Token")
		}
	case store.PushChannelServerChan:
		if !serverChanEndpoint(token, nil) {
			return errors.New("SendKey 格式无效：应以 SCT 开头；sctp 开头的新版密钥形如 sctp123456t…")
		}
	case store.PushChannelWxPusher:
		if !strings.HasPrefix(token, "AT_") {
			return errors.New("WxPusher AppToken 应以 AT_ 开头")
		}
		if len(splitUIDs(cfg.Target)) == 0 {
			return errors.New("请填写 WxPusher 接收人 UID（UID_ 开头）")
		}
	default:
		return errors.New("请选择推送渠道")
	}
	return nil
}

// NotifyMails 发送新邮件通知；mails 已按时间顺序聚合，调用方保证非空。
func NotifyMails(ctx context.Context, cfg Config, mails []Mail, showDetail bool) Result {
	title, htmlBody, mdBody := buildMessages(mails, showDetail)
	return dispatch(ctx, cfg, title, htmlBody, mdBody)
}

// SendTest 发送一条测试通知（保存配置前联调用）。
func SendTest(ctx context.Context, cfg Config) Result {
	title := "万脉邮箱测试通知"
	htmlBody := "<p>如果你在微信中收到这条消息，说明万脉邮箱的手机提醒已经配置成功。</p>"
	mdBody := "如果你在微信中收到这条消息，说明万脉邮箱的手机提醒已经配置成功。"
	return dispatch(ctx, cfg, title, htmlBody, mdBody)
}

// ---------------- 内容构造 ----------------

func buildMessages(mails []Mail, showDetail bool) (title, htmlBody, mdBody string) {
	count := len(mails)
	if count == 1 {
		if showDetail {
			title = "新邮件｜" + truncRunes(mails[0].From, 24)
		} else {
			title = "万脉邮箱：你有一封新邮件"
		}
	} else {
		title = fmt.Sprintf("万脉邮箱：收到 %d 封新邮件", count)
	}

	if !showDetail {
		who := "一封"
		if count > 1 {
			who = fmt.Sprintf("%d 封", count)
		}
		htmlBody = fmt.Sprintf("<p>万脉邮箱收到%s新邮件，打开邮箱查看详情。</p>", who)
		mdBody = fmt.Sprintf("万脉邮箱收到%s新邮件，打开邮箱查看详情。", who)
		return
	}

	var hb, mb strings.Builder
	fmt.Fprintf(&hb, "<p>万脉邮箱收到 <b>%d</b> 封新邮件：</p><ul>", count)
	fmt.Fprintf(&mb, "万脉邮箱收到 **%d** 封新邮件：\n\n", count)
	for i, m := range mails {
		if i >= maxDetailMails {
			break
		}
		subject := m.Subject
		if strings.TrimSpace(subject) == "" {
			subject = "（无主题）"
		}
		from := truncRunes(m.From, 60)
		subject = truncRunes(subject, 120)
		account := ""
		if m.AccountEmail != "" {
			account = " <span style=\"color:#999\">(" + html.EscapeString(m.AccountEmail) + ")</span>"
			mb.WriteString(fmt.Sprintf("- **%s**（%s）：%s\n",
				escapeMD(m.From), m.AccountEmail, escapeMD(subject)))
		} else {
			mb.WriteString(fmt.Sprintf("- **%s**：%s\n", escapeMD(m.From), escapeMD(subject)))
		}
		fmt.Fprintf(&hb, "<li><b>%s</b>%s<br>%s</li>",
			html.EscapeString(from), account, html.EscapeString(subject))
	}
	hb.WriteString("</ul>")
	if count > maxDetailMails {
		fmt.Fprintf(&hb, "<p style=\"color:#999\">…其余 %d 封请打开邮箱查看。</p>", count-maxDetailMails)
		fmt.Fprintf(&mb, "\n…其余 %d 封请打开邮箱查看。\n", count-maxDetailMails)
	}
	return title, hb.String(), mb.String()
}

// escapeMD 极简 Markdown 转义，避免发件人/主题中的特殊符号破坏排版。
func escapeMD(s string) string {
	r := strings.NewReplacer("*", "\\*", "_", "\\_", "`", "\\`", "[", "\\[")
	return r.Replace(s)
}

func truncRunes(s string, n int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// ---------------- 渠道分发 ----------------

func dispatch(ctx context.Context, cfg Config, title, htmlBody, mdBody string) Result {
	cfg.Token = strings.TrimSpace(cfg.Token)
	if err := Validate(cfg); err != nil {
		return Result{OK: false, Message: err.Error()}
	}

	switch cfg.Channel {
	case store.PushChannelPushPlus:
		return postJSON(ctx, endpointPushPlus, map[string]any{
			"token": cfg.Token, "title": title, "content": htmlBody, "template": "html",
		}, 200)
	case store.PushChannelServerChan:
		var endpoint string
		serverChanEndpoint(cfg.Token, &endpoint)
		return postJSON(ctx, endpoint, map[string]any{
			"title": strings.ReplaceAll(title, "\n", " "), "desp": mdBody,
		}, 0)
	case store.PushChannelWxPusher:
		return postJSON(ctx, endpointWxPusher, map[string]any{
			"appToken":    cfg.Token,
			"content":     htmlBody,
			"summary":     truncRunes(title, 50),
			"contentType": 2, // HTML
			"uids":        splitUIDs(cfg.Target),
		}, 1000)
	}
	return Result{OK: false, Message: "不支持的推送渠道"}
}

// serverChanEndpoint 依据 SendKey 前缀解析端点：
// sctp 开头的新版密钥端点为 https://{数字uid}.push.ft07.com/send/{key}.send，
// 其余（SCT 开头）走 https://sctapi.ftqq.com/{key}.send。
func serverChanEndpoint(key string, out *string) bool {
	key = strings.TrimSpace(key)
	if strings.HasPrefix(strings.ToLower(key), "sctp") {
		m := sctpKeyRe.FindStringSubmatch(key)
		if m == nil {
			return false
		}
		if out != nil {
			*out = fmt.Sprintf("https://%s.push.ft07.com/send/%s.send", m[1], key)
		}
		return true
	}
	if !strings.HasPrefix(strings.ToUpper(key), "SCT") {
		return false
	}
	if out != nil {
		*out = "https://sctapi.ftqq.com/" + key + ".send"
	}
	return true
}

var sctpKeyRe = regexp.MustCompile(`(?i)^sctp(\d+)t`)

// splitUIDs 从配置文本中解析 WxPusher UID（支持逗号/分号/空白/换行分隔）。
func splitUIDs(s string) []string {
	fields := strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == ';' || r == '，' || r == '；' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
	var out []string
	for _, f := range fields {
		f = strings.TrimSpace(f)
		if strings.HasPrefix(f, "UID_") {
			out = append(out, f)
		}
	}
	return out
}

// ---------------- HTTP ----------------

type channelResp struct {
	Code    int    `json:"code"`
	Msg     string `json:"msg"`
	Message string `json:"message"`
}

// postJSON 向渠道端点发送 JSON，成功判定为 HTTP 2xx 且业务 code == wantCode。
func postJSON(ctx context.Context, endpoint string, payload any, wantCode int) Result {
	body, err := json.Marshal(payload)
	if err != nil {
		return Result{Message: "构造请求失败：" + err.Error()}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return Result{Message: "请求地址无效：" + err.Error()}
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	resp, err := httpClient.Do(req)
	if err != nil {
		return Result{Message: "无法连接推送服务：" + err.Error()}
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Result{Message: fmt.Sprintf("推送服务返回 HTTP %d：%s", resp.StatusCode, truncRunes(string(raw), 200))}
	}

	var cr channelResp
	_ = json.Unmarshal(raw, &cr)
	cr.Msg = strings.TrimSpace(cr.Msg)
	cr.Message = strings.TrimSpace(cr.Message)
	if cr.Code != wantCode {
		msg := cr.Msg
		if msg == "" {
			msg = cr.Message
		}
		if msg == "" {
			msg = fmt.Sprintf("渠道返回异常码 %d", cr.Code)
		}
		return Result{OK: false, Code: cr.Code, Message: msg}
	}
	return Result{OK: true, Code: cr.Code}
}
