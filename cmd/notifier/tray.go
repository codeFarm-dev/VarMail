//go:build windows

// 托盘程序主体：Walk 隐藏主窗口 + NotifyIcon 托盘菜单 + 配置对话框。
package main

import (
	"context"
	"fmt"
	"log"
	"runtime"
	"strings"
	"time"

	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"

	"varmail/internal/version"
)

// unreadPollInterval 是托盘菜单未读数的轮询间隔。
const unreadPollInterval = 30 * time.Second

// 状态圆点颜色（walk.Color，与网页端一致）。
var (
	statusGreen = walk.RGB(0x22, 0xC5, 0x5E) // 已连接
	statusAmber = walk.RGB(0xF5, 0xA6, 0x23) // 连接中
	statusRed   = walk.RGB(0xD8, 0x54, 0x3D) // 未连接
)

// trayApp 持有托盘运行期状态。
type trayApp struct {
	cfg *Config
	mw  *walk.MainWindow
	ni  *walk.NotifyIcon
	menu *popMenu // 自绘右键菜单（首次使用时创建，常驻复用）

	statusText string    // 菜单状态行文字
	statusDot  walk.Color // 状态行圆点颜色
	accounts   []accountUnread // 最近一次拉取的邮箱未读摘要

	streamCancel context.CancelFunc
}

