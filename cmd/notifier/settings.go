//go:build windows

// 自绘设置窗口：与托盘菜单同一套卡片式视觉——白底圆角卡片、自绘标题栏
// （品牌 logo + 标题 + 关闭按钮，可拖动窗口）、品牌色主按钮 + 描边幽灵按钮。
// 输入行仍用原生 LineEdit/CheckBox（输入法与选词体验），窗口框架与按钮全自绘。
// 窗口尺寸固定（无边框不可拉伸）；Esc 关闭、Enter 保存。
package main

import (
	"time"

	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"
	"github.com/lxn/win"

	"varmail/internal/notifiercore"
)

// 按钮交互态（窗口每次打开时复位）。
type cbtnState struct {
	hover   bool
	pressed bool
}

// 设置窗口专用配色（与菜单同一视觉体系）。
var (
	clrWhite       = walk.RGB(0xFF, 0xFF, 0xFF)
	clrBtnBorder   = walk.RGB(0xDC, 0xE1, 0xE6) // 幽灵按钮描边
	clrAccentHover = walk.RGB(0x0A, 0x76, 0x67) // 主按钮悬停
	clrAccentPress = walk.RGB(0x08, 0x63, 0x57) // 主按钮按下
	clrOK          = walk.RGB(0x0B, 0x84, 0x72) // 结果行-成功
	clrErr         = walk.RGB(0xD8, 0x54, 0x3D) // 结果行-失败
)

// settingsUI 是常驻复用的设置窗口（首次打开时创建，之后 Show/Hide 复用）。
type settingsUI struct {
	app *trayApp
	mw  *walk.MainWindow

	serverLE, userLE, passLE *walk.LineEdit
	autostartCB              *walk.CheckBox
	resultLB                 *walk.Label
	titleCw                  *walk.CustomWidget

	saveCw, testCw, cancelCw *walk.CustomWidget
	saveSt, testSt, cancelSt cbtnState
	xHover                   bool // 标题栏关闭按钮悬停态

	font     *walk.Font // 9pt 正文
	fontBold *walk.Font // 10pt 标题
	brand    *walk.Icon // 标题栏 logo

	s    float64 // DPI 缩放
	w, h int     // 客户区像素尺寸
	open bool
}

func newSettingsUI(app *trayApp) *settingsUI {
	return &settingsUI{app: app}
}

// Show 打开（或聚焦已打开的）设置窗口，并用当前配置刷新表单。
func (st *settingsUI) Show() {
	if st.mw == nil {
		if err := st.create(); err != nil {
			walk.MsgBox(nil, "错误", "创建设置窗口失败："+err.Error(), walk.MsgBoxIconError)
			return
		}
	}
	if st.open {
		win.SetForegroundWindow(st.mw.Handle())
		return
	}
	st.loadValues()
	st.centerAndShow()
}

func (st *settingsUI) close() {
	st.open = false
	st.mw.Hide()
}

// loadValues 把当前配置写入表单并复位交互态。
func (st *settingsUI) loadValues() {
	pass, _ := st.app.cfg.Password()
	st.serverLE.SetText(st.app.cfg.Server)
	st.userLE.SetText(st.app.cfg.Username)
	st.passLE.SetText(pass)
	st.autostartCB.SetChecked(st.app.cfg.Autostart)
	st.setResult("", menuClrInk2)
	st.saveSt, st.testSt, st.cancelSt = cbtnState{}, cbtnState{}, cbtnState{}
	st.xHover = false
}

// setResult 更新结果行文字与颜色（须在 UI 线程调用）。
func (st *settingsUI) setResult(text string, clr walk.Color) {
	st.resultLB.SetText(text)
	st.resultLB.SetTextColor(clr)
}

// contentMinHeight 返回当前布局内容所需的最小外框高度（原生像素）。
// walk 表单约束窗口大小时用的是同一棵布局树（FormBase.SetBoundsPixels），
// 因此这里测得的高度与实际布局结果一致。
func (st *settingsUI) contentMinHeight() int {
	item := walk.CreateLayoutItemsForContainer(st.mw)
	client := item.MinSizeForSize(walk.Size{Width: st.w, Height: 0})
	b, cb := st.mw.BoundsPixels(), st.mw.ClientBoundsPixels()
	return client.Height + b.Height - cb.Height
}

