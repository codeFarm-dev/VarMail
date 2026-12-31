package store

import (
	"database/sql"
	"regexp"
	"sort"
	"strings"
)

// threadPrefixRe 匹配邮件主题开头的回复/转发前缀（含中英文与全半角冒号）。
var threadPrefixRe = regexp.MustCompile(`(?i)^(\s*(re|fwd?|回复|转发|答复)\s*[:：]\s*)+`)

// NormalizeMessageID 规范化 Message-ID（去除首尾空白与尖括号并转小写），用于跨文件夹会话关联。
func NormalizeMessageID(id string) string {
	s := strings.TrimSpace(id)
	s = strings.TrimPrefix(s, "<")
	s = strings.TrimSuffix(s, ">")
	return strings.ToLower(strings.TrimSpace(s))
}

// NormalizeThreadSubject 规范化邮件主题：剥离 Re:/Fwd:/回复:/转发:/答复: 前缀并合并空白。
func NormalizeThreadSubject(subj string) string {
	s := strings.TrimSpace(subj)
	s = threadPrefixRe.ReplaceAllString(s, "")
	s = strings.Join(strings.Fields(s), " ")
	return strings.ToLower(strings.TrimSpace(s))
}

func joinReferences(refs []string) string {
	if len(refs) == 0 {
		return ""
	}
	seen := make(map[string]struct{}, len(refs))
	out := make([]string, 0, len(refs))
	for _, r := range refs {
		norm := NormalizeMessageID(r)
		if norm == "" {
			continue
		}
		if _, ok := seen[norm]; ok {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	return strings.Join(out, " ")
}

func splitReferences(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	parts := strings.Fields(s)
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if norm := NormalizeMessageID(p); norm != "" {
			out = append(out, norm)
		}
	}
	return out
}

func isTrashOrJunkFolder(name, attrs string) bool {
	la := strings.ToLower(attrs)
	if strings.Contains(la, `\trash`) || strings.Contains(la, `\junk`) {
		return true
	}
	ln := strings.ToLower(strings.TrimSpace(name))
	switch ln {
	case "trash", "deleted", "deleted messages", "deleted items", "bin",
		"junk", "spam", "junk e-mail", "junk email", "bulk mail",
		"已删除", "回收站", "垃圾邮件", "垃圾箱":
		return true
	}
	return false
}

// excludedThreadMailboxes 返回指定账号应排除在普通会话聚合之外的文件夹集合（回收站与垃圾箱）。
func (s *Store) excludedThreadMailboxes(accountID int64) map[string]bool {
	excluded := map[string]bool{}
	rows, err := s.db.Query(`SELECT name, attrs FROM folders WHERE account_id=?`, accountID)
	if err != nil {
		return excluded
	}
	defer rows.Close()
	for rows.Next() {
		var name, attrs string
		if err := rows.Scan(&name, &attrs); err == nil {
			if isTrashOrJunkFolder(name, attrs) {
				excluded[name] = true
			}
		}
	}
	return excluded
}

type msgKeyTuple struct {
	mailbox string
	uid     uint32
}

// ListThreadMessages 查找与锚点邮件属于同一往来会话的全部本地缓存邮件（跨文件夹，含收件箱与已发送）。
// 关联策略：
//  1. 优先沿 Message-ID / In-Reply-To / References 关系图双向扩展；
//  2. 若规范化主题非空，再补充同账号下规范化主题相同的往来邮件；
//  3. 若锚点不在垃圾箱/回收站，则排除垃圾箱/回收站中的邮件；
//  4. 按 Message-ID 去重（保留锚点、收件箱、已发送优先），最终按时间正序（旧 → 新）返回。
func (s *Store) ListThreadMessages(accountID int64, mailbox string, uid uint32) ([]*Message, error) {
	anchor, err := s.GetMessage(accountID, mailbox, uid)
	if err != nil {
		return nil, err
	}

	excluded := s.excludedThreadMailboxes(accountID)
	anchorInExcluded := excluded[anchor.Mailbox] || isTrashOrJunkFolder(anchor.Mailbox, "")
	allowMailbox := func(mb string) bool {
		if mb == anchor.Mailbox {
			return true
		}
		if anchorInExcluded {
			// 锚点本身在回收站/垃圾箱时，只聚合同一文件夹内的邮件
			return false
		}
		return !excluded[mb] && !isTrashOrJunkFolder(mb, "")
	}

	collected := map[msgKeyTuple]*Message{
		{anchor.Mailbox, anchor.UID}: anchor,
	}
	knownIDs := map[string]bool{}
	addIDsFrom := func(m *Message) bool {
		added := false
		if id := NormalizeMessageID(m.MessageID); id != "" && !knownIDs[id] {
			knownIDs[id] = true
			added = true
		}
		if id := NormalizeMessageID(m.InReplyTo); id != "" && !knownIDs[id] {
			knownIDs[id] = true
			added = true
		}
		for _, r := range m.References {
			if id := NormalizeMessageID(r); id != "" && !knownIDs[id] {
				knownIDs[id] = true
				added = true
			}
		}
		return added
	}
	addIDsFrom(anchor)

	// 1) 按 Message-ID / In-Reply-To / References 关系图迭代扩展（最多 6 跳，上限 100 封）
	const maxThreadMsgs = 100
	for hop := 0; hop < 6 && len(knownIDs) > 0 && len(collected) < maxThreadMsgs; hop++ {
		foundNew, err := s.queryMessagesByHeaderIDs(accountID, knownIDs, allowMailbox, collected, maxThreadMsgs)
		if err != nil {
			return nil, err
		}
		if len(foundNew) == 0 {
			break
		}
		idAdded := false
		for _, m := range foundNew {
			if addIDsFrom(m) {
				idAdded = true
			}
		}
		if !idAdded {
			break
		}
	}

	// 2) 按规范化主题补充同会话往来邮件（兼容缺少 In-Reply-To/References 的旧邮件与老缓存；
	// 覆盖第 1 步已关联的所有邮件主题，与列表并查集聚合逻辑完全一致）
	normSubjs := map[string]bool{}
	for _, m := range collected {
		if ns := NormalizeThreadSubject(m.Subject); ns != "" {
			normSubjs[ns] = true
		}
	}
	for normSubj := range normSubjs {
		if len(collected) >= maxThreadMsgs {
			break
		}
		bySubj, err := s.queryMessagesBySubject(accountID, normSubj, allowMailbox, maxThreadMsgs)
		if err != nil {
			return nil, err
		}
		for _, m := range bySubj {
			if len(collected) >= maxThreadMsgs {
				break
			}
			k := msgKeyTuple{m.Mailbox, m.UID}
			if _, ok := collected[k]; !ok {
				collected[k] = m
			}
		}
	}

	// 3) 跨文件夹相同 Message-ID 去重（如 Gmail 同时存在于 INBOX 与 All Mail）
	deduped := dedupeThreadMessages(collected, anchor)

	// 4) 按时间正序（旧 → 新）排序
	sort.Slice(deduped, func(i, j int) bool {
		if !deduped[i].Date.Equal(deduped[j].Date) {
			return deduped[i].Date.Before(deduped[j].Date)
		}
		if deduped[i].Mailbox != deduped[j].Mailbox {
			return deduped[i].Mailbox < deduped[j].Mailbox
		}
		return deduped[i].UID < deduped[j].UID
	})
	return deduped, nil
}

func (s *Store) queryMessagesByHeaderIDs(
	accountID int64,
	ids map[string]bool,
	allowMailbox func(string) bool,
	collected map[msgKeyTuple]*Message,
	limit int,
) ([]*Message, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	// 同时兼容带尖括号与不带尖括号的存储格式
	rawSet := make([]string, 0, len(ids)*2)
	for id := range ids {
		rawSet = append(rawSet, id, "<"+id+">")
	}
	ph := strings.Repeat("?,", len(rawSet))
	ph = ph[:len(ph)-1]

	args := make([]any, 0, 1+len(rawSet)*2+len(ids))
	args = append(args, accountID)
	for _, v := range rawSet {
		args = append(args, v)
	}
	for _, v := range rawSet {
		args = append(args, v)
	}
	var refConds []string
	for id := range ids {
		refConds = append(refConds, "references_ids LIKE ?")
		args = append(args, "%"+id+"%")
	}

	q := `SELECT account_id, mailbox, uid, subject, from_name, from_addr, to_list, cc_list,
 date, size, seen, flagged, answered, draft, preview, body_text, body_html,
 attachments, has_attach, in_reply_to, message_id, references_ids, body_loaded, updated_at
FROM messages WHERE account_id=? AND (
 LOWER(message_id) IN (` + ph + `)
 OR LOWER(in_reply_to) IN (` + ph + `)
 OR (` + strings.Join(refConds, " OR ") + `)
) ORDER BY date ASC, uid ASC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var added []*Message
	for rows.Next() {
		m := &Message{}
		if _, err := scanOneMessage(rows, m); err != nil {
			return nil, err
		}
		if !allowMailbox(m.Mailbox) {
			continue
		}
		k := msgKeyTuple{m.Mailbox, m.UID}
		if _, exists := collected[k]; exists {
			continue
		}
		collected[k] = m
		added = append(added, m)
	}
	return added, rows.Err()
}

func (s *Store) queryMessagesBySubject(
	accountID int64,
	normSubj string,
	allowMailbox func(string) bool,
	limit int,
) ([]*Message, error) {
	like := "%" + normSubj + "%"
	rows, err := s.db.Query(`SELECT account_id, mailbox, uid, subject, from_name, from_addr, to_list, cc_list,
 date, size, seen, flagged, answered, draft, preview, body_text, body_html,
 attachments, has_attach, in_reply_to, message_id, references_ids, body_loaded, updated_at
FROM messages WHERE account_id=? AND LOWER(subject) LIKE ?
ORDER BY date ASC, uid ASC LIMIT ?`, accountID, like, limit*2)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*Message
	for rows.Next() {
		m := &Message{}
		if _, err := scanOneMessage(rows, m); err != nil {
			return nil, err
		}
		if !allowMailbox(m.Mailbox) {
			continue
		}
		if NormalizeThreadSubject(m.Subject) != normSubj {
			continue
		}
		out = append(out, m)
		if len(out) >= limit {
			break
		}
	}
	return out, rows.Err()
}

func dedupeThreadMessages(collected map[msgKeyTuple]*Message, anchor *Message) []*Message {
	byMsgID := map[string]*Message{}
	var noID []*Message

	priority := func(m *Message) int {
		if m.Mailbox == anchor.Mailbox && m.UID == anchor.UID {
			return 100
		}
		if strings.EqualFold(m.Mailbox, "INBOX") {
			return 80
		}
		if m.BodyLoaded {
			return 60
		}
		return 50
	}

	for _, m := range collected {
		nid := NormalizeMessageID(m.MessageID)
		if nid == "" {
			noID = append(noID, m)
			continue
		}
		if prev, ok := byMsgID[nid]; ok {
			if priority(m) > priority(prev) {
				byMsgID[nid] = m
			}
		} else {
			byMsgID[nid] = m
		}
	}

	out := make([]*Message, 0, len(byMsgID)+len(noID))
	for _, m := range byMsgID {
		out = append(out, m)
	}
	out = append(out, noID...)
	return out
}

// FillThreadCounts 为列表中的邮件批量填充跨文件夹会话总数（ThreadCount）与会话未读标记（ThreadUnread）。
// 用于在会话视图列表中准确显示包含已发送/其他文件夹在内的往来邮件条数。
func (s *Store) FillThreadCounts(msgs []*Message) error {
	if len(msgs) == 0 {
		return nil
	}
	// 按账号分组，避免跨账号查询
	byAcc := map[int64][]*Message{}
	for _, m := range msgs {
		byAcc[m.AccountID] = append(byAcc[m.AccountID], m)
	}

	for accID, list := range byAcc {
		excluded := s.excludedThreadMailboxes(accID)
		if err := s.fillAccountThreadCounts(accID, list, excluded); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) fillAccountThreadCounts(accID int64, list []*Message, excluded map[string]bool) error {
	// 读取该账号全部非垃圾/回收站邮件的轻量元数据，在内存中用并查集快速计算会话聚合数
	rows, err := s.db.Query(`SELECT mailbox, uid, subject, seen, message_id, in_reply_to, references_ids
FROM messages WHERE account_id=?`, accID)
	if err != nil {
		return err
	}
	defer rows.Close()

	type lightMsg struct {
		mailbox string
		uid     uint32
		normSub string
		seen    bool
		msgID   string
		inReply string
		refs    []string
	}
	var all []lightMsg
	for rows.Next() {
		var (
			mb, subj, mid, irt, refsStr string
			uid                         uint32
			seenInt                     int
		)
		if err := rows.Scan(&mb, &uid, &subj, &seenInt, &mid, &irt, &refsStr); err != nil {
			return err
		}
		if excluded[mb] || isTrashOrJunkFolder(mb, "") {
			continue
		}
		all = append(all, lightMsg{
			mailbox: mb,
			uid:     uid,
			normSub: NormalizeThreadSubject(subj),
			seen:    seenInt != 0,
			msgID:   NormalizeMessageID(mid),
			inReply: NormalizeMessageID(irt),
			refs:    splitReferences(refsStr),
		})
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(all) == 0 {
		return nil
	}

	// 并查集：将同一 Message-ID 链或同一规范化主题的邮件归为一组
	parent := make([]int, len(all))
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(x int) int {
		for parent[x] != x {
			parent[x] = parent[parent[x]]
			x = parent[x]
		}
		return x
	}
	union := func(a, b int) {
		ra, rb := find(a), find(b)
		if ra != rb {
			parent[ra] = rb
		}
	}

	byMsgID := map[string]int{}
	bySubj := map[string]int{}
	byKey := make(map[msgKeyTuple]int, len(all))

	for i, lm := range all {
		byKey[msgKeyTuple{lm.mailbox, lm.uid}] = i
		if lm.msgID != "" {
			if prev, ok := byMsgID[lm.msgID]; ok {
				union(i, prev)
			} else {
				byMsgID[lm.msgID] = i
			}
		}
		if lm.normSub != "" {
			if prev, ok := bySubj[lm.normSub]; ok {
				union(i, prev)
			} else {
				bySubj[lm.normSub] = i
			}
		}
	}
	for i, lm := range all {
		if lm.inReply != "" {
			if target, ok := byMsgID[lm.inReply]; ok {
				union(i, target)
			}
		}
		for _, r := range lm.refs {
			if target, ok := byMsgID[r]; ok {
				union(i, target)
			}
		}
	}

	// 统计每个连通分量的唯一邮件数（相同 Message-ID 去重）及未读状态
	type groupStat struct {
		seenIDs map[string]struct{}
		count   int
		unread  bool
	}
	stats := map[int]*groupStat{}
	for i, lm := range all {
		root := find(i)
		st := stats[root]
		if st == nil {
			st = &groupStat{seenIDs: map[string]struct{}{}}
			stats[root] = st
		}
		if !lm.seen {
			st.unread = true
		}
		if lm.msgID != "" {
			if _, dup := st.seenIDs[lm.msgID]; dup {
				continue
			}
			st.seenIDs[lm.msgID] = struct{}{}
		}
		st.count++
	}

	for _, m := range list {
		idx, ok := byKey[msgKeyTuple{m.Mailbox, m.UID}]
		if !ok {
			m.ThreadCount = 1
			m.ThreadUnread = !m.Seen
			continue
		}
		st := stats[find(idx)]
		if st != nil {
			m.ThreadCount = st.count
			m.ThreadUnread = st.unread
		}
	}
	return nil
}

// 确保 sql 包引用不因重构缺失
var _ = sql.ErrNoRows
