package mailbox

import (
	"bufio"
	"fmt"
	"net"
	"strconv"
	"strings"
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

// TestProbeConnectionWaitsForGreetingBeforeLogin 模拟 QQ/Foxmail 等带防抢跑保护的
// IMAP 服务器：服务端延迟发出 * OK greeting，若客户端在收到 greeting 之前就抢先
// 发送 LOGIN 命令则直接判定失败。
func TestProbeConnectionWaitsForGreetingBeforeLogin(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	earlyTalker := make(chan bool, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()

		// 60ms 内客户端不许抢先发任何字节
		_ = conn.SetReadDeadline(time.Now().Add(60 * time.Millisecond))
		buf := make([]byte, 1)
		n, _ := conn.Read(buf)
		if n > 0 {
			earlyTalker <- true
			return
		}
		earlyTalker <- false

		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, _ = fmt.Fprint(conn, "* OK [CAPABILITY IMAP4rev1] ready\r\n")

		sc := bufio.NewScanner(conn)
		for sc.Scan() {
			line := sc.Text()
			parts := strings.Fields(line)
			if len(parts) < 2 {
				continue
			}
			tag, cmd := parts[0], strings.ToUpper(parts[1])
			switch cmd {
			case "LOGIN":
				_, _ = fmt.Fprintf(conn, "%s OK logged in\r\n", tag)
			case "LOGOUT":
				_, _ = fmt.Fprint(conn, "* BYE bye\r\n")
				_, _ = fmt.Fprintf(conn, "%s OK logout\r\n", tag)
				return
			default:
				_, _ = fmt.Fprintf(conn, "%s OK\r\n", tag)
			}
		}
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
		Email:        "user@foxmail.com",
	}

	if err := (&Manager{}).probeConnection(a, "authcode", time.Second, 2*time.Second); err != nil {
		t.Fatalf("等待 greeting 后登录应成功，实际错误：%v", err)
	}
	if <-earlyTalker {
		t.Fatal("客户端在收到服务端 greeting 前抢先发送了数据（early-talker）")
	}
}
