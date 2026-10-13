// Varmail（万脉邮箱）— 纯 Web 邮件客户端。
// Go 单二进制内嵌前端静态资源，通过标准 IMAP/SMTP 直连邮箱服务商。
package main

import (
	"context"
	"embed"
	"flag"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"varmail/internal/api"
	"varmail/internal/appconf"
	"varmail/internal/cryptox"
	"varmail/internal/mailbox"
	"varmail/internal/store"
)

//go:embed web
var webFS embed.FS

//go:embed assets/varmail-notifier.exe
var notifierEXE []byte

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

	var explicitDataDir string
	flag.StringVar(&explicitDataDir, "data-dir", "", "数据目录（保存数据库与主密钥）")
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

	apiServer := api.NewServer(st, mgr, cipher, dataDir, notifierEXE)
	restartCh := apiServer.RegisterRestart()

	// 增量同步发现新邮件时推送给已连接的提醒客户端。
	mgr.OnNewMail = apiServer.PublishNewMail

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

	addr := ":8947"
	log.Printf("Varmail 已启动，正在监听 http://localhost%s", addr)
	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 15 * time.Second,
	}

	// 等待重启信号或服务结束；重启时优雅关闭后由新进程接管。
	serverErrCh := make(chan error, 1)
	go func() {
		// 重启后的新进程可能早于旧进程释放端口，重试绑定约 10 秒。
		var err error
		for i := 0; ; i++ {
			err = srv.ListenAndServe()
			if err != http.ErrServerClosed && i < 20 {
				time.Sleep(500 * time.Millisecond)
				continue
			}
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

// backgroundSync 每 1 分钟为全部账号执行一次增量同步。
func backgroundSync(st *store.Store, mgr *mailbox.Manager) {
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()

	for range ticker.C {
		accounts, err := st.ListAllAccounts()
		if err != nil {
			continue
		}
		for _, a := range accounts {
			func() {
				defer func() { _ = recover() }()
				// 账号正在执行首次收取（可能持续数分钟）时跳过本轮，避免并发同步。
				if _, ok, err := mgr.TrySyncAccount(a); !ok {
					return
				} else if err != nil {
					log.Printf("账号 %s 自动同步失败：%v", a.Email, err)
				}
			}()
		}
	}
}
