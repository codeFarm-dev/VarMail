//go:build windows

// 自绘托盘弹出菜单：卡片式圆角窗口、悬停高亮胶囊、分组分隔线，替代
// walk 原生 Win32 菜单（原生菜单样式无法定制）。
// 圆角实现：Win11 用 DWM 系统圆角（自带阴影与抗锯齿）；失败时退回
// GDI 圆角 region。点击菜单外（失焦轮询检测）、Esc 或点击菜单项后关闭。
package main

import (
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/lxn/walk"
	"github.com/lxn/win"
)

// ---- 菜单配色（亮色卡片风，与网页端视觉一致） ----
var (
	menuClrBg       = walk.RGB(0xFB, 0xFC, 0xFD) // 卡片底色
	menuClrHover    = walk.RGB(0xEA, 0xEE, 0xF2) // 悬停胶囊
	menuClrInk      = walk.RGB(0x22, 0x27, 0x2E) // 主文字
	menuClrInk2     = walk.RGB(0x78, 0x81, 0x8B) // 信息行文字
	menuClrDisabled = walk.RGB(0xB4, 0xBA, 0xC2) // 禁用项文字
	menuClrSep      = walk.RGB(0xE7, 0xEA, 0xEE) // 分隔线
	menuClrAccent   = walk.RGB(0x0B, 0x84, 0x72) // 品牌色（勾选）
)

// lxn/win 未封装的少量 GDI 函数，按需加载。
var (
	procCreateSolidBrush = syscall.NewLazyDLL("gdi32.dll").NewProc("CreateSolidBrush")
	procCreatePen        = syscall.NewLazyDLL("gdi32.dll").NewProc("CreatePen")
	procEllipse          = syscall.NewLazyDLL("gdi32.dll").NewProc("Ellipse")
	procRoundRect        = syscall.NewLazyDLL("gdi32.dll").NewProc("RoundRect")
	procSetWindowRgn     = syscall.NewLazyDLL("user32.dll").NewProc("SetWindowRgn")
	procCreateRoundRectRgn = syscall.NewLazyDLL("gdi32.dll").NewProc("CreateRoundRectRgn")
	procDwmSetWindowAttribute = syscall.NewLazyDLL("dwmapi.dll").NewProc("DwmSetWindowAttribute")
)

// menuLastCloseMs 记录菜单最近一次关闭的时刻（毫秒），
// 托盘据此防抖：失焦关闭后紧接着的托盘点击不再立即重弹。
var menuLastCloseMs atomic.Int64

// menuBrushes 按颜色缓存画刷：绘制每帧都取用，反复创建会泄漏 GDI 对象。
var (
	menuBrushMu sync.Mutex
	menuBrushes = map[walk.Color]walk.Brush{}
)

func menuBrush(clr walk.Color) walk.Brush {
	menuBrushMu.Lock()
	defer menuBrushMu.Unlock()
	if b := menuBrushes[clr]; b != nil {
		return b
	}
	sb, err := walk.NewSolidColorBrush(clr)
	if err != nil {
		return nil
	}
	menuBrushes[clr] = sb
	return sb
}

// popMenuItem 描述一行菜单：分隔线、信息行（状态/版本）或可点击项。
type popMenuItem struct {
	text     string
	sep      bool       // 分隔线
	info     bool       // 信息行：次要色、不响应点击
	dot      walk.Color // 信息行状态圆点颜色（0 表示不画）
	checked  bool       // 勾选标记（右侧 ✓）
	disabled bool
	fn       func() // 点击回调
}

// popMenu 是常驻复用的菜单窗口（首次显示时创建，之后 Show/Hide 复用）。
type popMenu struct {
	mw    *walk.MainWindow
	cw    *walk.CustomWidget
	font  *walk.Font
	items []popMenuItem
	rows  []rowBox
	hover int

	xpx, ypx int // 当前窗口左上角像素坐标
	wpx, hpx int // 客户区像素尺寸
	scale    float64

	open atomic.Bool
}

// rowBox 记录第 i 个菜单项的纵向像素区间，供绘制与命中测试共用。
type rowBox struct {
	y int
	h int
}

