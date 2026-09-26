// Package preset 内置主流邮箱服务商的 IMAP/SMTP 服务器参数，
// 用户输入邮箱地址后自动填充，同时提供特殊文件夹的中英文名称回退识别。
package preset

import "strings"

// Security 表示连接加密方式。
type Security string

const (
	SecuritySSL      Security = "ssl"      // 隐式 TLS（993/465）
	SecurityStartTLS Security = "starttls" // 显式 STARTTLS（587/143）
	SecurityNone     Security = "none"     // 不加密（25/143）
)

// Preset 描述一个邮箱服务商的连接参数。
type Preset struct {
	Name         string   `json:"name"`
	Domains      []string `json:"domains"`
	IMAPHost     string   `json:"imapHost"`
	IMAPPort     int      `json:"imapPort"`
	IMAPSecurity Security `json:"imapSecurity"`
	SMTPHost     string   `json:"smtpHost"`
	SMTPPort     int      `json:"smtpPort"`
	SMTPSecurity Security `json:"smtpSecurity"`
	// AutoSaveSent 表示服务商通过 SMTP 发信后会自动存入"已发送"，
	// 客户端无需再 IMAP APPEND，避免重复。
	AutoSaveSent bool `json:"autoSaveSent"`
	// CardDAVHosts 是通讯录同步服务器（按顺序尝试，第一个成功即用）。
	CardDAVHosts []string `json:"-"`
}

