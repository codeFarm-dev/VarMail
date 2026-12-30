//go:build windows

// 自绘设置窗口：现代卡片式视觉——纯净白底 + 柔和浅灰底栏、自绘标题栏
// （品牌 logo + 标题 + 矢量关闭按钮，可拖动窗口）、品牌色主按钮 + 描边次级按钮。
// 输入框使用原生 LineEdit/CheckBox（保障输入法与选词体验），支持 Tab / Shift+Tab
// 在输入框与复选框间顺序切换、Enter 保存、Esc 关闭，并屏蔽原生单行编辑框按键提示音。
package main

import (
	"syscall"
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

// 设置窗口配色（亮色卡片风，与网页端和托盘菜单统一）。
var (
	clrWhite          = walk.RGB(0xFF, 0xFF, 0xFF)
	clrCardBg         = walk.RGB(0xFF, 0xFF, 0xFF) // 卡片主体底色
	clrFooterBg       = walk.RGB(0xF5, 0xF7, 0xFA) // 底部操作栏底色
	clrDivider        = walk.RGB(0xE8, 0xED, 0xF2) // 分隔线
	clrLabel          = walk.RGB(0x47, 0x55, 0x69) // 表单标签文字
	clrBtnBg          = walk.RGB(0xFF, 0xFF, 0xFF) // 次级按钮底色
	clrBtnHoverBg     = walk.RGB(0xED, 0xF2, 0xF7) // 次级按钮悬停底色
	clrBtnPressBg     = walk.RGB(0xE2, 0xE8, 0xF0) // 次级按钮按下底色
	clrBtnBorder      = walk.RGB(0xD4, 0xDC, 0xE4) // 次级按钮描边
	clrAccentHover    = walk.RGB(0x09, 0x73, 0x64) // 主按钮悬停
	clrAccentPress    = walk.RGB(0x07, 0x5F, 0x52) // 主按钮按下
	clrCloseHoverBg   = walk.RGB(0xEE, 0xF2, 0xF6) // 标题栏关闭按钮悬停底色
	clrOK             = walk.RGB(0x0B, 0x84, 0x72) // 结果行-成功
	clrErr            = walk.RGB(0xD8, 0x54, 0x3D) // 结果行-失败
)

var (
	procMoveToEx          = syscall.NewLazyDLL("gdi32.dll").NewProc("MoveToEx")
	procLineTo            = syscall.NewLazyDLL("gdi32.dll").NewProc("LineTo")
	procSetWindowSubclass = syscall.NewLazyDLL("comctl32.dll").NewProc("SetWindowSubclass")
	procDefSubclassProc   = syscall.NewLazyDLL("comctl32.dll").NewProc("DefSubclassProc")
)

const (
	wmChar              = 0x0102
	editNavSubclassID   = 0x564D01 // "VM\x01"
	settingsFontFamily  = "Microsoft YaHei UI"
)

// editNavSubclassProc 屏蔽单行 Win32 EDIT 在按下 Tab / Enter / Esc 时由 WM_CHAR 触发的系统提示音，
// 按键动作本身由 KeyDown 统一处理。
var editNavSubclassProc = syscall.NewCallback(func(hwnd, msg, wParam, lParam, uIdSubclass, dwRefData uintptr) uintptr {
	if msg == wmChar && (wParam == '\t' || wParam == '\r' || wParam == 0x1b) {
		return 0
	}
	ret, _, _ := procDefSubclassProc.Call(hwnd, msg, wParam, lParam)
	return ret
})

func suppressEditNavBeep(hwnd win.HWND) {
	_, _, _ = procSetWindowSubclass.Call(uintptr(hwnd), editNavSubclassProc, editNavSubclassID, 0)
}

// settingsUI 是常驻复用的设置窗口（首次打开时创建，之后 Show/Hide 复用）。
type settingsUI struct {
	app *trayApp
	mw  *walk.MainWindow

	serverLE, userLE, passLE *walk.LineEdit
	autostartCB              *walk.CheckBox
	resultLB                 *walk.Label
	titleCw                  *walk.CustomWidget
	bodyComp, footerComp     *walk.Composite

	saveCw, testCw, cancelCw *walk.CustomWidget
	saveSt, testSt, cancelSt cbtnState
	xHover                   bool // 标题栏关闭按钮悬停态

	focusOrder []walk.Widget

	font     *walk.Font // 9pt 按钮/辅助文字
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
	st.autostartCB.SetChecked(st.app.cfg.Autostart && isAutostart())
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
	_ = st.serverLE.SetFocus()
	// walk 首次布局异步完成后原生控件度量才稳定，收紧到真实内容高度。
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
		Font:       Font{Family: settingsFontFamily, PointSize: 9},
		Background: SolidColorBrush{Color: clrCardBg},
		Layout:     VBox{MarginsZero: true, Spacing: 0},
		Children: []Widget{
			// 自绘标题栏：logo + 标题 + 矢量关闭按钮，可拖动窗口
			CustomWidget{
				AssignTo:    &st.titleCw,
				MinSize:     Size{Height: 52},
				MaxSize:     Size{Height: 52},
				PaintMode:   PaintBuffered,
				PaintPixels: st.paintTitle,
				OnMouseMove: st.titleMouseMove,
				OnMouseDown: st.titleMouseDown,
			},
			// 表单主体区：分组间距清晰，标签与输入框紧密配对
			Composite{
				AssignTo:   &st.bodyComp,
				Background: SolidColorBrush{Color: clrCardBg},
				Layout: VBox{
					Margins: Margins{Left: 26, Top: 18, Right: 26, Bottom: 12},
					Spacing: 12,
				},
				OnMouseMove: func(_, _ int, _ walk.MouseButton) { st.clearHovers() },
				Children: []Widget{
					Composite{
						Layout: VBox{MarginsZero: true, Spacing: 5},
						Children: []Widget{
							Label{Text: "服务器地址", TextColor: clrLabel},
							LineEdit{
								AssignTo:  &st.serverLE,
								Font:      Font{Family: settingsFontFamily, PointSize: 9},
								MinSize:   Size{Height: 28},
								CueBanner: "例如 https://mail.example.com 或 192.0.2.1:8947",
							},
						},
					},
					Composite{
						Layout: VBox{MarginsZero: true, Spacing: 5},
						Children: []Widget{
							Label{Text: "用户名", TextColor: clrLabel},
							LineEdit{
								AssignTo:  &st.userLE,
								Font:      Font{Family: settingsFontFamily, PointSize: 9},
								MinSize:   Size{Height: 28},
								CueBanner: "请输入登录用户名",
							},
						},
					},
					Composite{
						Layout: VBox{MarginsZero: true, Spacing: 5},
						Children: []Widget{
							Label{Text: "密码", TextColor: clrLabel},
							LineEdit{
								AssignTo:     &st.passLE,
								Font:         Font{Family: settingsFontFamily, PointSize: 9},
								MinSize:      Size{Height: 28},
								PasswordMode: true,
								CueBanner:    "请输入登录密码",
							},
						},
					},
					CheckBox{
						AssignTo:  &st.autostartCB,
						Text:      "开机时随系统自动启动",
						Alignment: AlignHNearVNear,
					},
					// 固定高度结果反馈行，避免空文本时布局跳动
					Composite{
						MinSize:   Size{Height: 18},
						MaxSize:   Size{Height: 18},
						Alignment: AlignHNearVNear,
						Layout:    HBox{MarginsZero: true},
						Children: []Widget{
							Label{AssignTo: &st.resultLB, Text: "", TextColor: menuClrInk2},
						},
					},
				},
			},
			// 底部操作栏顶部分隔线
			Composite{
				MinSize:    Size{Height: 1},
				MaxSize:    Size{Height: 1},
				Background: SolidColorBrush{Color: clrDivider},
				Layout:     HBox{MarginsZero: true},
			},
			// 底部操作栏：柔和浅灰底色 + 圆角按钮
			Composite{
				AssignTo:    &st.footerComp,
				Background:  SolidColorBrush{Color: clrFooterBg},
				MinSize:     Size{Height: 58},
				MaxSize:     Size{Height: 58},
				Layout:      HBox{Margins: Margins{Left: 26, Top: 12, Right: 26, Bottom: 12}, Spacing: 8},
				OnMouseMove: func(_, _ int, _ walk.MouseButton) { st.clearHovers() },
				Children: []Widget{
					st.customBtn(&testCw, &st.testSt, "测试连接", false, st.testConn),
					HSpacer{},
					st.customBtn(&cancelCw, &st.cancelSt, "取消", false, st.close),
					st.customBtn(&saveCw, &st.saveSt, "保存并连接", true, st.saveAndConnect),
				},
			},
		},
	}).Create()
	if err != nil {
		return err
	}
	st.saveCw, st.testCw, st.cancelCw = saveCw, testCw, cancelCw

	// 无边框卡片窗：去标题栏边框，不进任务栏/Alt-Tab，保留 WS_EX_CONTROLPARENT 以支持子控件焦点导航
	hwnd := st.mw.Handle()
	win.SetWindowLongPtr(hwnd, win.GWL_STYLE, uintptr(win.WS_POPUP))
	win.SetWindowLongPtr(hwnd, win.GWL_EXSTYLE, uintptr(win.WS_EX_TOOLWINDOW|win.WS_EX_CONTROLPARENT))
	win.SetWindowPos(hwnd, 0, 0, 0, 0, 0,
		win.SWP_NOMOVE|win.SWP_NOSIZE|win.SWP_NOZORDER|win.SWP_FRAMECHANGED)

	st.s = float64(st.mw.DPI()) / 96.0
	st.w = int(416 * st.s)
	st.h = st.contentMinHeight()
	st.font, _ = walk.NewFont(settingsFontFamily, 9, 0)
	st.fontBold, _ = walk.NewFont(settingsFontFamily, 10, walk.FontBold)

	st.focusOrder = []walk.Widget{st.serverLE, st.userLE, st.passLE, st.autostartCB}
	st.bindKeyboard()
	return nil
}

