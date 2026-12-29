package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"varmail/internal/version"
)

const clientManifestTTL = 5 * time.Minute

const githubReleasesLatestURL = "https://api.github.com/repos/codeFarm-dev/VarMail/releases/latest"

type clientVersionManifest struct {
	Version string            `json:"version"`
	Notes   string            `json:"notes"`
	Proxies []string          `json:"proxies"`
	Assets  map[string]string `json:"assets"`
}

var clientManifestURLs = []string{
	"https://raw.githubusercontent.com/codeFarm-dev/VarMail/main/version.json",
	"https://cdn.jsdelivr.net/gh/codeFarm-dev/VarMail@main/version.json",
	"https://testingcf.jsdelivr.net/gh/codeFarm-dev/VarMail@main/version.json",
}

var defaultDownloadProxies = []string{
	"https://ghfast.top/",
	"https://ghproxy.net/",
	"https://gh-proxy.com/",
}

var fallbackManifest = clientVersionManifest{
	Version: version.Notifier,
	Notes:   "Varmail 桌面提醒客户端",
	Proxies: defaultDownloadProxies,
	Assets: map[string]string{
		"windows_amd64": "https://github.com/codeFarm-dev/VarMail/releases/download/v" + version.Notifier + "/varmail-notifier-windows-amd64.exe",
	},
}

type manifestCache struct {
	mu        sync.Mutex
	manifest  *clientVersionManifest
	fetchedAt time.Time
}

var cachedManifest manifestCache

func getLatestClientManifest() *clientVersionManifest {
	cachedManifest.mu.Lock()
	if cachedManifest.manifest != nil && time.Since(cachedManifest.fetchedAt) < clientManifestTTL {
		m := cachedManifest.manifest
		cachedManifest.mu.Unlock()
		return m
	}
	cachedManifest.mu.Unlock()

	// 优先查询 GitHub Releases API（实时反映已真实发布的最新版本与附件，不受 jsDelivr 12~24 小时边缘缓存影响）；
	// 仅在 GitHub API 不可达或限流时回退到 version.json 与内置兜底。
	m, err := fetchGitHubLatestRelease()
	if err != nil || m == nil {
		m, err = fetchRemoteClientManifest()
	}
	if err != nil || m == nil {
		cp := fallbackManifest
		return &cp
	}

	cachedManifest.mu.Lock()
	cachedManifest.manifest = m
	cachedManifest.fetchedAt = time.Now()
	cachedManifest.mu.Unlock()
	return m
}

func fetchRemoteClientManifest() (*clientVersionManifest, error) {
	client := &http.Client{Timeout: 5 * time.Second}
	var lastErr error
	for _, u := range clientManifestURLs {
		req, err := http.NewRequest(http.MethodGet, u, nil)
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("User-Agent", "varmail-server/"+version.Server)
		req.Header.Set("Cache-Control", "no-cache")
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		resp.Body.Close()
		if readErr != nil || resp.StatusCode != http.StatusOK {
			if readErr != nil {
				lastErr = readErr
			} else {
				lastErr = fmt.Errorf("status %d", resp.StatusCode)
			}
			continue
		}
		var m clientVersionManifest
		if err := json.Unmarshal(body, &m); err != nil {
			lastErr = err
			continue
		}
		m.Version = strings.TrimPrefix(strings.TrimSpace(m.Version), "v")
		if m.Version == "" || len(m.Assets) == 0 {
			lastErr = fmt.Errorf("invalid manifest")
			continue
		}
		return &m, nil
	}
	return nil, lastErr
}

func fetchGitHubLatestRelease() (*clientVersionManifest, error) {
	client := &http.Client{Timeout: 5 * time.Second}
	req, err := http.NewRequest(http.MethodGet, githubReleasesLatestURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "varmail-server/"+version.Server)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("github api status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return nil, err
	}
	var rel struct {
		TagName string `json:"tag_name"`
		Body    string `json:"body"`
		Assets  []struct {
			Name               string `json:"name"`
			BrowserDownloadURL string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := json.Unmarshal(body, &rel); err != nil {
		return nil, err
	}
	ver := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(rel.TagName), "v"), "V")
	if ver == "" {
		return nil, fmt.Errorf("empty tag_name")
	}
	assets := map[string]string{}
	for _, a := range rel.Assets {
		name := strings.ToLower(a.Name)
		u := strings.TrimSpace(a.BrowserDownloadURL)
		if u == "" || !strings.Contains(name, "notifier") {
			continue
		}
		switch {
		case strings.Contains(name, "windows") && strings.Contains(name, "arm64"):
			assets["windows_arm64"] = u
		case strings.Contains(name, "windows") || strings.HasSuffix(name, ".exe"):
			if _, ok := assets["windows_amd64"]; !ok {
				assets["windows_amd64"] = u
			}
		case strings.Contains(name, "linux") && strings.Contains(name, "arm64"):
			assets["linux_arm64"] = u
		case strings.Contains(name, "linux"):
			assets["linux_amd64"] = u
		case (strings.Contains(name, "darwin") || strings.Contains(name, "mac")) && strings.Contains(name, "arm64"):
			assets["darwin_arm64"] = u
		case strings.Contains(name, "darwin") || strings.Contains(name, "mac"):
			assets["darwin_amd64"] = u
		}
	}
	if len(assets) == 0 {
		return nil, fmt.Errorf("no matching notifier assets")
	}
	return &clientVersionManifest{
		Version: ver,
		Notes:   strings.TrimSpace(rel.Body),
		Proxies: defaultDownloadProxies,
		Assets:  assets,
	}, nil
}

