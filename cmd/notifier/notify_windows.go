//go:build windows

// Windows Toast 通知与自定义 URL 协议。
// 通知正文/按钮以 protocol 方式激活 varmailnotifier://，由本程序
// （另一实例，命令行收到协议参数）换取令牌并打开浏览器。
package main

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"html"
	"log"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows/registry"
)

const (
	protocolScheme = "varmailnotifier"
	appID          = "Varmail.Notifier"
)

// showToast 弹出一条 Toast 通知。title 为标题，body 为正文第二行。
func showToast(title, body string) error {
	xml := buildToastXML(title, body)
	script := toastPowerShell(appID, xml)
	enc := base64.StdEncoding.EncodeToString(toUTF16LE(script))

	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-EncodedCommand", enc)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000} // CREATE_NO_WINDOW
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() {
		if err := cmd.Wait(); err != nil {
			log.Printf("toast powershell failed: %v: %s", err, stderr.String())
		} else if s := stderr.String(); s != "" {
			log.Printf("toast powershell warning: %s", s)
		}
	}()
	return nil
}

func buildToastXML(title, body string) string {
	return fmt.Sprintf(`<toast launch="%[1]s://open" activationType="protocol">
  <visual><binding template="ToastGeneric">
    <text>%[2]s</text>
    <text>%[3]s</text>
  </binding></visual>
  <actions>
    <action content="打开邮件" arguments="%[1]s://open" activationType="protocol" />
  </actions>
  <audio src="ms-winsoundevent:Notification.Default" />
</toast>`, protocolScheme, html.EscapeString(title), html.EscapeString(body))
}

func toastPowerShell(appID, xml string) string {
	return fmt.Sprintf(`$ErrorActionPreference='Stop'`+"\n"+
		`[Windows.UI.Notifications.ToastNotificationManager, Windows.UI.Notifications, ContentType=WindowsRuntime] | Out-Null`+"\n"+
		`[Windows.Data.Xml.Dom.XmlDocument, Windows.Data.Xml.Dom.XmlDocument, ContentType=WindowsRuntime] | Out-Null`+"\n"+
		`$xml = New-Object Windows.Data.Xml.Dom.XmlDocument`+"\n"+
		`$xml.LoadXml(%s)`+"\n"+
		`$toast = [Windows.UI.Notifications.ToastNotification]::new($xml)`+"\n"+
		`[Windows.UI.Notifications.ToastNotificationManager]::CreateToastNotifier('%s').Show($toast)`+"\n",
		psQuote(xml), appID)
}

// psQuote 生成 PowerShell 单引号字符串（单引号双写）。
func psQuote(s string) string {
	return "'" + replaceAll(s, "'", "''") + "'"
}

func replaceAll(s, old, new string) string {
	var b []byte
	for i := 0; i < len(s); i++ {
		if i+len(old) <= len(s) && s[i:i+len(old)] == old {
			b = append(b, new...)
			i += len(old) - 1
			continue
		}
		b = append(b, s[i])
	}
	return string(b)
}

// toUTF16LE 将字符串编码为 UTF-16LE 字节序列。
func toUTF16LE(s string) []byte {
	rs := []rune(s)
	b := make([]byte, len(rs)*2)
	for i, r := range rs {
		v := uint16(r)
		b[i*2] = byte(v)
		b[i*2+1] = byte(v >> 8)
	}
	return b
}

// registerProtocol 在 HKCU 注册自定义 URL 协议（无需管理员权限）。
// 注册后形如 varmailnotifier://open 的链接会以 "<exe>" "<url>" 方式启动本程序。
func registerProtocol() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}

	root := `Software\Classes\` + protocolScheme
	k, _, err := registry.CreateKey(registry.CURRENT_USER, root, registry.SET_VALUE|registry.CREATE_SUB_KEY)
	if err != nil {
		return err
	}
	_ = k.SetStringValue("", "URL:Varmail Notifier")
	_ = k.SetStringValue("URL Protocol", "")
	k.Close()

	cmdKey, _, err := registry.CreateKey(registry.CURRENT_USER,
		root+`\shell\open\command`, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer cmdKey.Close()
	return cmdKey.SetStringValue("", fmt.Sprintf(`"%s" "%%1"`, exe))
}
