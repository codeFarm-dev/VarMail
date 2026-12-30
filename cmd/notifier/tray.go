//go:build windows

// 托盘程序主体：Walk 隐藏主窗口 + NotifyIcon 托盘菜单 + 配置对话框。
package main

import (
	"context"
	"fmt"
	"log"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"

	"varmail/internal/notifiercore"
	"varmail/internal/version"
)

// 状态圆点颜色（walk.Color，与网页端一致）。
var (
	statusGreen = walk.RGB(0x22, 0xC5, 0x5E) // 已连接
	statusAmber = walk.RGB(0xF5, 0xA6, 0x23) // 连接中
	statusRed   = walk.RGB(0xD8, 0x54, 0x3D) // 未连接
)

// trayApp 持有托盘运行期状态。
type trayApp struct {
	cfg *notifiercore.Config
	mw  *walk.MainWindow
	ni  *walk.NotifyIcon
	menu *popMenu // 自绘右键菜单（首次使用时创建，常驻复用）
	settings *settingsUI // 自绘设置窗口（首次使用时创建，常驻复用）

	iconNormal *walk.Icon // 常态图标（白色 V 折线）
	iconUnread *walk.Icon // 有未读时的图标（橙红 V 折线）
	hasUnread  bool       // 当前是否处于未读图标状态（避免重复 SetIcon）
	unreadTotal int       // 最近一次拉取的全账号未读总数

	statusText string                       // 菜单状态行文字
	statusDot  walk.Color                   // 状态行圆点颜色
	accounts   []notifiercore.AccountUnread // 最近一次拉取的邮箱未读摘要

	latestVer   string // GitHub 检测到的最新客户端版本号
	downloadURL string // 对应平台镜像下载站内路径

	batchMu    sync.Mutex
	batchMsgs  []notifiercore.MailMessage
	batchTimer *time.Timer

	streamCancel context.CancelFunc
}

// runTray 启动托盘程序并阻塞，直到用户退出。
func runTray(cfg *notifiercore.Config) error {
	runtime.LockOSThread()

	app := &trayApp{cfg: cfg, statusText: "连接中…", statusDot: statusAmber}

	if err := (MainWindow{
		AssignTo: &app.mw,
		Title:    "万脉邮件提醒",
		Visible:  false,
	}).Create(); err != nil {
		return err
	}
	defer app.mw.Dispose()

	icon, err := makeTrayIcon()
	if err != nil {
		return err
	}
	defer icon.Dispose()
	iconUnread, err := makeUnreadTrayIcon()
	if err != nil {
		return err
	}
	defer iconUnread.Dispose()
	app.iconNormal, app.iconUnread = icon, iconUnread

	if err := app.buildTray(icon); err != nil {
		return err
	}
	defer app.ni.Dispose()

	// 开机自启时 Explorer 托盘可能尚未就绪，短暂重试避免图标注册失败。
	for i := 0; i < 10; i++ {
		if err := app.ni.SetVisible(true); err == nil {
			break
		} else if i == 9 {
			log.Printf("托盘图标显示失败：%v", err)
		} else {
			time.Sleep(500 * time.Millisecond)
		}
	}
	app.restartStream()
	app.startUnreadPoll()
	app.checkClientUpdate()

	// 首次运行（无有效配置）：直接弹出配置窗口。
	if !cfg.Ready() {
		app.openConfig()
	}

	app.mw.Run()
	return nil
}

func (a *trayApp) buildTray(icon *walk.Icon) error {
	ni, err := walk.NewNotifyIcon(a.mw)
	if err != nil {
		return err
	}
	a.ni = ni
	ni.SetIcon(icon)
	ni.SetToolTip(a.composeToolTip())

	// 右键弹自绘菜单（不向原生 ContextMenu 添加任何项：
	// walk 在原生菜单为空时不会弹出，避免两个菜单重叠）
	ni.MouseDown().Attach(func(_, _ int, button walk.MouseButton) {
		switch button {
		case walk.LeftButton:
			a.openWeb()
		case walk.RightButton:
			a.showMenu()
		}
	})
	return nil
}

