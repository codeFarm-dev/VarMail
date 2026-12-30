//go:build windows

// 开机自启：写 HKCU\Software\Microsoft\Windows\CurrentVersion\Run，
// 并校验/同步当前可执行文件路径与 Windows 启动项启用状态（StartupApproved）。
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows/registry"
)

const (
	runValueName       = "VarmailNotifier"
	runRegPath         = `Software\Microsoft\Windows\CurrentVersion\Run`
	startupApprovedKey = `Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\Run`
)

func autostartPath() string {
	return runRegPath
}

// currentExecutablePath 返回当前进程的规范化绝对路径。
func currentExecutablePath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if abs, err := filepath.Abs(exe); err == nil {
		exe = abs
	}
	return filepath.Clean(exe), nil
}

// normalizeAutostartPath 从注册表命令行字符串中提取可执行文件路径并规范化（小写），
// 用于在 Windows 下做大小写不敏感的路径比对。
func normalizeAutostartPath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, `"`) {
		if end := strings.Index(s[1:], `"`); end >= 0 {
			s = s[1 : 1+end]
		} else {
			s = strings.Trim(s, `"`)
		}
	} else if idx := strings.IndexAny(s, " \t"); idx >= 0 {
		// 未加引号时若后面带参数，仅截取 .exe 之前的部分（若路径本身不含 .exe 则保留原串）。
		lower := strings.ToLower(s)
		if exeIdx := strings.Index(lower, ".exe"); exeIdx >= 0 {
			s = s[:exeIdx+4]
		}
	}
	return strings.ToLower(filepath.Clean(strings.TrimSpace(s)))
}

// autostartMatchesExe 判断注册表值是否指向当前可执行文件。
func autostartMatchesExe(regVal, exePath string) bool {
	a := normalizeAutostartPath(regVal)
	b := normalizeAutostartPath(exePath)
	return a != "" && b != "" && a == b
}

// isStartupApprovedEnabled 判断 Windows 任务管理器 StartupApproved 二进制值是否为启用状态。
// 按 Windows 约定：首字节为偶数（如 0x02 / 0x06）表示启用，奇数（如 0x03 / 0x07）表示禁用；
// 空值或不存在视为默认启用。
func isStartupApprovedEnabled(data []byte) bool {
	if len(data) == 0 {
		return true
	}
	return data[0]&1 == 0
}

// isStartupApprovedAllowed 查询注册表 StartupApproved\Run 中本程序是否未被禁用。
func isStartupApprovedAllowed() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, startupApprovedKey, registry.QUERY_VALUE)
	if err != nil {
		return true
	}
	defer k.Close()
	data, _, err := k.GetBinaryValue(runValueName)
	if err != nil {
		return true
	}
	return isStartupApprovedEnabled(data)
}

// enableStartupApproved 若本程序曾在任务管理器启动项中被禁用，则恢复为启用状态。
func enableStartupApproved() {
	k, err := registry.OpenKey(registry.CURRENT_USER, startupApprovedKey, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return
	}
	defer k.Close()
	data, _, err := k.GetBinaryValue(runValueName)
	if err != nil || isStartupApprovedEnabled(data) {
		return
	}
	// 写回标准 12 字节启用标记（0x02 + 11 个 0），让任务管理器与系统均识别为已启用。
	enabled := make([]byte, 12)
	enabled[0] = 0x02
	_ = k.SetBinaryValue(runValueName, enabled)
}

// isAutostart 查询当前可执行文件是否已正确配置为开机启动且未被系统禁用。
func isAutostart() bool {
	exe, err := currentExecutablePath()
	if err != nil {
		return false
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, autostartPath(), registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	v, _, err := k.GetStringValue(runValueName)
	if err != nil || !autostartMatchesExe(v, exe) {
		return false
	}
	return isStartupApprovedAllowed()
}

// setAutostart 开启或取消开机启动。
// 开启时始终将注册表路径更新为当前可执行文件并确保 StartupApproved 为启用态，
// 避免程序重命名、移动或升级后注册表仍指向旧路径导致开机自启失效。
func setAutostart(on bool) error {
	if on {
		exe, err := currentExecutablePath()
		if err != nil {
			return err
		}
		k, _, err := registry.CreateKey(registry.CURRENT_USER, autostartPath(), registry.SET_VALUE)
		if err != nil {
			return err
		}
		defer k.Close()
		if err := k.SetStringValue(runValueName, fmt.Sprintf(`"%s"`, exe)); err != nil {
			return err
		}
		enableStartupApproved()
		return nil
	}

	k, err := registry.OpenKey(registry.CURRENT_USER, autostartPath(), registry.SET_VALUE)
	if err != nil {
		if err == registry.ErrNotExist {
			return nil
		}
		return err
	}
	defer k.Close()
	if err := k.DeleteValue(runValueName); err != nil && err != registry.ErrNotExist {
		return err
	}
	return nil
}
