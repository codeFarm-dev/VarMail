package main

import (
	"fmt"
	"net"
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

func TestResolveListenConfig(t *testing.T) {
	emptyEnv := func(string) string { return "" }

	t.Run("default is tcp4 IPv4-only", func(t *testing.T) {
		netw, addr := resolveListenConfig("", false, emptyEnv)
		if netw != "tcp4" || addr != "0.0.0.0:8947" {
			t.Fatalf("got (%q, %q), want (\"tcp4\", \"0.0.0.0:8947\")", netw, addr)
		}
	})

	t.Run("env overrides listen addr while staying tcp4", func(t *testing.T) {
		env := func(k string) string {
			if k == "VARMAIL_LISTEN_ADDR" {
				return "127.0.0.1:18947"
			}
			return ""
		}
		netw, addr := resolveListenConfig("", false, env)
		if netw != "tcp4" || addr != "127.0.0.1:18947" {
			t.Fatalf("got (%q, %q), want (\"tcp4\", \"127.0.0.1:18947\")", netw, addr)
		}
	})

	t.Run("flag overrides env listen addr", func(t *testing.T) {
		env := func(k string) string {
			if k == "VARMAIL_LISTEN_ADDR" {
				return "127.0.0.1:18947"
			}
			return ""
		}
		netw, addr := resolveListenConfig("0.0.0.0:9000", false, env)
		if netw != "tcp4" || addr != "0.0.0.0:9000" {
			t.Fatalf("got (%q, %q), want (\"tcp4\", \"0.0.0.0:9000\")", netw, addr)
		}
	})

	t.Run("explicit ipv6 flag enables dual-stack", func(t *testing.T) {
		netw, addr := resolveListenConfig("", true, emptyEnv)
		if netw != "tcp" || addr != ":8947" {
			t.Fatalf("got (%q, %q), want (\"tcp\", \":8947\")", netw, addr)
		}
	})

	t.Run("env enables ipv6", func(t *testing.T) {
		env := func(k string) string {
			if k == "VARMAIL_ENABLE_IPV6" {
				return "true"
			}
			return ""
		}
		netw, addr := resolveListenConfig("", false, env)
		if netw != "tcp" || addr != ":8947" {
			t.Fatalf("got (%q, %q), want (\"tcp\", \":8947\")", netw, addr)
		}
	})

	t.Run("tcp4 listener binds IPv4 address only", func(t *testing.T) {
		netw, _ := resolveListenConfig("", false, emptyEnv)
		ln, err := net.Listen(netw, "127.0.0.1:0")
		if err != nil {
			t.Fatalf("net.Listen(%q, 127.0.0.1:0) failed: %v", netw, err)
		}
		defer ln.Close()
		tcpAddr, ok := ln.Addr().(*net.TCPAddr)
		if !ok || tcpAddr.IP.To4() == nil {
			t.Fatalf("expected IPv4 TCPAddr, got %v", ln.Addr())
		}
	})
}