// buildMenuItems 依据当前状态组织菜单内容：
// 状态/版本信息行（含更新提示） → 邮箱未读分类 → 操作项 → 退出。
func (a *trayApp) buildMenuItems() []popMenuItem {
	items := []popMenuItem{
		{text: a.statusText, info: true, dot: a.statusDot},
		{text: "版本 " + version.Notifier, info: true},
	}
	if a.latestVer != "" && compareVer(a.latestVer, version.Notifier) > 0 {
		items = append(items, popMenuItem{
			text: "发现新版本 v" + a.latestVer + "（点击下载）",
			dot:  statusAmber,
			fn:   a.downloadUpdate,
		})
	}
	items = append(items, popMenuItem{sep: true})
	for _, e := range notifiercore.BuildAccountMenuEntries(a.accounts) {
		it := popMenuItem{text: e.Text, info: e.Info}
		if e.Clickable {
			accID := e.AccountID
			it.fn = func() { a.openWebAccount(accID) }
		}
		items = append(items, it)
	}
	return append(items,
		popMenuItem{sep: true},
		popMenuItem{text: "打开邮件网页", fn: a.openWeb},
		popMenuItem{text: "立即检查新邮件", fn: a.syncNow},
		popMenuItem{text: "免打扰（暂停提醒）", checked: a.cfg.Muted, fn: a.toggleMuted},
		popMenuItem{text: "服务器设置…", fn: a.openConfig},
		popMenuItem{text: "随系统启动", checked: a.cfg.Autostart, fn: a.toggleAutostart},
		popMenuItem{sep: true},
		popMenuItem{text: "退出", fn: a.quit},
	)
}

// composeToolTip 组合托盘悬浮提示：版本 + 连接状态 + 未读总数。
func (a *trayApp) composeToolTip() string {
	return notifiercore.FormatToolTip(version.Notifier, a.statusText, a.unreadTotal)
}

// updateUnreadIcon 按未读总数切换托盘图标（V 折线白↔橙红）并刷新悬浮提示。
// 未读数由 refreshUnreadLabel 拉取后在 UI 线程调用本方法。
func (a *trayApp) updateUnreadIcon() {
	total := notifiercore.TotalUnread(a.accounts)
	a.unreadTotal = total
	want := total > 0
	if want != a.hasUnread {
		a.hasUnread = want
		if want {
			a.ni.SetIcon(a.iconUnread)
		} else {
			a.ni.SetIcon(a.iconNormal)
		}
	}
	a.ni.SetToolTip(a.composeToolTip())
}

// showMenu 在托盘图标旁弹出自绘菜单。
func (a *trayApp) showMenu() {
	// 菜单因点击外部（失焦）刚关闭时，同一次托盘点击不再重弹
	if time.Now().UnixMilli()-menuLastCloseMs.Load() < 350 {
		return
	}
	if a.menu == nil {
		m := &popMenu{}
		a.menu = m
	}
	a.menu.Show(a.buildMenuItems())
}

// syncMenu 菜单开着时刷新其内容（未读数/状态变化后调用）。
func (a *trayApp) syncMenu() {
	if a.menu != nil && a.menu.IsOpen() {
		a.menu.Refresh(a.buildMenuItems())
	}
}

// toggleAutostart 切换开机自启。
func (a *trayApp) toggleAutostart() {
	checked := !a.cfg.Autostart
	if err := setAutostart(checked); err != nil {
		walk.MsgBox(a.mw, "设置失败", err.Error(), walk.MsgBoxIconWarning)
		return
	}
	a.cfg.Autostart = checked
	_ = a.cfg.Save()
}

// quit 退出托盘程序。
func (a *trayApp) quit() {
	if a.streamCancel != nil {
		a.streamCancel()
	}
	walk.App().Exit(0)
}