// Show 用给定菜单项弹出菜单（位置在鼠标附近，屏幕边缘自动翻转）。
func (m *popMenu) Show(items []popMenuItem) {
	if m.mw == nil {
		if err := m.initWindow(); err != nil {
			return
		}
	}
	m.items = items
	m.hover = -1
	m.placeAtCursor()

	hwnd := m.mw.Handle()
	m.mw.Show()
	win.SetWindowPos(hwnd, win.HWND_TOPMOST, 0, 0, 0, 0,
		win.SWP_NOMOVE|win.SWP_NOSIZE|win.SWP_NOACTIVATE)
	win.SetForegroundWindow(hwnd)
	applyMenuRoundCorners(hwnd, int32(m.wpx), int32(m.hpx))

	m.open.Store(true)
	go m.watchFocus()
	_ = m.cw.Invalidate()
}

// Refresh 在菜单开着时更新内容（保持位置与焦点）。
func (m *popMenu) Refresh(items []popMenuItem) {
	if !m.open.Load() || m.mw == nil {
		return
	}
	oldW, oldH := m.wpx, m.hpx
	m.items = items
	m.layoutRows()
	if m.hover >= len(m.items) || (m.hover >= 0 && (m.items[m.hover].info || m.items[m.hover].sep || m.items[m.hover].disabled)) {
		m.hover = -1
	}
	if m.wpx != oldW || m.hpx != oldH {
		x, y := m.xpx, m.ypx
		if sw := int(win.GetSystemMetrics(win.SM_CXSCREEN)); x+m.wpx > sw {
			x = sw - m.wpx
		}
		if sh := int(win.GetSystemMetrics(win.SM_CYSCREEN)); y+m.hpx > sh {
			y = sh - m.hpx
		}
		if x < 0 {
			x = 0
		}
		if y < 0 {
			y = 0
		}
		m.xpx, m.ypx = x, y
		m.mw.SetBoundsPixels(walk.Rectangle{X: x, Y: y, Width: m.wpx, Height: m.hpx})
		m.cw.SetBoundsPixels(walk.Rectangle{Width: m.wpx, Height: m.hpx})
		applyMenuRoundCorners(m.mw.Handle(), int32(m.wpx), int32(m.hpx))
	}
	_ = m.cw.Invalidate()
}

// Close 隐藏菜单并记录关闭时刻。
func (m *popMenu) Close() {
	if !m.open.CompareAndSwap(true, false) {
		return
	}
	menuLastCloseMs.Store(time.Now().UnixMilli())
	m.mw.Hide()
}

// IsOpen 报告菜单当前是否显示。
func (m *popMenu) IsOpen() bool { return m.open.Load() }

// ---- 内部实现 ----

// initWindow 创建无边框弹窗与自绘控件（仅执行一次，须在 UI 线程调用）。
func (m *popMenu) initWindow() error {
	mw, err := walk.NewMainWindow()
	if err != nil {
		return err
	}
	m.mw = mw
	hwnd := mw.Handle()

	// 去掉标题栏与边框：整窗即客户区；TOOLWINDOW 避免出现在任务栏/Alt-Tab
	// （WS_POPUP = 0x80000000 超出 int32，须走 SetWindowLongPtr）
	win.SetWindowLongPtr(hwnd, win.GWL_STYLE, uintptr(win.WS_POPUP))
	win.SetWindowLongPtr(hwnd, win.GWL_EXSTYLE, uintptr(win.WS_EX_TOOLWINDOW))
	win.SetWindowPos(hwnd, 0, 0, 0, 0, 0,
		win.SWP_NOMOVE|win.SWP_NOSIZE|win.SWP_NOZORDER|win.SWP_FRAMECHANGED)

	m.scale = float64(mw.DPI()) / 96.0
	m.font, _ = walk.NewFont("Segoe UI", 9, 0)

	// walk 在窗口尺寸变化/显示时自动执行布局，Layout 为 nil 会直接 panic；
	// 零边距 VBox 让自绘控件始终铺满整个客户区。
	vb := walk.NewVBoxLayout()
	_ = vb.SetMargins(walk.Margins{})
	_ = vb.SetSpacing(0)
	_ = mw.SetLayout(vb)

	cw, err := walk.NewCustomWidgetPixels(mw, 0, m.paint)
	if err != nil {
		return err
	}
	cw.SetPaintMode(walk.PaintBuffered)
	m.cw = cw
	cw.SetBoundsPixels(walk.Rectangle{Width: m.wpx, Height: m.hpx})

	mw.KeyDown().Attach(func(key walk.Key) {
		if key == walk.KeyEscape {
			m.Close()
		}
	})
	cw.MouseMove().Attach(func(_, y int, _ walk.MouseButton) { m.setHover(y) })
	cw.MouseDown().Attach(func(_, y int, _ walk.MouseButton) { m.click(y) })
	return nil
}

