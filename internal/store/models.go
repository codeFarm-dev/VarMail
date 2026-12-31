package store

import "time"

// User 是 Varmail 客户端账号（登录后可管理多个邮箱）。
type User struct {
	ID           int64     `json:"id"`
	Username     string    `json:"username"`
	DisplayName  string    `json:"displayName"`
	PasswordHash string    `json:"-"`
	CreatedAt    time.Time `json:"createdAt"`
}

// 首次收取历史邮件的范围枚举（accounts.sync_range）。
const (
	SyncRange1Week  = "1w"  // 最近一周
	SyncRange1Month = "1m"  // 最近一个月
	SyncRange3Month = "3m"  // 最近三个月
	SyncRangeAll    = "all" // 所有邮件
)

// RangeRank 返回范围枚举的相对大小（1w<1m<3m<all），未知值为 0。
func RangeRank(r string) int {
	switch r {
	case SyncRange1Week:
		return 1
	case SyncRange1Month:
		return 2
	case SyncRange3Month:
		return 3
	case SyncRangeAll:
		return 4
	}
	return 0
}

// Account 是用户名下添加的一个邮箱账号。
type Account struct {
	ID           int64  `json:"id"`
	UserID       int64  `json:"-"`
	DisplayName  string `json:"displayName"` // 发件人昵称：发邮件时 From 显示名
	Remark       string `json:"remark"`      // 邮箱备注名：仅本地界面显示，优先于邮箱地址
	Email        string `json:"email"`
	Username     string `json:"username"`
	IMAPHost     string `json:"imapHost"`
	IMAPPort     int    `json:"imapPort"`
	IMAPSecurity string `json:"imapSecurity"`
	SMTPHost     string `json:"smtpHost"`
	SMTPPort     int    `json:"smtpPort"`
	SMTPSecurity string `json:"smtpSecurity"`
	Signature    string `json:"signature"`
	// SyncRange 为添加账号时选择的首次收取历史邮件范围：1w | 1m | 3m | all。
	SyncRange string `json:"syncRange"`
	// MaxSyncedRange 为实际已成功收取到的最大历史范围（只增不减）。
	// 设置里扩大范围时据此判断是否需要重新收取（new <= max 则不再收取）。
	MaxSyncedRange string `json:"maxSyncedRange"`
	// Color 为主题色序号：0-6 对应 7 个预设色，-1 表示未设置（按名称哈希自动配色）。
	Color       int    `json:"color"`
	PasswordEnc []byte `json:"-"`
	// AuthMethod 为 "password"（密码/授权码）或 "oauth2"（XOAUTH2，仅 Outlook 等支持）。
	AuthMethod   string    `json:"authMethod"`
	OAuthAccess  []byte    `json:"-"` // 加密的 access token
	OAuthRefresh []byte    `json:"-"` // 加密的 refresh token
	OAuthExpiry  time.Time `json:"-"`
	CreatedAt    time.Time `json:"createdAt"`
	// Health 是最近一次 IMAP 连接检测结果，由 mailbox.Manager 在运行时填充，
	// 不落库；仅通过 GET /api/accounts 返回给前端用于侧栏异常提示。
	Health *AccountHealth `json:"health,omitempty"`
}

// AccountHealth 描述一个邮箱账号最近一次连接检测的结果。
// Status: ok（连接正常）/ error（连接失败）/ unknown（尚未检测）。
type AccountHealth struct {
	Status    string    `json:"status"`
	Code      string    `json:"code,omitempty"` // network | tls | auth | timeout | server | other
	Reason    string    `json:"reason,omitempty"`
	Hint      string    `json:"hint,omitempty"`
	Detail    string    `json:"detail,omitempty"`
	CheckedAt time.Time `json:"checkedAt,omitempty"`
}

// Folder 是本地缓存的文件夹信息。
type Folder struct {
	AccountID   int64     `json:"accountId"`
	Name        string    `json:"name"`
	Attrs       string    `json:"attrs"`
	Delim       string    `json:"delim"`
	Total       int       `json:"total"`
	Unread      int       `json:"unread"`
	UIDValidity uint32    `json:"uidValidity"`
	LastUID     uint32    `json:"lastUid"`
	SortOrder   int       `json:"sortOrder"`
	SyncedAt    time.Time `json:"syncedAt"`
}

