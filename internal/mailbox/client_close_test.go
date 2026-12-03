package mailbox

import (
	"testing"
	"time"

	"varmail/internal/store"
)

// TestCloseAccountDoesNotWaitForBusyConnection 模拟账号的 IMAP 操作卡住、
// 长时间持有连接锁的场景：关闭该账号必须立即返回，否则删除账号请求会挂起。
func TestCloseAccountDoesNotWaitForBusyConnection(t *testing.T) {
	m := &Manager{
		entries:  map[int64]*connEntry{7: {}},
		health:   map[int64]*store.AccountHealth{7: {Status: "error"}},
		progress: map[int64]*SyncProgress{7: {}},
	}
	e := m.entries[7]
	e.mu.Lock() // 模拟仍在进行中的同步/登录，持有连接锁

	done := make(chan struct{})
	go func() {
		m.CloseAccount(7)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(300 * time.Millisecond):
		e.mu.Unlock()
		t.Fatal("CloseAccount 被占用中的连接锁阻塞")
	}
	e.mu.Unlock()

	if _, ok := m.entries[7]; ok {
		t.Fatal("连接条目未从 entries 中移除")
	}
	if _, ok := m.health[7]; ok {
		t.Fatal("健康状态未清理")
	}
	if _, ok := m.progress[7]; ok {
		t.Fatal("同步进度未清理")
	}
}

func TestCloseAccountMissingID(t *testing.T) {
	m := &Manager{
		entries:  map[int64]*connEntry{},
		health:   map[int64]*store.AccountHealth{},
		progress: map[int64]*SyncProgress{},
	}
	m.CloseAccount(404) // 不应 panic
}
