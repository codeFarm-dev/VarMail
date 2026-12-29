// Varmail（万脉邮箱）— 纯 Web 邮件客户端。
// Go 单二进制内嵌前端静态资源，通过标准 IMAP/SMTP 直连邮箱服务商。
package main

import (
	"context"
	"embed"
	"flag"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"varmail/internal/api"
	"varmail/internal/appconf"
	"varmail/internal/cryptox"
	"varmail/internal/mailbox"
	"varmail/internal/store"
)

//go:embed web
var webFS embed.FS

// noCache 给响应加禁止缓存头，确保反向代理与浏览器每次都拿到最新静态资源。
func noCache(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
		h.ServeHTTP(w, r)
	})
}

func main() {
	log.SetFlags(log.LstdFlags | log.Lmsgprefix)
	log.SetPrefix("[Varmail] ")

	var (
		explicitDataDir string
		explicitListen  string
		enableIPv6      bool
	)
	flag.StringVar(&explicitDataDir, "data-dir", "", "数据目录（保存数据库与主密钥）")
	flag.StringVar(&explicitListen, "listen", "", "监听地址（默认 0.0.0.0:8947；开启 -enable-ipv6 时默认 :8947）")
	flag.BoolVar(&enableIPv6, "enable-ipv6", false, "是否允许监听 IPv6（默认关闭，仅监听 IPv4 以避免暴露公网 IPv6）")
	flag.Parse()

	dataDir := resolveDataDir(explicitDataDir)
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		log.Fatalf("初始化数据目录失败：%v", err)
	}
	log.Printf("数据目录：%s", dataDir)

	cipher, err := cryptox.LoadOrCreate(dataDir)
	if err != nil {
		log.Fatalf("初始化加密模块失败：%v", err)
	}

	st, err := store.Open(filepath.Join(dataDir, "varmail.db"))
	if err != nil {
		log.Fatalf("打开数据库失败：%v", err)
	}
	defer st.Close()

	mgr := mailbox.NewManager(st, cipher)
	defer mgr.CloseAll()

	apiServer := api.NewServer(st, mgr, cipher, dataDir)
	restartCh := apiServer.RegisterRestart()

	// 增量同步发现新邮件时推送给已连接的提醒客户端与 Web 前端；
	// 首次/历史同步过程中的文件夹落库、邮件批次入库与进度变化通过 SSE 实时推送给 Web 前端。
	mgr.OnNewMail = apiServer.PublishNewMail
	mgr.OnSyncEvent = apiServer.PublishSyncEvent

	mux := http.NewServeMux()
	mux.Handle("/api/", apiServer.Routes())

	// 提醒客户端点击通知后：一次性令牌自动登录
	mux.HandleFunc("GET /auto-login", apiServer.AutoLogin)

	// 托盘提醒客户端下载
	mux.Handle("GET /download/notifier", apiServer.NotifierDownload())

	// 静态资源（/static/...）
	staticFS, err := fs.Sub(webFS, "web/static")
	if err != nil {
		log.Fatalf("读取内嵌静态资源失败：%v", err)
	}
	mux.Handle("GET /static/", noCache(http.StripPrefix("/static/", http.FileServer(http.FS(staticFS)))))

	// 首页
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		index, err := webFS.ReadFile("web/index.html")
		if err != nil {
			http.Error(w, "index not found", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
		_, _ = w.Write(index)
	})

	go mgr.BackfillAutoContacts()
	go backgroundSync(st, mgr)

	network, addr := resolveListenConfig(explicitListen, enableIPv6, os.Getenv)
	log.Printf("Varmail 已启动，正在监听 %s (%s)", addr, network)
	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 15 * time.Second,
	}

	// 等待重启信号或服务结束；重启时优雅关闭后由新进程接管。
	serverErrCh := make(chan error, 1)
	go func() {
		// 重启后的新进程可能早于旧进程释放端口，重试绑定约 10 秒。
		var (
			ln  net.Listener
			err error
		)
		for i := 0; ; i++ {
			ln, err = net.Listen(network, addr)
			if err != nil {
				if i < 20 {
					time.Sleep(500 * time.Millisecond)
					continue
				}
				break
			}
			err = srv.Serve(ln)
			break
		}
		serverErrCh <- err
	}()

	restarting := false
	select {
	case <-restartCh:
		restarting = true
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	case err := <-serverErrCh:
		if err != nil && err != http.ErrServerClosed {
			log.Fatalf("服务器启动失败：%v", err)
		}
	}
	if restarting {
		log.Printf("Varmail 正在重启…")
		os.Exit(0)
	}
}

