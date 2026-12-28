// Package notifiercore 提供万脉邮箱桌面提醒客户端的跨平台核心能力
// （Windows / macOS / Linux 共用）：
//   - 配置持久化与本地 AES-256-GCM 密码加密
//   - 与 Varmail 服务端的 SSE 新邮件事件流长连接、未读拉取与一次性自动登录
//   - 多邮箱菜单折叠规则、通知文案格式化与纯标准库品牌图标渲染
//
// 各平台客户端只需实现极薄的系统托盘、弹窗通知、设置界面、单实例与开机自启壳层。
package notifiercore

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Config 是提醒客户端的本地配置。
type Config struct {
	Server    string `json:"server"`                // 形如 http://192.168.1.10:8947
	Username  string `json:"username"`              // Web 端登录用户名
	PassEnc   string `json:"passEnc"`               // 加密后的密码（Base64，nonce 前置）
	Autostart bool   `json:"autostart"`             // 随系统启动
	Muted     bool   `json:"muted,omitempty"`       // 免打扰：仅变色图标不弹桌面通知
	LastEvent int64  `json:"lastEventId,omitempty"` // 已收到的最大提醒事件 ID（离线补推水位）
}

// saveMu 串行化配置文件写入：事件水位更新在后台 goroutine，
// 与 UI 线程保存配置并发进行，避免交错写坏文件或丢字段。
var saveMu sync.Mutex

// ConfigDir 返回当前平台的用户配置目录：
//   - Windows: %AppData%\VarmailNotifier
//   - macOS:   ~/Library/Application Support/VarmailNotifier
//   - Linux:   $XDG_CONFIG_HOME/VarmailNotifier（默认 ~/.config/VarmailNotifier）
func ConfigDir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "VarmailNotifier"), nil
}

// ConfigPath 返回配置文件完整路径。
func ConfigPath() (string, error) {
	dir, err := ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "config.json"), nil
}

// InitLogFile 将标准 log 输出重定向到配置目录下的 notifier.log，便于排查问题。
func InitLogFile() {
	dir, err := ConfigDir()
	if err != nil {
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(dir, "notifier.log"),
		os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	log.SetOutput(f)
	log.SetFlags(log.LstdFlags | log.Lshortfile)
}

// LoadConfig 读取配置；文件不存在时返回空配置（不视为错误）。
func LoadConfig() (*Config, error) {
	p, err := ConfigPath()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return &Config{}, nil
	}
	if err != nil {
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, err
	}
	return &c, nil
}

// Save 写入配置（密码字段需先加密）。
func (c *Config) Save() error {
	saveMu.Lock()
	defer saveMu.Unlock()
	return c.saveLocked()
}

// SetLastEventID 推进离线补推水位并落盘；水位只增不减。
func (c *Config) SetLastEventID(id int64) {
	if id <= 0 {
		return
	}
	saveMu.Lock()
	defer saveMu.Unlock()
	if id <= c.LastEvent {
		return
	}
	c.LastEvent = id
	_ = c.saveLocked()
}

// saveLocked 写入配置文件，调用方须持有 saveMu。
func (c *Config) saveLocked() error {
	dir, err := ConfigDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	p := filepath.Join(dir, "config.json")
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, data, 0o600)
}

// Ready 判断配置是否完整可用。
func (c *Config) Ready() bool {
	return c.Server != "" && c.Username != "" && c.PassEnc != ""
}

// BuildDraftConfig 用用户输入构造待保存配置：
// 规范化服务器地址（缺协议头时补 http://）并加密密码。
func BuildDraftConfig(server, user, pass string) *Config {
	server = strings.TrimSpace(server)
	server = strings.TrimRight(server, "/")
	if server != "" && !strings.HasPrefix(server, "http://") && !strings.HasPrefix(server, "https://") {
		server = "http://" + server
	}
	c := &Config{Server: server, Username: strings.TrimSpace(user)}
	_ = c.SetPassword(pass)
	return c
}

// ValidateConfig 校验必填项。
func ValidateConfig(c *Config) error {
	switch {
	case c.Server == "":
		return errors.New("请填写服务器地址（IP:端口）")
	case c.Username == "":
		return errors.New("请填写用户名")
	case c.PassEnc == "":
		return errors.New("请填写密码")
	}
	return nil
}

// Password 解密并返回本地保存的密码。
func (c *Config) Password() (string, error) {
	if c.PassEnc == "" {
		return "", nil
	}
	raw, err := base64.StdEncoding.DecodeString(c.PassEnc)
	if err != nil {
		return "", err
	}
	gcm, err := localCipher()
	if err != nil {
		return "", err
	}
	if len(raw) < gcm.NonceSize() {
		return "", errors.New("密文过短")
	}
	nonce, ciphertext := raw[:gcm.NonceSize()], raw[gcm.NonceSize():]
	out, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// SetPassword 用本机 AES-256-GCM 密钥加密密码并写入 PassEnc。
func (c *Config) SetPassword(pass string) error {
	if pass == "" {
		c.PassEnc = ""
		return nil
	}
	gcm, err := localCipher()
	if err != nil {
		return err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return err
	}
	sealed := gcm.Seal(nonce, nonce, []byte(pass), nil)
	c.PassEnc = base64.StdEncoding.EncodeToString(sealed)
	return nil
}

// localCipher 返回以本机密钥初始化的 AES-GCM。
// 密钥文件不存在时随机生成（32 字节）。
func localCipher() (cipher.AEAD, error) {
	dir, err := ConfigDir()
	if err != nil {
		return nil, err
	}
	keyPath := filepath.Join(dir, "key.bin")

	key, err := os.ReadFile(keyPath)
	if errors.Is(err, os.ErrNotExist) {
		key = make([]byte, 32)
		if _, err := io.ReadFull(rand.Reader, key); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(keyPath, key, 0o600); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	} else if len(key) != 32 {
		return nil, errors.New("本地密钥长度非法")
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