// layoutRows 计算各行纵向区间与菜单整体像素尺寸。
func (m *popMenu) layoutRows() {
	s := m.scale
	rowH, sepH := int(34*s), int(10*s)
	padT, padB := int(7*s), int(7*s)
	m.wpx = int(238 * s)

	m.rows = make([]rowBox, len(m.items))
	y := padT
	for i, it := range m.items {
		h := rowH
		if it.sep {
			h = sepH
		}
		m.rows[i] = rowBox{y: y, h: h}
		y += h
	}
	m.hpx = y + padB
}

// placeAtCursor 计算尺寸并把窗口摆到鼠标附近（越界翻转）。
func (m *popMenu) placeAtCursor() {
	m.layoutRows()

	var pt win.POINT
	win.GetCursorPos(&pt)
	x, yCur := int(pt.X), int(pt.Y)
	if x+m.wpx > int(win.GetSystemMetrics(win.SM_CXSCREEN)) {
		x -= m.wpx
	}
	if yCur+m.hpx > int(win.GetSystemMetrics(win.SM_CYSCREEN)) {
		yCur -= m.hpx
	}
	if x < 0 {
		x = 0
	}
	if yCur < 0 {
		yCur = 0
	}
	m.xpx, m.ypx = x, yCur
	m.mw.SetBoundsPixels(walk.Rectangle{X: x, Y: yCur, Width: m.wpx, Height: m.hpx})
	m.cw.SetBoundsPixels(walk.Rectangle{Width: m.wpx, Height: m.hpx})
}

// paint 绘制整张菜单：底色、悬停胶囊、状态圆点、勾选与文字。
func (m *popMenu) paint(canvas *walk.Canvas, _ walk.Rectangle) error {
	s := m.scale
	canvas.FillRectanglePixels(menuBrush(menuClrBg), walk.Rectangle{Width: m.wpx, Height: m.hpx})
	hdc := canvas.HDC()

	for i, it := range m.items {
		r := m.rows[i]
		if it.sep {
			canvas.FillRectanglePixels(menuBrush(menuClrSep), walk.Rectangle{
				X: int(14 * s), Y: r.y + r.h/2, Width: m.wpx - int(28*s), Height: 1,
			})
			continue
		}

		if it.info && it.dot != 0 {
			// 状态圆点（连接状态），纯 GDI 圆
			cx, cy, rad := int(19*s), r.y+r.h/2, int(4*s)
			fillEllipseGDI(hdc, cx-rad, cy-rad, cx+rad, cy+rad, it.dot)
		}
		if m.hover == i && !it.info && !it.disabled {
			fillRoundRectGDI(hdc, int(7*s), r.y+int(2*s), m.wpx-int(7*s), r.y+r.h-int(2*s), int(7*s), menuClrHover)
		}

		clr := menuClrInk
		tx := int(16 * s)
		if it.info {
			clr = menuClrInk2
			if it.dot != 0 {
				tx = int(30 * s)
			}
		} else if it.disabled {
			clr = menuClrDisabled
		}
		bounds := walk.Rectangle{X: tx, Y: r.y, Width: m.wpx - tx - int(14*s), Height: r.h}
		_ = canvas.DrawTextPixels(it.text, m.font, clr, bounds,
			walk.TextLeft|walk.TextVCenter|walk.TextSingleLine|walk.TextEndEllipsis)

		if it.checked {
			cb := walk.Rectangle{X: m.wpx - int(30*s), Y: r.y, Width: int(20*s), Height: r.h}
			_ = canvas.DrawTextPixels("✓", m.font, menuClrAccent, cb,
				walk.TextRight|walk.TextVCenter|walk.TextSingleLine)
		}
	}
	return nil
}

