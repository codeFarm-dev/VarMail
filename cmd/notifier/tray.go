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

// trayApp 持有托盘运行期状态。
type trayApp struct {
	cfg *Config
	mw  *walk.MainWindow
	ni  *walk.NotifyIcon

	statusAction    *walk.Action
	configAction   *walk.Action            // 锚点：动态邮箱项插在它之前
	accountActions []*walk.Action         // 各邮箱动态菜单项
	accSepAction   *walk.Action           // 邮箱分类与操作分类之间的分隔线
	streamCancel   context.CancelFunc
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

	a.statusAction = walk.NewAction()
	a.statusAction.SetText("连接中…")
	a.statusAction.SetImage(dotIcon(dotAmber))
	// 注意：不要 SetEnabled(false)——Windows 会把禁用菜单项的图标和文字
	// 整体灰度化，彩色状态圆点会显示成灰色。状态项无点击动作，保持启用。

	// 版本信息项：与状态项一样仅作展示，不挂点击动作，保持文字颜色正常。
	verAction := walk.NewAction()
	verAction.SetText("版本 " + version.Notifier)

	openAction := walk.NewAction()
	openAction.SetText("打开邮件网页")
	openAction.Triggered().Attach(a.openWeb)

	a.configAction = walk.NewAction()
	a.configAction.SetText("服务器设置…")
	a.configAction.Triggered().Attach(a.openConfig)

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
	actions.Add(verAction)
	actions.Add(walk.NewSeparatorAction())
	// 邮箱未读分类（动态项插入点）与「打开网页/设置/启动」操作分类之间用分隔线隔开
	a.accSepAction = walk.NewSeparatorAction()
	actions.Add(a.accSepAction)
	actions.Add(openAction)
	actions.Add(a.configAction)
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
					a.ni.SetToolTip("万脉邮件提醒 " + version.Notifier + " · 已连接")
					// 连接成功后刷新一次各邮箱未读数
					a.refreshUnreadLabel()
				default:
					a.statusAction.SetText("未连接")
					a.statusAction.SetImage(dotIcon(dotRed))
					a.ni.SetToolTip("万脉邮件提醒 " + version.Notifier + " · 未连接")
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

// refreshUnreadLabel 调服务端拉取各邮箱未读数，动态更新右键菜单：
// 在邮箱分类与操作分类之间的分隔线之前插入每个邮箱一项
// （文本为"备注名：N 封未读"），每次刷新前先删除旧动态项。
// 无邮箱时插入"暂无邮箱账号"占位项。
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
			actions := a.ni.ContextMenu().Actions()
			// 删除旧动态项
			for _, act := range a.accountActions {
				_ = actions.Remove(act)
			}
			a.accountActions = nil
			// 在邮箱/操作分类分隔线之前插入新动态项
			sepIdx := actions.Index(a.accSepAction)
			if sepIdx < 0 {
				return
			}
			if len(summary) == 0 {
				ph := walk.NewAction()
				ph.SetText("（暂无邮箱账号）")
				ph.SetEnabled(false)
				actions.Insert(sepIdx, ph)
				a.accountActions = []*walk.Action{ph}
				return
			}
			for i, s := range summary {
				name := s.Remark
				if name == "" {
					name = s.Email
				}
				var text string
				if s.Unread > 0 {
					text = fmt.Sprintf("%s：%d 封未读", name, s.Unread)
				} else {
					text = fmt.Sprintf("%s：无未读", name)
				}
				act := walk.NewAction()
				act.SetText(text)
				act.Triggered().Attach(a.openWeb) // 点击任意邮箱项直接打开网页
				actions.Insert(sepIdx+i, act)
				a.accountActions = append(a.accountActions, act)
			}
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
