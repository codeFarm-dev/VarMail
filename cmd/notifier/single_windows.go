//go:build windows

// 单实例控制：通过命名 Mutex 保证托盘程序只运行一个实例。
package main

import (
	"golang.org/x/sys/windows"
)

func singleInstance() func() {
	name, _ := windows.UTF16PtrFromString("VarmailNotifier_SingleInstance")
	h, err := windows.CreateMutex(nil, false, name)
	if err == windows.ERROR_ALREADY_EXISTS {
		if h != 0 {
			_ = windows.CloseHandle(h)
		}
		return nil
	}
	if err != nil {
		return func() {}
	}
	return func() { _ = windows.CloseHandle(h) }
}
