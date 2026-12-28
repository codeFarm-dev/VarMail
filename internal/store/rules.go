package store

import (
	"strings"
	"time"
)

// ListRules 返回用户的全部收信规则。
func (s *Store) ListRules(userID int64) ([]*MailRule, error) {
	rows, err := s.db.Query(`SELECT id, user_id, account_id, name, enabled, match_field, match_op, match_value, action, target_folder, created_at
FROM mail_rules WHERE user_id=? ORDER BY id DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*MailRule
	for rows.Next() {
		r := &MailRule{}
		var en int
		var ts int64
		if err := rows.Scan(&r.ID, &r.UserID, &r.AccountID, &r.Name, &en, &r.MatchField, &r.MatchOp, &r.MatchValue, &r.Action, &r.TargetFolder, &ts); err != nil {
			return nil, err
		}
		r.Enabled = en != 0
		r.CreatedAt = time.Unix(ts, 0)
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListEnabledRulesForAccount 返回适用于指定账号（或全部账号）的已启用规则。
func (s *Store) ListEnabledRulesForAccount(userID, accountID int64) ([]*MailRule, error) {
	rows, err := s.db.Query(`SELECT id, user_id, account_id, name, enabled, match_field, match_op, match_value, action, target_folder, created_at
FROM mail_rules WHERE user_id=? AND enabled=1 AND (account_id=0 OR account_id=?) ORDER BY id`, userID, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*MailRule
	for rows.Next() {
		r := &MailRule{}
		var en int
		var ts int64
		if err := rows.Scan(&r.ID, &r.UserID, &r.AccountID, &r.Name, &en, &r.MatchField, &r.MatchOp, &r.MatchValue, &r.Action, &r.TargetFolder, &ts); err != nil {
			return nil, err
		}
		r.Enabled = en != 0
		r.CreatedAt = time.Unix(ts, 0)
		out = append(out, r)
	}
	return out, rows.Err()
}

// CreateRule 新建收信规则并回填 ID。
func (s *Store) CreateRule(r *MailRule) error {
	if r.CreatedAt.IsZero() {
		r.CreatedAt = time.Now()
	}
	res, err := s.db.Exec(`INSERT INTO mail_rules
(user_id, account_id, name, enabled, match_field, match_op, match_value, action, target_folder, created_at)
VALUES (?,?,?,?,?,?,?,?,?,?)`,
		r.UserID, r.AccountID, r.Name, boolInt(r.Enabled), r.MatchField, r.MatchOp, r.MatchValue, r.Action, r.TargetFolder, r.CreatedAt.Unix())
	if err != nil {
		return err
	}
	r.ID, _ = res.LastInsertId()
	return nil
}

// UpdateRule 更新收信规则。
func (s *Store) UpdateRule(r *MailRule) error {
	_, err := s.db.Exec(`UPDATE mail_rules SET account_id=?, name=?, enabled=?, match_field=?, match_op=?, match_value=?, action=?, target_folder=?
WHERE id=? AND user_id=?`,
		r.AccountID, r.Name, boolInt(r.Enabled), r.MatchField, r.MatchOp, r.MatchValue, r.Action, r.TargetFolder, r.ID, r.UserID)
	return err
}

// DeleteRule 删除收信规则。
func (s *Store) DeleteRule(userID, id int64) error {
	_, err := s.db.Exec(`DELETE FROM mail_rules WHERE id=? AND user_id=?`, id, userID)
	return err
}

// MatchRule 判断邮件是否命中指定规则。
func MatchRule(r *MailRule, m *Message) bool {
	if r == nil || m == nil || !r.Enabled {
		return false
	}
	val := strings.ToLower(strings.TrimSpace(r.MatchValue))
	if val == "" {
		return false
	}
	var targets []string
	switch r.MatchField {
	case "from":
		targets = append(targets, m.FromAddr, m.FromName)
	case "subject":
		targets = append(targets, m.Subject)
	case "to":
		for _, a := range m.ToList {
			targets = append(targets, a.Addr, a.Name)
		}
		for _, a := range m.CcList {
			targets = append(targets, a.Addr, a.Name)
		}
	default:
		return false
	}
	for _, t := range targets {
		tl := strings.ToLower(strings.TrimSpace(t))
		if tl == "" {
			continue
		}
		if r.MatchOp == "equals" {
			if tl == val {
				return true
			}
		} else {
			if strings.Contains(tl, val) {
				return true
			}
		}
	}
	return false
}
