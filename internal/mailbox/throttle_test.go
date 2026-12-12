package mailbox

import (
	"errors"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"

	"varmail/internal/store"
)

func TestBackoffProgressionAndReset(t *testing.T) {
	want := []time.Duration{
		5 * time.Minute,
		15 * time.Minute,
		30 * time.Minute,
		1 * time.Hour,
		2 * time.Hour,
		2 * time.Hour, // 超过阶梯上限后封顶 2 小时
	}
	for i, w := range want {
		if got := backoffDuration(i + 1); got != w {
			t.Fatalf("fails=%d: backoffDuration=%v, want %v", i+1, got, w)
		}
	}

	mgr := NewManager(nil, nil)
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	if cooling, _ := mgr.inBackoff(1, base); cooling {
		t.Fatal("初始状态不应处于冷却期")
	}

	netErr := errors.New("read tcp 1.2.3.4:993: i/o timeout")
	d1, fails, paused := mgr.recordBackoffFailure(1, netErr, base)
	if paused || fails != 1 || d1 < 4*time.Minute || d1 > 6*time.Minute {
		t.Fatalf("第 1 次网络失败返回 (%v, %d, %v)，期望在 [4m,6m] 内且不熔断", d1, fails, paused)
	}
	if cooling, until := mgr.inBackoff(1, base.Add(d1-time.Second)); !cooling || !until.Equal(base.Add(d1)) {
		t.Fatalf("冷却期内应返回 true，got=(%v, %v)", cooling, until)
	}
	if cooling, _ := mgr.inBackoff(1, base.Add(d1)); cooling {
		t.Fatal("到达冷却截止时间后应解除冷却")
	}

	// 第 2 次失败：15m ± 20% → [12m, 18m]
	d2, _, paused2 := mgr.recordBackoffFailure(1, netErr, base.Add(d1))
	if paused2 || d2 < 12*time.Minute || d2 > 18*time.Minute {
		t.Fatalf("第 2 次失败冷却 = %v (paused=%v)，期望在 [12m, 18m]", d2, paused2)
	}

	// 认证失败直接熔断：即使过 24 小时仍处于暂停状态，直到 resetBackoff
	authErr := errors.New("登录失败，请检查邮箱地址与授权码/密码：AUTHENTICATIONFAILED")
	_, _, authPaused := mgr.recordBackoffFailure(3, authErr, base)
	if !authPaused {
		t.Fatal("认证失败应触发后台同步熔断")
	}
	if cooling, _ := mgr.inBackoff(3, base.Add(24*time.Hour)); !cooling {
		t.Fatal("认证熔断在 24 小时后仍应保持暂停，避免错误密码持续尝试")
	}
	mgr.resetBackoff(3)
	if cooling, _ := mgr.inBackoff(3, base.Add(24*time.Hour)); cooling {
		t.Fatal("resetBackoff 后应解除认证熔断")
	}

	// TrySyncAccount 在冷却期内直接跳过，不触发网络或数据库访问
	mgr.recordBackoffFailure(2, netErr, time.Now())
	if _, ok, err := mgr.TrySyncAccount(&store.Account{ID: 2, Email: "fox@foxmail.com"}); ok || err != nil {
		t.Fatalf("冷却期 TrySyncAccount 应跳过返回 (false, nil)，实际 (%v, %v)", ok, err)
	}

	// 恢复成功后立即重置
	mgr.resetBackoff(1)
	if cooling, _ := mgr.inBackoff(1, base.Add(d1+time.Minute)); cooling {
		t.Fatal("resetBackoff 后不应仍在冷却期")
	}

	// 删除账号时应清理节流状态
	mgr.markListFresh(2, base)
	mgr.markDeepSyncFresh(2, "INBOX", base)
	mgr.clearThrottleState(2)
	if cooling, _ := mgr.inBackoff(2, time.Now()); cooling {
		t.Fatal("clearThrottleState 后不应仍在冷却期")
	}
	if mgr.isListFresh(2, base) || mgr.isDeepSyncFresh(2, "INBOX", base) {
		t.Fatal("clearThrottleState 后 LIST 与深度同步缓存应已清理")
	}
}

func TestShouldSkipFolderInBackground(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	// INBOX 永不跳过
	if shouldSkipFolderInBackground(&store.Folder{Name: "INBOX", LastUID: 100, SyncedAt: now.Add(-1 * time.Minute)}, now) {
		t.Fatal("INBOX 不应在后台同步中被跳过")
	}
	if shouldSkipFolderInBackground(&store.Folder{Name: "inbox", LastUID: 100, SyncedAt: now.Add(-1 * time.Minute)}, now) {
		t.Fatal("小写 inbox 也不应被跳过")
	}

	// 尚未首次同步的非收件箱文件夹不跳过
	if shouldSkipFolderInBackground(&store.Folder{Name: "Sent", LastUID: 0, SyncedAt: now.Add(-1 * time.Minute)}, now) {
		t.Fatal("LastUID=0 的文件夹不应跳过")
	}

	// 刚同步过的非收件箱文件夹跳过
	if !shouldSkipFolderInBackground(&store.Folder{Name: "Sent", LastUID: 50, SyncedAt: now.Add(-5 * time.Minute)}, now) {
		t.Fatal("5 分钟前同步过的 Sent 文件夹应跳过")
	}

	// 超过 15 分钟的非收件箱文件夹不跳过
	if shouldSkipFolderInBackground(&store.Folder{Name: "Sent", LastUID: 50, SyncedAt: now.Add(-16 * time.Minute)}, now) {
		t.Fatal("16 分钟前同步过的 Sent 文件夹应执行同步")
	}
}