var presets = []Preset{
	{
		Name: "网易 163 邮箱", Domains: []string{"163.com", "163.net"},
		IMAPHost: "imap.163.com", IMAPPort: 993, IMAPSecurity: SecuritySSL,
		SMTPHost: "smtp.163.com", SMTPPort: 465, SMTPSecurity: SecuritySSL,
		CardDAVHosts: []string{"https://contacts.163.com"},
	},
	{
		Name: "网易 126 邮箱", Domains: []string{"126.com"},
		IMAPHost: "imap.126.com", IMAPPort: 993, IMAPSecurity: SecuritySSL,
		SMTPHost: "smtp.126.com", SMTPPort: 465, SMTPSecurity: SecuritySSL,
		CardDAVHosts: []string{"https://contacts.126.com", "https://contacts.163.com"},
	},
	{
		Name: "网易 Yeah 邮箱", Domains: []string{"yeah.net"},
		IMAPHost: "imap.yeah.net", IMAPPort: 993, IMAPSecurity: SecuritySSL,
		SMTPHost: "smtp.yeah.net", SMTPPort: 465, SMTPSecurity: SecuritySSL,
		CardDAVHosts: []string{"https://contacts.yeah.net", "https://contacts.163.com"},
	},
	{
		Name: "QQ 邮箱", Domains: []string{"qq.com", "foxmail.com"},
		IMAPHost: "imap.qq.com", IMAPPort: 993, IMAPSecurity: SecuritySSL,
		SMTPHost: "smtp.qq.com", SMTPPort: 465, SMTPSecurity: SecuritySSL,
		CardDAVHosts: []string{"https://contacts.qq.com", "https://carddav.qq.com"},
	},
	{
		Name: "Gmail", Domains: []string{"gmail.com", "googlemail.com"},
		IMAPHost: "imap.gmail.com", IMAPPort: 993, IMAPSecurity: SecuritySSL,
		SMTPHost: "smtp.gmail.com", SMTPPort: 465, SMTPSecurity: SecuritySSL,
		AutoSaveSent: true,
	},
	{
		Name: "Outlook", Domains: []string{"outlook.com", "hotmail.com", "live.com", "msn.com", "hotmail.co.uk"},
		IMAPHost: "outlook.office365.com", IMAPPort: 993, IMAPSecurity: SecuritySSL,
		SMTPHost: "smtp.office365.com", SMTPPort: 587, SMTPSecurity: SecurityStartTLS,
		AutoSaveSent: true,
	},
	{
		Name: "Yahoo 邮箱", Domains: []string{"yahoo.com", "yahoo.co.jp", "yahoo.co.uk"},
		IMAPHost: "imap.mail.yahoo.com", IMAPPort: 993, IMAPSecurity: SecuritySSL,
		SMTPHost: "smtp.mail.yahoo.com", SMTPPort: 465, SMTPSecurity: SecuritySSL,
		AutoSaveSent: true,
		CardDAVHosts: []string{"https://carddav.address.yahoo.com"},
	},
	{
		Name: "iCloud 邮箱", Domains: []string{"icloud.com", "me.com", "mac.com"},
		IMAPHost: "imap.mail.me.com", IMAPPort: 993, IMAPSecurity: SecuritySSL,
		SMTPHost: "smtp.mail.me.com", SMTPPort: 587, SMTPSecurity: SecurityStartTLS,
		AutoSaveSent: true,
		CardDAVHosts: []string{"https://contacts.icloud.com"},
	},
	{
		Name: "新浪邮箱", Domains: []string{"sina.com", "sina.cn"},
		IMAPHost: "imap.sina.com", IMAPPort: 993, IMAPSecurity: SecuritySSL,
		SMTPHost: "smtp.sina.com", SMTPPort: 465, SMTPSecurity: SecuritySSL,
	},
	{
		Name: "搜狐邮箱", Domains: []string{"sohu.com"},
		IMAPHost: "imap.sohu.com", IMAPPort: 993, IMAPSecurity: SecuritySSL,
		SMTPHost: "smtp.sohu.com", SMTPPort: 465, SMTPSecurity: SecuritySSL,
	},
	{
		Name: "139 邮箱", Domains: []string{"139.com"},
		IMAPHost: "imap.139.com", IMAPPort: 993, IMAPSecurity: SecuritySSL,
		SMTPHost: "smtp.139.com", SMTPPort: 465, SMTPSecurity: SecuritySSL,
	},
	{
		Name: "阿里云邮箱", Domains: []string{"aliyun.com", "alibaba-inc.com"},
		IMAPHost: "imap.aliyun.com", IMAPPort: 993, IMAPSecurity: SecuritySSL,
		SMTPHost: "smtp.aliyun.com", SMTPPort: 465, SMTPSecurity: SecuritySSL,
	},
	{
		Name: "21CN 邮箱", Domains: []string{"21cn.com"},
		IMAPHost: "imap.21cn.com", IMAPPort: 993, IMAPSecurity: SecuritySSL,
		SMTPHost: "smtp.21cn.com", SMTPPort: 465, SMTPSecurity: SecuritySSL,
	},
	{
		Name: "TOM 邮箱", Domains: []string{"tom.com"},
		IMAPHost: "imap.tom.com", IMAPPort: 993, IMAPSecurity: SecuritySSL,
		SMTPHost: "smtp.tom.com", SMTPPort: 465, SMTPSecurity: SecuritySSL,
	},
	{
		Name: "Yandex 邮箱", Domains: []string{"yandex.com", "yandex.ru"},
		IMAPHost: "imap.yandex.com", IMAPPort: 993, IMAPSecurity: SecuritySSL,
		SMTPHost: "smtp.yandex.com", SMTPPort: 465, SMTPSecurity: SecuritySSL,
		AutoSaveSent: true,
		CardDAVHosts: []string{"https://carddav.yandex.com"},
	},
	{
		Name: "GMX 邮箱", Domains: []string{"gmx.com", "gmx.net", "gmx.de"},
		IMAPHost: "imap.gmx.com", IMAPPort: 993, IMAPSecurity: SecuritySSL,
		SMTPHost: "mail.gmx.com", SMTPPort: 587, SMTPSecurity: SecurityStartTLS,
	},
	{
		Name: "Web.de", Domains: []string{"web.de"},
		IMAPHost: "imap.web.de", IMAPPort: 993, IMAPSecurity: SecuritySSL,
		SMTPHost: "smtp.web.de", SMTPPort: 587, SMTPSecurity: SecurityStartTLS,
	},
}

// Detect 根据邮箱地址返回服务商预设；未知域名返回基于域名的通用默认值。
func Detect(emailAddr string) Preset {
	domain := domainOf(emailAddr)
	for _, p := range presets {
		for _, d := range p.Domains {
			if strings.EqualFold(d, domain) {
				return p
			}
		}
	}
	return Preset{
		Name:         "自定义邮箱",
		Domains:      []string{domain},
		IMAPHost:     "imap." + domain,
		IMAPPort:     993,
		IMAPSecurity: SecuritySSL,
		SMTPHost:     "smtp." + domain,
		SMTPPort:     465,
		SMTPSecurity: SecuritySSL,
	}
}

// List 返回全部内置预设（供前端展示服务商列表）。
func List() []Preset {
	return presets
}

func domainOf(emailAddr string) string {
	emailAddr = strings.TrimSpace(emailAddr)
	at := strings.LastIndex(emailAddr, "@")
	if at < 0 || at == len(emailAddr)-1 {
		return ""
	}
	return strings.ToLower(emailAddr[at+1:])
}
