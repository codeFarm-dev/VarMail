package mailbox

import (
	"net"
	"strconv"
	"testing"
	"time"

	"varmail/internal/store"
)

// TestProbeConnectionTimesOutOnSilentServer 模拟服务器接受 TCP 连接但永不返回
// IMAP greeting（foxmail/imap.qq.com 的故障表现）：探测必须在总时限内失败返回，
// 不能让添加账号界面一直停在「正在验证并连接…」。
func TestProbeConnectionTimesOutOnSilentServer(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		time.Sleep(2 * time.Second) // 静默不响应
	}()

	host, portStr, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatal(err)
	}
	a := &store.Account{
		IMAPHost:     host,
		IMAPPort:     port,
		IMAPSecurity: "none",
		Email:        "test@example.com",
	}

	start := time.Now()
	err = (&Manager{}).probeConnection(a, "pass", time.Second, 300*time.Millisecond)
	if err == nil {
		t.Fatal("静默服务器应返回超时错误")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("探测未能在总时限内返回，实际耗时 %v", elapsed)
	}
}
