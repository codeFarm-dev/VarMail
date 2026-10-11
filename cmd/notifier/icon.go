//go:build windows

// 托盘图标在运行时用标准库绘制，与网页 favicon 同一几何：
// 32 视框，品牌青绿圆角底（rx=8，#0e9f8a）+ 白色 V 折线（线宽 2.4 圆帽）。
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
	brandR, brandG, brandB = 0x0e, 0x9f, 0x8a
	cornerR                = 8.0
	strokeW                = 2.4
	viewBox                = 32.0
)

func makeTrayIcon() (*walk.Icon, error) {
	return walk.NewIconFromImage(renderBrandIcon(iconSize))
}

// renderBrandIcon 用有符号距离场抗锯齿绘制品牌图标。
func renderBrandIcon(size int) *image.RGBA {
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

			r := float64(brandR) + (255-float64(brandR))*aLine
			g := float64(brandG) + (255-float64(brandG))*aLine
			b := float64(brandB) + (255-float64(brandB))*aLine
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
