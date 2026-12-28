package mailbox

import (
	"errors"
	"fmt"
	"io"
	"log"
	"strings"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"varmail/internal/store"
)

// CreateFolder 在 IMAP 服务器新建自定义文件夹并写入本地缓存。
func (m *Manager) CreateFolder(a *store.Account, displayName string) (string, error) {
	displayName = strings.TrimSpace(displayName)
	if displayName == "" {
		return "", errors.New("文件夹名称不能为空")
	}
	rawName := EncodeUTF7(displayName)
	err := m.withClient(a, func(c *imapclient.Client) error {
		return c.Create(rawName, nil).Wait()
	})
	if err != nil {
		return "", fmt.Errorf("创建文件夹失败：%w", err)
	}
	_ = m.store.UpsertFolder(&store.Folder{
		AccountID: a.ID,
		Name:      rawName,
		SortOrder: 50,
	})
	m.clearFolderListCache(a.ID)
	m.emitSyncEvent(SyncEvent{UserID: a.UserID, AccountID: a.ID, Kind: "folders"})
	return rawName, nil
}

// RenameFolder 重命名 IMAP 文件夹并同步本地缓存。
func (m *Manager) RenameFolder(a *store.Account, oldName, newDisplayName string) (string, error) {
	newDisplayName = strings.TrimSpace(newDisplayName)
	if oldName == "" || newDisplayName == "" {
		return "", errors.New("文件夹名称不能为空")
	}
	if strings.EqualFold(oldName, "INBOX") {
		return "", errors.New("不能重命名收件箱")
	}
	newRaw := EncodeUTF7(newDisplayName)
	if newRaw == oldName {
		return newRaw, nil
	}
	err := m.withClient(a, func(c *imapclient.Client) error {
		return c.Rename(oldName, newRaw, nil).Wait()
	})
	if err != nil {
		return "", fmt.Errorf("重命名文件夹失败：%w", err)
	}
	_ = m.store.RenameFolderCache(a.ID, oldName, newRaw)
	m.clearFolderListCache(a.ID)
	m.emitSyncEvent(SyncEvent{UserID: a.UserID, AccountID: a.ID, Kind: "folders"})
	return newRaw, nil
}

// DeleteFolder 删除 IMAP 自定义文件夹并清理本地缓存。
func (m *Manager) DeleteFolder(a *store.Account, name string) error {
	if name == "" || strings.EqualFold(name, "INBOX") {
		return errors.New("不能删除收件箱")
	}
	err := m.withClient(a, func(c *imapclient.Client) error {
		return c.Delete(name).Wait()
	})
	if err != nil {
		return fmt.Errorf("删除文件夹失败：%w", err)
	}
	_ = m.store.DeleteFolderRow(a.ID, name)
	m.clearFolderListCache(a.ID)
	m.emitSyncEvent(SyncEvent{UserID: a.UserID, AccountID: a.ID, Kind: "folders"})
	return nil
}

