package mailbox

import (
	"strings"

	"github.com/emersion/go-imap/v2"
)

// Specials 保存账号的特殊用途文件夹（原始 IMAP 名称）。
type Specials struct {
	Inbox  string
	Sent   string
	Drafts string
	Trash  string
	Junk   string
}

// 特殊文件夹的名称回退（属性缺失时按显示名匹配，覆盖中英文）。
var nameFallbacks = map[string][]string{
	"sent": {
		"sent", "sent mail", "sent messages", "sent items",
		"已发送", "发送邮件", "已发邮件", "发送的邮件",
	},
	"drafts": {
		"drafts", "draft",
		"草稿箱", "草稿", "草稿夹",
	},
	"trash": {
		"trash", "deleted", "deleted items", "deleted messages", "bin",
		"已删除", "已删除邮件", "删除的邮件", "废件箱", "回收站",
	},
	"junk": {
		"junk", "junk e-mail", "junk email", "spam", "bulk mail",
		"垃圾邮件", "垃圾信箱", "垃圾箱",
	},
}

// resolveSpecials 从 LIST 结果中识别特殊文件夹。
func resolveSpecials(mailboxes []*imap.ListData) *Specials {
	s := &Specials{Inbox: "INBOX"}

	// 第一轮：依据 SPECIAL-USE 属性
	for _, mb := range mailboxes {
		if hasAttr(mb.Attrs, imap.MailboxAttrSent) {
			s.Sent = mb.Mailbox
		} else if hasAttr(mb.Attrs, imap.MailboxAttrDrafts) {
			s.Drafts = mb.Mailbox
		} else if hasAttr(mb.Attrs, imap.MailboxAttrTrash) {
			s.Trash = mb.Mailbox
		} else if hasAttr(mb.Attrs, imap.MailboxAttrJunk) {
			s.Junk = mb.Mailbox
		}
	}

	// 第二轮：依据显示名回退
	matched := map[string]bool{}
	mark := func(kind, raw string) {
		switch kind {
		case "sent":
			if s.Sent == "" {
				s.Sent = raw
			}
		case "drafts":
			if s.Drafts == "" {
				s.Drafts = raw
			}
		case "trash":
			if s.Trash == "" {
				s.Trash = raw
			}
		case "junk":
			if s.Junk == "" {
				s.Junk = raw
			}
		}
		matched[raw] = true
	}

	for _, mb := range mailboxes {
		if mb.Mailbox == "INBOX" || hasAttr(mb.Attrs, imap.MailboxAttrNoSelect) {
			continue
		}
		display := strings.ToLower(decodeUTF7(mb.Mailbox))
		for kind, names := range nameFallbacks {
			for _, n := range names {
				if display == strings.ToLower(n) {
					mark(kind, mb.Mailbox)
					break
				}
			}
		}
	}

	return s
}

func hasAttr(attrs []imap.MailboxAttr, want imap.MailboxAttr) bool {
	for _, a := range attrs {
		if strings.EqualFold(string(a), string(want)) {
			return true
		}
	}
	return false
}

// IsJunkFolder 判断文件夹是否为垃圾邮件文件夹：
// 优先匹配 IMAP SPECIAL-USE 属性 \Junk，属性缺失时按解码后的文件夹名回退匹配（覆盖中英文）。
func IsJunkFolder(rawName, attrs string) bool {
	for _, attr := range strings.Fields(attrs) {
		if strings.EqualFold(attr, string(imap.MailboxAttrJunk)) {
			return true
		}
	}
	display := strings.ToLower(strings.TrimSpace(decodeUTF7(rawName)))
	if display == "" {
		return false
	}
	for _, n := range nameFallbacks["junk"] {
		if display == strings.ToLower(n) {
			return true
		}
	}
	return false
}
