package api

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"varmail/internal/appconf"
)

// getDataDir 返回当前正在使用的数据目录。
func (s *Server) getDataDir(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{
		"dir": s.dataDir, "defaultDir": appconf.DefaultDir(),
	})
}

// setDataDir 保存新的数据目录设置；migrate 为 true 时把数据库与
// 主密钥一致性迁移到新目录。设置在程序重启后生效。
func (s *Server) setDataDir(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Dir     string `json:"dir"`
		Migrate bool   `json:"migrate"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, errors.New("请求数据无效"))
		return
	}
	dir := filepath.Clean(strings.TrimSpace(req.Dir))
	if dir == "" || dir == "." {
		writeError(w, http.StatusBadRequest, errors.New("请填写有效的目录路径"))
		return
	}

	curAbs, _ := filepath.Abs(s.dataDir)
	newAbs, _ := filepath.Abs(dir)
	if strings.EqualFold(curAbs, newAbs) {
		writeJSON(w, http.StatusOK, map[string]bool{"same": true})
		return
	}

	// 创建并验证可写
	if err := os.MkdirAll(newAbs, 0o755); err != nil {
		writeError(w, http.StatusBadRequest, errors.New("无法创建目录："+err.Error()))
		return
	}
	probe := filepath.Join(newAbs, ".varmail-write-test")
	if err := os.WriteFile(probe, []byte("ok"), 0o644); err != nil {
		writeError(w, http.StatusBadRequest, errors.New("目录不可写："+err.Error()))
		return
	}
	os.Remove(probe)

	migrated := false
	if req.Migrate {
		destDB := filepath.Join(newAbs, "varmail.db")
		if _, err := os.Stat(destDB); err == nil {
			writeError(w, http.StatusBadRequest,
				errors.New("目标目录已存在 varmail.db，为避免覆盖请选择空目录"))
			return
		}
		// VACUUM INTO 产出一致性的数据库快照
		if err := s.st.VacuumInto(destDB); err != nil {
			writeError(w, http.StatusBadGateway, errors.New("数据库迁移失败："+err.Error()))
			return
		}
		if err := copyCompanionFiles(curAbs, newAbs); err != nil {
			writeError(w, http.StatusBadGateway, errors.New("主密钥迁移失败："+err.Error()))
			return
		}
		migrated = true
	}

	if err := appconf.WriteDataDir(newAbs); err != nil {
		writeError(w, http.StatusInternalServerError, errors.New("无法写入引导配置"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"restartNeeded": true, "migrated": migrated, "dir": newAbs,
	})
}

// copyCompanionFiles 复制数据目录中除数据库文件外的全部内容
// （主密钥 key.secret 必须随数据库一起迁移）。
func copyCompanionFiles(srcDir, dstDir string) error {
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if name == "varmail.db" || strings.HasPrefix(name, "varmail.db-") ||
			name == "varmail.conf" || strings.HasSuffix(name, "write-test") {
			continue
		}
		if err := copyFile(filepath.Join(srcDir, name), filepath.Join(dstDir, name)); err != nil {
			return err
		}
	}
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}

// restart 重启程序：先派生脱离的新进程，再通知 main 优雅关闭。
func (s *Server) restart(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	go func() {
		time.Sleep(400 * time.Millisecond) // 等待响应发出
		if err := spawnDetached(filepath.Join(s.dataDir, "varmail.log")); err != nil {
			return
		}
		s.restartCh <- struct{}{}
	}()
}
