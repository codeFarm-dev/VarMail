//go:build windows

// 开机自启：写 HKCU\Software\Microsoft\Windows\CurrentVersion\Run。
package main

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows/registry"
)

const runValueName = "VarmailNotifier"

func autostartPath() string {
	return `Software\Microsoft\Windows\CurrentVersion\Run`
}

// isAutostart 查询当前是否已设置开机启动。
func isAutostart() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, autostartPath(), registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	v, _, err := k.GetStringValue(runValueName)
	return err == nil && v != ""
}

// setAutostart 开启或取消开机启动。关闭时值不存在视为成功（幂等）。
func setAutostart(on bool) error {
	if on == isAutostart() {
		return nil
	}

	k, err := registry.OpenKey(registry.CURRENT_USER, autostartPath(), registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()

	if on {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		return k.SetStringValue(runValueName, fmt.Sprintf(`"%s"`, exe))
	}
	if err := k.DeleteValue(runValueName); err != nil && err != registry.ErrNotExist {
		return err
	}
	return nil
}