// centerAndShow 居中显示窗口并应用圆角。
func (st *settingsUI) centerAndShow() {
	hwnd := st.mw.Handle()
	sw, sh := int(win.GetSystemMetrics(win.SM_CXSCREEN)), int(win.GetSystemMetrics(win.SM_CYSCREEN))
	x, y := (sw-st.w)/2, (sh-st.h)*2/5
	st.mw.SetBoundsPixels(walk.Rectangle{X: x, Y: y, Width: st.w, Height: st.h})
	st.mw.Show()
	win.SetForegroundWindow(hwnd)
	applyMenuRoundCorners(hwnd, int32(st.w), int32(st.h))
	st.open = true
	st.serverLE.SetFocus()
	// fitHeight 的预显示测量偏小（原生控件度量未就绪），窗口先按近似高度显示；
	// walk 首次布局异步完成后度量才准确，届时收紧到真实内容高度（只改高度，
	// 位置不变），避免窗口底部留大片空白或结果行被压缩。
	time.AfterFunc(100*time.Millisecond, func() {
		st.mw.Synchronize(func() {
			if !st.open {
				return
			}
			if h := st.contentMinHeight(); h > 0 && h != st.h {
				st.h = h
				st.mw.SetBoundsPixels(walk.Rectangle{X: x, Y: y, Width: st.w, Height: st.h})
				applyMenuRoundCorners(hwnd, int32(st.w), int32(st.h))
			}
		})
	})
}

// create 用 declarative 构建窗口骨架（仅执行一次，须在 UI 线程调用）。
func (st *settingsUI) create() error {
	var err error
	if st.brand, err = walk.NewIconFromImage(notifiercore.RenderBrandIcon(64, notifiercore.NormalLineRGB)); err != nil {
		return err
	}

	var saveCw, testCw, cancelCw *walk.CustomWidget
	err = (MainWindow{
		AssignTo:   &st.mw,
		Title:      "万脉邮件提醒 · 设置",
		Visible:    false,
		Font:       Font{Family: "Segoe UI", PointSize: 9},
		Background: SolidColorBrush{Color: menuClrBg},
		Layout:     VBox{MarginsZero: true, Spacing: 0},
		Children: []Widget{
			// 自绘标题栏：logo + 标题 + 关闭按钮，可拖动窗口
			CustomWidget{
				AssignTo:    &st.titleCw,
				MinSize:     Size{Height: 48},
				MaxSize:     Size{Height: 48},
				PaintMode:   PaintBuffered,
				PaintPixels: st.paintTitle,
				OnMouseMove: st.titleMouseMove,
				OnMouseDown: st.titleMouseDown,
			},
			Composite{
				Layout: VBox{
					Margins: Margins{Left: 26, Top: 18, Right: 26, Bottom: 22},
					Spacing: 8,
				},
				Children: []Widget{
					Label{Text: "服务器地址（IP:端口）", TextColor: menuClrInk2},
					LineEdit{AssignTo: &st.serverLE, CueBanner: "例如 varmail.codefarm.site 或 192.168.1.10:8947"},
					Label{Text: "用户名", TextColor: menuClrInk2},
					LineEdit{AssignTo: &st.userLE},
					Label{Text: "密码", TextColor: menuClrInk2},
					LineEdit{AssignTo: &st.passLE, PasswordMode: true},
					// walk 布局对按钮类控件（无横向贪婪标志）默认水平居中放置，
					// 设置界面应左对齐（AlignHNearVNear = 左对齐）
					CheckBox{AssignTo: &st.autostartCB, Text: "随系统启动", Alignment: AlignHNearVNear},
					// 结果行用固定高度容器承载：walk 布局会跳过理想尺寸为 0×0 且
					// 无布局标志的项，裸 Label 空文本时（ideal 0×0）会被整体移出
					// 布局导致按钮行跳动；Composite 自带 Growable 标志且行高恒定。
					// 容器默认水平居中，需显式左对齐与上方控件对齐。
					Composite{
						MinSize:   Size{Height: 15},
						MaxSize:   Size{Height: 15},
						Alignment: AlignHNearVNear,
						Layout:    HBox{MarginsZero: true},
						Children: []Widget{
							Label{AssignTo: &st.resultLB, Text: "", TextColor: menuClrInk2},
						},
					},
					// 按钮行紧跟内容；窗口高度按内容自适应（contentMinHeight + 显示后收紧）
					Composite{
						MinSize: Size{Height: 32},
						MaxSize: Size{Height: 32},
						Layout:  HBox{MarginsZero: true, Spacing: 8},
						Children: []Widget{
							st.customBtn(&testCw, &st.testSt, "测试连接", false, st.testConn),
							HSpacer{},
							st.customBtn(&cancelCw, &st.cancelSt, "取 消", false, st.close),
							st.customBtn(&saveCw, &st.saveSt, "保存并连接", true, st.saveAndConnect),
						},
					},
				},
			},
		},
	}).Create()
	if err != nil {
		return err
	}
	st.saveCw, st.testCw, st.cancelCw = saveCw, testCw, cancelCw

	// 无边框卡片窗：去标题栏边框，不进任务栏/Alt-Tab
	hwnd := st.mw.Handle()
	win.SetWindowLongPtr(hwnd, win.GWL_STYLE, uintptr(win.WS_POPUP))
	win.SetWindowLongPtr(hwnd, win.GWL_EXSTYLE, uintptr(win.WS_EX_TOOLWINDOW))
	win.SetWindowPos(hwnd, 0, 0, 0, 0, 0,
		win.SWP_NOMOVE|win.SWP_NOSIZE|win.SWP_NOZORDER|win.SWP_FRAMECHANGED)

	st.s = float64(st.mw.DPI()) / 96.0
	st.w = int(380 * st.s)
	// 显示前原生控件（复选框等）主题度量未就绪，此高度是近似值；
	// centerAndShow 在首次布局完成后会按真实最小高度再收紧一次。
	st.h = st.contentMinHeight()
	st.font, _ = walk.NewFont("Segoe UI", 9, 0)
	st.fontBold, _ = walk.NewFont("Segoe UI", 10, walk.FontBold)

	st.mw.KeyDown().Attach(func(key walk.Key) {
		switch key {
		case walk.KeyEscape:
			st.close()
		case walk.KeyReturn:
			st.saveAndConnect()
		}
	})
	return nil
}

