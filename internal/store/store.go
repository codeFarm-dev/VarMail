// Package store 基于纯 Go 的 modernc.org/sqlite 持久化账号、文件夹与邮件缓存。
package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Store 封装数据库访问。
type Store struct {
	db *sql.DB
}

// Open 打开（或创建）数据库并初始化表结构。
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // SQLite 单写连接，避免锁竞争

	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		return nil, err
	}
	return s, nil
}

// Close 关闭数据库。
func (s *Store) Close() error { return s.db.Close() }

// VacuumInto 把数据库的一致性快照写入 dest（SQLite VACUUM INTO），
// 用于在线迁移数据目录；dest 必须尚不存在。
func (s *Store) VacuumInto(dest string) error {
	q := "VACUUM INTO '" + strings.ReplaceAll(dest, "'", "''") + "'"
	_, err := s.db.Exec(q)
	return err
}

func (s *Store) migrate() error {
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS users (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    username      TEXT NOT NULL UNIQUE,
    display_name  TEXT NOT NULL DEFAULT '',
    password_hash TEXT NOT NULL,
    created_at    INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS sessions (
    token      TEXT PRIMARY KEY,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS accounts (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id       INTEGER NOT NULL DEFAULT 0,
    display_name  TEXT NOT NULL DEFAULT '',
    remark        TEXT NOT NULL DEFAULT '',
    email         TEXT NOT NULL UNIQUE,
    username      TEXT NOT NULL DEFAULT '',
    imap_host     TEXT NOT NULL,
    imap_port     INTEGER NOT NULL,
    imap_security TEXT NOT NULL DEFAULT 'ssl',
    smtp_host     TEXT NOT NULL,
    smtp_port     INTEGER NOT NULL,
    smtp_security TEXT NOT NULL DEFAULT 'ssl',
    signature     TEXT NOT NULL DEFAULT '',
    sync_range    TEXT NOT NULL DEFAULT 'all',
    password_enc  BLOB NOT NULL,
    created_at    INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS folders (
    account_id   INTEGER NOT NULL,
    name         TEXT NOT NULL,
    attrs        TEXT NOT NULL DEFAULT '',
    delim        TEXT NOT NULL DEFAULT '',
    total        INTEGER NOT NULL DEFAULT 0,
    unread       INTEGER NOT NULL DEFAULT 0,
    uid_validity INTEGER NOT NULL DEFAULT 0,
    last_uid     INTEGER NOT NULL DEFAULT 0,
    sort_order   INTEGER NOT NULL DEFAULT 0,
    synced_at    INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (account_id, name)
);
CREATE TABLE IF NOT EXISTS messages (
    account_id   INTEGER NOT NULL,
    mailbox      TEXT NOT NULL,
    uid          INTEGER NOT NULL,
    subject      TEXT NOT NULL DEFAULT '',
    from_name    TEXT NOT NULL DEFAULT '',
    from_addr    TEXT NOT NULL DEFAULT '',
    to_list      TEXT NOT NULL DEFAULT '[]',
    cc_list      TEXT NOT NULL DEFAULT '[]',
    date         INTEGER NOT NULL DEFAULT 0,
    size         INTEGER NOT NULL DEFAULT 0,
    seen         INTEGER NOT NULL DEFAULT 0,
    flagged      INTEGER NOT NULL DEFAULT 0,
    answered     INTEGER NOT NULL DEFAULT 0,
    draft        INTEGER NOT NULL DEFAULT 0,
    preview      TEXT NOT NULL DEFAULT '',
    body_text    TEXT NOT NULL DEFAULT '',
    body_html    TEXT NOT NULL DEFAULT '',
    attachments  TEXT NOT NULL DEFAULT '[]',
    has_attach     INTEGER NOT NULL DEFAULT 0,
    in_reply_to    TEXT NOT NULL DEFAULT '',
    message_id     TEXT NOT NULL DEFAULT '',
    references_ids TEXT NOT NULL DEFAULT '',
    body_loaded    INTEGER NOT NULL DEFAULT 0,
    updated_at     INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (account_id, mailbox, uid)
);
CREATE INDEX IF NOT EXISTS idx_messages_date ON messages(account_id, mailbox, date);
CREATE INDEX IF NOT EXISTS idx_messages_msgid ON messages(account_id, message_id);
CREATE INDEX IF NOT EXISTS idx_messages_inreplyto ON messages(account_id, in_reply_to);

CREATE TABLE IF NOT EXISTS contacts (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id    INTEGER NOT NULL,
    account_id INTEGER NOT NULL DEFAULT 0,
    source     TEXT NOT NULL DEFAULT 'manual',
    uid        TEXT NOT NULL DEFAULT '',
    name       TEXT NOT NULL DEFAULT '',
    email      TEXT NOT NULL,
    phone      TEXT NOT NULL DEFAULT '',
    company    TEXT NOT NULL DEFAULT '',
    note       TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL DEFAULT 0,
    updated_at INTEGER NOT NULL DEFAULT 0,
    UNIQUE(user_id, email)
);
CREATE INDEX IF NOT EXISTS idx_contacts_user ON contacts(user_id);

CREATE TABLE IF NOT EXISTS app_meta (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS notifier_events (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id    INTEGER NOT NULL,
    payload    TEXT NOT NULL,
    created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_notifier_events_user ON notifier_events(user_id, id);
CREATE INDEX IF NOT EXISTS idx_notifier_events_exp  ON notifier_events(created_at);

CREATE TABLE IF NOT EXISTS push_configs (
    user_id     INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    enabled     INTEGER NOT NULL DEFAULT 0,
    channel     TEXT NOT NULL DEFAULT '',
    token_enc   BLOB,
    target      TEXT NOT NULL DEFAULT '',
    show_detail INTEGER NOT NULL DEFAULT 1,
    quiet_start TEXT NOT NULL DEFAULT '',
    quiet_end   TEXT NOT NULL DEFAULT '',
    updated_at  INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS mail_rules (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id       INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    account_id    INTEGER NOT NULL DEFAULT 0,
    name          TEXT NOT NULL DEFAULT '',
    enabled       INTEGER NOT NULL DEFAULT 1,
    match_field   TEXT NOT NULL DEFAULT 'from',
    match_op      TEXT NOT NULL DEFAULT 'contains',
    match_value   TEXT NOT NULL DEFAULT '',
    action        TEXT NOT NULL DEFAULT 'move',
    target_folder TEXT NOT NULL DEFAULT '',
    created_at    INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_mail_rules_user ON mail_rules(user_id);
`)
	if err != nil {
		return err
	}
	// 旧库迁移：accounts 表补充 user_id 列
	if !s.hasColumn("accounts", "user_id") {
		if _, err := s.db.Exec(`ALTER TABLE accounts ADD COLUMN user_id INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	// 旧库迁移：accounts 表补充 signature 列（每账号独立的邮件签名）
	if !s.hasColumn("accounts", "signature") {
		if _, err := s.db.Exec(`ALTER TABLE accounts ADD COLUMN signature TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	// 旧库迁移：accounts 表补充 remark 列（邮箱备注名）
	if !s.hasColumn("accounts", "remark") {
		if _, err := s.db.Exec(`ALTER TABLE accounts ADD COLUMN remark TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	// 旧库迁移：accounts 表补充 sync_range 列（首次收取历史邮件范围）
	if !s.hasColumn("accounts", "sync_range") {
		if _, err := s.db.Exec(`ALTER TABLE accounts ADD COLUMN sync_range TEXT NOT NULL DEFAULT 'all'`); err != nil {
			return err
		}
	}
	// 旧库迁移：accounts 表补充 max_synced_range 列（实际已收取的最大历史范围）。
	// 老账号视为已达到其选择的 sync_range，避免升级后点「立即收取」重复全量拉取。
	if !s.hasColumn("accounts", "max_synced_range") {
		if _, err := s.db.Exec(`ALTER TABLE accounts ADD COLUMN max_synced_range TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
		if _, err := s.db.Exec(`UPDATE accounts SET max_synced_range=sync_range WHERE max_synced_range=''`); err != nil {
			return err
		}
	}
	// 旧库迁移：accounts 表补充 OAuth2 认证相关列
	if !s.hasColumn("accounts", "auth_method") {
		if _, err := s.db.Exec(`ALTER TABLE accounts ADD COLUMN auth_method TEXT NOT NULL DEFAULT 'password'`); err != nil {
			return err
		}
	}
	if !s.hasColumn("accounts", "oauth_access") {
		if _, err := s.db.Exec(`ALTER TABLE accounts ADD COLUMN oauth_access BLOB`); err != nil {
			return err
		}
	}
	if !s.hasColumn("accounts", "oauth_refresh") {
		if _, err := s.db.Exec(`ALTER TABLE accounts ADD COLUMN oauth_refresh BLOB`); err != nil {
			return err
		}
	}
	if !s.hasColumn("accounts", "oauth_expiry") {
		if _, err := s.db.Exec(`ALTER TABLE accounts ADD COLUMN oauth_expiry INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	// 旧库迁移：accounts 表补充 sort_order 列（用户拖拽自定义的侧边栏邮箱排序）
	if !s.hasColumn("accounts", "sort_order") {
		if _, err := s.db.Exec(`ALTER TABLE accounts ADD COLUMN sort_order INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	// 旧库迁移：accounts 表补充 color 列（主题色序号，-1 为按名称哈希自动配色）
	if !s.hasColumn("accounts", "color") {
		if _, err := s.db.Exec(`ALTER TABLE accounts ADD COLUMN color INTEGER NOT NULL DEFAULT -1`); err != nil {
			return err
		}
	}
	// 旧库迁移：messages 表补充 references_ids 列（会话关联用 References 邮件头）
	if !s.hasColumn("messages", "references_ids") {
		if _, err := s.db.Exec(`ALTER TABLE messages ADD COLUMN references_ids TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	_, _ = s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_messages_inreplyto ON messages(account_id, in_reply_to)`)
	return nil
}

// hasColumn 检查表是否已有指定列。
func (s *Store) hasColumn(table, column string) bool {
	rows, err := s.db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return false
		}
		if name == column {
			return true
		}
	}
	return false
}

// ---------------- User / Session ----------------

// CreateUser 创建客户端账号并回填 ID。
func (s *Store) CreateUser(u *User) error {
	res, err := s.db.Exec(`INSERT INTO users (username, display_name, password_hash, created_at)
VALUES (?,?,?,?)`, u.Username, u.DisplayName, u.PasswordHash, u.CreatedAt.Unix())
	if err != nil {
		return err
	}
	u.ID, _ = res.LastInsertId()
	return nil
}

// GetUserByUsername 按用户名查询用户。
func (s *Store) GetUserByUsername(username string) (*User, error) {
	u := &User{}
	var ts int64
	err := s.db.QueryRow(`SELECT id, username, display_name, password_hash, created_at
FROM users WHERE username=?`, username).
		Scan(&u.ID, &u.Username, &u.DisplayName, &u.PasswordHash, &ts)
	if err != nil {
		return nil, err
	}
	u.CreatedAt = time.Unix(ts, 0)
	return u, nil
}

// GetUser 按 ID 查询用户。
func (s *Store) GetUser(id int64) (*User, error) {
	u := &User{}
	var ts int64
	err := s.db.QueryRow(`SELECT id, username, display_name, password_hash, created_at
FROM users WHERE id=?`, id).
		Scan(&u.ID, &u.Username, &u.DisplayName, &u.PasswordHash, &ts)
	if err != nil {
		return nil, err
	}
	u.CreatedAt = time.Unix(ts, 0)
	return u, nil
}

// HasAnyUser 返回数据库中是否已存在至少一个本地账号（用于首次启动默认定位到注册页）。
func (s *Store) HasAnyUser() (bool, error) {
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(1) FROM users`).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// CreateSession 创建登录会话（token 由调用方生成）。
func (s *Store) CreateSession(token string, userID int64, ttl time.Duration) error {
	now := time.Now()
	_, err := s.db.Exec(`INSERT INTO sessions (token, user_id, created_at, expires_at)
VALUES (?,?,?,?)`, token, userID, now.Unix(), now.Add(ttl).Unix())
	return err
}

// GetSessionUser 校验会话并返回对应用户；过期会话自动清除。
func (s *Store) GetSessionUser(token string) (*User, error) {
	var userID, expiresAt int64
	err := s.db.QueryRow(`SELECT user_id, expires_at FROM sessions WHERE token=?`, token).
		Scan(&userID, &expiresAt)
	if err != nil {
		return nil, err
	}
	if time.Now().Unix() > expiresAt {
		_, _ = s.db.Exec(`DELETE FROM sessions WHERE token=?`, token)
		return nil, sql.ErrNoRows
	}
	return s.GetUser(userID)
}

// DeleteSession 注销会话。
func (s *Store) DeleteSession(token string) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE token=?`, token)
	return err
}

// UpdateUserPassword 更新客户端账号登录密码散列。
func (s *Store) UpdateUserPassword(userID int64, passwordHash string) error {
	_, err := s.db.Exec(`UPDATE users SET password_hash=? WHERE id=?`, passwordHash, userID)
	return err
}

// ---------------- Account ----------------

// CreateAccount 插入新账号并回填 ID。
func (s *Store) CreateAccount(a *Account) error {
	// OAuth2 账号无密码，password_enc 列为 NOT NULL，用空切片占位。
	passwordEnc := a.PasswordEnc
	if passwordEnc == nil {
		passwordEnc = []byte{}
	}
	syncRange := a.SyncRange
	if syncRange == "" {
		syncRange = SyncRangeAll
	}
	res, err := s.db.Exec(`INSERT INTO accounts
(user_id, display_name, remark, email, username, imap_host, imap_port, imap_security, smtp_host, smtp_port, smtp_security, password_enc, created_at, auth_method, oauth_access, oauth_refresh, oauth_expiry, sync_range, color)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		a.UserID, a.DisplayName, a.Remark, a.Email, a.Username, a.IMAPHost, a.IMAPPort, a.IMAPSecurity,
		a.SMTPHost, a.SMTPPort, a.SMTPSecurity, passwordEnc, a.CreatedAt.Unix(),
		a.AuthMethod, a.OAuthAccess, a.OAuthRefresh, a.OAuthExpiry.Unix(), syncRange, a.Color)
	if err != nil {
		return err
	}
	a.ID, _ = res.LastInsertId()
	return nil
}

// SetSignature 更新账号的邮件签名。
func (s *Store) SetSignature(id int64, signature string) error {
	_, err := s.db.Exec(`UPDATE accounts SET signature=? WHERE id=?`, signature, id)
	return err
}

// SetAccountNaming 更新账号的备注名与发件人昵称。
func (s *Store) SetAccountNaming(id int64, remark, displayName string) error {
	_, err := s.db.Exec(`UPDATE accounts SET remark=?, display_name=? WHERE id=?`, remark, displayName, id)
	return err
}

// SetAccountColor 更新账号的主题色序号（-1 为按名称哈希自动配色）。
func (s *Store) SetAccountColor(id int64, color int) error {
	_, err := s.db.Exec(`UPDATE accounts SET color=? WHERE id=?`, color, id)
	return err
}

// UpdateAccountConfig 更新已有邮箱账号的凭证与服务器配置。
// 若 a.PasswordEnc 非空则同时更新密码。
func (s *Store) UpdateAccountConfig(a *Account) error {
	if len(a.PasswordEnc) > 0 {
		_, err := s.db.Exec(`UPDATE accounts SET username=?, imap_host=?, imap_port=?, imap_security=?,
smtp_host=?, smtp_port=?, smtp_security=?, password_enc=? WHERE id=?`,
			a.Username, a.IMAPHost, a.IMAPPort, a.IMAPSecurity,
			a.SMTPHost, a.SMTPPort, a.SMTPSecurity, a.PasswordEnc, a.ID)
		return err
	}
	_, err := s.db.Exec(`UPDATE accounts SET username=?, imap_host=?, imap_port=?, imap_security=?,
smtp_host=?, smtp_port=?, smtp_security=? WHERE id=?`,
		a.Username, a.IMAPHost, a.IMAPPort, a.IMAPSecurity,
		a.SMTPHost, a.SMTPPort, a.SMTPSecurity, a.ID)
	return err
}

// SetAccountSyncRange 更新账号的收取历史邮件范围（设置界面使用）。
func (s *Store) SetAccountSyncRange(id int64, rang string) error {
	_, err := s.db.Exec(`UPDATE accounts SET sync_range=? WHERE id=?`, rang, id)
	return err
}

// RaiseMaxSyncedRange 提升账号实际已收取的最大历史范围（只增不减）。
// 收取任务成功完成后调用，用于设置界面判断「已收取范围是否已覆盖所选范围」。
func (s *Store) RaiseMaxSyncedRange(id int64, rang string) error {
	newRank := RangeRank(rang)
	if newRank == 0 {
		return nil
	}
	var cur string
	if err := s.db.QueryRow(`SELECT max_synced_range FROM accounts WHERE id=?`, id).Scan(&cur); err != nil {
		return err
	}
	if RangeRank(cur) >= newRank {
		return nil
	}
	_, err := s.db.Exec(`UPDATE accounts SET max_synced_range=? WHERE id=?`, rang, id)
	return err
}

// SetOAuthTokens 更新账号的 OAuth2 令牌（加密后存储）。
func (s *Store) SetOAuthTokens(id int64, accessEnc, refreshEnc []byte, expiry time.Time) error {
	_, err := s.db.Exec(`UPDATE accounts SET auth_method='oauth2', oauth_access=?, oauth_refresh=?, oauth_expiry=? WHERE id=?`,
		accessEnc, refreshEnc, expiry.Unix(), id)
	return err
}

// ListAccounts 返回指定用户的全部邮箱账号（按用户自定义排序，未排序过的按添加顺序）。
func (s *Store) ListAccounts(userID int64) ([]*Account, error) {
	return s.queryAccounts(`SELECT id, user_id, display_name, remark, email, username, imap_host, imap_port, imap_security,
smtp_host, smtp_port, smtp_security, signature, sync_range, max_synced_range, password_enc, created_at, auth_method, oauth_access, oauth_refresh, oauth_expiry, color FROM accounts WHERE user_id=? ORDER BY sort_order, id`, userID)
}

// ReorderAccounts 按给定 id 顺序写入用户的邮箱排序（仅更新属于该用户的账号）。
func (s *Store) ReorderAccounts(userID int64, ids []int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.Prepare(`UPDATE accounts SET sort_order=? WHERE id=? AND user_id=?`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for i, id := range ids {
		if _, err := stmt.Exec(i, id, userID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListAllAccounts 返回全部账号（后台同步等系统任务使用）。
func (s *Store) ListAllAccounts() ([]*Account, error) {
	return s.queryAccounts(`SELECT id, user_id, display_name, remark, email, username, imap_host, imap_port, imap_security,
smtp_host, smtp_port, smtp_security, signature, sync_range, max_synced_range, password_enc, created_at, auth_method, oauth_access, oauth_refresh, oauth_expiry, color FROM accounts ORDER BY id`)
}

func (s *Store) queryAccounts(q string, args ...any) ([]*Account, error) {
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*Account
	for rows.Next() {
		a := &Account{}
		var ts, oauthExpiry int64
		if err := rows.Scan(&a.ID, &a.UserID, &a.DisplayName, &a.Remark, &a.Email, &a.Username, &a.IMAPHost, &a.IMAPPort,
			&a.IMAPSecurity, &a.SMTPHost, &a.SMTPPort, &a.SMTPSecurity, &a.Signature, &a.SyncRange, &a.MaxSyncedRange, &a.PasswordEnc, &ts,
			&a.AuthMethod, &a.OAuthAccess, &a.OAuthRefresh, &oauthExpiry, &a.Color); err != nil {
			return nil, err
		}
		a.CreatedAt = time.Unix(ts, 0)
		a.OAuthExpiry = time.Unix(oauthExpiry, 0)
		out = append(out, a)
	}
	return out, rows.Err()
}

// GetAccount 按 ID 查询账号。
func (s *Store) GetAccount(id int64) (*Account, error) {
	a := &Account{}
	var ts, oauthExpiry int64
	err := s.db.QueryRow(`SELECT id, user_id, display_name, remark, email, username, imap_host, imap_port, imap_security,
smtp_host, smtp_port, smtp_security, signature, sync_range, max_synced_range, password_enc, created_at, auth_method, oauth_access, oauth_refresh, oauth_expiry, color FROM accounts WHERE id=?`, id).
		Scan(&a.ID, &a.UserID, &a.DisplayName, &a.Remark, &a.Email, &a.Username, &a.IMAPHost, &a.IMAPPort,
			&a.IMAPSecurity, &a.SMTPHost, &a.SMTPPort, &a.SMTPSecurity, &a.Signature, &a.SyncRange, &a.MaxSyncedRange, &a.PasswordEnc, &ts,
			&a.AuthMethod, &a.OAuthAccess, &a.OAuthRefresh, &oauthExpiry, &a.Color)
	if err != nil {
		return nil, err
	}
	a.CreatedAt = time.Unix(ts, 0)
	a.OAuthExpiry = time.Unix(oauthExpiry, 0)
	return a, nil
}

// GetAccountByEmail 按邮箱地址查询账号（用于判断占用方）。
func (s *Store) GetAccountByEmail(email string) (*Account, error) {
	rows, err := s.queryAccounts(
		`SELECT id, user_id, display_name, remark, email, username, imap_host, imap_port, imap_security,
smtp_host, smtp_port, smtp_security, signature, sync_range, max_synced_range, password_enc, created_at, auth_method, oauth_access, oauth_refresh, oauth_expiry, color FROM accounts WHERE email=?`, email)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, sql.ErrNoRows
	}
	return rows[0], nil
}

// DeleteAccount 删除账号及其全部缓存数据。
func (s *Store) DeleteAccount(id int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`DELETE FROM messages WHERE account_id=?`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM folders WHERE account_id=?`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM accounts WHERE id=?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// ---------------- Folder ----------------

// UpsertFolder 插入或更新文件夹（不更新状态计数字段）。
func (s *Store) UpsertFolder(f *Folder) error {
	_, err := s.db.Exec(`INSERT INTO folders (account_id, name, attrs, delim, sort_order)
VALUES (?,?,?,?,?)
ON CONFLICT(account_id, name) DO UPDATE SET attrs=excluded.attrs, delim=excluded.delim, sort_order=excluded.sort_order`,
		f.AccountID, f.Name, f.Attrs, f.Delim, f.SortOrder)
	return err
}

// ListFolders 返回账号的全部缓存文件夹。
func (s *Store) ListFolders(accountID int64) ([]*Folder, error) {
	rows, err := s.db.Query(`SELECT account_id, name, attrs, delim, total, unread, uid_validity, last_uid, sort_order, synced_at
FROM folders WHERE account_id=? ORDER BY sort_order, name`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*Folder
	for rows.Next() {
		f := &Folder{}
		var ts int64
		if err := rows.Scan(&f.AccountID, &f.Name, &f.Attrs, &f.Delim, &f.Total, &f.Unread,
			&f.UIDValidity, &f.LastUID, &f.SortOrder, &ts); err != nil {
			return nil, err
		}
		f.SyncedAt = time.Unix(ts, 0)
		out = append(out, f)
	}
	return out, rows.Err()
}

// GetFolder 查询单个文件夹缓存。
func (s *Store) GetFolder(accountID int64, name string) (*Folder, error) {
	f := &Folder{}
	var ts int64
	err := s.db.QueryRow(`SELECT account_id, name, attrs, delim, total, unread, uid_validity, last_uid, sort_order, synced_at
FROM folders WHERE account_id=? AND name=?`, accountID, name).
		Scan(&f.AccountID, &f.Name, &f.Attrs, &f.Delim, &f.Total, &f.Unread,
			&f.UIDValidity, &f.LastUID, &f.SortOrder, &ts)
	if err != nil {
		return nil, err
	}
	f.SyncedAt = time.Unix(ts, 0)
	return f, nil
}

// UpdateFolderStatus 更新文件夹状态计数、UID 信息与同步时间。
func (s *Store) UpdateFolderStatus(f *Folder) error {
	_, err := s.db.Exec(`UPDATE folders SET total=?, unread=?, uid_validity=?, last_uid=?, synced_at=?
WHERE account_id=? AND name=?`,
		f.Total, f.Unread, f.UIDValidity, f.LastUID, time.Now().Unix(), f.AccountID, f.Name)
	return err
}

// ClearFolders 清空账号文件夹缓存（UIDVALIDITY 失效时使用）。
func (s *Store) ClearFolders(accountID int64) error {
	_, err := s.db.Exec(`DELETE FROM folders WHERE account_id=?`, accountID)
	return err
}

// RenameFolderCache 同步更新文件夹表与邮件缓存中的文件夹名。
func (s *Store) RenameFolderCache(accountID int64, oldName, newName string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE folders SET name=? WHERE account_id=? AND name=?`, newName, accountID, oldName); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE messages SET mailbox=? WHERE account_id=? AND mailbox=?`, newName, accountID, oldName); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteFolderRow 删除文件夹记录及其缓存邮件。
func (s *Store) DeleteFolderRow(accountID int64, name string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM messages WHERE account_id=? AND mailbox=?`, accountID, name); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM folders WHERE account_id=? AND name=?`, accountID, name); err != nil {
		return err
	}
	return tx.Commit()
}

// ---------------- Message ----------------

// UpsertMessages 在一个事务中批量写入邮件（已存在则更新）。
func (s *Store) UpsertMessages(msgs []*Message) error {
	if len(msgs) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	stmt, err := tx.Prepare(`INSERT INTO messages
(account_id, mailbox, uid, subject, from_name, from_addr, to_list, cc_list, date, size,
 seen, flagged, answered, draft, preview, body_text, body_html, attachments, has_attach,
 in_reply_to, message_id, references_ids, body_loaded, updated_at)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(account_id, mailbox, uid) DO UPDATE SET
 subject=excluded.subject, from_name=excluded.from_name, from_addr=excluded.from_addr,
 to_list=excluded.to_list, cc_list=excluded.cc_list, date=excluded.date, size=excluded.size,
 seen=excluded.seen, flagged=excluded.flagged, answered=excluded.answered, draft=excluded.draft,
 preview=excluded.preview,
 body_text=CASE WHEN excluded.body_loaded=1 THEN excluded.body_text ELSE body_text END,
 body_html=CASE WHEN excluded.body_loaded=1 THEN excluded.body_html ELSE body_html END,
 attachments=excluded.attachments, has_attach=excluded.has_attach,
 in_reply_to=CASE WHEN excluded.in_reply_to<>'' THEN excluded.in_reply_to ELSE in_reply_to END,
 message_id=CASE WHEN excluded.message_id<>'' THEN excluded.message_id ELSE message_id END,
 references_ids=CASE WHEN excluded.references_ids<>'' THEN excluded.references_ids ELSE references_ids END,
 body_loaded=MAX(body_loaded, excluded.body_loaded), updated_at=excluded.updated_at`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for _, m := range msgs {
		if err := writeMessageRow(stmt, m); err != nil {
			return err
		}
	}
	if err := stmt.Close(); err != nil {
		return err
	}
	return tx.Commit()
}

func writeMessageRow(stmt *sql.Stmt, m *Message) error {
	toJSON := mustJSON(m.ToList)
	ccJSON := mustJSON(m.CcList)
	attJSON := mustJSON(m.Attachments)
	refsStr := joinReferences(m.References)
	_, err := stmt.Exec(m.AccountID, m.Mailbox, int64(m.UID), m.Subject, m.FromName, m.FromAddr,
		toJSON, ccJSON, m.Date.Unix(), m.Size,
		boolInt(m.Seen), boolInt(m.Flagged), boolInt(m.Answered), boolInt(m.Draft),
		m.Preview, m.BodyText, m.BodyHTML, attJSON, boolInt(m.HasAttach),
		m.InReplyTo, m.MessageID, refsStr, boolInt(m.BodyLoaded), m.UpdatedAt.Unix())
	return err
}

// CountMessages 返回文件夹内已缓存的邮件行数。
func (s *Store) CountMessages(accountID int64, mailbox string) (int, error) {
	var n int
	err := s.db.QueryRow(
		`SELECT COUNT(*) FROM messages WHERE account_id=? AND mailbox=?`, accountID, mailbox).Scan(&n)
	return n, err
}

// ExistingUIDs 返回给定 UID 中已缓存的集合。
func (s *Store) ExistingUIDs(accountID int64, mailbox string, uids []uint32) (map[uint32]bool, error) {
	out := make(map[uint32]bool)
	if len(uids) == 0 {
		return out, nil
	}
	placeholders := strings.Repeat("?,", len(uids))
	placeholders = placeholders[:len(placeholders)-1]
	args := make([]any, 0, len(uids)+2)
	args = append(args, accountID, mailbox)
	for _, u := range uids {
		args = append(args, u)
	}
	rows, err := s.db.Query(
		`SELECT uid FROM messages WHERE account_id=? AND mailbox=? AND uid IN (`+placeholders+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var u uint32
		if err := rows.Scan(&u); err != nil {
			return nil, err
		}
		out[u] = true
	}
	return out, rows.Err()
}

// CachedUIDSet 返回某文件夹本地已缓存的全部 UID 集合（用于与服务端全集做差集补漏）。
func (s *Store) CachedUIDSet(accountID int64, mailbox string) (map[uint32]bool, error) {
	out := make(map[uint32]bool)
	rows, err := s.db.Query(`SELECT uid FROM messages WHERE account_id=? AND mailbox=?`, accountID, mailbox)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var u uint32
		if err := rows.Scan(&u); err != nil {
			return nil, err
		}
		out[u] = true
	}
	return out, rows.Err()
}

// ListMessages 返回文件夹内的邮件列表（按日期倒序）。
func (s *Store) ListMessages(accountID int64, mailbox string, limit, offset int) ([]*Message, error) {
	return s.ListMessagesFiltered(accountID, mailbox, "", limit, offset)
}

// ListMessagesFiltered 返回文件夹内的邮件列表，支持按 unread / attach / flagged 筛选。
func (s *Store) ListMessagesFiltered(accountID int64, mailbox, filter string, limit, offset int) ([]*Message, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	extra := ""
	switch filter {
	case "unread":
		extra = " AND seen=0"
	case "attach":
		extra = " AND has_attach=1"
	case "flagged":
		extra = " AND flagged=1"
	}
	rows, err := s.db.Query(`SELECT account_id, mailbox, uid, subject, from_name, from_addr, to_list, cc_list,
 date, size, seen, flagged, answered, draft, preview, COALESCE(LENGTH(body_html),0)+COALESCE(LENGTH(body_text),0),
 attachments, has_attach, in_reply_to, message_id, references_ids, body_loaded, updated_at
FROM messages WHERE account_id=? AND mailbox=?`+extra+` ORDER BY date DESC, uid DESC LIMIT ? OFFSET ?`,
		accountID, mailbox, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanMessages(rows)
}

// ListUnifiedMessages 返回跨账号聚合邮件列表：kind 支持 inbox / unread / starred。
func (s *Store) ListUnifiedMessages(userID int64, kind, filter string, limit, offset int) ([]*Message, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	conds := []string{"m.account_id IN (SELECT id FROM accounts WHERE user_id=?)"}
	switch kind {
	case "inbox":
		conds = append(conds, "LOWER(m.mailbox)='inbox'")
	case "unread":
		conds = append(conds, "m.seen=0")
		conds = append(conds, `NOT EXISTS (
			SELECT 1 FROM folders f WHERE f.account_id=m.account_id AND f.name=m.mailbox
			AND (LOWER(f.attrs) LIKE '%\junk%' OR LOWER(f.attrs) LIKE '%\trash%' OR LOWER(f.name) IN ('junk','spam','trash','deleted','deleted messages'))
		)`)
	case "starred":
		conds = append(conds, "m.flagged=1")
	default:
		conds = append(conds, "LOWER(m.mailbox)='inbox'")
	}
	switch filter {
	case "unread":
		conds = append(conds, "m.seen=0")
	case "attach":
		conds = append(conds, "m.has_attach=1")
	case "flagged":
		conds = append(conds, "m.flagged=1")
	}
	q := `SELECT m.account_id, m.mailbox, m.uid, m.subject, m.from_name, m.from_addr, m.to_list, m.cc_list,
 m.date, m.size, m.seen, m.flagged, m.answered, m.draft, m.preview, COALESCE(LENGTH(m.body_html),0)+COALESCE(LENGTH(m.body_text),0),
 m.attachments, m.has_attach, m.in_reply_to, m.message_id, m.references_ids, m.body_loaded, m.updated_at
FROM messages m WHERE ` + strings.Join(conds, " AND ") + ` ORDER BY m.date DESC, m.uid DESC LIMIT ? OFFSET ?`
	rows, err := s.db.Query(q, userID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanMessages(rows)
}

// SearchScope 定义搜索范围取值。
const (
	ScopeSubject = "subject"
	ScopeFrom    = "from"
	ScopeTo      = "to"
	ScopeBody    = "body"
	ScopeAttach  = "attachment"
)

// searchScopeWhere 返回各搜索范围对应的 SQL 条件表达式。
func searchScopeWhere(scope string) string {
	switch scope {
	case ScopeSubject:
		return "subject LIKE ?"
	case ScopeFrom:
		return "(from_name LIKE ? OR from_addr LIKE ?)"
	case ScopeTo:
		return "(to_list LIKE ? OR cc_list LIKE ?)"
	case ScopeBody:
		return "(body_text LIKE ? OR preview LIKE ?)"
	case ScopeAttach:
		return "attachments LIKE ?"
	}
	return ""
}

// SearchMessages 在用户名下全部邮箱账号的全部文件夹中按关键词搜索。
// scopes 为空时搜索全部范围（主题/发件人/收件人/正文/附件名）；
// 否则仅在指定范围内匹配。返回结果的 Hits 标记每条邮件命中的范围，
// AccountID 标识邮件所属账号（跨账号结果需据此区分）。
func (s *Store) SearchMessages(userID int64, q string, scopes []string, limit int) ([]*Message, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if len(scopes) == 0 {
		scopes = []string{ScopeSubject, ScopeFrom, ScopeTo, ScopeBody, ScopeAttach}
	}
	like := "%" + q + "%"

	conds := make([]string, 0, len(scopes))
	for _, sc := range scopes {
		if w := searchScopeWhere(sc); w != "" {
			conds = append(conds, w)
		}
	}
	if len(conds) == 0 {
		return nil, nil
	}

	// 命中标记列：每个范围一个 CASE 表达式，命中为 1。
	marks := make([]string, 0, len(scopes))
	for _, sc := range scopes {
		marks = append(marks, "CASE WHEN "+searchScopeWhere(sc)+" THEN 1 ELSE 0 END")
	}

	// 参数顺序必须与 SQL 文本中 ? 出现顺序一致：
	// SELECT 的 CASE 标记列在前，其次 WHERE（user 子查询 + 各条件），最后 LIMIT。
	likesPerScope := func(sc string) int {
		switch sc {
		case ScopeFrom, ScopeTo, ScopeBody:
			return 2
		}
		return 1
	}
	args := []any{}
	for _, sc := range scopes { // SELECT marks 参数
		for i := 0; i < likesPerScope(sc); i++ {
			args = append(args, like)
		}
	}
	args = append(args, userID)
	for _, sc := range scopes { // WHERE 参数
		for i := 0; i < likesPerScope(sc); i++ {
			args = append(args, like)
		}
	}
	args = append(args, limit)

	query := `SELECT account_id, mailbox, uid, subject, from_name, from_addr, to_list, cc_list,
 date, size, seen, flagged, answered, draft, preview, COALESCE(LENGTH(body_html),0)+COALESCE(LENGTH(body_text),0),
 attachments, has_attach, in_reply_to, message_id, references_ids, body_loaded, updated_at,
 ` + strings.Join(marks, ", ") + `
FROM messages WHERE account_id IN (SELECT id FROM accounts WHERE user_id=?)
 AND (` + strings.Join(conds, " OR ") + `)
ORDER BY date DESC, uid DESC LIMIT ?`

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*Message
	for rows.Next() {
		m := &Message{}
		var (
			toJSON, ccJSON, attJSON, preview, refsStr string
			dateTS, updatedTS                         int64
			seen, flagged, answered, draft            int
			hasAttach, bodyLoaded                     int
			bodyLen                                   int64
		)
		flagVals := make([]int, len(scopes))
		dst := []any{&m.AccountID, &m.Mailbox, &m.UID, &m.Subject, &m.FromName, &m.FromAddr,
			&toJSON, &ccJSON, &dateTS, &m.Size, &seen, &flagged, &answered, &draft, &preview, &bodyLen,
			&attJSON, &hasAttach, &m.InReplyTo, &m.MessageID, &refsStr, &bodyLoaded, &updatedTS}
		for i := range flagVals {
			dst = append(dst, &flagVals[i])
		}
		if err := rows.Scan(dst...); err != nil {
			return nil, err
		}
		fillScanned(m, toJSON, ccJSON, attJSON, preview, refsStr, dateTS, updatedTS, seen, flagged, answered, draft, hasAttach, bodyLoaded, bodyLen > 0)
		for i, sc := range scopes {
			if flagVals[i] == 1 {
				m.Hits = append(m.Hits, sc)
			}
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ListStarred 返回账号在全部文件夹中被加星标的邮件。
func (s *Store) ListStarred(accountID int64, limit int) ([]*Message, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.Query(`SELECT account_id, mailbox, uid, subject, from_name, from_addr, to_list, cc_list,
 date, size, seen, flagged, answered, draft, preview, COALESCE(LENGTH(body_html),0)+COALESCE(LENGTH(body_text),0),
 attachments, has_attach, in_reply_to, message_id, references_ids, body_loaded, updated_at
FROM messages WHERE account_id=? AND flagged=1
ORDER BY date DESC, uid DESC LIMIT ?`, accountID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanMessages(rows)
}

// GetMessage 返回单封邮件的完整缓存。
func (s *Store) GetMessage(accountID int64, mailbox string, uid uint32) (*Message, error) {
	row := s.db.QueryRow(`SELECT account_id, mailbox, uid, subject, from_name, from_addr, to_list, cc_list,
 date, size, seen, flagged, answered, draft, preview, body_text, body_html,
 attachments, has_attach, in_reply_to, message_id, references_ids, body_loaded, updated_at
FROM messages WHERE account_id=? AND mailbox=? AND uid=?`,
		accountID, mailbox, uid)
	m := &Message{}
	return scanOneMessage(row, m)
}

// SetFlag 更新单封邮件的某个布尔标记。
func (s *Store) SetFlag(accountID int64, mailbox string, uid uint32, field string, value bool) error {
	col := ""
	switch field {
	case "seen":
		col = "seen"
	case "flagged":
		col = "flagged"
	case "answered":
		col = "answered"
	case "draft":
		col = "draft"
	default:
		return fmt.Errorf("unknown flag field %q", field)
	}
	_, err := s.db.Exec(fmt.Sprintf(`UPDATE messages SET %s=? WHERE account_id=? AND mailbox=? AND uid=?`, col),
		boolInt(value), accountID, mailbox, uid)
	return err
}

// MarkFolderSeen 把指定文件夹中本地缓存的未读邮件全部标为已读，
// 返回被更新的行数。
func (s *Store) MarkFolderSeen(accountID int64, mailbox string) (int64, error) {
	res, err := s.db.Exec(
		`UPDATE messages SET seen=1 WHERE account_id=? AND mailbox=? AND seen=0`,
		accountID, mailbox)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// RefreshUnread 依据 messages 表重算 folders 表缓存的未读计数。
func (s *Store) RefreshUnread(accountID int64, mailbox string) error {
	_, err := s.db.Exec(
		`UPDATE folders SET unread=(
			SELECT COUNT(*) FROM messages WHERE account_id=? AND mailbox=? AND seen=0
		) WHERE account_id=? AND name=?`,
		accountID, mailbox, accountID, mailbox)
	return err
}

// AccountUnreadSummary 是单账号未读合计摘要。
type AccountUnreadSummary struct {
	AccountID int64  `json:"accountId"`
	Email     string `json:"email"`
	Remark    string `json:"remarkName"`
	Unread    int    `json:"unread"`
}

// UnreadSummaryByUser 返回该用户全部邮箱的未读邮件数合计（按账号汇总 folders.unread）。
// 若 exclude 非 nil 且对某文件夹返回 true（例如垃圾邮件文件夹），则该文件夹的未读数不计入合计。
func (s *Store) UnreadSummaryByUser(userID int64, exclude func(name, attrs string) bool) ([]AccountUnreadSummary, error) {
	rows, err := s.db.Query(
		`SELECT a.id, a.email, a.remark, COALESCE(f.name, ''), COALESCE(f.attrs, ''), COALESCE(f.unread, 0)
		 FROM accounts a LEFT JOIN folders f ON f.account_id=a.id
		 WHERE a.user_id=? ORDER BY a.id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AccountUnreadSummary
	idxByID := map[int64]int{}
	for rows.Next() {
		var (
			accID        int64
			email, remark string
			fname, fattrs string
			unread       int
		)
		if err := rows.Scan(&accID, &email, &remark, &fname, &fattrs, &unread); err != nil {
			return nil, err
		}
		idx, ok := idxByID[accID]
		if !ok {
			idx = len(out)
			idxByID[accID] = idx
			out = append(out, AccountUnreadSummary{
				AccountID: accID,
				Email:     email,
				Remark:    remark,
			})
		}
		if fname != "" && (exclude == nil || !exclude(fname, fattrs)) {
			out[idx].Unread += unread
		}
	}
	return out, rows.Err()
}

// FlagUpdate 是单封邮件的标记批量更新数据。
type FlagUpdate struct {
	UID                            uint32
	Seen, Flagged, Answered, Draft bool
}

// UpdateFlags 在一个事务中批量更新邮件标记。
func (s *Store) UpdateFlags(accountID int64, mailbox string, updates []*FlagUpdate) error {
	if len(updates) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	stmt, err := tx.Prepare(`UPDATE messages SET seen=?, flagged=?, answered=?, draft=?
WHERE account_id=? AND mailbox=? AND uid=?`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for _, u := range updates {
		if _, err := stmt.Exec(boolInt(u.Seen), boolInt(u.Flagged), boolInt(u.Answered), boolInt(u.Draft),
			accountID, mailbox, u.UID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// HasSeenTwin 判断同一账号下其他文件夹中是否存在相同 Message-ID 且已读的缓存邮件。
// 用于兜底：部分 IMAP 服务器（如 Outlook.com）把邮件移动到回收站后会丢失 \Seen，
// 而移动可能发生在其他客户端，本地只能靠 Message-ID 关联。
func (s *Store) HasSeenTwin(accountID int64, messageID, excludeMailbox string) bool {
	if messageID == "" {
		return false
	}
	var dummy int
	err := s.db.QueryRow(
		`SELECT 1 FROM messages WHERE account_id=? AND message_id=? AND mailbox<>? AND seen=1 LIMIT 1`,
		accountID, messageID, excludeMailbox).Scan(&dummy)
	return err == nil
}

// DeleteMessages 删除指定邮件的本地缓存。
func (s *Store) DeleteMessages(accountID int64, mailbox string, uids []uint32) error {
	if len(uids) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, uid := range uids {
		if _, err := tx.Exec(`DELETE FROM messages WHERE account_id=? AND mailbox=? AND uid=?`, accountID, mailbox, uid); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// MoveMessages 同步本地缓存中的邮件移动：若服务端通过 COPYUID 返回了目标 UID，
// 则将源记录直接迁至目标文件夹的新 UID，避免目标文件夹在下次同步前看不到该邮件；
// 否则删除源记录等待下次同步拉取。
func (s *Store) MoveMessages(accountID int64, srcMailbox, destMailbox string, uids []uint32, dstUIDBySrc map[uint32]uint32) error {
	if len(uids) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, srcUID := range uids {
		if dstUID, ok := dstUIDBySrc[srcUID]; ok && dstUID > 0 {
			if _, err := tx.Exec(
				`DELETE FROM messages WHERE account_id=? AND mailbox=? AND uid=?`,
				accountID, destMailbox, dstUID,
			); err != nil {
				return err
			}
			if _, err := tx.Exec(
				`UPDATE messages SET mailbox=?, uid=?, updated_at=? WHERE account_id=? AND mailbox=? AND uid=?`,
				destMailbox, dstUID, time.Now().Unix(), accountID, srcMailbox, srcUID,
			); err != nil {
				return err
			}
		} else {
			if _, err := tx.Exec(
				`DELETE FROM messages WHERE account_id=? AND mailbox=? AND uid=?`,
				accountID, srcMailbox, srcUID,
			); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// DeleteFolderCache 清空某文件夹的邮件缓存。
func (s *Store) DeleteFolderCache(accountID int64, mailbox string) error {
	_, err := s.db.Exec(`DELETE FROM messages WHERE account_id=? AND mailbox=?`, accountID, mailbox)
	return err
}

// FlagRefreshUIDs 返回文件夹内所有已缓存邮件的 UID（用于全量刷新标记）。
func (s *Store) FlagRefreshUIDs(accountID int64, mailbox string) ([]uint32, error) {
	rows, err := s.db.Query(`SELECT uid FROM messages WHERE account_id=? AND mailbox=?`, accountID, mailbox)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []uint32
	for rows.Next() {
		var uid uint32
		if err := rows.Scan(&uid); err != nil {
			return nil, err
		}
		out = append(out, uid)
	}
	return out, rows.Err()
}

// ---------------- 提醒客户端离线补推 ----------------

// notifierEventTTL 为提醒事件的保留时长：客户端离线超过该时长后，
// 期间的新邮件不再补推（避免积压过久产生大量过期通知）。
const notifierEventTTL = 7 * 24 * time.Hour

// NotifierEvent 是一条已持久化的提醒事件。
type NotifierEvent struct {
	ID      int64  // 自增事件 ID（SSE id 字段，客户端以此为水位）
	Payload string // 事件 JSON（与实时推送帧的 data 一致）
}

// AppendNotifierEvent 落库一条提醒事件并返回自增 ID；顺带清理超过保留期的旧事件。
func (s *Store) AppendNotifierEvent(userID int64, payload string) (int64, error) {
	res, err := s.db.Exec(`INSERT INTO notifier_events (user_id, payload, created_at) VALUES (?,?,?)`,
		userID, payload, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	cutoff := time.Now().Add(-notifierEventTTL).Unix()
	_, _ = s.db.Exec(`DELETE FROM notifier_events WHERE created_at < ?`, cutoff)
	return id, nil
}

// NotifierEventsAfter 返回某用户事件 ID 大于 after 的事件（升序），用于客户端离线补推。
func (s *Store) NotifierEventsAfter(userID, after, limit int64) ([]NotifierEvent, error) {
	rows, err := s.db.Query(`SELECT id, payload FROM notifier_events WHERE user_id=? AND id>? ORDER BY id LIMIT ?`,
		userID, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NotifierEvent
	for rows.Next() {
		var ev NotifierEvent
		if err := rows.Scan(&ev.ID, &ev.Payload); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// ---------------- scan helpers ----------------

type scannable interface {
	Scan(dest ...any) error
}

func scanMessages(rows *sql.Rows) ([]*Message, error) {
	var out []*Message
	for rows.Next() {
		m := &Message{}
		var err error
		m, err = scanListRow(rows, m)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func scanListRow(row scannable, m *Message) (*Message, error) {
	var (
		toJSON, ccJSON, attJSON, preview, refsStr string
		dateTS, updatedTS                         int64
		seen, flagged, answered, draft            int
		hasAttach, bodyLoaded                     int
		bodyLen                                   int64
	)
	if err := row.Scan(&m.AccountID, &m.Mailbox, &m.UID, &m.Subject, &m.FromName, &m.FromAddr,
		&toJSON, &ccJSON, &dateTS, &m.Size, &seen, &flagged, &answered, &draft, &preview, &bodyLen,
		&attJSON, &hasAttach, &m.InReplyTo, &m.MessageID, &refsStr, &bodyLoaded, &updatedTS); err != nil {
		return nil, err
	}
	fillScanned(m, toJSON, ccJSON, attJSON, preview, refsStr, dateTS, updatedTS, seen, flagged, answered, draft, hasAttach, bodyLoaded, bodyLen > 0)
	return m, nil
}

func scanOneMessage(row scannable, m *Message) (*Message, error) {
	var (
		toJSON, ccJSON, attJSON, preview, refsStr string
		dateTS, updatedTS                         int64
		seen, flagged, answered, draft            int
		hasAttach, bodyLoaded                     int
	)
	if err := row.Scan(&m.AccountID, &m.Mailbox, &m.UID, &m.Subject, &m.FromName, &m.FromAddr,
		&toJSON, &ccJSON, &dateTS, &m.Size, &seen, &flagged, &answered, &draft,
		&preview, &m.BodyText, &m.BodyHTML, &attJSON, &hasAttach, &m.InReplyTo, &m.MessageID,
		&refsStr, &bodyLoaded, &updatedTS); err != nil {
		return nil, err
	}
	fillScanned(m, toJSON, ccJSON, attJSON, preview, refsStr, dateTS, updatedTS, seen, flagged, answered, draft, hasAttach, bodyLoaded, true)
	return m, nil
}

func fillScanned(m *Message, toJSON, ccJSON, attJSON, preview, refsStr string, dateTS, updatedTS int64,
	seen, flagged, answered, draft, hasAttach, bodyLoaded int, _ bool) {
	m.ToList = parseAddresses(toJSON)
	m.CcList = parseAddresses(ccJSON)
	m.Attachments = parseAttachments(attJSON)
	m.References = splitReferences(refsStr)
	m.Preview = preview
	m.Date = time.Unix(dateTS, 0)
	m.UpdatedAt = time.Unix(updatedTS, 0)
	m.Seen = seen != 0
	m.Flagged = flagged != 0
	m.Answered = answered != 0
	m.Draft = draft != 0
	m.HasAttach = hasAttach != 0
	m.BodyLoaded = bodyLoaded != 0
}

func parseAddresses(s string) []Address {
	var out []Address
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return []Address{}
	}
	if out == nil {
		out = []Address{}
	}
	return out
}

func parseAttachments(s string) []Attachment {
	var out []Attachment
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return []Attachment{}
	}
	if out == nil {
		out = []Attachment{}
	}
	return out
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// JoinUIDs 把 UID 列表拼成 IMAP 逗号字符串，如 "1,2,3"。
func JoinUIDs(uids []uint32) string {
	parts := make([]string, 0, len(uids))
	for _, u := range uids {
		parts = append(parts, fmt.Sprintf("%d", u))
	}
	return strings.Join(parts, ",")
}