// EmptyFolder 清空指定文件夹（通常用于回收站或垃圾邮件）中的全部邮件。
func (m *Manager) EmptyFolder(a *store.Account, mailboxName string) (int, error) {
	if mailboxName == "" || strings.EqualFold(mailboxName, "INBOX") {
		return 0, errors.New("不支持清空收件箱")
	}
	var deleted int
	err := m.withClient(a, func(c *imapclient.Client) error {
		sel, err := c.Select(mailboxName, nil).Wait()
		if err != nil {
			return err
		}
		if sel.NumMessages == 0 {
			return nil
		}
		var all imap.SeqSet
		all.AddRange(1, 0) // 1:*
		storeFlags := imap.StoreFlags{
			Op:     imap.StoreFlagsAdd,
			Silent: true,
			Flags:  []imap.Flag{imap.FlagDeleted},
		}
		if err := c.Store(all, &storeFlags, nil).Close(); err != nil {
			return err
		}
		if err := c.Expunge().Close(); err != nil {
			return err
		}
		deleted = int(sel.NumMessages)
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("清空文件夹失败：%w", err)
	}
	_ = m.store.DeleteFolderCache(a.ID, mailboxName)
	_ = m.store.RefreshUnread(a.ID, mailboxName)
	if f, err := m.store.GetFolder(a.ID, mailboxName); err == nil {
		f.Total = 0
		f.Unread = 0
		_ = m.store.UpdateFolderStatus(f)
	}
	m.emitSyncEvent(SyncEvent{UserID: a.UserID, AccountID: a.ID, Kind: "folders"})
	return deleted, nil
}

// FetchRawMessage 从 IMAP 服务器拉取邮件的原始 RFC822 字节流（用于导出 .eml 或查看原文）。
func (m *Manager) FetchRawMessage(a *store.Account, mailboxName string, uid uint32) ([]byte, error) {
	var raw []byte
	err := m.withClient(a, func(c *imapclient.Client) error {
		if _, err := c.Select(mailboxName, &imap.SelectOptions{ReadOnly: true}).Wait(); err != nil {
			return err
		}
		var set imap.UIDSet
		set.AddNum(imap.UID(uid))
		sec := &imap.FetchItemBodySection{Peek: true}
		fetchCmd := c.Fetch(set, &imap.FetchOptions{
			BodySection: []*imap.FetchItemBodySection{sec},
		})
		defer fetchCmd.Close()

		msg := fetchCmd.Next()
		if msg == nil {
			return errors.New("邮件不存在或已被删除")
		}
		for {
			item := msg.Next()
			if item == nil {
				break
			}
			if bd, ok := item.(imapclient.FetchItemDataBodySection); ok {
				b, err := io.ReadAll(io.LimitReader(bd.Literal, 32<<20))
				if err != nil {
					return err
				}
				raw = b
			}
		}
		return fetchCmd.Close()
	})
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, errors.New("未能读取到邮件原文")
	}
	return raw, nil
}

// clearFolderListCache 清除该账号的文件夹列表缓存时间戳，确保下次同步刷新 LIST。
func (m *Manager) clearFolderListCache(accountID int64) {
	m.throttleMu.Lock()
	delete(m.lastListAt, accountID)
	m.throttleMu.Unlock()
}

// ApplyRulesForNewMessages 对收件箱新到达的邮件异步应用用户的收信规则。
func (m *Manager) ApplyRulesForNewMessages(a *store.Account, folder string, msgs []*store.Message) {
	if !strings.EqualFold(folder, "INBOX") || len(msgs) == 0 {
		return
	}
	rules, err := m.store.ListEnabledRulesForAccount(a.UserID, a.ID)
	if err != nil || len(rules) == 0 {
		return
	}
	for _, msg := range msgs {
		for _, r := range rules {
			if !store.MatchRule(r, msg) {
				continue
			}
			switch r.Action {
			case "read":
				if !msg.Seen {
					if err := m.SetMessageFlags(a, folder, []uint32{msg.UID}, "read"); err != nil {
						log.Printf("rule %d (read) failed: %v", r.ID, err)
					} else {
						msg.Seen = true
					}
				}
			case "star":
				if !msg.Flagged {
					if err := m.SetMessageFlags(a, folder, []uint32{msg.UID}, "star"); err != nil {
						log.Printf("rule %d (star) failed: %v", r.ID, err)
					} else {
						msg.Flagged = true
					}
				}
			case "delete":
				if err := m.DeleteMessages(a, folder, []uint32{msg.UID}); err != nil {
					log.Printf("rule %d (delete) failed: %v", r.ID, err)
				}
				goto nextMsg
			case "junk":
				junk := m.findSpecial(a, imap.MailboxAttrJunk)
				if junk != "" && junk != folder {
					if err := m.MoveMessages(a, folder, []uint32{msg.UID}, junk); err != nil {
						log.Printf("rule %d (junk) failed: %v", r.ID, err)
					}
					goto nextMsg
				}
			case "move":
				dest := strings.TrimSpace(r.TargetFolder)
				if dest != "" && dest != folder {
					if err := m.MoveMessages(a, folder, []uint32{msg.UID}, dest); err != nil {
						log.Printf("rule %d (move) failed: %v", r.ID, err)
					}
					goto nextMsg
				}
			}
		}
	nextMsg:
	}
}