// bindKeyboard 绑定 Tab / Shift+Tab 焦点切换、Enter 保存、Esc 关闭，并静音编辑框按键提示音。
func (st *settingsUI) bindKeyboard() {
	handleKey := func(key walk.Key) {
		switch key {
		case walk.KeyTab:
			if walk.ShiftDown() {
				st.moveFocus(-1)
			} else {
				st.moveFocus(1)
			}
		case walk.KeyEscape:
			st.close()
		case walk.KeyReturn:
			st.saveAndConnect()
		}
	}

	st.mw.KeyDown().Attach(handleKey)
	for _, w := range st.focusOrder {
		w.KeyDown().Attach(handleKey)
	}
	suppressEditNavBeep(st.serverLE.Handle())
	suppressEditNavBeep(st.userLE.Handle())
	suppressEditNavBeep(st.passLE.Handle())
}

// moveFocus 按 focusOrder 顺序切换焦点（delta=+1 下一项，-1 上一项）。
func (st *settingsUI) moveFocus(delta int) {
	if len(st.focusOrder) == 0 {
		return
	}
	cur := win.GetFocus()
	idx := -1
	for i, w := range st.focusOrder {
		if w.Handle() == cur {
			idx = i
			break
		}
	}
	if idx < 0 {
		idx = 0
	} else {
		idx = (idx + delta + len(st.focusOrder)) % len(st.focusOrder)
	}
	target := st.focusOrder[idx]
	_ = target.SetFocus()
	if le, ok := target.(*walk.LineEdit); ok {
		le.SetTextSelection(0, -1)
	}
}

