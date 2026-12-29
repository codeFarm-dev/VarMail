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
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"varmail/internal/notifiercore"
)

const (
	protocolScheme = "varmailnotifier"
	// 使用新 AUMID 避免受旧版未注册的 Varmail.Notifier 在 Windows 通知服务中的缓存影响。
	appID          = "Varmail.Mail"
	appDisplayName = "万脉邮箱"
	toastIconSize  = 128
	toastIconFile  = "app-icon.png"
)

var (
	shell32                               = windows.NewLazySystemDLL("shell32.dll")
	procSetCurrentProcessExplicitAppUMID  = shell32.NewProc("SetCurrentProcessExplicitAppUserModelID")
)

// toastTarget 描述单封邮件通知的直达目标（AccountID=0 表示批量汇总通知）。
type toastTarget struct {
	AccountID int64
	Mailbox   string
	UID       uint32
}

// showToast 弹出一条 Toast 通知：优先使用纯 Go 原生 WinRT COM API，失败时回退 PowerShell。
func showToast(title, body string, target toastTarget) error {
	xml := buildToastXML(title, body, target)
	if err := showToastNative(appID, xml); err == nil {
		return nil
	} else {
		log.Printf("native winrt toast failed, fallback to powershell: %v", err)
	}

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

func buildToastXML(title, body string, target toastTarget) string {
	openURL := protocolScheme + "://open"
	actions := fmt.Sprintf(`<action content="打开邮件" arguments="%s" activationType="protocol" />`, html.EscapeString(openURL))
	if target.AccountID > 0 && target.UID > 0 {
		q := url.Values{}
		q.Set("acc", fmt.Sprintf("%d", target.AccountID))
		if target.Mailbox != "" {
			q.Set("mb", target.Mailbox)
		}
		q.Set("uid", fmt.Sprintf("%d", target.UID))
		qs := q.Encode()
		openURL = protocolScheme + "://open?" + qs
		readURL := protocolScheme + "://read?" + qs
		actions = fmt.Sprintf(
			`<action content="打开邮件" arguments="%s" activationType="protocol" />`+
				`<action content="标为已读" arguments="%s" activationType="protocol" />`,
			html.EscapeString(openURL), html.EscapeString(readURL))
	}
	return fmt.Sprintf(`<toast launch="%s" activationType="protocol">
  <visual><binding template="ToastGeneric">
    <text>%s</text>
    <text>%s</text>
  </binding></visual>
  <actions>%s</actions>
  <audio src="ms-winsoundevent:Notification.Default" />
</toast>`, html.EscapeString(openURL), html.EscapeString(title), html.EscapeString(body), actions)
}

// ensureToastIcon 在用户配置目录中生成并返回 128×128 品牌 PNG 图标路径（幂等）。
func ensureToastIcon() (string, error) {
	dir, err := notifiercore.ConfigDir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	pngBytes, err := notifiercore.RenderTrayIconPNG(toastIconSize, false)
	if err != nil {
		return "", err
	}
	p := filepath.Join(dir, toastIconFile)
	if existing, err := os.ReadFile(p); err == nil && bytes.Equal(existing, pngBytes) {
		return p, nil
	}
	if err := os.WriteFile(p, pngBytes, 0o644); err != nil {
		return "", err
	}
	return p, nil
}

// registerAppUserModelID 在 HKCU 注册 AppUserModelID 的显示名称与图标，
// 使 Windows Toast 通知顶部标题显示为「万脉邮箱」并在标题左侧展示品牌小 Logo（无需管理员权限）。
func registerAppUserModelID() error {
	if u16, err := windows.UTF16PtrFromString(appID); err == nil {
		_, _, _ = procSetCurrentProcessExplicitAppUMID.Call(uintptr(unsafe.Pointer(u16)))
	}

	iconPath, iconErr := ensureToastIcon()
	if iconErr != nil {
		log.Printf("生成通知图标失败：%v", iconErr)
	}

	keyPath := `Software\Classes\AppUserModelId\` + appID
	k, _, err := registry.CreateKey(registry.CURRENT_USER, keyPath, registry.SET_VALUE|registry.CREATE_SUB_KEY)
	if err != nil {
		return err
	}
	defer k.Close()

	if err := k.SetStringValue("DisplayName", appDisplayName); err != nil {
		return err
	}
	if iconPath != "" {
		if err := k.SetStringValue("IconUri", iconPath); err != nil {
			return err
		}
	}
	return nil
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
