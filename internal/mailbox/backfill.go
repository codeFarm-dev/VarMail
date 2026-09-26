package mailbox

import (
	"log"
	"strings"

	"varmail/internal/store"
)

const metaKeyContactsBackfill = "contacts_backfill_v2"

// BackfillAutoContacts 一次性从已存储的历史邮件中提取联系人。
// 新版本首次启动时在后台执行；失败不影响其他功能，下次启动会重试。
func (m *Manager) BackfillAutoContacts() {
	v, err := m.store.GetMeta(metaKeyContactsBackfill)
	if err == nil && v == "done" {
		return
	}

	accts, err := m.store.ListAllAccounts()
	if err != nil {
		log.Printf("[联系人回填] 读取账号失败：%v", err)
		return
	}
	msgs, err := m.store.AllMessagesLight()
	if err != nil {
		log.Printf("[联系人回填] 读取历史邮件失败：%v", err)
		return
	}

	// 按 账号 + 文件夹 分组
	type gk struct {
		accountID int64
		mailbox   string
	}
	groups := map[gk][]*store.Message{}
	for _, mm := range msgs {
		k := gk{mm.AccountID, mm.Mailbox}
		groups[k] = append(groups[k], mm)
	}

	total := 0
	for _, a := range accts {
		// 记录该账号下的已发送文件夹：\Sent 属性优先，属性缺失按名称回退
		folders, _ := m.store.ListFolders(a.ID)
		sentSet := map[string]bool{}
		for _, f := range folders {
			isSent := false
			for _, attr := range strings.Fields(f.Attrs) {
				if strings.EqualFold(attr, `\Sent`) {
					isSent = true
				}
			}
			if !isSent {
				d := strings.ToLower(decodeUTF7(f.Name))
				for _, n := range nameFallbacks["sent"] {
					if d == strings.ToLower(n) {
						isSent = true
						break
					}
				}
			}
			if isSent {
				sentSet[f.Name] = true
			}
		}

		userCollected := map[string]store.Contact{}
		for k, list := range groups {
			isSent := sentSet[k.mailbox]
			for _, c := range contactsFromMessages(list, isSent) {
				userCollected[c.Email] = c
			}
		}
		if len(userCollected) == 0 {
			continue
		}
		items := make([]store.Contact, 0, len(userCollected))
		for _, c := range userCollected {
			items = append(items, c)
		}
		if err := m.store.CollectAuto(a.UserID, items); err != nil {
			log.Printf("[联系人回填] 用户 %d 写入失败：%v", a.UserID, err)
			return
		}
		total += len(items)
	}

	if err := m.store.SetMeta(metaKeyContactsBackfill, "done"); err != nil {
		log.Printf("[联系人回填] 写入完成标记失败：%v", err)
		return
	}
	log.Printf("[联系人回填] 完成，共采集 %d 位联系人", total)
}