// restartStream （重新）启动 SSE 事件循环。
func (a *trayApp) restartStream() {
	if a.streamCancel != nil {
		a.streamCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.streamCancel = cancel

	go notifiercore.RunStream(ctx, a.cfg,
		func(connected bool, detail string) {
			a.mw.Synchronize(func() {
				if connected {
					a.statusText, a.statusDot = "已连接", statusGreen
					// 连接成功后刷新一次各邮箱未读数
					a.refreshUnreadLabel()
				} else {
					a.statusText, a.statusDot = "未连接", statusRed
				}
				a.ni.SetToolTip(a.composeToolTip())
				a.syncMenu()
			})
		},
		func(m notifiercore.MailMessage) {
			log.Printf("received mail event account=%q from=%q subject=%q", m.AccountEmail, notifiercore.OrFallback(m.From, m.FromAddr), m.Subject)
			if !a.cfg.Muted {
				a.enqueueNotification(m)
			}
			// 收到新邮件后静默刷新菜单项未读数
			a.refreshUnreadLabel()
		},
	)
}

// enqueueNotification 把短时间内到达的多封邮件在 2.5 秒窗口内合并为一条通知，防止通知轰炸。
func (a *trayApp) enqueueNotification(m notifiercore.MailMessage) {
	a.batchMu.Lock()
	defer a.batchMu.Unlock()
	a.batchMsgs = append(a.batchMsgs, m)
	if a.batchTimer != nil {
		a.batchTimer.Stop()
	}
	a.batchTimer = time.AfterFunc(2500*time.Millisecond, a.flushNotifications)
}

func (a *trayApp) flushNotifications() {
	a.batchMu.Lock()
	msgs := a.batchMsgs
	a.batchMsgs = nil
	a.batchTimer = nil
	a.batchMu.Unlock()
	if len(msgs) == 0 || a.cfg.Muted {
		return
	}
	var target toastTarget
	if len(msgs) == 1 {
		target = toastTarget{
			AccountID: msgs[0].AccountID,
			Mailbox:   msgs[0].Folder,
			UID:       msgs[0].UID,
		}
	}
	title, body := notifiercore.FormatBatchNotification(msgs)
	if err := showToast(title, body, target); err != nil {
		log.Printf("show toast failed: %v", err)
	}
}

func (a *trayApp) openWeb() {
	a.openWebAccount(0)
}

func (a *trayApp) openWebAccount(accID int64) {
	if !a.cfg.Ready() {
		a.openConfig()
		return
	}
	next := ""
	if accID > 0 {
		next = fmt.Sprintf("/?open_acc=%d", accID)
	}
	if err := notifiercore.OpenInBrowserNext(a.cfg, next); err != nil {
		walk.MsgBox(a.mw, "打开失败", err.Error(), walk.MsgBoxIconWarning)
	}
}

func (a *trayApp) toggleMuted() {
	a.cfg.Muted = !a.cfg.Muted
	_ = a.cfg.Save()
	a.syncMenu()
}

func (a *trayApp) syncNow() {
	if !a.cfg.Ready() {
		a.openConfig()
		return
	}
	go func() {
		summary, err := notifiercore.TriggerSync(a.cfg)
		a.mw.Synchronize(func() {
			if err != nil {
				log.Printf("manual sync failed: %v", err)
				return
			}
			a.accounts = summary
			a.updateUnreadIcon()
			a.syncMenu()
		})
	}()
}

func (a *trayApp) checkClientUpdate() {
	if !a.cfg.Ready() {
		return
	}
	go func() {
		latest, dlURL, err := notifiercore.CheckClientUpdate(a.cfg)
		if err != nil || latest == "" {
			return
		}
		a.mw.Synchronize(func() {
			a.latestVer = latest
			a.downloadURL = dlURL
			a.syncMenu()
		})
	}()
}

func (a *trayApp) downloadUpdate() {
	if !a.cfg.Ready() {
		a.openConfig()
		return
	}
	next := a.downloadURL
	if next == "" {
		next = fmt.Sprintf("/download/notifier?os=%s&arch=%s", runtime.GOOS, runtime.GOARCH)
	}
	if err := notifiercore.OpenInBrowserNext(a.cfg, next); err != nil {
		walk.MsgBox(a.mw, "打开下载失败", err.Error(), walk.MsgBoxIconWarning)
	}
}

func compareVer(a, b string) int {
	pa := strings.Split(strings.TrimPrefix(strings.TrimSpace(a), "v"), ".")
	pb := strings.Split(strings.TrimPrefix(strings.TrimSpace(b), "v"), ".")
	n := len(pa)
	if len(pb) > n {
		n = len(pb)
	}
	for i := 0; i < n; i++ {
		var va, vb int
		if i < len(pa) {
			va, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			vb, _ = strconv.Atoi(pb[i])
		}
		if va > vb {
			return 1
		}
		if va < vb {
			return -1
		}
	}
	return 0
}

// refreshUnreadLabel 调服务端拉取各邮箱未读数，更新自绘菜单的邮箱分类
// （文本为"备注名：N 封未读"）；菜单开着时同步重绘。
func (a *trayApp) refreshUnreadLabel() {
	if !a.cfg.Ready() {
		return
	}
	go func() {
		summary, err := notifiercore.FetchAccounts(a.cfg)
		a.mw.Synchronize(func() {
			if err != nil {
				return
			}
			a.accounts = summary
			a.updateUnreadIcon()
			a.syncMenu()
		})
	}()
}

// startUnreadPoll 定时校准菜单未读数。
// 菜单项只在「连接成功」与「收到新邮件」两个时点刷新，用户在网页里读完邮件后
// 服务端未读数已归零，而菜单项仍停在旧值，因此需要按固定间隔重新拉取。
func (a *trayApp) startUnreadPoll() {
	go func() {
		t := time.NewTicker(notifiercore.UnreadPollInterval)
		defer t.Stop()
		for range t.C {
			a.refreshUnreadLabel()
		}
	}()
}

// openConfig 打开自绘设置窗口（非模态，窗口常驻复用）。
func (a *trayApp) openConfig() {
	if a.settings == nil {
		a.settings = newSettingsUI(a)
	}
	a.settings.Show()
}
