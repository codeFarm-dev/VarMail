//go:build windows

package main

import (
	"os"
	"strings"
	"testing"
)

func TestBuildToastXML(t *testing.T) {
	xml := buildToastXML(
		"测试主题 <1>",
		"发件人 · 摘要",
		toastTarget{AccountID: 2, Mailbox: "INBOX", UID: 42},
	)
	if strings.Contains(xml, "appLogoOverride") {
		t.Fatalf("did not expect appLogoOverride in XML, got:\n%s", xml)
	}
	if !strings.Contains(xml, "测试主题 &lt;1&gt;") {
		t.Fatalf("expected escaped title in XML, got:\n%s", xml)
	}
	if !strings.Contains(xml, `content="标为已读"`) {
		t.Fatalf("expected mark-read action in XML, got:\n%s", xml)
	}
}

func TestPreviewToastManual(t *testing.T) {
	if os.Getenv("VARMAIL_PREVIEW_TOAST") != "1" {
		t.Skip("set VARMAIL_PREVIEW_TOAST=1 to send a real Windows toast notification")
	}
	if err := registerAppUserModelID(); err != nil {
		t.Fatalf("registerAppUserModelID failed: %v", err)
	}
	if err := showToast("新邮件预览", "这是一条测试通知，正文区域不再被图标占用", toastTarget{}); err != nil {
		t.Fatalf("showToast failed: %v", err)
	}
}
