package api

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"varmail/internal/store"
)

// ---------------- 系统设置 ----------------

func (s *Server) getSystemSettings(w http.ResponseWriter, r *http.Request) {
	v, _ := s.st.GetMeta("registration_disabled")
	writeJSON(w, http.StatusOK, map[string]bool{
		"registrationDisabled": v == "1",
	})
}

func (s *Server) saveSystemSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RegistrationDisabled bool `json:"registrationDisabled"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, errors.New("请求数据无效"))
		return
	}
	val := "0"
	if req.RegistrationDisabled {
		val = "1"
	}
	if err := s.st.SetMeta("registration_disabled", val); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{
		"ok":                   true,
		"registrationDisabled": req.RegistrationDisabled,
	})
}

// ---------------- 编辑已有邮箱配置 ----------------

func (s *Server) updateAccountConfig(w http.ResponseWriter, r *http.Request) {
	a := s.accountFromRequest(w, r)
	if a == nil {
		return
	}
	var req struct {
		Password     string `json:"password"`
		Username     string `json:"username"`
		IMAPHost     string `json:"imapHost"`
		IMAPPort     int    `json:"imapPort"`
		IMAPSecurity string `json:"imapSecurity"`
		SMTPHost     string `json:"smtpHost"`
		SMTPPort     int    `json:"smtpPort"`
		SMTPSecurity string `json:"smtpSecurity"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, errors.New("请求数据无效"))
		return
	}

	updated := *a
	updated.Username = strings.TrimSpace(req.Username)
	if h := strings.TrimSpace(req.IMAPHost); h != "" {
		updated.IMAPHost = h
	}
	if req.IMAPPort > 0 && req.IMAPPort <= 65535 {
		updated.IMAPPort = req.IMAPPort
	}
	if sec := strings.TrimSpace(req.IMAPSecurity); sec != "" {
		updated.IMAPSecurity = sec
	}
	if h := strings.TrimSpace(req.SMTPHost); h != "" {
		updated.SMTPHost = h
	}
	if req.SMTPPort > 0 && req.SMTPPort <= 65535 {
		updated.SMTPPort = req.SMTPPort
	}
	if sec := strings.TrimSpace(req.SMTPSecurity); sec != "" {
		updated.SMTPSecurity = sec
	}
	var newPwdEnc []byte
	if req.Password != "" {
		enc, err := s.cipher.Encrypt([]byte(req.Password))
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		updated.PasswordEnc = enc
		newPwdEnc = enc
	}

	// 保存前验证连接可用
	if err := s.mgr.TestConnection(&updated); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}

	saveObj := updated
	saveObj.PasswordEnc = newPwdEnc
	if err := s.st.UpdateAccountConfig(&saveObj); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	// 关闭旧连接以便下次使用新凭证/服务器建立连接
	s.mgr.CloseAccount(a.ID)
	writeJSON(w, http.StatusOK, &updated)
}

// ---------------- 跨账号聚合视图 ----------------

func (s *Server) listUnifiedMessages(w http.ResponseWriter, r *http.Request) {
	kind := strings.TrimSpace(r.PathValue("kind"))
	switch kind {
	case "inbox", "unread", "starred":
	default:
		writeError(w, http.StatusBadRequest, errors.New("未知聚合视图类型"))
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	filter := strings.TrimSpace(r.URL.Query().Get("filter"))

	msgs, err := s.st.ListUnifiedMessages(userFrom(r).ID, kind, filter, limit, offset)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if msgs == nil {
		msgs = []*store.Message{}
	}
	if r.URL.Query().Get("thread") == "1" {
		_ = s.st.FillThreadCounts(msgs)
	}
	s.applyContactNames(userFrom(r).ID, msgs...)
	writeJSON(w, http.StatusOK, msgs)
}

// ---------------- 文件夹管理 ----------------

func (s *Server) createFolder(w http.ResponseWriter, r *http.Request) {
	a := s.accountFromRequest(w, r)
	if a == nil {
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := decodeJSON(r, &req); err != nil || strings.TrimSpace(req.Name) == "" {
		writeError(w, http.StatusBadRequest, errors.New("文件夹名称不能为空"))
		return
	}
	raw, err := s.mgr.CreateFolder(a, req.Name)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "name": raw})
}

func (s *Server) renameFolder(w http.ResponseWriter, r *http.Request) {
	a := s.accountFromRequest(w, r)
	if a == nil {
		return
	}
	var req struct {
		OldName string `json:"oldName"`
		NewName string `json:"newName"`
	}
	if err := decodeJSON(r, &req); err != nil || strings.TrimSpace(req.OldName) == "" || strings.TrimSpace(req.NewName) == "" {
		writeError(w, http.StatusBadRequest, errors.New("文件夹名称不能为空"))
		return
	}
	raw, err := s.mgr.RenameFolder(a, req.OldName, req.NewName)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "name": raw})
}

func (s *Server) deleteFolder(w http.ResponseWriter, r *http.Request) {
	a := s.accountFromRequest(w, r)
	if a == nil {
		return
	}
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		writeError(w, http.StatusBadRequest, errors.New("缺少文件夹名称"))
		return
	}
	if err := s.mgr.DeleteFolder(a, name); err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) emptyFolder(w http.ResponseWriter, r *http.Request) {
	a := s.accountFromRequest(w, r)
	if a == nil {
		return
	}
	var req struct {
		Mailbox string `json:"mailbox"`
	}
	if err := decodeJSON(r, &req); err != nil || strings.TrimSpace(req.Mailbox) == "" {
		writeError(w, http.StatusBadRequest, errors.New("缺少文件夹名称"))
		return
	}
	n, err := s.mgr.EmptyFolder(a, req.Mailbox)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": n})
}

