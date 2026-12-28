package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDetectClientPlatform(t *testing.T) {
	cases := []struct {
		name     string
		url      string
		ua       string
		wantOS   string
		wantArch string
	}{
		{"query_win_amd64", "/download/notifier?os=windows&arch=x86_64", "", "windows", "amd64"},
		{"query_linux_arm64", "/download/notifier?os=linux&arch=aarch64", "", "linux", "arm64"},
		{"ua_windows", "/download/notifier", "Mozilla/5.0 (Windows NT 10.0; Win64; x64)", "windows", "amd64"},
		{"ua_linux_arm", "/download/notifier", "Mozilla/5.0 (X11; Linux aarch64)", "linux", "arm64"},
		{"ua_mac", "/download/notifier", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)", "darwin", "amd64"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.url, nil)
			if tc.ua != "" {
				req.Header.Set("User-Agent", tc.ua)
			}
			gotOS, gotArch := detectClientPlatform(req)
			if gotOS != tc.wantOS || gotArch != tc.wantArch {
				t.Fatalf("got (%s, %s), want (%s, %s)", gotOS, gotArch, tc.wantOS, tc.wantArch)
			}
		})
	}
}

func TestBuildClientDownloadCandidates(t *testing.T) {
	raw := "https://github.com/codeFarm-dev/VarMail/releases/download/v1.1.0.0/varmail-notifier-windows-amd64.exe"
	cands := buildClientDownloadCandidates(raw, []string{"https://ghfast.top", "https://ghproxy.net/"})
	if len(cands) != 3 {
		t.Fatalf("expected 3 candidates, got %d", len(cands))
	}
	if !strings.HasPrefix(cands[0], "https://ghfast.top/https://github.com/") {
		t.Fatalf("unexpected first candidate: %s", cands[0])
	}
	if cands[2] != raw {
		t.Fatalf("expected direct URL as last candidate, got %s", cands[2])
	}
}

func TestSelectAssetURL(t *testing.T) {
	assets := map[string]string{
		"windows_amd64": "https://example.com/win.exe",
	}
	if k, u := selectAssetURL(assets, "windows", "arm64"); k != "windows_amd64" || u == "" {
		t.Fatalf("expected windows_arm64 fallback to windows_amd64, got %s %s", k, u)
	}
	if _, u := selectAssetURL(assets, "linux", "amd64"); u != "" {
		t.Fatalf("expected empty url for missing linux_amd64, got %s", u)
	}
}

func TestActiveNotifierVersionPerUser(t *testing.T) {
	s := &Server{}
	unreg1 := s.registerNotifierVersion(1, "1.0.1.0")
	if got := s.activeNotifierVersion(1); got != "1.0.1.0" {
		t.Fatalf("user 1 expected 1.0.1.0, got %q", got)
	}
	// 其他用户未连接客户端时必须返回空串
	if got := s.activeNotifierVersion(2); got != "" {
		t.Fatalf("user 2 expected empty version, got %q", got)
	}
	// 客户端断开连接后应自动清空
	unreg1()
	if got := s.activeNotifierVersion(1); got != "" {
		t.Fatalf("user 1 expected empty after disconnect, got %q", got)
	}
}
