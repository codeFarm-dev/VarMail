//go:build windows

package main

import "testing"

func TestNormalizeAutostartPath(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{`"D:\Program Files\varmail-notifier-windows-amd64.exe"`, `d:\program files\varmail-notifier-windows-amd64.exe`},
		{`  "C:\Tools\Varmail\varmail-notifier.exe" --minimized  `, `c:\tools\varmail\varmail-notifier.exe`},
		{`D:\Program Files\varmail-notifier.exe`, `d:\program files\varmail-notifier.exe`},
		{`D:\Tools\varmail-notifier.exe --bg`, `d:\tools\varmail-notifier.exe`},
		{``, ``},
	}
	for _, tc := range cases {
		if got := normalizeAutostartPath(tc.raw); got != tc.want {
			t.Errorf("normalizeAutostartPath(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestAutostartMatchesExe(t *testing.T) {
	exe := `D:\Program Files\varmail-notifier-windows-amd64.exe`
	if !autostartMatchesExe(`"d:\Program Files\varmail-notifier-windows-amd64.exe"`, exe) {
		t.Fatalf("expected matching quoted path with different case")
	}
	if autostartMatchesExe(`"D:\Program Files\varmail-notifier.exe"`, exe) {
		t.Fatalf("stale filename must not match current executable")
	}
}

func TestIsStartupApprovedEnabled(t *testing.T) {
	if !isStartupApprovedEnabled(nil) {
		t.Fatalf("empty value should be treated as enabled")
	}
	if !isStartupApprovedEnabled([]byte{0x02, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}) {
		t.Fatalf("0x02 should be enabled")
	}
	if isStartupApprovedEnabled([]byte{0x03, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}) {
		t.Fatalf("0x03 should be disabled")
	}
}
