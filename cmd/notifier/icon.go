//go:build windows

// 托盘图标在运行时用标准库绘制，与网页 logo 同一几何与质感（B 方案）：
// 32 视框，对角渐变圆角底（#18B9A0→#0B8472）+ 顶部内高光 + 白色 V 折线（线宽 2.4 圆帽）。
package main

import (
	"image"
	"image/color"
	"math"

	"github.com/lxn/walk"
)

const iconSize = 32

// favicon 同款几何常量（SVG 视框 32 坐标系）
const (
	cornerR = 8.0
	strokeW = 2.4
	viewBox = 32.0
)

// 渐变端点与高光参数（与网页 logo 一致）
var (
	grad0 = [3]float64{0x18, 0xB9, 0xA0} // 左上
	grad1 = [3]float64{0x0B, 0x84, 0x72} // 右下
)

// 未读态 V 折线颜色：橙红（与菜单状态点同色系但更亮，保证 16×16 小尺寸可辨）
var unreadLineRGB = [3]float64{0xE8, 0x56, 0x3D}

func makeTrayIcon() (*walk.Icon, error) {
	return walk.NewIconFromImage(renderBrandIcon(iconSize, [3]float64{255, 255, 255}))
}

// makeUnreadTrayIcon 生成有未读邮件时的托盘图标：品牌几何不变，V 折线换为橙红色。
func makeUnreadTrayIcon() (*walk.Icon, error) {
	return walk.NewIconFromImage(renderBrandIcon(iconSize, unreadLineRGB))
}

// renderBrandIcon 用有符号距离场抗锯齿绘制品牌图标，line 为 V 折线颜色。
func renderBrandIcon(size int, line [3]float64) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	s := float64(size) / viewBox
	half := strokeW / 2
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			ux := (float64(x) + 0.5) / s
			uy := (float64(y) + 0.5) / s

			dRect := roundedBoxSDF(ux-16, uy-16, 16, 16, cornerR) * s
			aRect := clamp01(0.5 - dRect)
			if aRect <= 0 {
				continue
			}

			// 折线 (7,11)→(16,18)→(25,11)
			dLine := math.Min(
				segmentSDF(ux, uy, 7, 11, 16, 18),
				segmentSDF(ux, uy, 16, 18, 25, 11),
			)*s - half*s
			aLine := clamp01(0.5 - dLine)

			// 对角渐变底色（方向同网页版：左上→右下，投影归一化）
			u, v := ux/viewBox, uy/viewBox
			t := clamp01((0.9*u + v) / 1.81)
			br := grad0[0] + (grad1[0]-grad0[0])*t
			bg := grad0[1] + (grad1[1]-grad0[1])*t
			bb := grad0[2] + (grad1[2]-grad0[2])*t

			// 顶部内高光：上 45% 区域白 22%→0
			if v < 0.45 {
				hl := 0.22 * (1 - v/0.45)
				br += (255 - br) * hl
				bg += (255 - bg) * hl
				bb += (255 - bb) * hl
			}

			// V 折线按指定颜色叠加（正常白 / 未读橙红）
			r := br + (line[0]-br)*aLine
			g := bg + (line[1]-bg)*aLine
			b := bb + (line[2]-bb)*aLine
			img.SetRGBA(x, y, color.RGBA{
				R: uint8(r + 0.5), G: uint8(g + 0.5), B: uint8(b + 0.5),
				A: uint8(aRect*255 + 0.5),
			})
		}
	}
	return img
}

// roundedBoxSDF 圆角矩形有符号距离场（负值在内部），p 为相对中心的坐标。
func roundedBoxSDF(px, py, bx, by, r float64) float64 {
	qx := math.Abs(px) - (bx - r)
	qy := math.Abs(py) - (by - r)
	ax, ay := math.Max(qx, 0), math.Max(qy, 0)
	return math.Hypot(ax, ay) + math.Min(math.Max(qx, qy), 0) - r
}

// segmentSDF 线段有符号距离。
func segmentSDF(px, py, ax, ay, bx, by float64) float64 {
	pax, pay := px-ax, py-ay
	bax, bay := bx-ax, by-ay
	h := (pax*bax + pay*bay) / (bax*bax + bay*bay)
	h = math.Min(math.Max(h, 0), 1)
	dx, dy := pax-bax*h, pay-bay*h
	return math.Hypot(dx, dy)
}

func clamp01(v float64) float64 { return math.Min(math.Max(v, 0), 1) }

// 托盘菜单状态圆点颜色：已连接绿、连接中琥珀、未连接红。
var (
	dotGreen = color.RGBA{R: 0x22, G: 0xc5, B: 0x5e, A: 0xFF}
	dotAmber = color.RGBA{R: 0xf5, G: 0xa6, B: 0x23, A: 0xFF}
	dotRed   = color.RGBA{R: 0xd8, G: 0x54, B: 0x3d, A: 0xFF}
)

// dotIcon 生成菜单状态圆点图标（walk 菜单项需要 walk.Image 接口）。
func dotIcon(c color.RGBA) *walk.Icon {
	ic, err := walk.NewIconFromImage(dotImage(c))
	if err != nil {
		return nil
	}
	return ic
}

// dotImage 生成菜单状态圆点图标（16×16，SDF 抗锯齿，预乘 alpha）。
func dotImage(c color.RGBA) *image.RGBA {
	const size = 16
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	cx, cy, r := size/2.0, size/2.0, 5.0
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			d := math.Hypot(float64(x)+0.5-cx, float64(y)+0.5-cy) - r
			a := clamp01(0.5 - d)
			if a <= 0 {
				continue
			}
			img.SetRGBA(x, y, color.RGBA{
				R: uint8(float64(c.R)*a + 0.5),
				G: uint8(float64(c.G)*a + 0.5),
				B: uint8(float64(c.B)*a + 0.5),
				A: uint8(a*255 + 0.5),
			})
		}
	}
	return img
}
