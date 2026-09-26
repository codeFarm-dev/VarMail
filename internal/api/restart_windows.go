//go:build windows

package api

import (
	"os"
	"os/exec"
	"syscall"
)

const (
	winDetachedProcess  = 0x00000008
	winNewProcessGroup  = 0x00000200
	winBreakawayFromJob = 0x01000000
)

// spawnDetached 启动一个脱离当前进程的新实例。
func spawnDetached(logPath string) error {
	cmd := exec.Command(os.Args[0], os.Args[1:]...)
	if wd, err := os.Getwd(); err == nil {
		cmd.Dir = wd
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: winDetachedProcess | winNewProcessGroup | winBreakawayFromJob,
	}
	if logPath != "" {
		if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
			cmd.Stdout = f
			cmd.Stderr = f
		}
	}
	return cmd.Start()
}
