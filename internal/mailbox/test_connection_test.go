package mailbox

import (
	"bufio"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"

	"varmail/internal/cryptox"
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

// TestWithClientTimeoutRetriesOAuth2AfterStaleDisconnect 模拟 Outlook 持久连接被服务端
// 闲置断开后，客户端自动重连时撞上微软偶发 "NO User is authenticated but not connected."，
// 验证重连路径会自动延迟重试并恢复，而不会直接把错误抛给上层。
func TestWithClientTimeoutRetriesOAuth2AfterStaleDisconnect(t *testing.T) {
	origDelay := oauth2RetryDelay
	oauth2RetryDelay = 10 * time.Millisecond
	t.Cleanup(func() { oauth2RetryDelay = origDelay })

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	// 第 1 条连接：登录成功，处理完第一次 NOOP 后由服务端主动断开（模拟闲置超时）；
	// 第 2 条连接（重连首试）：返回微软典型瞬态错误 NO User is authenticated but not connected.；
	// 第 3 条连接（自动重试）：登录成功并正常响应 NOOP。
	var connCount atomic.Int32
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			seq := connCount.Add(1)
			go func(c net.Conn, idx int32) {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(5 * time.Second))
				_, _ = fmt.Fprint(c, "* OK [CAPABILITY IMAP4rev1 AUTH=XOAUTH2] ready\r\n")
				sc := bufio.NewScanner(c)
				for sc.Scan() {
					line := sc.Text()
					parts := strings.Fields(line)
					if len(parts) < 2 {
						continue
					}
					tag, cmd := parts[0], strings.ToUpper(parts[1])
					switch cmd {
					case "AUTHENTICATE":
						// 若客户端未发送初始响应，先发 "+" 续行提示再读取响应
						if len(parts) < 4 {
							_, _ = fmt.Fprint(c, "+ \r\n")
							if !sc.Scan() {
								return
							}
						}
						if idx == 2 {
							_, _ = fmt.Fprintf(c, "%s NO User is authenticated but not connected.\r\n", tag)
							return
						}
						_, _ = fmt.Fprintf(c, "%s OK AUTHENTICATE completed.\r\n", tag)
					case "NOOP":
						_, _ = fmt.Fprintf(c, "%s OK NOOP completed.\r\n", tag)
						if idx == 1 {
							// 模拟服务端在两次同步之间断开闲置持久连接
							return
						}
					case "LOGOUT":
						_, _ = fmt.Fprint(c, "* BYE bye\r\n")
						_, _ = fmt.Fprintf(c, "%s OK LOGOUT completed.\r\n", tag)
						return
					default:
						_, _ = fmt.Fprintf(c, "%s OK\r\n", tag)
					}
				}
			}(conn, seq)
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

	ciph, err := cryptox.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	accessEnc, err := ciph.Encrypt([]byte("valid-access-token"))
	if err != nil {
		t.Fatal(err)
	}

	a := &store.Account{
		ID:           42,
		Email:        "user@outlook.com",
		IMAPHost:     host,
		IMAPPort:     port,
		IMAPSecurity: "none",
		AuthMethod:   "oauth2",
		OAuthAccess:  accessEnc,
		OAuthExpiry:  time.Now().Add(time.Hour),
	}

	mgr := NewManager(nil, ciph)

	// 第一次操作：建立持久连接 #1 并成功执行 NOOP；随后服务端关闭连接 #1。
	if err := mgr.withClientTimeout(a, 3*time.Second, func(c *imapclient.Client) error {
		return c.Noop().Wait()
	}); err != nil {
		t.Fatalf("首次操作应成功，实际失败：%v", err)
	}

	// 等一小会儿确保服务端关闭连接 #1 的 FIN 已到达本地 socket。
	time.Sleep(30 * time.Millisecond)

	// 第二次操作：复用旧连接 #1 失败 → 进入重连路径 → 连接 #2 报微软瞬态错误 → 自动重试连接 #3 成功。
	if err := mgr.withClientTimeout(a, 3*time.Second, func(c *imapclient.Client) error {
		return c.Noop().Wait()
	}); err != nil {
		t.Fatalf("旧连接断开后重连遇到瞬态 OAuth2 错误应自动重试恢复，实际失败：%v", err)
	}

	if got := connCount.Load(); got != 3 {
		t.Fatalf("期望共建立 3 次连接（首次+失败重连+重试成功），实际 %d 次", got)
	}
	if h := mgr.Health(a.ID); h.Status != "ok" {
		t.Fatalf("恢复后账号健康状态应为 ok，实际 %+v", h)
	}
}
