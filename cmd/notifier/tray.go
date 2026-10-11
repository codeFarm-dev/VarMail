//go:build windows

// 托盘程序主体：Walk 隐藏主窗口 + NotifyIcon 托盘菜单 + 配置对话框。
package main

import (
	"context"
	"log"
	"runtime"
	"strings"

	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"
)

// trayApp 持有托盘运行期状态。
type trayApp struct {
	cfg *Config
	mw  *walk.MainWindow
	ni  *walk.NotifyIcon

	statusAction *walk.Action
	streamCancel context.CancelFunc
}

// runTray 启动托盘程序并阻塞，直到用户退出。
func runTray(cfg *Config) error {
	runtime.LockOSThread()

	app := &trayApp{cfg: cfg}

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
	ni.SetToolTip("万脉邮件提醒")

	a.statusAction = walk.NewAction()
	a.statusAction.SetText("连接中…")
	a.statusAction.SetImage(dotIcon(dotAmber))
	// 注意：不要 SetEnabled(false)——Windows 会把禁用菜单项的图标和文字
	// 整体灰度化，彩色状态圆点会显示成灰色。状态项无点击动作，保持启用。

	openAction := walk.NewAction()
	openAction.SetText("打开邮件网页")
	openAction.Triggered().Attach(a.openWeb)

	configAction := walk.NewAction()
	configAction.SetText("服务器设置…")
	configAction.Triggered().Attach(a.openConfig)

	autoAction := walk.NewAction()
	autoAction.SetText("随系统启动")
	autoAction.SetCheckable(true)
	autoAction.SetChecked(a.cfg.Autostart)
	autoAction.Triggered().Attach(func() {
		checked := autoAction.Checked()
		if err := setAutostart(checked); err != nil {
			walk.MsgBox(a.mw, "设置失败", err.Error(), walk.MsgBoxIconWarning)
			autoAction.SetChecked(!checked)
			return
		}
		a.cfg.Autostart = checked
		_ = a.cfg.save()
	})

	quitAction := walk.NewAction()
	quitAction.SetText("退出")
	quitAction.Triggered().Attach(func() {
		if a.streamCancel != nil {
			a.streamCancel()
		}
		walk.App().Exit(0)
	})

	actions := ni.ContextMenu().Actions()
	actions.Add(a.statusAction)
	actions.Add(walk.NewSeparatorAction())
	actions.Add(openAction)
	actions.Add(configAction)
	actions.Add(autoAction)
	actions.Add(walk.NewSeparatorAction())
	actions.Add(quitAction)

	// 左键点击托盘图标直接打开网页。
	ni.MouseDown().Attach(func(_, _ int, button walk.MouseButton) {
		if button == walk.LeftButton {
			a.openWeb()
		}
	})
	return nil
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
				switch {
				case connected:
					a.statusAction.SetText("已连接")
					a.statusAction.SetImage(dotIcon(dotGreen))
					a.ni.SetToolTip("万脉邮件提醒 · 已连接")
				default:
					a.statusAction.SetText("未连接")
					a.statusAction.SetImage(dotIcon(dotRed))
					a.ni.SetToolTip("万脉邮件提醒 · 未连接")
				}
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