// setHover 跟踪鼠标所在行，变更时重绘。
func (m *popMenu) setHover(y int) {
	idx := m.hitRow(y)
	if idx >= 0 {
		it := m.items[idx]
		if it.info || it.sep || it.disabled {
			idx = -1
		}
	}
	if idx == m.hover {
		return
	}
	m.hover = idx
	_ = m.cw.Invalidate()
}

// click 命中可点击项后先关菜单再执行回调（回调可能弹出模态对话框）。
func (m *popMenu) click(y int) {
	idx := m.hitRow(y)
	if idx < 0 {
		return
	}
	it := m.items[idx]
	if it.info || it.sep || it.disabled {
		return
	}
	fn := it.fn
	m.Close()
	if fn != nil {
		fn()
	}
}

// hitRow 返回纵向坐标 y 命中的菜单项下标；未命中返回 -1。
func (m *popMenu) hitRow(y int) int {
	for i, r := range m.rows {
		if y >= r.y && y < r.y+r.h {
			return i
		}
	}
	return -1
}

// watchFocus 轮询前台窗口：菜单失去前台（用户点击了菜单外）即关闭。
// 上限约 72 秒，超时后停止监视（菜单仍可通过点击/Esc 关闭）。
func (m *popMenu) watchFocus() {
	hwnd := m.mw.Handle()
	for i := 0; i < 600; i++ {
		if !m.open.Load() {
			return
		}
		time.Sleep(120 * time.Millisecond)
		if !m.open.Load() {
			return
		}
		if win.GetForegroundWindow() != hwnd {
			m.mw.Synchronize(func() { m.Close() })
			return
		}
	}
}

// applyMenuRoundCorners 优先用 Win11 DWM 圆角（带阴影与抗锯齿），
// 失败（Win10 等）退回 GDI 圆角 region。
func applyMenuRoundCorners(hwnd win.HWND, w, h int32) {
	const DWMWA_WINDOW_CORNER_PREFERENCE = 33
	const DWMWCP_ROUND = 2
	pref := int32(DWMWCP_ROUND)
	if ret, _, _ := procDwmSetWindowAttribute.Call(
		uintptr(hwnd), DWMWA_WINDOW_CORNER_PREFERENCE,
		uintptr(unsafe.Pointer(&pref)), 4,
	); ret == 0 {
		return
	}
	rgn, _, _ := procCreateRoundRectRgn.Call(0, 0, uintptr(w+1), uintptr(h+1), 20, 20)
	procSetWindowRgn.Call(uintptr(hwnd), rgn, 1)
}

// ---- 少量 GDI 辅助（画刷即用即建即删） ----

func fillRoundRectGDI(hdc win.HDC, x1, y1, x2, y2, r int, clr walk.Color) {
	hbr, _, _ := procCreateSolidBrush.Call(uintptr(uint32(clr)))
	hpen, _, _ := procCreatePen.Call(win.PS_NULL, 0, 0)
	oldBr := win.SelectObject(hdc, win.HGDIOBJ(hbr))
	oldPen := win.SelectObject(hdc, win.HGDIOBJ(hpen))
	procRoundRect.Call(uintptr(hdc), uintptr(x1), uintptr(y1), uintptr(x2), uintptr(y2), uintptr(2*r), uintptr(2*r))
	win.SelectObject(hdc, oldBr)
	win.SelectObject(hdc, oldPen)
	win.DeleteObject(win.HGDIOBJ(hbr))
	win.DeleteObject(win.HGDIOBJ(hpen))
}

func fillEllipseGDI(hdc win.HDC, x1, y1, x2, y2 int, clr walk.Color) {
	hbr, _, _ := procCreateSolidBrush.Call(uintptr(uint32(clr)))
	hpen, _, _ := procCreatePen.Call(win.PS_NULL, 0, 0)
	oldBr := win.SelectObject(hdc, win.HGDIOBJ(hbr))
	oldPen := win.SelectObject(hdc, win.HGDIOBJ(hpen))
	procEllipse.Call(uintptr(hdc), uintptr(x1), uintptr(y1), uintptr(x2), uintptr(y2))
	win.SelectObject(hdc, oldBr)
	win.SelectObject(hdc, oldPen)
	win.DeleteObject(win.HGDIOBJ(hbr))
	win.DeleteObject(win.HGDIOBJ(hpen))
}
