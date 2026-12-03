package main

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"varmail/internal/store"
)

// 验证多个账号确实并行启动，且不超过设定的并发上限。
func TestSyncAccountsParallel(t *testing.T) {
	const accountCount = 6
	accounts := make([]*store.Account, accountCount)
	for i := range accounts {
		accounts[i] = &store.Account{ID: int64(i + 1), Email: fmt.Sprintf("acc%d@example.com", i+1)}
	}

	started := make(chan int64, accountCount)
	release := make(chan struct{})
	var completed atomic.Int64
	syncOne := func(a *store.Account) (bool, error) {
		started <- a.ID
		<-release // 模拟一个账号同步卡住，直到测试放行
		completed.Add(1)
		return true, nil
	}

	finished := make(chan struct{})
	go func() {
		syncAccountsParallel(accounts, syncOne)
		close(finished)
	}()

	for i := 0; i < maxConcurrentAccountSync; i++ {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatalf("只启动了 %d 个账号，预期并行启动 %d 个", i, maxConcurrentAccountSync)
		}
	}
	select {
	case id := <-started:
		t.Fatalf("账号 %d 在前序账号未完成时启动，并发上限失效", id)
	default:
	}

	close(release)
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("同步未能在放行后完成")
	}
	if got := completed.Load(); got != accountCount {
		t.Fatalf("完成同步的账号数 = %d，期望 %d", got, accountCount)
	}
	if total := maxConcurrentAccountSync + len(started); total != accountCount {
		t.Fatalf("实际启动的账号数 = %d，期望 %d", total, accountCount)
	}
}

// 单个账号 panic 不能中断其他账号的同步。
func TestSyncAccountsParallelPanicIsolated(t *testing.T) {
	accounts := []*store.Account{
		{ID: 1, Email: "bad@example.com"},
		{ID: 2, Email: "good@example.com"},
	}
	var completed atomic.Int64
	syncAccountsParallel(accounts, func(a *store.Account) (bool, error) {
		if a.ID == 1 {
			panic("模拟账号同步异常")
		}
		completed.Add(1)
		return true, nil
	})
	if got := completed.Load(); got != 1 {
		t.Fatalf("panic 后完成同步的账号数 = %d，期望 1", got)
	}
}
