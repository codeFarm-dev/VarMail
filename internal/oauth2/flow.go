// Package oauth2 实现 Outlook/Office 365 的 OAuth2 Device Code Flow，
// 适用于自部署 Web 应用（无固定回调地址）。
package oauth2

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

const (
	// ClientID 是 Varmail 在 Microsoft Entra 注册的应用 ID（公开，非机密）。
	ClientID = "2fa334ed-8442-470c-a6e1-5735ce713882"
	// Scopes 申请 IMAP 读取、SMTP 发送与离线刷新权限（同属 outlook.office.com 资源）。
	Scopes = "https://outlook.office.com/IMAP.AccessAsUser.All https://outlook.office.com/SMTP.Send offline_access"
)

var (
	deviceCodeURL = "https://login.microsoftonline.com/consumers/oauth2/v2.0/devicecode"
	tokenURL      = "https://login.microsoftonline.com/consumers/oauth2/v2.0/token"
)

// TokenURL 返回 token 端点（供刷新 token 使用）。
func TokenURL() string { return tokenURL }

// DeviceCodeResponse 是微软 /devicecode 端点的返回。
type DeviceCodeResponse struct {
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURI string `json:"verification_uri"`
	ExpiresIn       int    `json:"expires_in"`
	Interval        int    `json:"interval"`
	Message         string `json:"message"`
}

// Flow 管理一次 Device Code Flow。
type Flow struct {
	DeviceCode string
	UserCode   string
	VerifyURL  string
	Interval   int
	ExpiresAt  time.Time
}

// Start 请求设备码，返回用户需输入的代码和验证地址。
func Start() (*Flow, error) {
	data := url.Values{
		"client_id": {ClientID},
		"scope":     {Scopes},
	}
	resp, err := http.PostForm(deviceCodeURL, data)
	if err != nil {
		return nil, fmt.Errorf("请求设备码失败：%w", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("请求设备码失败（%d）：%s", resp.StatusCode, body)
	}

	var dcr DeviceCodeResponse
	if err := json.Unmarshal(body, &dcr); err != nil {
		return nil, fmt.Errorf("解析设备码响应失败：%w", err)
	}

	return &Flow{
		DeviceCode: dcr.DeviceCode,
		UserCode:   dcr.UserCode,
		VerifyURL:  dcr.VerificationURI,
		Interval:   dcr.Interval,
		ExpiresAt:  time.Now().Add(time.Duration(dcr.ExpiresIn) * time.Second),
	}, nil
}

// Poll 轮询微软 token 端点，直到用户完成授权或超时。
func (f *Flow) Poll(ctx context.Context) (*oauth2.Token, error) {
	interval := time.Duration(f.Interval) * time.Second
	if interval < 3*time.Second {
		interval = 3 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
			if time.Now().After(f.ExpiresAt) {
				return nil, fmt.Errorf("设备码已过期，请重新获取")
			}
			token, done, err := f.tryToken()
			if err != nil {
				return nil, err
			}
			if done {
				return token, nil
			}
		}
	}
}

// tryToken 尝试用 device_code 换 token，done=false 表示用户尚未完成授权。
func (f *Flow) tryToken() (*oauth2.Token, bool, error) {
	data := url.Values{
		"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
		"client_id":   {ClientID},
		"device_code": {f.DeviceCode},
	}
	resp, err := http.PostForm(tokenURL, data)
	if err != nil {
		return nil, false, fmt.Errorf("请求 token 失败：%w", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == http.StatusOK {
		// 注意：x/oauth2 v0.37.0 的 Token 不再把 expires_in 自动换算为 Expiry
		// （新增独立 ExpiresIn 字段，由调用方自行换算）。直接 Unmarshal 到
		// oauth2.Token 会导致 Expiry 零值、每次使用都被误判过期而强制刷新。
		var wire struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
			TokenType    string `json:"token_type"`
			ExpiresIn    int64  `json:"expires_in"`
			Scope        string `json:"scope"`
		}
		if err := json.Unmarshal(body, &wire); err != nil {
			return nil, false, fmt.Errorf("解析 token 失败：%w", err)
		}
		if wire.AccessToken == "" {
			return nil, false, fmt.Errorf("token 响应缺少 access_token：%s", body)
		}
		tok := &oauth2.Token{
			AccessToken:  wire.AccessToken,
			RefreshToken: wire.RefreshToken,
			TokenType:    wire.TokenType,
		}
		if wire.ExpiresIn > 0 {
			tok.Expiry = time.Now().Add(time.Duration(wire.ExpiresIn) * time.Second)
		}
		// 微软会在响应中回显实际授予的 scope；缺少 IMAP 权限时快速失败，
		// 避免后续 IMAP 登录才报含义模糊的 "User is authenticated but not connected"。
		if wire.Scope != "" && !strings.Contains(wire.Scope, "IMAP.AccessAsUser.All") {
			return nil, false, fmt.Errorf("授权响应缺少 IMAP 权限（实际 scope：%s），请在 Azure 应用中确认已授予 IMAP.AccessAsUser.All 并重新授权", wire.Scope)
		}
		return tok, true, nil
	}

	// 400 系列错误：authorization_pending / slow_down / expired_token 等
	var errResp struct {
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	if err := json.Unmarshal(body, &errResp); err != nil {
		return nil, false, fmt.Errorf("token 请求失败（%d）：%s", resp.StatusCode, body)
	}

	switch errResp.Error {
	case "authorization_pending":
		return nil, false, nil // 继续轮询
	case "slow_down":
		time.Sleep(5 * time.Second)
		return nil, false, nil
	case "expired_token":
		return nil, false, fmt.Errorf("设备码已过期，请重新获取")
	case "authorization_declined":
		return nil, false, fmt.Errorf("用户拒绝了授权")
	default:
		return nil, false, fmt.Errorf("授权失败：%s（%s）", errResp.Error, errResp.ErrorDescription)
	}
}