func detectClientPlatform(r *http.Request) (goos, goarch string) {
	qOS := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("os")))
	qArch := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("arch")))

	ua := strings.ToLower(r.UserAgent())
	chPlatform := strings.ToLower(strings.Trim(r.Header.Get("Sec-CH-UA-Platform"), `"`))
	chArch := strings.ToLower(strings.Trim(r.Header.Get("Sec-CH-UA-Arch"), `"`))

	switch qOS {
	case "windows", "win", "win32", "win64":
		goos = "windows"
	case "linux":
		goos = "linux"
	case "darwin", "mac", "macos":
		goos = "darwin"
	default:
		switch {
		case strings.Contains(chPlatform, "win") || strings.Contains(ua, "windows"):
			goos = "windows"
		case strings.Contains(chPlatform, "mac") || strings.Contains(ua, "mac os x") || strings.Contains(ua, "macintosh"):
			goos = "darwin"
		case strings.Contains(chPlatform, "linux") || strings.Contains(ua, "linux") || strings.Contains(ua, "x11"):
			goos = "linux"
		default:
			goos = "windows"
		}
	}

	switch qArch {
	case "amd64", "x86_64", "x64", "x86":
		goarch = "amd64"
	case "arm64", "aarch64", "arm":
		goarch = "arm64"
	default:
		switch {
		case strings.Contains(chArch, "arm") || strings.Contains(ua, "aarch64") || strings.Contains(ua, "arm64"):
			goarch = "arm64"
		default:
			goarch = "amd64"
		}
	}
	return goos, goarch
}

func selectAssetURL(assets map[string]string, goos, goarch string) (key, rawURL string) {
	key = goos + "_" + goarch
	if u := strings.TrimSpace(assets[key]); u != "" {
		return key, u
	}
	// Windows ARM64 可兼容运行 x64 版本
	if goos == "windows" {
		if u := strings.TrimSpace(assets["windows_amd64"]); u != "" {
			return "windows_amd64", u
		}
	}
	return key, ""
}

func buildClientDownloadCandidates(rawURL string, proxies []string) []string {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return nil
	}
	list := proxies
	if len(list) == 0 {
		list = defaultDownloadProxies
	}
	candidates := make([]string, 0, len(list)+1)
	seen := make(map[string]struct{}, len(list)+1)
	for _, p := range list {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if !strings.HasSuffix(p, "/") {
			p += "/"
		}
		u := p + rawURL
		if _, ok := seen[u]; !ok {
			seen[u] = struct{}{}
			candidates = append(candidates, u)
		}
	}
	if _, ok := seen[rawURL]; !ok {
		candidates = append(candidates, rawURL)
	}
	return candidates
}

func resolveReachableDownloadURL(rawURL string, proxies []string) string {
	candidates := buildClientDownloadCandidates(rawURL, proxies)
	if len(candidates) == 0 {
		return ""
	}
	client := &http.Client{Timeout: 3 * time.Second}
	for _, u := range candidates {
		req, err := http.NewRequest(http.MethodHead, u, nil)
		if err != nil {
			continue
		}
		req.Header.Set("User-Agent", "varmail-server/"+version.Server)
		resp, err := client.Do(req)
		if err != nil {
			continue
		}
		resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 400 {
			return u
		}
	}
	return candidates[0]
}

// downloadNotifier 根据客户端系统与架构，通过国内友好的 GitHub 镜像加速重定向下载客户端。
func (s *Server) downloadNotifier(w http.ResponseWriter, r *http.Request) {
	m := getLatestClientManifest()
	goos, goarch := detectClientPlatform(r)
	key, rawAsset := selectAssetURL(m.Assets, goos, goarch)
	if rawAsset == "" {
		writeError(w, http.StatusNotFound, fmt.Errorf("暂无适用于 %s 的客户端安装包，当前仅支持 Windows", key))
		return
	}
	target := resolveReachableDownloadURL(rawAsset, m.Proxies)
	if target == "" {
		writeError(w, http.StatusBadGateway, fmt.Errorf("无法解析客户端下载地址"))
		return
	}
	http.Redirect(w, r, target, http.StatusFound)
}