// ---------------- 邮件原文 / .eml 导出 / 附件打包 ----------------

func (s *Server) getRawMessage(w http.ResponseWriter, r *http.Request) {
	a := s.accountFromRequest(w, r)
	if a == nil {
		return
	}
	mailboxName := strings.TrimSpace(r.URL.Query().Get("mailbox"))
	uid, err := parseUID(r)
	if mailboxName == "" || err != nil {
		writeError(w, http.StatusBadRequest, errors.New("mailbox 与 uid 参数必填"))
		return
	}
	raw, err := s.mgr.FetchRawMessage(a, mailboxName, uid)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	if r.URL.Query().Get("download") == "1" {
		fname := fmt.Sprintf("mail-%d.eml", uid)
		if m, merr := s.st.GetMessage(a.ID, mailboxName, uid); merr == nil && strings.TrimSpace(m.Subject) != "" {
			clean := strings.Map(func(r rune) rune {
				if strings.ContainsRune(`\/:*?"<>|`, r) || r < 0x20 {
					return '_'
				}
				return r
			}, strings.TrimSpace(m.Subject))
			if len([]rune(clean)) > 60 {
				clean = string([]rune(clean)[:60])
			}
			if clean != "" {
				fname = clean + ".eml"
			}
		}
		w.Header().Set("Content-Type", "message/rfc822")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename*=UTF-8''%s`, url.PathEscape(fname)))
		_, _ = w.Write(raw)
		return
	}
	// 查看原文模式限制返回 1MB 防止超大附件撑爆浏览器
	truncated := false
	if len(raw) > 1<<20 {
		raw = raw[:1<<20]
		truncated = true
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"raw":       string(raw),
		"truncated": truncated,
	})
}

func (s *Server) downloadAttachmentsZip(w http.ResponseWriter, r *http.Request) {
	a := s.accountFromRequest(w, r)
	if a == nil {
		return
	}
	mailboxName := strings.TrimSpace(r.URL.Query().Get("mailbox"))
	uid, err := parseUID(r)
	if mailboxName == "" || err != nil {
		writeError(w, http.StatusBadRequest, errors.New("mailbox 与 uid 参数必填"))
		return
	}
	m, err := s.mgr.OpenMessage(a, mailboxName, uid)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	if len(m.Attachments) == 0 {
		writeError(w, http.StatusNotFound, errors.New("该邮件没有附件"))
		return
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	used := map[string]int{}
	for _, att := range m.Attachments {
		fname, _, data, ferr := s.mgr.FetchAttachment(a, mailboxName, uid, att.Part)
		if ferr != nil {
			continue
		}
		if fname == "" {
			fname = att.Filename
		}
		if fname == "" {
			fname = "attachment"
		}
		// 避免重名覆盖
		if c := used[fname]; c > 0 {
			fname = fmt.Sprintf("(%d)_%s", c, fname)
		}
		used[fname]++
		fw, zerr := zw.Create(fname)
		if zerr != nil {
			continue
		}
		_, _ = fw.Write(data)
	}
	_ = zw.Close()

	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition",
		fmt.Sprintf(`attachment; filename*=UTF-8''%s`, url.PathEscape(fmt.Sprintf("attachments-%d.zip", uid))))
	_, _ = w.Write(buf.Bytes())
}

// ---------------- 收信规则 ----------------

func (s *Server) listRules(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.ListRules(userFrom(r).ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if list == nil {
		list = []*store.MailRule{}
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) createRule(w http.ResponseWriter, r *http.Request) {
	var req store.MailRule
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, errors.New("请求数据无效"))
		return
	}
	if err := normalizeRule(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	req.UserID = userFrom(r).ID
	if err := s.st.CreateRule(&req); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusCreated, &req)
}

func (s *Server) updateRule(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, errors.New("规则 ID 非法"))
		return
	}
	var req store.MailRule
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, errors.New("请求数据无效"))
		return
	}
	if err := normalizeRule(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	req.ID = id
	req.UserID = userFrom(r).ID
	if err := s.st.UpdateRule(&req); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, &req)
}

func (s *Server) deleteRule(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, errors.New("规则 ID 非法"))
		return
	}
	if err := s.st.DeleteRule(userFrom(r).ID, id); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func normalizeRule(r *store.MailRule) error {
	r.Name = strings.TrimSpace(r.Name)
	r.MatchValue = strings.TrimSpace(r.MatchValue)
	r.TargetFolder = strings.TrimSpace(r.TargetFolder)
	if r.MatchValue == "" {
		return errors.New("匹配关键词不能为空")
	}
	if r.Name == "" {
		r.Name = r.MatchValue
	}
	switch r.MatchField {
	case "from", "subject", "to":
	default:
		r.MatchField = "from"
	}
	switch r.MatchOp {
	case "contains", "equals":
	default:
		r.MatchOp = "contains"
	}
	switch r.Action {
	case "move", "read", "delete", "junk", "star":
	default:
		return errors.New("未知执行动作")
	}
	if r.Action == "move" && r.TargetFolder == "" {
		return errors.New("移动规则必须指定目标文件夹")
	}
	return nil
}