// resolveListenConfig 解析 HTTP 监听协议栈与地址：
// 默认仅使用 tcp4 监听 0.0.0.0:8947，避免在启用 IPv6 的 Linux/NAS 环境中绑定 [::]:8947 导致直接暴露公网 IPv6。
// 仅当命令行 -enable-ipv6 或环境变量 VARMAIL_ENABLE_IPV6=true/1/yes 显式开启时才使用双栈 tcp。
func resolveListenConfig(explicitAddr string, explicitIPv6 bool, getenv func(string) string) (network, addr string) {
	enableIPv6 := explicitIPv6
	if !enableIPv6 && getenv != nil {
		switch strings.ToLower(strings.TrimSpace(getenv("VARMAIL_ENABLE_IPV6"))) {
		case "1", "true", "yes", "on":
			enableIPv6 = true
		}
	}

	addr = strings.TrimSpace(explicitAddr)
	if addr == "" && getenv != nil {
		addr = strings.TrimSpace(getenv("VARMAIL_LISTEN_ADDR"))
	}

	if enableIPv6 {
		network = "tcp"
		if addr == "" {
			addr = ":8947"
		}
		return network, addr
	}

	network = "tcp4"
	if addr == "" {
		addr = "0.0.0.0:8947"
	}
	return network, addr
}

// resolveDataDir 解析数据目录，优先级：
// 命令行 -data-dir > 环境变量 VARMAIL_DATA_DIR > 引导配置 varmail.conf > 默认 %AppData%/Varmail。
func resolveDataDir(explicit string) string {
	if explicit != "" {
		return explicit
	}
	if env := os.Getenv("VARMAIL_DATA_DIR"); env != "" {
		return env
	}
	if dir := appconf.ReadDataDir(); dir != "" {
		return dir
	}
	return appconf.DefaultDir()
}

// maxConcurrentAccountSync 限制同时同步的账号数：
// 各账号使用独立 IMAP 连接，并发可避免一个无响应账号拖住整轮；
// 但国内邮箱服务商对同 IP 连接数敏感，故保留上限防止连接过多被风控。
const maxConcurrentAccountSync = 4

// backgroundSync 按 mailbox.BackgroundSyncInterval（默认 3 分钟）为全部账号执行增量同步。
// 账号之间并行同步，且每轮独立调度：卡住的账号不会延迟其他账号的下一轮同步；
// TrySyncAccount 内置账号锁与连续失败指数退避，防止被限流账号持续重连加重风控。
func backgroundSync(st *store.Store, mgr *mailbox.Manager) {
	ticker := time.NewTicker(mailbox.BackgroundSyncInterval)
	defer ticker.Stop()

	for range ticker.C {
		accounts, err := st.ListAllAccounts()
		if err != nil {
			continue
		}
		go func(accounts []*store.Account) {
			started := time.Now()
			syncAccountsParallel(accounts, func(a *store.Account) (bool, error) {
				// 账号正在执行首次收取或上一轮同步时跳过本轮，避免同账号并发。
				_, ok, err := mgr.TrySyncAccount(a)
				return ok, err
			})
			log.Printf("账号自动同步完成：%d 个账号，耗时 %v", len(accounts), time.Since(started).Round(time.Millisecond))
		}(accounts)
	}
}

// syncAccountsParallel 并发对每个账号执行 syncOne，最多同时运行 maxConcurrentAccountSync 个。
// 会等待全部账号结束后返回；单个账号的 panic 不会中断其他账号。
func syncAccountsParallel(accounts []*store.Account, syncOne func(*store.Account) (bool, error)) {
	sem := make(chan struct{}, maxConcurrentAccountSync)
	var wg sync.WaitGroup
	for _, a := range accounts {
		a := a
		sem <- struct{}{} // 达到上限时阻塞，直到有账号同步完成
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			defer func() {
				if r := recover(); r != nil {
					log.Printf("账号 %s 自动同步异常：%v", a.Email, r)
				}
			}()
			if ok, err := syncOne(a); !ok {
				return
			} else if err != nil {
				log.Printf("账号 %s 自动同步失败：%v", a.Email, err)
			}
		}()
	}
	wg.Wait()
}