// ---- 标题栏 ----

// paintTitle 绘制标题栏：底色、logo、标题、关闭按钮（悬停胶囊）。
// 注意：几何一律用 updateBounds（本控件的实际区域）。canvas.BoundsPixels()
// 返回的是屏幕尺寸（GetDeviceCaps HORZRES/VERTRES），用它定位会把内容画出控件。
func (st *settingsUI) paintTitle(canvas *walk.Canvas, b walk.Rectangle) error {
	s := st.s
	canvas.FillRectanglePixels(menuBrush(menuClrBg), b)
	canvas.FillRectanglePixels(menuBrush(menuClrSep),
		walk.Rectangle{X: b.X, Y: b.Y + b.Height - 1, Width: b.Width, Height: 1})

	logo := int(22 * s)
	_ = canvas.DrawImageStretched(st.brand, walk.Rectangle{
		X: b.X + int(18*s), Y: b.Y + (b.Height-logo)/2, Width: logo, Height: logo,
	})
	// 标题从 logo 右侧起画
	tb := walk.Rectangle{
		X: b.X + int(18*s) + logo + int(10*s), Y: b.Y,
		Width: b.Width - int(28*s) - logo, Height: b.Height,
	}
	_ = canvas.DrawTextPixels("万脉邮件提醒 · 设置", st.fontBold, menuClrInk, tb,
		walk.TextLeft|walk.TextVCenter|walk.TextSingleLine)

	if st.xHover {
		fillRoundRectGDI(canvas.HDC(),
			b.X+b.Width-int(40*s), b.Y+int(8*s), b.X+b.Width-int(8*s), b.Y+b.Height-int(8*s), int(6*s), menuClrHover)
	}
	xb := walk.Rectangle{X: b.X + b.Width - int(40*s), Y: b.Y, Width: int(32*s), Height: b.Height}
	_ = canvas.DrawTextPixels("✕", st.font, menuClrInk2, xb,
		walk.TextCenter|walk.TextVCenter|walk.TextSingleLine)
	return nil
}

// titleMouseMove 跟踪关闭按钮悬停态。
func (st *settingsUI) titleMouseMove(x, _ int, _ walk.MouseButton) {
	inX := x >= st.titleCw.WidthPixels()-int(40*st.s)
	if inX != st.xHover {
		st.xHover = inX
		_ = st.titleCw.Invalidate()
	}
}

// titleMouseDown 关闭按钮命中即关窗；其余区域整体拖动窗口。
func (st *settingsUI) titleMouseDown(x, _ int, button walk.MouseButton) {
	if button != walk.LeftButton {
		return
	}
	if x >= st.titleCw.WidthPixels()-int(40*st.s) {
		st.close()
		return
	}
	hwnd := st.mw.Handle()
	win.ReleaseCapture()
	win.SendMessage(hwnd, win.WM_NCLBUTTONDOWN, win.HTCAPTION, 0)
}

// ---- 自绘按钮 ----

