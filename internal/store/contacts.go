package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// ErrServerManaged 表示该联系人由邮箱服务器（CardDAV）管理，不能本地编辑。
var ErrServerManaged = errors.New("这是邮箱服务器同步的联系人，请在邮箱网页端修改")

const contactCols = `id, user_id, account_id, source, uid, name, email, phone, company, note, created_at, updated_at`

func scanContact(row scannable) (*Contact, error) {
	c := &Contact{}
	var createdTS, updatedTS int64
	if err := row.Scan(&c.ID, &c.UserID, &c.AccountID, &c.Source, &c.UID, &c.Name,
		&c.Email, &c.Phone, &c.Company, &c.Note, &createdTS, &updatedTS); err != nil {
		return nil, err
	}
	c.CreatedAt = time.Unix(createdTS, 0)
	c.UpdatedAt = time.Unix(updatedTS, 0)
	return c, nil
}

// ContactNames 返回用户的 邮箱地址(小写)→姓名 映射（仅姓名非空的条目），
// 供消息展示层按通讯录覆盖显示名。
func (s *Store) ContactNames(userID int64) (map[string]string, error) {
	rows, err := s.db.Query(`SELECT email, name FROM contacts WHERE user_id=? AND name<>''`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]string)
	for rows.Next() {
		var email, name string
		if err := rows.Scan(&email, &name); err != nil {
			return nil, err
		}
		out[strings.ToLower(email)] = name
	}
	return out, rows.Err()
}

// GetContact 按 ID 查询当前用户的联系人。
func (s *Store) GetContact(id, userID int64) (*Contact, error) {
	row := s.db.QueryRow(`SELECT `+contactCols+` FROM contacts WHERE id=? AND user_id=?`, id, userID)
	return scanContact(row)
}

func (s *Store) getContactByEmail(userID int64, email string) (*Contact, error) {
	row := s.db.QueryRow(`SELECT `+contactCols+` FROM contacts WHERE user_id=? AND email=?`, userID, email)
	return scanContact(row)
}

// GetContactByEmail 查询联系人（供外部判断是否已存在）。
func (s *Store) GetContactByEmail(userID int64, email string) (*Contact, error) {
	return s.getContactByEmail(userID, strings.ToLower(strings.TrimSpace(email)))
}