// runTray 启动托盘程序并阻塞，直到用户退出。
func runTray(cfg *Config) error {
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

	if err := app.buildTray(icon); err != nil {
		return err
	}
	defer app.ni.Dispose()

	app.ni.SetVisible(true)
	app.restartStream()
	app.startUnreadPoll()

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
	ni.SetToolTip("万脉邮件提醒 " + version.Notifier)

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
// 状态/版本信息行 → 邮箱未读分类 → 打开网页/设置/随系统启动 → 退出。
func (a *trayApp) buildMenuItems() []popMenuItem {
	items := []popMenuItem{
		{text: a.statusText, info: true, dot: a.statusDot},
		{text: "版本 " + version.Notifier, info: true},
		{sep: true},
	}
	if len(a.accounts) == 0 {
		items = append(items, popMenuItem{text: "（暂无邮箱账号）", info: true})
	}
	for _, s := range a.accounts {
		name := orFallback(s.Remark, s.Email)
		text := fmt.Sprintf("%s：无未读", name)
		if s.Unread > 0 {
			text = fmt.Sprintf("%s：%d 封未读", name, s.Unread)
		}
		items = append(items, popMenuItem{text: text, fn: a.openWeb}) // 点击任意邮箱项直接打开网页
	}
	return append(items,
		popMenuItem{sep: true},
		popMenuItem{text: "打开邮件网页", fn: a.openWeb},
		popMenuItem{text: "服务器设置…", fn: a.openConfig},
		popMenuItem{text: "随系统启动", checked: a.cfg.Autostart, fn: a.toggleAutostart},
		popMenuItem{sep: true},
		popMenuItem{text: "退出", fn: a.quit},
	)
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
	_ = a.cfg.save()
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

	go runStream(ctx, a.cfg,
		func(connected bool, detail string) {
			a.mw.Synchronize(func() {
				if connected {
					a.statusText, a.statusDot = "已连接", statusGreen
					a.ni.SetToolTip("万脉邮件提醒 " + version.Notifier + " · 已连接")
					// 连接成功后刷新一次各邮箱未读数
					a.refreshUnreadLabel()
				} else {
					a.statusText, a.statusDot = "未连接", statusRed
					a.ni.SetToolTip("万脉邮件提醒 " + version.Notifier + " · 未连接")
				}
				a.syncMenu()
			})
		},
		func(m mailMessage) {
			log.Printf("received mail event account=%q from=%q subject=%q", m.AccountEmail, orFallback(m.From, m.FromAddr), m.Subject)
			body := m.Subject
			if body == "" {
				body = "（无主题）"
			}
			// 标题格式：新邮件 → 邮箱地址：发件人（让用户一眼看出是哪个邮箱收到的）
			title := "新邮件"
			if m.AccountEmail != "" {
				title += " → " + m.AccountEmail
			}
			title += "：" + orFallback(m.From, m.FromAddr)
			if err := showToast(title, body); err != nil {
				log.Printf("show toast failed: %v", err)
			}
			// 收到新邮件后静默刷新菜单项未读数
			a.refreshUnreadLabel()
		},
	)
}

func (a *trayApp) openWeb() {
	if !a.cfg.Ready() {
		a.openConfig()
		return
	}
	if err := openInBrowser(a.cfg); err != nil {
		walk.MsgBox(a.mw, "打开失败", err.Error(), walk.MsgBoxIconWarning)
	}
}

// refreshUnreadLabel 调服务端拉取各邮箱未读数，更新自绘菜单的邮箱分类
// （文本为"备注名：N 封未读"）；菜单开着时同步重绘。
func (a *trayApp) refreshUnreadLabel() {
	if !a.cfg.Ready() {
		return
	}
	go func() {
		summary, err := fetchAccounts(a.cfg)
		a.mw.Synchronize(func() {
			if err != nil {
				return
			}
			a.accounts = summary
			a.syncMenu()
		})
	}()
}

// startUnreadPoll 定时校准菜单未读数。
// 菜单项只在「连接成功」与「收到新邮件」两个时点刷新，用户在网页里读完邮件后
// 服务端未读数已归零，而菜单项仍停在旧值，因此需要按固定间隔重新拉取。
func (a *trayApp) startUnreadPoll() {
	go func() {
		t := time.NewTicker(unreadPollInterval)
		defer t.Stop()
		for range t.C {
			a.refreshUnreadLabel()
		}
	}()
}

// openConfig 打开服务器设置对话框（模态）。
func (a *trayApp) openConfig() {
	var (
		serverLE, userLE, passLE *walk.LineEdit
		startCB                  *walk.CheckBox
		resultLB                 *walk.Label
		dlg                      *walk.Dialog
	)
	pass, _ := a.cfg.password()

	if err := (Dialog{
		AssignTo:  &dlg,
		Title:     "万脉邮件提醒 · 设置",
		MinSize:   Size{Width: 370, Height: 270},
		Layout:    VBox{Spacing: 9, Margins: Margins{Left: 14, Top: 12, Right: 14, Bottom: 12}},
		FixedSize: false,
		Children: []Widget{
			Label{Text: "服务器地址（IP:端口）"},
			LineEdit{AssignTo: &serverLE, Text: a.cfg.Server,
				CueBanner: "例如 192.168.1.10:8947"},
			Label{Text: "用户名"},
			LineEdit{AssignTo: &userLE, Text: a.cfg.Username},
			Label{Text: "密码"},
			LineEdit{AssignTo: &passLE, Text: pass, PasswordMode: true},
			CheckBox{AssignTo: &startCB, Text: "随系统启动", Checked: a.cfg.Autostart},
			PushButton{
				Text: "测试连接",
				OnClicked: func() {
					c := buildDraftConfig(serverLE.Text(), userLE.Text(), passLE.Text())
					resultLB.SetText("正在测试…")
					go func() {
						err := testServer(c)
						a.mw.Synchronize(func() {
							if err != nil {
								resultLB.SetText("连接失败：" + err.Error())
							} else {
								resultLB.SetText("连接成功，账号密码有效")
							}
						})
					}()
				},
			},
			Label{AssignTo: &resultLB, Text: ""},
			Composite{
				Layout: HBox{MarginsZero: true},
				Children: []Widget{
					HSpacer{},
					PushButton{
						Text: "保存并连接",
						OnClicked: func() {
							c := buildDraftConfig(serverLE.Text(), userLE.Text(), passLE.Text())
							if err := validateConfig(c); err != nil {
								walk.MsgBox(a.mw, "信息不完整", err.Error(), walk.MsgBoxIconWarning)
								return
							}
							resultLB.SetText("正在连接…")
							if err := testServer(c); err != nil {
								walk.MsgBox(a.mw, "无法连接", err.Error(), walk.MsgBoxIconExclamation)
								resultLB.SetText("连接失败：" + err.Error())
								return
							}
							c.Autostart = startCB.Checked()
							if err := setAutostart(c.Autostart); err != nil {
								walk.MsgBox(a.mw, "开机启动设置失败", err.Error(), walk.MsgBoxIconWarning)
							}
							if err := c.save(); err != nil {
								walk.MsgBox(a.mw, "保存失败", err.Error(), walk.MsgBoxIconError)
								return
							}
							*a.cfg = *c
							a.restartStream()
							dlg.Accept()
						},
					},
					PushButton{
						Text:      "取消",
						OnClicked: func() { dlg.Cancel() },
					},
				},
			},
		},
	}).Create(a.mw); err == nil {
		dlg.Run()
	}
}

func orFallback(v, fallback string) string {
	if strings.TrimSpace(v) != "" {
		return v
	}
	return fallback
}
