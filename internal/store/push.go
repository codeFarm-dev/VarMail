// 手机微信提醒（PushPlus / Server酱 / WxPusher）的每用户配置存储。
// token 属于敏感凭证，由上层用主密钥 AES-256-GCM 加密后写入 token_enc。
package store

import "time"

// 推送渠道常量。
const (
	PushChannelPushPlus   = "pushplus"   // PushPlus 推送加
	PushChannelServerChan = "serverchan" // Server酱
	PushChannelWxPusher   = "wxpusher"   // WxPusher
)

// PushConfig 是一个用户的手机提醒配置。
type PushConfig struct {
	UserID     int64
	Enabled    bool
	Channel    string // pushplus | serverchan | wxpusher
	TokenEnc   []byte // 加密后的凭证（PushPlus token / Server酱 SendKey / WxPusher AppToken）
	Target     string // WxPusher 接收人 UID（UID_ 开头，多个以逗号分隔）；其余渠道为空
	ShowDetail bool   // 通知内容是否包含发件人与主题（关闭后只提示有新邮件）
	QuietStart string // 免打扰开始时间 HH:MM，空串表示不启用
	QuietEnd   string // 免打扰结束时间 HH:MM（支持跨夜，如 22:00-08:00）
	UpdatedAt  time.Time
}

// GetPushConfig 读取用户的推送配置。用户从未配置过时返回 (nil, false, nil)。
func (s *Store) GetPushConfig(userID int64) (*PushConfig, bool, error) {
	c := &PushConfig{}
	var enabled, showDetail, updatedTS int64
	var tokenEnc []byte
	err := s.db.QueryRow(`SELECT enabled, channel, token_enc, target, show_detail, quiet_start, quiet_end, updated_at
FROM push_configs WHERE user_id=?`, userID).
		Scan(&enabled, &c.Channel, &tokenEnc, &c.Target, &showDetail, &c.QuietStart, &c.QuietEnd, &updatedTS)
	if err != nil {
		return nil, false, err
	}
	c.UserID = userID
	c.Enabled = enabled != 0
	c.TokenEnc = tokenEnc
	c.ShowDetail = showDetail != 0
	c.UpdatedAt = time.Unix(updatedTS, 0)
	return c, true, nil
}

// UpsertPushConfig 写入（或覆盖）用户的推送配置。
func (s *Store) UpsertPushConfig(c *PushConfig) error {
	_, err := s.db.Exec(`INSERT INTO push_configs
(user_id, enabled, channel, token_enc, target, show_detail, quiet_start, quiet_end, updated_at)
VALUES (?,?,?,?,?,?,?,?,?)
ON CONFLICT(user_id) DO UPDATE SET
 enabled=excluded.enabled, channel=excluded.channel, token_enc=excluded.token_enc,
 target=excluded.target, show_detail=excluded.show_detail,
 quiet_start=excluded.quiet_start, quiet_end=excluded.quiet_end, updated_at=excluded.updated_at`,
		c.UserID, boolInt(c.Enabled), c.Channel, c.TokenEnc, c.Target, boolInt(c.ShowDetail),
		c.QuietStart, c.QuietEnd, time.Now().Unix())
	return err
}
