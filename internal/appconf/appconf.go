// Package appconf 管理程序的引导级配置：数据目录的解析与持久化。
// 数据目录保存主密钥（key.secret）与邮件数据库（varmail.db），
// 二者必须一起迁移，否则已保存的邮箱密码将无法解密。
package appconf

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
)

const (
	confName = "varmail.conf"
	dirKey   = "data_dir"
)

// DefaultDir 返回默认数据目录：%AppData%/Varmail。
func DefaultDir() string { return defaultDir() }

// defaultDir 返回默认数据目录：%AppData%/Varmail。
func defaultDir() string {
	base, err := os.UserConfigDir()
	if err != nil || base == "" {
		return filepath.Join(".", "data")
	}
	return filepath.Join(base, "Varmail")
}

// confCandidates 返回引导配置的候选位置：可执行文件目录优先，
// 其次默认数据目录（安装在 Program Files 等不可写位置时的回退）。
func confCandidates() []string {
	out := make([]string, 0, 2)
	if exe, err := os.Executable(); err == nil {
		out = append(out, filepath.Join(filepath.Dir(exe), confName))
	}
	out = append(out, filepath.Join(defaultDir(), confName))
	return out
}

// ReadDataDir 读取引导配置中记录的数据目录；未配置时返回空串。
func ReadDataDir() string {
	for _, p := range confCandidates() {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		dir := scanDir(f)
		f.Close()
		if dir != "" {
			return dir
		}
	}
	return ""
}

// scanDir 从 key=value 格式配置中解析 data_dir。
func scanDir(f *os.File) string {
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if ok && strings.TrimSpace(k) == dirKey {
			if d := strings.Trim(strings.TrimSpace(v), `"'`); d != "" {
				return d
			}
		}
	}
	return ""
}

// WriteDataDir 把数据目录持久化到引导配置。优先写在可执行文件旁，
// 不可写时退回默认数据目录。
func WriteDataDir(dir string) error {
	content := "# Varmail 引导配置（由程序自动生成）\n" +
		dirKey + "=" + dir + "\n"
	data := []byte(content)

	for _, p := range confCandidates() {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			continue
		}
		if err := os.WriteFile(p, data, 0o644); err == nil {
			return nil
		}
	}
	return os.ErrPermission
}