// customBtn 生成自绘按钮的 declarative 描述（固定尺寸、像素绘制、悬停/按下态）。
func (st *settingsUI) customBtn(assign **walk.CustomWidget, s *cbtnState, text string, accent bool, onClick func()) CustomWidget {
	moveH := func(x, y int, _ walk.MouseButton) {
		cw := *assign
		if cw == nil {
			return
		}
		hit := x >= 0 && y >= 0 && x < cw.WidthPixels() && y < cw.HeightPixels()
		if s.hover != hit {
			s.hover = hit
			_ = cw.Invalidate()
		}
	}
	downH := func(x, y int, _ walk.MouseButton) {
		cw := *assign
		if cw == nil || s.pressed {
			return
		}
		s.pressed = true
		_ = cw.Invalidate()
	}
	upH := func(x, y int, _ walk.MouseButton) {
		cw := *assign
		if cw == nil {
			return
		}
		was := s.pressed
		s.pressed = false
		hit := x >= 0 && y >= 0 && x < cw.WidthPixels() && y < cw.HeightPixels()
		_ = cw.Invalidate()
		if was && hit {
			onClick()
		}
	}
	return CustomWidget{
		AssignTo:    assign,
		MinSize:     Size{Width: btnWidth(text, accent), Height: 32},
		MaxSize:     Size{Width: btnWidth(text, accent), Height: 32},
		PaintMode:   PaintBuffered,
		PaintPixels: st.paintBtn(s, text, accent),
		OnMouseMove: moveH,
		OnMouseDown: downH,
		OnMouseUp:   upH,
	}
}

func btnWidth(text string, accent bool) int {
	if accent {
		return 116
	}
	if text == "测试连接" {
		return 96
	}
	return 88
}

// paintBtn 生成按钮绘制函数：主按钮品牌实底，幽灵按钮描边白底。
// 几何用 updateBounds（控件实际区域），不能用 canvas.BoundsPixels()（屏幕尺寸）。
func (st *settingsUI) paintBtn(s *cbtnState, text string, accent bool) walk.PaintFunc {
	return func(canvas *walk.Canvas, b walk.Rectangle) error {
		hdc := canvas.HDC()
		r := int(8 * st.s)
		if accent {
			clr := menuClrAccent
			if s.pressed {
				clr = clrAccentPress
			} else if s.hover {
				clr = clrAccentHover
			}
			fillRoundRectGDI(hdc, b.X, b.Y, b.X+b.Width, b.Y+b.Height, r, clr)
			_ = canvas.DrawTextPixels(text, st.font, clrWhite, b,
				walk.TextCenter|walk.TextVCenter|walk.TextSingleLine)
			return nil
		}
		// 描边样式：先画边框色整块，再内缩 1px 画底色
		fillRoundRectGDI(hdc, b.X, b.Y, b.X+b.Width, b.Y+b.Height, r, clrBtnBorder)
		bg := menuClrBg
		if s.hover || s.pressed {
			bg = menuClrHover
		}
		fillRoundRectGDI(hdc, b.X+1, b.Y+1, b.X+b.Width-1, b.Y+b.Height-1, r, bg)
		_ = canvas.DrawTextPixels(text, st.font, menuClrInk, b,
			walk.TextCenter|walk.TextVCenter|walk.TextSingleLine)
		return nil
	}
}

// ---- 业务动作 ----

// collectDraft 从表单构造待保存配置（须在 UI 线程调用）。
func (st *settingsUI) collectDraft() *notifiercore.Config {
	return notifiercore.BuildDraftConfig(st.serverLE.Text(), st.userLE.Text(), st.passLE.Text())
}

// testConn 异步测试连接，结果显示在结果行。
func (st *settingsUI) testConn() {
	c := st.collectDraft()
	if err := notifiercore.ValidateConfig(c); err != nil {
		st.setResult(err.Error(), clrErr)
		return
	}
	st.setResult("正在测试连接…", menuClrInk2)
	go func() {
		err := notifiercore.TestServer(c)
		st.mw.Synchronize(func() {
			if !st.open {
				return
			}
			if err != nil {
				st.setResult("连接失败："+err.Error(), clrErr)
			} else {
				st.setResult("连接成功，账号密码有效", clrOK)
			}
		})
	}()
}

// saveAndConnect 校验并测试通过后保存配置、重连事件流并关窗。
func (st *settingsUI) saveAndConnect() {
	c := st.collectDraft()
	if err := notifiercore.ValidateConfig(c); err != nil {
		st.setResult(err.Error(), clrErr)
		return
	}
	st.setResult("正在连接…", menuClrInk2)
	go func() {
		err := notifiercore.TestServer(c)
		st.mw.Synchronize(func() {
			if !st.open {
				return
			}
			if err != nil {
				st.setResult("连接失败："+err.Error(), clrErr)
				return
			}
			c.Autostart = st.autostartCB.Checked()
			if err := setAutostart(c.Autostart); err != nil {
				st.setResult("开机启动设置失败："+err.Error(), clrErr)
				return
			}
			if err := c.Save(); err != nil {
				st.setResult("保存失败："+err.Error(), clrErr)
				return
			}
			*st.app.cfg = *c
			st.app.restartStream()
			st.close()
		})
	}()
}