// Address 是 JSON 序列化的邮件地址。
type Address struct {
	Name string `json:"name"`
	Addr string `json:"addr"`
}

// 联系人来源。
const (
	ContactSourceManual  = "manual"  // 用户手动新建/编辑
	ContactSourceAuto    = "auto"    // 从收发邮件自动采集
	ContactSourceCardDAV = "carddav" // 从邮箱服务器 CardDAV 同步
)

// Contact 是一个联系人（归属 Varmail 用户，跨邮箱共用）。
type Contact struct {
	ID        int64     `json:"id"`
	UserID    int64     `json:"-"`
	AccountID int64     `json:"accountId,omitempty"` // CardDAV 来源时的邮箱账号 ID
	Source    string    `json:"source"`              // manual | auto | carddav
	UID       string    `json:"uid,omitempty"`       // CardDAV 服务器条目路径
	Name      string    `json:"name"`
	Email     string    `json:"email"`
	Phone     string    `json:"phone,omitempty"`
	Company   string    `json:"company,omitempty"`
	Note      string    `json:"note,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// Attachment 是邮件附件元信息。
type Attachment struct {
	Filename    string `json:"filename"`
	ContentType string `json:"contentType"`
	Size        int64  `json:"size"`
	// Part 是 IMAP BODY 部分路径，如 "2" 或 "1.2"，下载附件时使用。
	Part string `json:"part"`
}

// Message 是本地缓存的邮件（列表数据与正文）。
type Message struct {
	AccountID   int64        `json:"accountId"`
	Mailbox     string       `json:"mailbox"`
	UID         uint32       `json:"uid"`
	Subject     string       `json:"subject"`
	FromName    string       `json:"fromName"`
	FromAddr    string       `json:"fromAddr"`
	ToList      []Address    `json:"toList"`
	CcList      []Address    `json:"ccList"`
	Date        time.Time    `json:"date"`
	Size        int64        `json:"size"`
	Seen        bool         `json:"seen"`
	Flagged     bool         `json:"flagged"`
	Answered    bool         `json:"answered"`
	Draft       bool         `json:"draft"`
	Preview     string       `json:"preview"`
	BodyText    string       `json:"bodyText,omitempty"`
	BodyHTML    string       `json:"bodyHtml,omitempty"`
	Attachments []Attachment `json:"attachments"`
	// Hits 为搜索命中的范围标记（subject/from/to/body/attachment），仅搜索接口填充。
	Hits       []string   `json:"hits,omitempty"`
	HasAttach  bool       `json:"hasAttach"`
	InReplyTo  string     `json:"inReplyTo,omitempty"`
	MessageID  string     `json:"messageId,omitempty"`
	References []string   `json:"references,omitempty"`
	BodyLoaded bool       `json:"bodyLoaded"`
	UpdatedAt  time.Time  `json:"updatedAt"`
	ICSInvite  *ICSInvite `json:"icsInvite,omitempty"`
	// ThreadCount / ThreadUnread 仅在列表开启会话模式（thread=1）时由后端按跨文件夹会话计算填充，不落库。
	ThreadCount  int  `json:"threadCount,omitempty"`
	ThreadUnread bool `json:"threadUnread,omitempty"`
}

// ICSInvite 表示从邮件 .ics 附件解析出的日历会议邀请摘要。
type ICSInvite struct {
	Summary     string `json:"summary"`
	Start       string `json:"start"`
	End         string `json:"end,omitempty"`
	Location    string `json:"location,omitempty"`
	Organizer   string `json:"organizer,omitempty"`
	Description string `json:"description,omitempty"`
	Method      string `json:"method,omitempty"`
}

// MailRule 是用户自定义的收信过滤规则。
type MailRule struct {
	ID           int64     `json:"id"`
	UserID       int64     `json:"-"`
	AccountID    int64     `json:"accountId"` // 0 表示适用于全部邮箱
	Name         string    `json:"name"`
	Enabled      bool      `json:"enabled"`
	MatchField   string    `json:"matchField"` // from | subject | to
	MatchOp      string    `json:"matchOp"`    // contains | equals
	MatchValue   string    `json:"matchValue"`
	Action       string    `json:"action"` // move | read | delete | junk | star
	TargetFolder string    `json:"targetFolder,omitempty"`
	CreatedAt    time.Time `json:"createdAt"`
}
