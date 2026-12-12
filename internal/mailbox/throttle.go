// 防风控与同步节流策略：
//  1. 账号级失败指数退避（5m → 15m → 30m → 1h → 2h），避免被限流/静默丢包时持续重连续封；
//  2. 后台同步分级降频（INBOX 每轮检查，非 INBOX 文件夹 15 分钟一次，LIST 缓存 15 分钟）；
//  3. 文件夹 STATUS 无变化快速跳过（30 分钟兜底做一次深度对齐），大幅减少 UID SEARCH / FETCH 命令量。
package mailbox

import (
	"math/rand/v2"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"

	"varmail/internal/store"
)

const (
	// BackgroundSyncInterval 后台定时同步周期（默认 3 分钟，平衡新邮件实时性与服务商频率限制）。
	BackgroundSyncInterval = 3 * time.Minute

	// folderListRefreshInterval 后台同步复用本地文件夹列表缓存的有效期；
	// 期间跳过 LIST "" "*"，手动同步不受此限制。
	folderListRefreshInterval = 15 * time.Minute

	// nonInboxSyncInterval 后台同步时非收件箱文件夹的最小同步间隔。
	nonInboxSyncInterval = 15 * time.Minute

	// deepSyncInterval 文件夹 STATUS 未变化时，兜底执行一次深度同步
	// （UID SEARCH ALL 补漏/删检 + FETCH FLAGS 标记对齐）的周期。
	deepSyncInterval = 30 * time.Minute

	// maxAutoFullFetchBytes 增量/常规同步自动预拉正文的邮件大小上限（256KB）。
	// 超过该大小的大邮件（通常含大附件）只缓存元数据，点开时再懒加载正文，
	// 避免后台同步产生大流量突发触发国内邮箱风控。
	maxAutoFullFetchBytes = 256 * 1024
)

// backoffSteps 为连续同步失败后的退避冷却阶梯。
var backoffSteps = []time.Duration{
	5 * time.Minute,
	15 * time.Minute,
	30 * time.Minute,
	1 * time.Hour,
	2 * time.Hour,
}

type accountBackoff struct {
	fails      int
	nextTry    time.Time
	authPaused bool // 遇到明确认证/授权码错误时熔断后台同步，避免反复错误登录导致封 IP
}

type deepSyncKey struct {
	accountID int64
	folder    string
}

// backoffDuration 返回第 fails 次（从 1 开始）连续失败对应的冷却时长。
func backoffDuration(fails int) time.Duration {
	if fails <= 0 {
		return 0
	}
	idx := fails - 1
	if idx >= len(backoffSteps) {
		idx = len(backoffSteps) - 1
	}
	return backoffSteps[idx]
}

// jitteredBackoff 为退避时长施加 ±20% 随机抖动，避免多账号同步失败时同时重连。
func jitteredBackoff(base time.Duration) time.Duration {
	if base <= 0 {
		return 0
	}
	// factor ∈ [0.8, 1.2)
	factor := 0.8 + rand.Float64()*0.4
	return time.Duration(float64(base) * factor)
}

// isAuthFailure 判断错误是否为明确的账号认证/授权码失败（排除网络超时与微软瞬态路由错误）。
// 这类错误重试无法自愈，持续尝试反而极易触发邮箱服务商封 IP。
func isAuthFailure(err error) bool {
	if err == nil || isTimeoutError(err) || isTransientOAuth2Error(err) {
		return false
	}
	s := err.Error()
	return strings.Contains(s, "登录失败") ||
		strings.Contains(s, "OAuth2 登录失败") ||
		strings.Contains(s, "刷新 token 失败") ||
		strings.Contains(s, "缺少 IMAP 权限")
}

// inBackoff 判断账号当前是否处于失败冷却期或认证失败熔断状态；
// 是则返回 (true, 下次可尝试时间)；认证熔断时 nextTry 为零值。
func (m *Manager) inBackoff(accountID int64, now time.Time) (bool, time.Time) {
	m.throttleMu.Lock()
	defer m.throttleMu.Unlock()
	b := m.backoffs[accountID]
	if b == nil {
		return false, time.Time{}
	}
	if b.authPaused {
		return true, time.Time{}
	}
	if !now.Before(b.nextTry) {
		return false, time.Time{}
	}
	return true, b.nextTry
}

