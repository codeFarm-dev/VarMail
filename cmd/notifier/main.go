//go:build windows

// Command varmail-notifier 是 Varmail 的 Windows 新邮件提醒客户端：
// 常驻系统托盘，通过 SSE 接收新邮件事件并弹出原生 WinRT Toast，点击通知后
// 以一次性令牌打开浏览器并直达对应邮件，或直接标记为已读。
package main

import (
	"fmt"
	"log"
	"net/url"
	"os"
	"strconv"
	"strings"

	"varmail/internal/notifiercore"
)

func main() {
	// 自定义协议激活：varmailnotifier://open?... 或 varmailnotifier://read?...
	if len(os.Args) >= 2 && strings.HasPrefix(strings.ToLower(os.Args[1]), protocolScheme+"://") {
		handleProtocolActivate(os.Args[1])
		return
	}

	// 单实例：已有托盘运行则直接退出。
	release := singleInstance()
	if release == nil {
		return
	}
	defer release()

	notifiercore.InitLogFile()

	cfg, err := notifiercore.LoadConfig()
	if err != nil {
		log.Printf("读取配置失败：%v", err)
		cfg = &notifiercore.Config{}
	}

	// 幂等注册自定义 URL 协议（Toast 点击依赖）与 AppUserModelID（通知标题与图标）。
	if err := registerProtocol(); err != nil {
		log.Printf("注册协议失败：%v", err)
	}
	if err := registerAppUserModelID(); err != nil {
		log.Printf("注册通知应用标识失败：%v", err)
	}
	// 若配置已开启开机自启，启动时自动校正注册表路径（兼容程序重命名/升级/移动目录）。
	if cfg.Autostart {
		if err := setAutostart(true); err != nil {
			log.Printf("同步开机自启失败：%v", err)
		}
	}

	if err := runTray(cfg); err != nil {
		log.Fatal(err)
	}
}

// handleProtocolActivate 处理通知点击或操作按钮：
// - varmailnotifier://open?acc=...&mb=...&uid=... → 自动登录并直达该封邮件
// - varmailnotifier://read?acc=...&mb=...&uid=... → 直接调用服务端标为已读
func handleProtocolActivate(rawURL string) {
	notifiercore.InitLogFile()

	cfg, err := notifiercore.LoadConfig()
	if err != nil {
		log.Printf("协议激活：读取配置失败：%v", err)
		return
	}
	if !cfg.Ready() {
		log.Printf("协议激活：配置不完整，忽略")
		return
	}

	u, err := url.Parse(rawURL)
	if err != nil {
		_ = notifiercore.OpenInBrowser(cfg)
		return
	}
	q := u.Query()
	accID, _ := strconv.ParseInt(q.Get("acc"), 10, 64)
	mb := q.Get("mb")
	uid64, _ := strconv.ParseUint(q.Get("uid"), 10, 32)
	uid := uint32(uid64)

	if strings.EqualFold(u.Host, "read") && accID > 0 && uid > 0 {
		if err := notifiercore.MarkMessageRead(cfg, accID, mb, uid); err != nil {
			log.Printf("协议激活：标记已读失败：%v", err)
		}
		return
	}

	next := ""
	if accID > 0 {
		nq := url.Values{}
		nq.Set("open_acc", fmt.Sprintf("%d", accID))
		if mb != "" {
			nq.Set("open_mb", mb)
		}
		if uid > 0 {
			nq.Set("open_uid", fmt.Sprintf("%d", uid))
		}
		next = "/?" + nq.Encode()
	}
	if err := notifiercore.OpenInBrowserNext(cfg, next); err != nil {
		log.Printf("协议激活：打开浏览器失败：%v", err)
	}
}