// clearHovers 清除标题栏与所有按钮的悬停态，避免鼠标移出控件后高亮残留。
func (st *settingsUI) clearHovers() {
	if st.xHover {
		st.xHover = false
		if st.titleCw != nil {
			_ = st.titleCw.Invalidate()
		}
	}
	reset := func(cw *walk.CustomWidget, s *cbtnState) {
		if s.hover {
			s.hover = false
			if cw != nil {
				_ = cw.Invalidate()
			}
		}
	}
	reset(st.testCw, &st.testSt)
	reset(st.cancelCw, &st.cancelSt)
	reset(st.saveCw, &st.saveSt)
}

// ---- 标题栏 ----

// paintTitle 绘制标题栏：白底、分隔线、品牌 logo、标题、矢量关闭按钮（悬停圆角胶囊）。
func (st *settingsUI) paintTitle(canvas *walk.Canvas, b walk.Rectangle) error {
	s := st.s
	canvas.FillRectanglePixels(menuBrush(clrCardBg), b)
	canvas.FillRectanglePixels(menuBrush(clrDivider),
		walk.Rectangle{X: b.X, Y: b.Y + b.Height - 1, Width: b.Width, Height: 1})

	logo := int(22 * s)
	padL := int(22 * s)
	_ = canvas.DrawImageStretched(st.brand, walk.Rectangle{
		X: b.X + padL, Y: b.Y + (b.Height-logo)/2, Width: logo, Height: logo,
	})
	tb := walk.Rectangle{
		X: b.X + padL + logo + int(10*s), Y: b.Y,
		Width: b.Width - padL - logo - int(62*s), Height: b.Height,
	}
	_ = canvas.DrawTextPixels("万脉邮件提醒 · 设置", st.fontBold, menuClrInk, tb,
		walk.TextLeft|walk.TextVCenter|walk.TextSingleLine)

	btnSize := int(30 * s)
	bx := b.X + b.Width - int(14*s) - btnSize
	by := b.Y + (b.Height-btnSize)/2
	if st.xHover {
		fillRoundRectGDI(canvas.HDC(), bx, by, bx+btnSize, by+btnSize, int(6*s), clrCloseHoverBg)
	}
	drawCloseXGDI(canvas.HDC(), bx+btnSize/2, by+btnSize/2, int(4.5*s), menuClrInk2)
	return nil
}