// recordBackoffFailure 记录一次同步失败：
// 若为认证失败则直接熔断后台同步（paused=true）；否则推进带 ±20% 抖动的指数退避。
func (m *Manager) recordBackoffFailure(accountID int64, err error, now time.Time) (delay time.Duration, fails int, paused bool) {
	m.throttleMu.Lock()
	defer m.throttleMu.Unlock()
	b := m.backoffs[accountID]
	if b == nil {
		b = &accountBackoff{}
		m.backoffs[accountID] = b
	}
	b.fails++
	if isAuthFailure(err) {
		b.authPaused = true
		b.nextTry = time.Time{}
		return 0, b.fails, true
	}
	d := jitteredBackoff(backoffDuration(b.fails))
	b.nextTry = now.Add(d)
	return d, b.fails, false
}

// resetBackoff 在账号恢复正常连接/同步后清除退避状态。
func (m *Manager) resetBackoff(accountID int64) {
	m.throttleMu.Lock()
	delete(m.backoffs, accountID)
	m.throttleMu.Unlock()
}

// clearThrottleState 在删除账号时清理其全部节流/退避内存状态。
func (m *Manager) clearThrottleState(accountID int64) {
	m.throttleMu.Lock()
	defer m.throttleMu.Unlock()
	delete(m.backoffs, accountID)
	delete(m.lastListAt, accountID)
	for k := range m.lastDeepSync {
		if k.accountID == accountID {
			delete(m.lastDeepSync, k)
		}
	}
}

func (m *Manager) isListFresh(accountID int64, now time.Time) bool {
	m.throttleMu.Lock()
	defer m.throttleMu.Unlock()
	t, ok := m.lastListAt[accountID]
	return ok && now.Sub(t) < folderListRefreshInterval
}

func (m *Manager) markListFresh(accountID int64, now time.Time) {
	m.throttleMu.Lock()
	m.lastListAt[accountID] = now
	m.throttleMu.Unlock()
}

func (m *Manager) isDeepSyncFresh(accountID int64, folder string, now time.Time) bool {
	m.throttleMu.Lock()
	defer m.throttleMu.Unlock()
	t, ok := m.lastDeepSync[deepSyncKey{accountID: accountID, folder: folder}]
	return ok && now.Sub(t) < deepSyncInterval
}

func (m *Manager) markDeepSyncFresh(accountID int64, folder string, now time.Time) {
	m.throttleMu.Lock()
	m.lastDeepSync[deepSyncKey{accountID: accountID, folder: folder}] = now
	m.throttleMu.Unlock()
}

// shouldSkipFolderInBackground 判断后台增量同步时是否可以跳过该文件夹：
// INBOX 每次必检；其他文件夹若已完成首次同步且距上次同步不足 nonInboxSyncInterval 则跳过。
func shouldSkipFolderInBackground(f *store.Folder, now time.Time) bool {
	if f == nil {
		return false
	}
	if strings.EqualFold(f.Name, "INBOX") {
		return false
	}
	if f.LastUID == 0 || f.SyncedAt.IsZero() {
		return false
	}
	return now.Sub(f.SyncedAt) < nonInboxSyncInterval
}

// canQuickSkipFolder 判断文件夹在 STATUS 返回后是否可直接快速跳过：
// 仅后台常规同步生效；要求文件夹已初始化、UIDVALIDITY/UIDNEXT/Total/Unread 均无变化，
// 且仍在深度对齐有效期内。不返回 UIDNEXT 的服务器（如网易 Coremail）st.UIDNext==0，
// 不会误跳过。
func canQuickSkipFolder(f *store.Folder, st *imap.StatusData, fullSync bool, deepFresh bool) bool {
	if fullSync || !deepFresh || f == nil || st == nil {
		return false
	}
	if f.LastUID == 0 || f.UIDValidity == 0 || f.UIDValidity != st.UIDValidity {
		return false
	}
	if st.UIDNext <= 1 || uint32(st.UIDNext-1) != f.LastUID {
		return false
	}
	if st.NumMessages == nil || int(*st.NumMessages) != f.Total {
		return false
	}
	if st.NumUnseen == nil || int(*st.NumUnseen) != f.Unread {
		return false
	}
	return true
}

// isTimeoutError 判断错误是否为网络/服务端响应超时。
func isTimeoutError(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	lower := strings.ToLower(s)
	return strings.Contains(lower, "i/o timeout") ||
		strings.Contains(lower, "timeout") ||
		strings.Contains(lower, "deadline exceeded") ||
		strings.Contains(s, "响应超时")
}

// supportsOptionalIMAPID 判断服务器是否建议在支持 ID 扩展时发送可选 IMAP ID 声明。
func supportsOptionalIMAPID(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	for _, suffix := range []string{"qq.com", "foxmail.com"} {
		if strings.HasSuffix(h, suffix) {
			return true
		}
	}
	return false
}
