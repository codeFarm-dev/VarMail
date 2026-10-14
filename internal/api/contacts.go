package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"varmail/internal/contacts"
	"varmail/internal/store"
)

type contactReq struct {
	Name    string `json:"name"`
	Email   string `json:"email"`
	Phone   string `json:"phone"`
	Company string `json:"company"`
	Note    string `json:"note"`
}

// listContacts 返回当前用户的全部联系人（可 ?q= 过滤）。
func (s *Server) listContacts(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	list, err := s.st.ListContacts(userFrom(r).ID, q, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if list == nil {
		list = []*store.Contact{}
	}
	writeJSON(w, http.StatusOK, list)
}

// contactExists 判断指定邮箱是否已在当前用户通讯录中（?email=）。
func (s *Server) contactExists(w http.ResponseWriter, r *http.Request) {
	email := strings.TrimSpace(r.URL.Query().Get("email"))
	if email == "" {
		writeError(w, http.StatusBadRequest, errors.New("email 参数必填"))
		return
	}
	c, err := s.st.GetContactByEmail(userFrom(r).ID, email)
	writeJSON(w, http.StatusOK, map[string]bool{"exists": err == nil && c != nil})
}

// suggestContacts 返回收件人自动补全候选（?q=，最多 8 条）。
func (s *Server) suggestContacts(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	list, err := s.st.SuggestContacts(userFrom(r).ID, q, 8)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if list == nil {
		list = []*store.Contact{}
	}
	writeJSON(w, http.StatusOK, list)
}

// createContact 手动新建联系人。
func (s *Server) createContact(w http.ResponseWriter, r *http.Request) {
	var req contactReq
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, errors.New("请求数据无效"))
		return
	}
	c := &store.Contact{
		UserID:  userFrom(r).ID,
		Name:    strings.TrimSpace(req.Name),
		Email:   strings.TrimSpace(req.Email),
		Phone:   strings.TrimSpace(req.Phone),
		Company: strings.TrimSpace(req.Company),
		Note:    strings.TrimSpace(req.Note),
	}
	saved, err := s.st.UpsertManual(c)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, store.ErrServerManaged) {
			status = http.StatusBadRequest
		}
		writeError(w, status, err)
		return
	}
	writeJSON(w, http.StatusCreated, saved)
}

// updateContact 更新联系人。
func (s *Server) updateContact(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, errors.New("联系人 ID 非法"))
		return
	}
	var req contactReq
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, errors.New("请求数据无效"))
		return
	}
	c := &store.Contact{
		ID: id, UserID: userFrom(r).ID,
		Name: strings.TrimSpace(req.Name), Email: strings.TrimSpace(req.Email),
		Phone: strings.TrimSpace(req.Phone), Company: strings.TrimSpace(req.Company),
		Note: strings.TrimSpace(req.Note),
	}
	saved, err := s.st.UpsertManual(c)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, store.ErrServerManaged) {
			status = http.StatusBadRequest
		}
		writeError(w, status, err)
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

// deleteContact 删除联系人。
func (s *Server) deleteContact(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, errors.New("联系人 ID 非法"))
		return
	}
	if err := s.st.DeleteContact(id, userFrom(r).ID); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, store.ErrServerManaged) {
			status = http.StatusBadRequest
		}
		writeError(w, status, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// syncContacts 通过 CardDAV 从邮箱服务器同步联系人。
func (s *Server) syncContacts(w http.ResponseWriter, r *http.Request) {
	a := s.accountFromRequest(w, r)
	if a == nil {
		return
	}
	password, err := s.cipher.Decrypt(a.PasswordEnc)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}

	items, err := contacts.Fetch(a, string(password))
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	n, err := s.st.ReplaceCardDAV(a.UserID, a.ID, items)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"synced": n})
}