// UpsertManual 新建或更新手动联系人；服务器同步的联系人不允许本地覆盖。
func (s *Store) UpsertManual(c *Contact) (*Contact, error) {
	c.Email = strings.ToLower(strings.TrimSpace(c.Email))
	if !strings.Contains(c.Email, "@") {
		return nil, errors.New("请填写有效的邮箱地址")
	}

	existing, err := s.getContactByEmail(c.UserID, c.Email)
	if err == nil {
		if existing.Source == ContactSourceCardDAV {
			return existing, ErrServerManaged
		}
		existing.Name = c.Name
		existing.Phone = c.Phone
		existing.Company = c.Company
		existing.Note = c.Note
		existing.Source = ContactSourceManual
		existing.UpdatedAt = time.Now()
		if err := s.updateContact(existing); err != nil {
			return nil, err
		}
		return existing, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	now := time.Now()
	c.Source = ContactSourceManual
	c.CreatedAt = now
	c.UpdatedAt = now
	res, err := s.db.Exec(`INSERT INTO contacts
(user_id, account_id, source, uid, name, email, phone, company, note, created_at, updated_at)
VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
		c.UserID, 0, c.Source, "", c.Name, c.Email, c.Phone, c.Company, c.Note,
		c.CreatedAt.Unix(), c.UpdatedAt.Unix())
	if err != nil {
		return nil, err
	}
	c.ID, _ = res.LastInsertId()
	return c, nil
}

func (s *Store) updateContact(c *Contact) error {
	_, err := s.db.Exec(`UPDATE contacts SET name=?, phone=?, company=?, note=?, source=?, updated_at=?
WHERE id=? AND user_id=?`, c.Name, c.Phone, c.Company, c.Note, c.Source,
		c.UpdatedAt.Unix(), c.ID, c.UserID)
	return err
}

// DeleteContact 删除联系人（仅手动/自动来源；服务器条目下次同步会回来，故拒绝）。
func (s *Store) DeleteContact(id, userID int64) error {
	c, err := s.GetContact(id, userID)
	if err != nil {
		return err
	}
	if c.Source == ContactSourceCardDAV {
		return ErrServerManaged
	}
	_, err = s.db.Exec(`DELETE FROM contacts WHERE id=? AND user_id=?`, id, userID)
	return err
}

// CollectAuto 批量保存从邮件自动采集的联系人：已存在则不覆盖（仅更新 auto 来源的姓名）。
func (s *Store) CollectAuto(userID int64, items []Contact) error {
	if len(items) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	now := time.Now().Unix()
	stmt, err := tx.Prepare(`INSERT INTO contacts
(user_id, source, name, email, created_at, updated_at) VALUES (?,?,?,?,?,?)
ON CONFLICT(user_id, email) DO UPDATE SET
  name = CASE WHEN contacts.source='auto' AND excluded.name<>'' THEN excluded.name ELSE contacts.name END,
  updated_at = excluded.updated_at`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for i := range items {
		email := strings.ToLower(strings.TrimSpace(items[i].Email))
		if !strings.Contains(email, "@") {
			continue
		}
		if _, err := stmt.Exec(userID, ContactSourceAuto, items[i].Name, email, now, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ReplaceCardDAV 以邮箱服务器返回的全量联系人做替换：upsert 全部条目，
// 再删除该账号下服务器已不存在的旧条目。返回条目数。
func (s *Store) ReplaceCardDAV(userID, accountID int64, items []Contact) (int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	now := time.Now().Unix()
	seen := make([]string, 0, len(items))

	stmt, err := tx.Prepare(`INSERT INTO contacts
(user_id, account_id, source, uid, name, email, phone, company, note, created_at, updated_at)
VALUES (?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(user_id, email) DO UPDATE SET
  account_id=excluded.account_id, source='carddav', uid=excluded.uid,
  name = CASE WHEN excluded.name<>'' THEN excluded.name ELSE contacts.name END,
  phone=excluded.phone, company=excluded.company, note=excluded.note,
  updated_at=excluded.updated_at`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()

	for i := range items {
		email := strings.ToLower(strings.TrimSpace(items[i].Email))
		if !strings.Contains(email, "@") {
			continue
		}
		uid := items[i].UID
		if _, err := stmt.Exec(userID, accountID, ContactSourceCardDAV, uid,
			items[i].Name, email, items[i].Phone, items[i].Company, items[i].Note, now, now); err != nil {
			return 0, err
		}
		seen = append(seen, uid)
	}

	// 清理服务器端已删除的旧条目
	query := `DELETE FROM contacts WHERE user_id=? AND source='carddav' AND account_id=?`
	args := []any{userID, accountID}
	if len(seen) > 0 {
		query += ` AND uid NOT IN (` + placeholders(len(seen)) + `)`
		for _, u := range seen {
			args = append(args, u)
		}
	}
	if _, err := tx.Exec(query, args...); err != nil {
		return 0, err
	}

	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(seen), nil
}

func placeholders(n int) string {
	return strings.Repeat("?,", n-1) + "?"
}

// escapeLike 转义 LIKE 通配符，配合 ESCAPE '\\' 使用。
func escapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, "%", `\%`)
	return strings.ReplaceAll(s, "_", `\_`)
}

func contactWhere(q string) (string, []any) {
	q = strings.TrimSpace(q)
	if q == "" {
		return "", nil
	}
	like := "%" + escapeLike(q) + "%"
	return ` AND (name LIKE ? ESCAPE '\' OR email LIKE ? ESCAPE '\')`, []any{like, like}
}

// ListContacts 返回联系人列表（可按关键词过滤），排序：服务器→手动→自动，同组按姓名。
func (s *Store) ListContacts(userID int64, q string, limit int) ([]*Contact, error) {
	where, args := contactWhere(q)
	query := `SELECT ` + contactCols + ` FROM contacts WHERE user_id=?` + where + `
ORDER BY CASE source WHEN 'carddav' THEN 0 WHEN 'manual' THEN 1 ELSE 2 END, name`
	allArgs := append([]any{userID}, args...)
	if limit > 0 {
		query += ` LIMIT ?`
		allArgs = append(allArgs, limit)
	}
	rows, err := s.db.Query(query, allArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*Contact
	for rows.Next() {
		c, err := scanContact(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// SuggestContacts 返回自动补全候选：前缀匹配优先，其次包含匹配；同等级服务器联系人优先。
func (s *Store) SuggestContacts(userID int64, q string, limit int) ([]*Contact, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		// 空关键词：返回最近联系人（前 N 个）
		rows, err := s.db.Query(`SELECT `+contactCols+` FROM contacts WHERE user_id=?
ORDER BY updated_at DESC LIMIT ?`, userID, limit)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []*Contact
		for rows.Next() {
			c, err := scanContact(rows)
			if err != nil {
				return nil, err
			}
			out = append(out, c)
		}
		return out, rows.Err()
	}

	like := "%" + escapeLike(q) + "%"
	prefix := escapeLike(q) + "%"
	rows, err := s.db.Query(`SELECT `+contactCols+` FROM contacts
WHERE user_id=? AND (name LIKE ? ESCAPE '\' OR email LIKE ? ESCAPE '\')
ORDER BY
  CASE WHEN name LIKE ? ESCAPE '\' OR email LIKE ? ESCAPE '\' THEN 0 ELSE 1 END,
  CASE source WHEN 'carddav' THEN 0 WHEN 'manual' THEN 1 ELSE 2 END,
  name LIMIT ?`,
		userID, like, like, prefix, prefix, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*Contact
	for rows.Next() {
		c, err := scanContact(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

/* ---------------- app_meta（一次性迁移标记等） ---------------- */

// GetMeta 读取应用级元信息；不存在时返回空字符串。
func (s *Store) GetMeta(key string) (string, error) {
	var v string
	err := s.db.QueryRow(`SELECT value FROM app_meta WHERE key=?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// SetMeta 写入应用级元信息。
func (s *Store) SetMeta(key, value string) error {
	_, err := s.db.Exec(`INSERT INTO app_meta(key,value) VALUES(?,?)
ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

// AllMessagesLight 返回全部邮件的联系人相关字段，用于联系人首次回填。
func (s *Store) AllMessagesLight() ([]*Message, error) {
	rows, err := s.db.Query(
		`SELECT account_id, mailbox, uid, from_name, from_addr, to_list, cc_list FROM messages`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]*Message, 0)
	for rows.Next() {
		m := &Message{ToList: []Address{}, CcList: []Address{}}
		var toJSON, ccJSON string
		if err := rows.Scan(&m.AccountID, &m.Mailbox, &m.UID,
			&m.FromName, &m.FromAddr, &toJSON, &ccJSON); err != nil {
			return nil, err
		}
		if toJSON != "" && toJSON != "[]" {
			if err := json.Unmarshal([]byte(toJSON), &m.ToList); err != nil {
				m.ToList = []Address{}
			}
		}
		if ccJSON != "" && ccJSON != "[]" {
			if err := json.Unmarshal([]byte(ccJSON), &m.CcList); err != nil {
				m.CcList = []Address{}
			}
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
