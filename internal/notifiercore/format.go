// 托盘菜单展示、悬浮提示与系统通知文案的跨平台公共规则。
package notifiercore

import (
	"fmt"
	"strings"
)

// MaxMenuAccounts 是托盘菜单直接平铺显示的邮箱数量上限。
// 超过此数量时仅展开有未读的邮箱（最多同样展示此数量），其余折叠为汇总行，
// 避免邮箱过多时菜单撑出屏幕导致底部操作项无法点击。
const MaxMenuAccounts = 8

// AccountMenuEntry 描述菜单邮箱区块中的一行（与具体 UI 框架解耦）。
type AccountMenuEntry struct {
	AccountID int64 // 非 0 时点击可直达对应账号
	Text      string
	Info      bool // 纯信息行（次要色、不可点击）
	Clickable bool // 点击后打开邮件网页
}

// BuildAccountMenuEntries 生成菜单中的邮箱未读区块。
// 账号数不超过 MaxMenuAccounts 时全部平铺；超过时仅展开有未读的邮箱
// （最多展示 MaxMenuAccounts 个），其余折叠为汇总行。
func BuildAccountMenuEntries(accounts []AccountUnread) []AccountMenuEntry {
	if len(accounts) == 0 {
		return []AccountMenuEntry{{Text: "（暂无邮箱账号）", Info: true}}
	}
	if len(accounts) <= MaxMenuAccounts {
		items := make([]AccountMenuEntry, 0, len(accounts))
		for _, s := range accounts {
			name := OrFallback(s.Remark, s.Email)
			text := fmt.Sprintf("%s：无未读", name)
			if s.Unread > 0 {
				text = fmt.Sprintf("%s：%d 封未读", name, s.Unread)
			}
			items = append(items, AccountMenuEntry{AccountID: s.AccountID, Text: text, Clickable: true})
		}
		return items
	}

	var unread []AccountUnread
	for _, s := range accounts {
		if s.Unread > 0 {
			unread = append(unread, s)
		}
	}
	if len(unread) == 0 {
		return []AccountMenuEntry{{Text: fmt.Sprintf("全部 %d 个邮箱均无未读", len(accounts)), Info: true}}
	}

	limit := len(unread)
	if limit > MaxMenuAccounts {
		limit = MaxMenuAccounts
	}
	items := make([]AccountMenuEntry, 0, limit+1)
	for _, s := range unread[:limit] {
		name := OrFallback(s.Remark, s.Email)
		items = append(items, AccountMenuEntry{
			AccountID: s.AccountID,
			Text:      fmt.Sprintf("%s：%d 封未读", name, s.Unread),
			Clickable: true,
		})
	}

	if moreUnread := len(unread) - limit; moreUnread > 0 {
		items = append(items, AccountMenuEntry{
			Text:      fmt.Sprintf("另有 %d 个未读，共 %d 个邮箱…", moreUnread, len(accounts)),
			Clickable: true,
		})
	} else if noUnread := len(accounts) - len(unread); noUnread > 0 {
		items = append(items, AccountMenuEntry{
			Text: fmt.Sprintf("其余 %d 个邮箱无未读", noUnread),
			Info: true,
		})
	}
	return items
}

// TotalUnread 汇总全部邮箱的未读总数。
func TotalUnread(accounts []AccountUnread) int {
	total := 0
	for _, s := range accounts {
		total += s.Unread
	}
	return total
}

// FormatToolTip 组合托盘悬浮提示：版本 + 连接状态 + 未读总数。
func FormatToolTip(ver, statusText string, unreadTotal int) string {
	t := "万脉邮件提醒 " + ver + " · " + statusText
	if unreadTotal > 0 {
		t += fmt.Sprintf(" · %d 封未读", unreadTotal)
	}
	return t
}

// FormatNotification 将新邮件事件格式化为系统通知的标题与正文。
func FormatNotification(m MailMessage) (title, body string) {
	body = m.Subject
	if body == "" {
		body = "（无主题）"
	}
	title = "新邮件"
	if m.AccountEmail != "" {
		title += " → " + m.AccountEmail
	}
	title += "：" + OrFallback(m.From, m.FromAddr)
	return title, body
}

// FormatBatchNotification 将短时间内收到的多封新邮件合并为一条通知文案。
func FormatBatchNotification(msgs []MailMessage) (title, body string) {
	if len(msgs) == 0 {
		return "新邮件提醒", ""
	}
	if len(msgs) == 1 {
		return FormatNotification(msgs[0])
	}
	seen := map[string]bool{}
	var senders []string
	for _, m := range msgs {
		s := OrFallback(m.From, m.FromAddr)
		if s != "" && !seen[s] {
			seen[s] = true
			senders = append(senders, s)
			if len(senders) >= 3 {
				break
			}
		}
	}
	title = fmt.Sprintf("收到 %d 封新邮件", len(msgs))
	if len(senders) > 0 {
		body = "来自 " + strings.Join(senders, "、")
		if len(msgs) > len(senders) {
			body += " 等"
		}
	} else {
		body = "点击查看收件箱"
	}
	return title, body
}

// OrFallback 返回非空白的 v，否则返回 fallback。
func OrFallback(v, fallback string) string {
	if strings.TrimSpace(v) != "" {
		return v
	}
	return fallback
}
