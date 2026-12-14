//go:build windows

// Windows 托盘图标适配：复用 notifiercore 的纯标准库品牌图标渲染，
// 转为 walk.Icon 供系统托盘与设置窗标题栏使用。
package main

import (
	"github.com/lxn/walk"

	"varmail/internal/notifiercore"
)

func makeTrayIcon() (*walk.Icon, error) {
	return walk.NewIconFromImage(notifiercore.RenderTrayIcon(notifiercore.DefaultIconSize, false))
}

// makeUnreadTrayIcon 生成有未读邮件时的托盘图标：品牌几何不变，V 折线换为橙红色。
func makeUnreadTrayIcon() (*walk.Icon, error) {
	return walk.NewIconFromImage(notifiercore.RenderTrayIcon(notifiercore.DefaultIconSize, true))
}
