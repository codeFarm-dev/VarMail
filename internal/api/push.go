// 手机微信提醒：
//   - GET  /api/push/config 读取推送配置（token 不回显，仅返回是否已设置）
//   - PUT  /api/push/config 保存推送配置（token 留空表示沿用已保存的凭证）
//   - POST /api/push/test   用请求中的配置（缺省回退已保存配置）发送一条测试通知
//
// 新邮件不直接逐封推送：pushFan 按用户聚合一窗口（30s）内的新邮件为一条通知，
// 既避免一轮同步收到多封邮件时刷屏，也节省渠道额度（Server酱免费版每天仅 5 条）。
package api

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"varmail/internal/cryptox"
	"varmail/internal/mailbox"
	"varmail/internal/push"
	"varmail/internal/store"
)

// pushBatchWindow 为同一用户连续到达新邮件的聚合窗口。
const pushBatchWindow = 30 * time.Second

// pushSendTimeout 为渠道请求的整体超时（包内 HTTP 超时之外再加一道保险）。
const pushSendTimeout = 12 * time.Second

// pushFan 负责把实时新邮件事件聚合后投递到用户配置的微信渠道。
type pushFan struct {
	st     *store.Store
	cipher *cryptox.Cipher

	mu      sync.Mutex
	batches map[int64]*pushBatch
}

type pushBatch struct {
	mails []push.Mail
	timer *time.Timer
}

func newPushFan(st *store.Store, c *cryptox.Cipher) *pushFan {
	return &pushFan{st: st, cipher: c, batches: map[int64]*pushBatch{}}
}

// Enqueue 将一封新邮件并入用户的待发批次；窗口结束时聚合成一条通知发出。
func (f *pushFan) Enqueue(e mailbox.NewMailEvent, accountEmail string) {
	if f == nil {
		return
	}
	from := strings.TrimSpace(e.FromName)
	if from == "" {
		from = e.FromAddr
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.batches[e.UserID]
	if b == nil {
		b = &pushBatch{}
		f.batches[e.UserID] = b
		userID := e.UserID
		b.timer = time.AfterFunc(pushBatchWindow, func() { f.flush(userID) })
	}
	b.mails = append(b.mails, push.Mail{
		AccountEmail: accountEmail,
		From:         from,
		Subject:      e.Subject,
	})
}

// flush 发送一个用户的聚合批次。任何错误都只记录日志，绝不影响邮件同步主流程。
func (f *pushFan) flush(userID int64) {
	defer func() { _ = recover() }()

	f.mu.Lock()
	b := f.batches[userID]
	delete(f.batches, userID)
	f.mu.Unlock()
	if b == nil || len(b.mails) == 0 {
		return
	}

	cfg, ok, err := f.st.GetPushConfig(userID)
	if err != nil || !ok || !cfg.Enabled || len(cfg.TokenEnc) == 0 {
		return
	}
	if inQuietHours(cfg.QuietStart, cfg.QuietEnd, time.Now()) {
		return
	}
	token, err := f.cipher.Decrypt(cfg.TokenEnc)
	if err != nil {
		log.Printf("手机提醒凭证解密失败（用户 %d）：%v", userID, err)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), pushSendTimeout)
	defer cancel()
	res := push.NotifyMails(ctx, push.Config{
		Channel: cfg.Channel,
		Token:   string(token),
		Target:  cfg.Target,
	}, b.mails, cfg.ShowDetail)
	if !res.OK {
		log.Printf("手机提醒推送失败（用户 %d）：%s", userID, res.Message)
	}
}

// inQuietHours 判断当前时刻是否处于免打扰时段。
// start/end 均为 HH:MM；两者相等或任一非法视为不启用；start>end 表示跨夜（如 22:00-08:00）。
func inQuietHours(start, end string, now time.Time) bool {
	s, ok1 := parseHHMM(start)
	e, ok2 := parseHHMM(end)
	if !ok1 || !ok2 || s == e {
		return false
	}
	cur := now.Hour()*60 + now.Minute()
	if s < e {
		return cur >= s && cur < e
	}
	return cur >= s || cur < e
}

// parseHHMM 解析 HH:MM 为当天分钟数。
func parseHHMM(v string) (int, bool) {
	v = strings.TrimSpace(v)
	t, err := time.Parse("15:04", v)
	if err != nil {
		return 0, false
	}
	return t.Hour()*60 + t.Minute(), true
}

// ---------------- 配置接口 ----------------

type pushConfigReq struct {
	Enabled    bool   `json:"enabled"`
	Channel    string `json:"channel"`
	Token      string `json:"token"` // 留空表示不修改已保存凭证
	Target     string `json:"target"`
	ShowDetail *bool  `json:"showDetail"`
	QuietStart string `json:"quietStart"`
	QuietEnd   string `json:"quietEnd"`
}