func TestCanQuickSkipFolder(t *testing.T) {
	u32 := func(v uint32) *uint32 { return &v }
	baseFolder := &store.Folder{
		Name:        "INBOX",
		UIDValidity: 1001,
		LastUID:     500,
		Total:       120,
		Unread:      3,
	}
	sameStatus := &imap.StatusData{
		UIDValidity: 1001,
		UIDNext:     501,
		NumMessages: u32(120),
		NumUnseen:   u32(3),
	}

	if !canQuickSkipFolder(baseFolder, sameStatus, false, true) {
		t.Fatal("STATUS 完全一致且在深度对齐有效期内应允许快速跳过")
	}
	if canQuickSkipFolder(baseFolder, sameStatus, true, true) {
		t.Fatal("手动全量同步 fullSync=true 不应快速跳过")
	}
	if canQuickSkipFolder(baseFolder, sameStatus, false, false) {
		t.Fatal("深度对齐周期已到时不应快速跳过")
	}

	// 新邮件到达（UIDNext 增长）
	newMail := *sameStatus
	newMail.UIDNext = 502
	if canQuickSkipFolder(baseFolder, &newMail, false, true) {
		t.Fatal("UIDNext 增长时不应跳过")
	}

	// 服务器不返回 UIDNext（如网易 Coremail）
	noUIDNext := *sameStatus
	noUIDNext.UIDNext = 0
	if canQuickSkipFolder(baseFolder, &noUIDNext, false, true) {
		t.Fatal("UIDNext 为 0 时不应跳过")
	}

	// 邮件总数或未读数变化
	diffTotal := *sameStatus
	diffTotal.NumMessages = u32(119)
	if canQuickSkipFolder(baseFolder, &diffTotal, false, true) {
		t.Fatal("邮件总数变化时不应跳过")
	}
	diffUnseen := *sameStatus
	diffUnseen.NumUnseen = u32(2)
	if canQuickSkipFolder(baseFolder, &diffUnseen, false, true) {
		t.Fatal("未读数变化时不应跳过")
	}

	// UIDValidity 重置
	diffVal := *sameStatus
	diffVal.UIDValidity = 1002
	if canQuickSkipFolder(baseFolder, &diffVal, false, true) {
		t.Fatal("UIDValidity 变化时不应跳过")
	}
}

func TestIsTimeoutErrorAndOptionalIMAPID(t *testing.T) {
	if !isTimeoutError(errors.New("read tcp 1.2.3.4:993: i/o timeout")) {
		t.Fatal("i/o timeout 应识别为超时错误")
	}
	if !isTimeoutError(errors.New("邮箱服务器响应超时（5m），连接已重置")) {
		t.Fatal("中文响应超时应识别为超时错误")
	}
	if isTimeoutError(errors.New("EOF")) {
		t.Fatal("EOF 不应误判为超时错误")
	}

	if !supportsOptionalIMAPID("imap.qq.com") || !supportsOptionalIMAPID("imap.foxmail.com") {
		t.Fatal("QQ/Foxmail 应启用可选 IMAP ID")
	}
	if supportsOptionalIMAPID("outlook.office365.com") {
		t.Fatal("Outlook 不应命中 QQ/Foxmail 可选 IMAP ID")
	}

	if !isAuthFailure(errors.New("登录失败，请检查邮箱地址与授权码/密码：NO")) {
		t.Fatal("授权码错误应识别为认证失败")
	}
	if isAuthFailure(errors.New("登录失败，请检查邮箱地址与授权码/密码：read tcp: i/o timeout")) {
		t.Fatal("登录阶段超时不应误判为认证失败")
	}

	transientOAuthErr := errors.New("OAuth2 登录失败：imap: NO User is authenticated but not connected.")
	if !isTransientOAuth2Error(transientOAuthErr) {
		t.Fatal("微软瞬态路由错误应被 isTransientOAuth2Error 识别")
	}
	if isAuthFailure(transientOAuthErr) {
		t.Fatal("微软瞬态路由错误不应判定为永久认证失败")
	}
	if !isAuthFailure(errors.New("OAuth2 登录失败：invalid_token")) {
		t.Fatal("真实 OAuth2 授权错误应识别为认证失败")
	}
	if !isAuthFailure(errors.New("刷新 token 失败（400）：invalid_grant")) {
		t.Fatal("refresh token 失效仍应识别为认证失败")
	}

	// 微软瞬态路由错误应走普通指数退避而非永久熔断
	mgr := NewManager(nil, nil)
	base := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	d, fails, paused := mgr.recordBackoffFailure(9, transientOAuthErr, base)
	if paused || fails != 1 || d <= 0 {
		t.Fatalf("微软瞬态路由错误应走指数退避而非永久熔断，got=(%v, %d, %v)", d, fails, paused)
	}
}

func TestSelectAutoFullUIDs(t *testing.T) {
	metas := []*store.Message{
		{UID: 1, Size: 12 * 1024},                // 小邮件，应预拉
		{UID: 2, Size: maxAutoFullFetchBytes},    // 刚好 256KB，应预拉
		{UID: 3, Size: maxAutoFullFetchBytes + 1}, // 大邮件，跳过预拉
		{UID: 4, Size: 5 * 1024 * 1024},          // 大附件，跳过预拉
		{UID: 5, Size: 0},                        // 未知大小，跳过预拉
	}
	got := selectAutoFullUIDs(metas)
	if len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Fatalf("selectAutoFullUIDs = %v, want [1 2]", got)
	}
}