// titleMouseMove 跟踪关闭按钮悬停态。
func (st *settingsUI) titleMouseMove(x, _ int, _ walk.MouseButton) {
	inX := x >= st.titleCw.WidthPixels()-int(48*st.s)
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
	if x >= st.titleCw.WidthPixels()-int(48*st.s) {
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
		MinSize:     Size{Width: btnWidth(text, accent), Height: 34},
		MaxSize:     Size{Width: btnWidth(text, accent), Height: 34},
		PaintMode:   PaintBuffered,
		PaintPixels: st.paintBtn(s, text, accent),
		OnMouseMove: moveH,
		OnMouseDown: downH,
		OnMouseUp:   upH,
	}
}

func btnWidth(text string, accent bool) int {
	if accent {
		return 112
	}
	if text == "测试连接" {
		return 94
	}
	return 76
}

// paintBtn 生成按钮绘制函数：先用底栏背景色填充全区（消除双缓冲圆角黑边），
// 再用单次 GDI RoundRect 绘制实底或描边圆角按钮。
func (st *settingsUI) paintBtn(s *cbtnState, text string, accent bool) walk.PaintFunc {
	return func(canvas *walk.Canvas, b walk.Rectangle) error {
		canvas.FillRectanglePixels(menuBrush(clrFooterBg), b)
		hdc := canvas.HDC()
		r := int(7 * st.s)
		if accent {
			clr := menuClrAccent
			if s.pressed {
				clr = clrAccentPress
			} else if s.hover {
				clr = clrAccentHover
			}
			drawRoundRectBorderGDI(hdc, b.X, b.Y, b.X+b.Width, b.Y+b.Height, r, clr, clr)
			_ = canvas.DrawTextPixels(text, st.font, clrWhite, b,
				walk.TextCenter|walk.TextVCenter|walk.TextSingleLine)
			return nil
		}
		bg := clrBtnBg
		if s.pressed {
			bg = clrBtnPressBg
		} else if s.hover {
			bg = clrBtnHoverBg
		}
		drawRoundRectBorderGDI(hdc, b.X, b.Y, b.X+b.Width, b.Y+b.Height, r, bg, clrBtnBorder)
		_ = canvas.DrawTextPixels(text, st.font, menuClrInk, b,
			walk.TextCenter|walk.TextVCenter|walk.TextSingleLine)
		return nil
	}
}

// drawRoundRectBorderGDI 单次绘制带 1px 描边的圆角矩形，避免双层叠画的边缘锯齿与偏移。
func drawRoundRectBorderGDI(hdc win.HDC, x1, y1, x2, y2, r int, fillClr, borderClr walk.Color) {
	hbr, _, _ := procCreateSolidBrush.Call(uintptr(uint32(fillClr)))
	hpen, _, _ := procCreatePen.Call(win.PS_SOLID, 1, uintptr(uint32(borderClr)))
	oldBr := win.SelectObject(hdc, win.HGDIOBJ(hbr))
	oldPen := win.SelectObject(hdc, win.HGDIOBJ(hpen))
	procRoundRect.Call(uintptr(hdc), uintptr(x1), uintptr(y1), uintptr(x2), uintptr(y2), uintptr(2*r), uintptr(2*r))
	win.SelectObject(hdc, oldBr)
	win.SelectObject(hdc, oldPen)
	win.DeleteObject(win.HGDIOBJ(hbr))
	win.DeleteObject(win.HGDIOBJ(hpen))
}

// drawCloseXGDI 用矢量线段绘制居中的关闭图标 ×。
func drawCloseXGDI(hdc win.HDC, cx, cy, half int, clr walk.Color) {
	if half < 4 {
		half = 4
	}
	hpen, _, _ := procCreatePen.Call(win.PS_SOLID, 1, uintptr(uint32(clr)))
	oldPen := win.SelectObject(hdc, win.HGDIOBJ(hpen))
	procMoveToEx.Call(uintptr(hdc), uintptr(cx-half), uintptr(cy-half), 0)
	procLineTo.Call(uintptr(hdc), uintptr(cx+half+1), uintptr(cy+half+1))
	procMoveToEx.Call(uintptr(hdc), uintptr(cx+half), uintptr(cy-half), 0)
	procLineTo.Call(uintptr(hdc), uintptr(cx-half-1), uintptr(cy+half+1))
	win.SelectObject(hdc, oldPen)
	win.DeleteObject(win.HGDIOBJ(hpen))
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