// pushConfigView 是返回给前端的配置视图；token 永不回显。
type pushConfigView struct {
	Enabled    bool   `json:"enabled"`
	Channel    string `json:"channel"`
	Token      string `json:"token"`
	TokenSet   bool   `json:"tokenSet"`
	Target     string `json:"target"`
	ShowDetail bool   `json:"showDetail"`
	QuietStart string `json:"quietStart"`
	QuietEnd   string `json:"quietEnd"`
}

func validPushChannel(ch string) bool {
	switch ch {
	case store.PushChannelPushPlus, store.PushChannelServerChan, store.PushChannelWxPusher:
		return true
	}
	return false
}

func (s *Server) getPushConfig(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	view := pushConfigView{ShowDetail: true}

	cfg, ok, err := s.st.GetPushConfig(u.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if ok {
		view = pushConfigView{
			Enabled:    cfg.Enabled,
			Channel:    cfg.Channel,
			TokenSet:   len(cfg.TokenEnc) > 0,
			Target:     cfg.Target,
			ShowDetail: cfg.ShowDetail,
			QuietStart: cfg.QuietStart,
			QuietEnd:   cfg.QuietEnd,
		}
	}
	writeJSON(w, http.StatusOK, view)
}

// normalizeQuiet 校验免打扰时间：要么都为空（不启用），要么都是合法 HH:MM。
func normalizeQuiet(start, end string) (string, string, error) {
	start, end = strings.TrimSpace(start), strings.TrimSpace(end)
	if start == "" && end == "" {
		return "", "", nil
	}
	if _, ok := parseHHMM(start); !ok {
		return "", "", errors.New("免打扰开始时间格式应为 HH:MM")
	}
	if _, ok := parseHHMM(end); !ok {
		return "", "", errors.New("免打扰结束时间格式应为 HH:MM")
	}
	return start, end, nil
}

func (s *Server) savePushConfig(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	var req pushConfigReq
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, errors.New("请求数据无效"))
		return
	}
	if !validPushChannel(req.Channel) {
		writeError(w, http.StatusBadRequest, errors.New("请选择推送渠道"))
		return
	}

	quietStart, quietEnd, err := normalizeQuiet(req.QuietStart, req.QuietEnd)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	target := strings.TrimSpace(req.Target)
	tokenInput := strings.TrimSpace(req.Token)
	showDetail := true
	if req.ShowDetail != nil {
		showDetail = *req.ShowDetail
	}

	existing, existed, err := s.st.GetPushConfig(u.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusInternalServerError, err)
		return
	}

	// 凭证：请求携带了新 token 就加密覆盖；留空则沿用库里的旧凭证。
	var tokenEnc []byte
	plainToken := tokenInput
	if tokenInput != "" {
		b, err := s.cipher.Encrypt([]byte(tokenInput))
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		tokenEnc = b
	} else if existed && len(existing.TokenEnc) > 0 {
		tokenEnc = existing.TokenEnc
		if b, err := s.cipher.Decrypt(existing.TokenEnc); err == nil {
			plainToken = string(b)
		}
	}

	if req.Enabled {
		if err := push.Validate(push.Config{
			Channel: req.Channel, Token: plainToken, Target: target,
		}); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
	}

	cfg := &store.PushConfig{
		UserID:     u.ID,
		Enabled:    req.Enabled,
		Channel:    req.Channel,
		TokenEnc:   tokenEnc,
		Target:     target,
		ShowDetail: showDetail,
		QuietStart: quietStart,
		QuietEnd:   quietEnd,
	}
	if err := s.st.UpsertPushConfig(cfg); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, pushConfigView{
		Enabled:    req.Enabled,
		Channel:    req.Channel,
		TokenSet:   len(tokenEnc) > 0,
		Target:     target,
		ShowDetail: showDetail,
		QuietStart: quietStart,
		QuietEnd:   quietEnd,
	})
}

// testPush 发送测试通知。请求里没填的凭证/UID 回退到已保存配置，便于「保存后直接测试」。
func (s *Server) testPush(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	var req pushConfigReq
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, errors.New("请求数据无效"))
		return
	}
	if !validPushChannel(req.Channel) {
		writeError(w, http.StatusBadRequest, errors.New("请先选择推送渠道"))
		return
	}

	token := strings.TrimSpace(req.Token)
	target := strings.TrimSpace(req.Target)
	if token == "" || (req.Channel == store.PushChannelWxPusher && target == "") {
		cfg, ok, err := s.st.GetPushConfig(u.ID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if ok {
			if token == "" && len(cfg.TokenEnc) > 0 {
				if b, err := s.cipher.Decrypt(cfg.TokenEnc); err == nil {
					token = strings.TrimSpace(string(b))
				}
			}
			if target == "" {
				target = strings.TrimSpace(cfg.Target)
			}
		}
	}

	pcfg := push.Config{Channel: req.Channel, Token: token, Target: target}
	if err := push.Validate(pcfg); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), pushSendTimeout)
	defer cancel()
	res := push.SendTest(ctx, pcfg)
	if !res.OK {
		writeError(w, http.StatusBadGateway, errors.New("推送渠道返回错误："+res.Message))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "测试通知已发送，请查看微信"})
}
