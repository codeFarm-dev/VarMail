// 客户端账号认证：注册、登录、登出、会话校验。
// 密码使用 PBKDF2-HMAC-SHA256（12 万次迭代）散列，仅依赖标准库。
package api

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"net/http"
	"strings"
	"time"

	"varmail/internal/store"
)

const (
	sessionCookie  = "varmail_sid"
	sessionTTL     = 30 * 24 * time.Hour // 会话有效期 30 天
	pbkdf2Iter     = 120000
	pbkdf2KeyLen   = 32
	pbkdf2SaltSize = 16
)

type ctxKey int

const ctxUser ctxKey = iota

// ---------------- 密码散列 ----------------

// pbkdf2Key 实现 PBKDF2（RFC 2898）。
func pbkdf2Key(password, salt []byte, iter, keyLen int, h func() hash.Hash) []byte {
	prf := hmac.New(h, password)
	hashLen := prf.Size()
	numBlocks := (keyLen + hashLen - 1) / hashLen

	dk := make([]byte, 0, numBlocks*hashLen)
	var block [4]byte
	for i := 1; i <= numBlocks; i++ {
		prf.Reset()
		prf.Write(salt)
		binary.BigEndian.PutUint32(block[:], uint32(i))
		prf.Write(block[:])
		u := prf.Sum(nil)
		t := make([]byte, hashLen)
		copy(t, u)
		for n := 1; n < iter; n++ {
			prf.Reset()
			prf.Write(u)
			u = prf.Sum(nil)
			for x := range t {
				t[x] ^= u[x]
			}
		}
		dk = append(dk, t...)
	}
	return dk[:keyLen]
}

// hashPassword 生成可存储的散列串：pbkdf2$iterations$salt$hash（Base64）。
func hashPassword(password string) (string, error) {
	salt := make([]byte, pbkdf2SaltSize)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	dk := pbkdf2Key([]byte(password), salt, pbkdf2Iter, pbkdf2KeyLen, sha256.New)
	return fmt.Sprintf("pbkdf2$%d$%s$%s", pbkdf2Iter,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(dk)), nil
}

// verifyPassword 校验密码与散列串是否匹配。
func verifyPassword(password, stored string) bool {
	parts := strings.Split(stored, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2" {
		return false
	}
	var iter int
	if _, err := fmt.Sscanf(parts[1], "%d", &iter); err != nil || iter <= 0 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	expected, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil {
		return false
	}
	dk := pbkdf2Key([]byte(password), salt, iter, len(expected), sha256.New)
	return subtle.ConstantTimeCompare(dk, expected) == 1
}

// ---------------- 会话 ----------------

func newToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func (s *Server) setSessionCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Expires:  time.Now().Add(sessionTTL),
	})
}

func (s *Server) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: "", Path: "/",
		HttpOnly: true, MaxAge: -1,
	})
}

// requireAuth 校验会话，通过后将用户放入请求上下文。
func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(sessionCookie)
		if err != nil || c.Value == "" {
			writeError(w, http.StatusUnauthorized, errors.New("请先登录"))
			return
		}
		u, err := s.st.GetSessionUser(c.Value)
		if err != nil {
			s.clearSessionCookie(w)
			writeError(w, http.StatusUnauthorized, errors.New("登录已过期，请重新登录"))
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), ctxUser, u)))
	}
}

// userFrom 从请求上下文取当前登录用户（requireAuth 已保证存在）。
func userFrom(r *http.Request) *store.User {
	u, _ := r.Context().Value(ctxUser).(*store.User)
	return u
}

// ---------------- 认证接口 ----------------

type authReq struct {
	Username    string `json:"username"`
	Password    string `json:"password"`
	DisplayName string `json:"displayName"`
}

func validUsername(name string) bool {
	if len(name) < 2 || len(name) > 64 {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '_' || r == '-' || r == '.' || r == '@':
		case r >= 0x4e00 && r <= 0x9fff: // 允许中文用户名
		default:
			return false
		}
	}
	return true
}

func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	if hasUsers, _ := s.st.HasAnyUser(); hasUsers {
		if v, _ := s.st.GetMeta("registration_disabled"); v == "1" {
			writeError(w, http.StatusForbidden, errors.New("管理员已关闭新用户注册"))
			return
		}
	}
	var req authReq
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, errors.New("请求数据无效"))
		return
	}
	username := strings.TrimSpace(req.Username)
	if !validUsername(username) {
		writeError(w, http.StatusBadRequest,
			errors.New("用户名需 2-64 个字符，仅支持中英文、数字及 _ - . @"))
		return
	}
	if len(req.Password) < 6 {
		writeError(w, http.StatusBadRequest, errors.New("密码至少 6 位"))
		return
	}

	hash, err := hashPassword(req.Password)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	displayName := strings.TrimSpace(req.DisplayName)
	if displayName == "" {
		displayName = username
	}

	u := &store.User{
		Username: username, DisplayName: displayName,
		PasswordHash: hash, CreatedAt: time.Now(),
	}
	if err := s.st.CreateUser(u); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			writeError(w, http.StatusConflict, errors.New("该用户名已被注册"))
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	s.issueSession(w, u, http.StatusCreated)
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var req authReq
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, errors.New("请求数据无效"))
		return
	}
	u, err := s.st.GetUserByUsername(strings.TrimSpace(req.Username))
	if err != nil || !verifyPassword(req.Password, u.PasswordHash) {
		writeError(w, http.StatusUnauthorized, errors.New("用户名或密码错误"))
		return
	}
	s.issueSession(w, u, http.StatusOK)
}

func (s *Server) issueSession(w http.ResponseWriter, u *store.User, status int) {
	token, err := newToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if err := s.st.CreateSession(token, u.ID, sessionTTL); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	s.setSessionCookie(w, token)
	writeJSON(w, status, u)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		_ = s.st.DeleteSession(c.Value)
	}
	s.clearSessionCookie(w)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, userFrom(r))
}

// authStatus 返回认证页初始化状态（数据库中是否已存在本地账号及是否关闭注册）。
func (s *Server) authStatus(w http.ResponseWriter, r *http.Request) {
	hasUsers, err := s.st.HasAnyUser()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	regDisabled := false
	if hasUsers {
		if v, err := s.st.GetMeta("registration_disabled"); err == nil && v == "1" {
			regDisabled = true
		}
	}
	writeJSON(w, http.StatusOK, map[string]bool{
		"hasUsers":             hasUsers,
		"registrationDisabled": regDisabled,
	})
}

// changePassword 修改当前登录 Varmail 账号的密码。
func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		OldPassword string `json:"oldPassword"`
		NewPassword string `json:"newPassword"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, errors.New("请求数据无效"))
		return
	}
	if len(req.NewPassword) < 6 {
		writeError(w, http.StatusBadRequest, errors.New("新密码至少需要 6 位"))
		return
	}
	u := userFrom(r)
	if !verifyPassword(req.OldPassword, u.PasswordHash) {
		writeError(w, http.StatusBadRequest, errors.New("当前密码不正确"))
		return
	}
	hash, err := hashPassword(req.NewPassword)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if err := s.st.UpdateUserPassword(u.ID, hash); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
