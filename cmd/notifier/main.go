//go:build windows

// Command varmail-notifier 是 Varmail 的 Windows 新邮件提醒客户端：
// 常驻系统托盘，通过 SSE 接收新邮件事件并弹出 Toast，点击通知后
// 以一次性令牌打开浏览器并自动登录 Web 端。
package main

import (
	"log"
	"os"
	"strings"
)

func main() {
	// 自定义协议激活：varmail-notifier.exe "varmailnotifier://open"
	if len(os.Args) >= 2 && strings.HasPrefix(strings.ToLower(os.Args[1]), protocolScheme+"://") {
		handleProtocolActivate()
		return
	}

	// 单实例：已有托盘运行则直接退出。
	release := singleInstance()
	if release == nil {
		return
	}
	defer release()

	initLogFile()

	cfg, err := loadConfig()
	if err != nil {
		log.Printf("读取配置失败：%v", err)
		cfg = &Config{}
	}

	// 幂等注册自定义 URL 协议（Toast 点击依赖）。
	if err := registerProtocol(); err != nil {
		log.Printf("注册协议失败：%v", err)
	}

	if err := runTray(cfg); err != nil {
		log.Fatal(err)
	}
}

// handleProtocolActivate 处理通知点击：读取配置 → 换取令牌 → 浏览器打开。
func handleProtocolActivate() {
	initLogFile()

	cfg, err := loadConfig()
	if err != nil {
		log.Printf("协议激活：读取配置失败：%v", err)
		return
	}
	if !cfg.Ready() {
		log.Printf("协议激活：配置不完整，忽略")
		return
	}
	if err := openInBrowser(cfg); err != nil {
		log.Printf("协议激活：打开浏览器失败：%v", err)
	}
}

// initLogFile 将日志写入配置目录，便于排查问题。
func initLogFile() {
	dir, err := configDir()
	if err != nil {
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	f, err := os.OpenFile(dir+string(os.PathSeparator)+"notifier.log",
		os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	log.SetOutput(f)
	log.SetFlags(log.LstdFlags | log.Lshortfile)
}
