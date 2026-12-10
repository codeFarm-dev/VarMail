// 邮件收取范围控制：添加账号后的首次同步按用户选择的时间范围
// （最近一周 / 一个月 / 三个月 / 所有）拉取历史邮件，并提供进度查询。
package mailbox

import (
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"varmail/internal/store"
)

// SyncProgress 描述一个账号当前的后台收取进度（供设置界面进度条使用）。
type SyncProgress struct {
	Running      bool   `json:"running"`
	Total        int    `json:"total"` // 待收取邮件总数（范围内）
	Done         int    `json:"done"`  // 已收取邮件数
	Percent      int    `json:"percent"`
	FoldersTotal int    `json:"foldersTotal"`
	FoldersDone  int    `json:"foldersDone"`
	Error        string `json:"error,omitempty"`
}

// SyncCutoff 把范围枚举转换为截止时间；all 或非法值返回 false（不限时间）。
func SyncCutoff(rang string) (time.Time, bool) {
	switch rang {
	case store.SyncRange1Week:
		return time.Now().AddDate(0, 0, -7), true
	case store.SyncRange1Month:
		return time.Now().AddDate(0, -1, 0), true
	case store.SyncRange3Month:
		return time.Now().AddDate(0, -3, 0), true
	default:
		return time.Time{}, false
	}
}

func (m *Manager) accountLock(id int64) *sync.Mutex {
	m.lockMu.Lock()
	defer m.lockMu.Unlock()
	l := m.locks[id]
	if l == nil {
		l = &sync.Mutex{}
		m.locks[id] = l
	}
	return l
}

// IsSyncing 返回账号是否正在执行收取任务（首次同步或常规同步）。
func (m *Manager) IsSyncing(id int64) bool {
	l := m.accountLock(id)
	if l.TryLock() {
		l.Unlock()
		return false
	}
	return true
}

// TrySyncAccount 尝试执行一次后台常规同步；账号正忙（通常在首次收取）
// 或处于连续失败退避冷却期时返回 ok=false，不向服务器发起连接。
func (m *Manager) TrySyncAccount(a *store.Account) (res *SyncResult, ok bool, err error) {
	if cooling, _ := m.inBackoff(a.ID, time.Now()); cooling {
		return nil, false, nil
	}
	l := m.accountLock(a.ID)
	if !l.TryLock() {
		return nil, false, nil
	}
	defer l.Unlock()
	r, e := m.syncAccountLocked(a, nil, syncOpTimeout, false)
	if e != nil {
		d, fails, paused := m.recordBackoffFailure(a.ID, e, time.Now())
		if paused {
			log.Printf("账号 %s 认证失败，已暂停后台自动同步（修复授权或重新检测成功后恢复）", a.Email)
		} else {
			log.Printf("账号 %s 后台同步连续失败 %d 次，冷却 %v 后再试", a.Email, fails, d.Round(time.Second))
		}
	} else {
		m.resetBackoff(a.ID)
		m.clearProgress(a.ID)
	}
	return r, true, e
}

// SyncAccount 执行手动全量同步（阻塞等待账号锁，绕过退避与文件夹缓存节流）。
func (m *Manager) SyncAccount(a *store.Account) (*SyncResult, error) {
	l := m.accountLock(a.ID)
	l.Lock()
	defer l.Unlock()
	r, err := m.syncAccountLocked(a, nil, syncOpTimeout, true)
	if err == nil {
		m.resetBackoff(a.ID)
		m.clearProgress(a.ID)
	}
	return r, err
}

// clearProgress 清除账号的历史收取进度记录（常规同步恢复正常后清掉首收失败提示）。
func (m *Manager) clearProgress(id int64) {
	m.progMu.Lock()
	delete(m.progress, id)
	m.progMu.Unlock()
}

// InitialSync 执行添加账号后的首次收取，按 a.SyncRange 限定历史邮件时间范围，
// 全程更新进度（可通过 GetSyncProgress 查询）。
func (m *Manager) InitialSync(a *store.Account) (res *SyncResult, err error) {
	l := m.accountLock(a.ID)
	l.Lock()
	defer l.Unlock()

	cutoff, limited := SyncCutoff(a.SyncRange)
	prog := m.startProgress(a.ID)
	defer func() {
		m.finishProgress(a.ID, err)
		if err == nil {
			// 收取成功后提升「实际已收取的最大范围」（只增不减），
			// 供设置界面判断所选范围是否已被覆盖、无需重复收取。
			_ = m.store.RaiseMaxSyncedRange(a.ID, a.SyncRange)
		}
	}()

	if !limited {
		// 收取“所有”：沿用常规全量逻辑，按文件夹维度汇报进度。
		return m.syncAccountLocked(a, prog, initialSyncTimeout, true)
	}
	return m.initialSyncLimited(a, cutoff, prog)
}

// GetSyncProgress 返回账号最近一次/当前的收取进度（无记录时返回未运行的零值）。
func (m *Manager) GetSyncProgress(id int64) SyncProgress {
	m.progMu.Lock()
	defer m.progMu.Unlock()
	if p := m.progress[id]; p != nil {
		return *p
	}
	return SyncProgress{}
}

func (m *Manager) startProgress(id int64) *SyncProgress {
	p := &SyncProgress{Running: true}
	m.progMu.Lock()
	m.progress[id] = p
	m.progMu.Unlock()
	return p
}

func (m *Manager) finishProgress(id int64, err error) {
	m.progMu.Lock()
	defer m.progMu.Unlock()
	p := m.progress[id]
	if p == nil {
		return
	}
	p.Running = false
	if err != nil {
		p.Error = err.Error()
	} else {
		p.Percent = 100
		if p.Total > 0 {
			p.Done = p.Total
		}
		p.Error = ""
	}
}

func (p *SyncProgress) setTotals(mail, folders int) {
	p.Total = mail
	p.FoldersTotal = folders
	if mail > 0 {
		p.Percent = p.Done * 100 / mail
	}
}

func (p *SyncProgress) add(delta int) {
	p.Done += delta
	if p.Done > p.Total {
		p.Done = p.Total
	}
	if p.Total > 0 {
		p.Percent = p.Done * 100 / p.Total
		if p.Percent > 100 {
			p.Percent = 100
		}
	}
}

func (p *SyncProgress) folderDone() {
	p.FoldersDone++
	if p.Total == 0 {
		// 范围内没有邮件时，用文件夹进度计算百分比
		if p.FoldersTotal > 0 {
			p.Percent = p.FoldersDone * 100 / p.FoldersTotal
		}
	}
}

// initialSyncLimited 按时间范围执行首次收取。
func (m *Manager) initialSyncLimited(a *store.Account, cutoff time.Time, prog *SyncProgress) (*SyncResult, error) {
	res := &SyncResult{}
	err := m.withClientTimeout(a, initialSyncTimeout, func(c *imapclient.Client) error {
		mailboxes, err := c.List("", "*", nil).Collect()
		if err != nil {
			return fmt.Errorf("获取文件夹列表失败：%w", err)
		}

		// 先 Upsert 文件夹信息
		for i, mb := range mailboxes {
			delim := ""
			if mb.Delim != 0 {
				delim = string(mb.Delim)
			}
			f := &store.Folder{
				AccountID: a.ID, Name: mb.Mailbox,
				Attrs: joinAttrs(mb.Attrs), Delim: delim, SortOrder: i,
			}
			if err := m.store.UpsertFolder(f); err != nil {
				res.Errors = append(res.Errors, mb.Mailbox+": "+err.Error())
			}
		}

		syncable := make([]*imap.ListData, 0, len(mailboxes))
		for _, mb := range mailboxes {
			if hasAttr(mb.Attrs, imap.MailboxAttrNoSelect) {
				continue
			}
			syncable = append(syncable, mb)
			if len(syncable) >= maxSyncFolders {
				break
			}
		}

		// 第一轮：统计每个文件夹范围内的 UID，汇总待收取总数。
		// 过滤本地已缓存的 UID：设置里扩大范围补收时只拉增量，不重复拉取已有邮件。
		targets := make(map[string][]uint32, len(syncable))
		total := 0
		for _, mb := range syncable {
			uids, err := m.searchSince(c, mb.Mailbox, cutoff)
			if err != nil {
				res.Errors = append(res.Errors, decodeUTF7(mb.Mailbox)+": "+err.Error())
				continue
			}
			if cached, cerr := m.store.CachedUIDSet(a.ID, mb.Mailbox); cerr == nil && len(cached) > 0 {
				filtered := uids[:0]
				for _, u := range uids {
					if !cached[u] {
						filtered = append(filtered, u)
					}
				}
				uids = filtered
			}
			targets[mb.Mailbox] = uids
			total += len(uids)
		}
		m.progMu.Lock()
		prog.setTotals(total, len(syncable))
		m.progMu.Unlock()

		// 第二轮：按文件夹分批拉取（元数据全量、近期邮件取全文）。
		for _, mb := range syncable {
			uids := targets[mb.Mailbox]
			if err := m.initialSyncFolderRange(c, a, mb.Mailbox, uids, res, prog, 0); err != nil {
				res.Errors = append(res.Errors, decodeUTF7(mb.Mailbox)+": "+err.Error())
			}
			m.progMu.Lock()
			prog.folderDone()
			m.progMu.Unlock()
		}
		return nil
	})
	return res, err
}

// searchSince SELECT 文件夹并返回 INTERNALDATE >= cutoff 的全部 UID（升序）。
func (m *Manager) searchSince(c *imapclient.Client, name string, cutoff time.Time) ([]uint32, error) {
	if _, err := c.Select(name, nil).Wait(); err != nil {
		return nil, err
	}
	sd, err := c.UIDSearch(&imap.SearchCriteria{Since: cutoff}, nil).Wait()
	if err != nil {
		return nil, err
	}
	rawUIDs := sd.AllUIDs()
	uids := make([]uint32, 0, len(rawUIDs))
	for _, u := range rawUIDs {
		uids = append(uids, uint32(u))
	}
	sort.Slice(uids, func(i, j int) bool { return uids[i] < uids[j] })
	return uids, nil
}

// initialSyncFolderRange 收取单个文件夹内给定 UID 集合（已按时间范围过滤）。
// highest 为文件夹当前最高 UID（调用方已知时直接传入，传 0 则在此自行探测）。
func (m *Manager) initialSyncFolderRange(c *imapclient.Client, a *store.Account, rawName string,
	uids []uint32, res *SyncResult, prog *SyncProgress, highest uint32) error {
	if _, err := c.Select(rawName, nil).Wait(); err != nil {
		return err
	}
	st, err := c.Status(rawName, &imap.StatusOptions{
		NumMessages: true, NumUnseen: true, UIDValidity: true, UIDNext: true,
	}).Wait()
	if err != nil {
		return err
	}

	// 部分服务器（实测网易 Coremail：126/163）的 STATUS 不返回 UIDNEXT，
	// 必须用 UID SEARCH ALL 自行探测最高 UID，否则无法推进 LastUID。
	if highest == 0 {
		highest = highestFromStatus(c, st)
	}

	f, _ := m.store.GetFolder(a.ID, rawName)
	if f == nil {
		f = &store.Folder{AccountID: a.ID, Name: rawName}
	}
	isSent, isTrash := classifyFolder(f, rawName)

	if f.UIDValidity != 0 && f.UIDValidity != st.UIDValidity {
		if err := m.store.DeleteFolderCache(a.ID, rawName); err != nil {
			return err
		}
		f.LastUID = 0
	}

	var numMsg, numUnseen uint32
	if st.NumMessages != nil {
		numMsg = *st.NumMessages
	}
	if st.NumUnseen != nil {
		numUnseen = *st.NumUnseen
	}
	f.UIDValidity = st.UIDValidity
	f.Total = int(numMsg)
	// 未读数按文件夹实时真实值（不受收取范围影响）
	if sd, err := c.UIDSearch(&imap.SearchCriteria{
		NotFlag: []imap.Flag{imap.FlagSeen},
	}, nil).Wait(); err == nil && sd != nil {
		f.Unread = len(sd.AllUIDs())
	} else {
		f.Unread = int(numUnseen)
	}

	advance := func(batch []*store.Message) error {
		m.normalizeTrashSeen(c, a.ID, rawName, batch, isTrash)
		if err := m.store.UpsertMessages(batch); err != nil {
			return err
		}
		if err := m.store.CollectAuto(a.UserID, contactsFromMessages(batch, isSent)); err != nil {
			res.Errors = append(res.Errors, rawName+": 联系人采集失败")
		}
		res.Fetched += len(batch)
		return nil
	}

	n := len(uids)
	if n > 0 {
		// 最近 fullFetchCount 封取全文（便于立即打开），其余只取元数据（正文按需懒加载）。
		fullCount := fullFetchCount
		if n < fullCount {
			fullCount = n
		}
		metaUIDs := uids[:n-fullCount]
		fullUIDs := uids[n-fullCount:]

		if err := m.fetchInBatches(metaUIDs, false, c, a, rawName, prog, advance); err != nil {
			return err
		}
		if err := m.fetchInBatches(fullUIDs, true, c, a, rawName, prog, advance); err != nil {
			return err
		}
	}

	if highest > 0 {
		f.LastUID = highest
	}
	m.markDeepSyncFresh(a.ID, rawName, time.Now())
	return m.store.UpdateFolderStatus(f)
}

// highestFromStatus 返回文件夹当前最高 UID：优先用 STATUS UIDNEXT-1；
// 服务器不返回 UIDNEXT（网易 Coremail）时用 UID SEARCH ALL 的最大 UID 兜底。
// 调用前必须已 SELECT 该文件夹。
func highestFromStatus(c *imapclient.Client, st *imap.StatusData) uint32 {
	if st != nil && st.UIDNext > 1 {
		return uint32(st.UIDNext - 1)
	}
	all, err := c.UIDSearch(&imap.SearchCriteria{}, nil).Wait()
	if err != nil || all == nil {
		return 0
	}
	uids := all.AllUIDs()
	if len(uids) == 0 {
		return 0
	}
	sort.Slice(uids, func(i, j int) bool { return uids[i] < uids[j] })
	return uint32(uids[len(uids)-1])
}

const initialFetchBatch = 150

// fetchInBatches 按 UID 分批拉取并逐批落库、上报进度。
func (m *Manager) fetchInBatches(uids []uint32, withBody bool, c *imapclient.Client,
	a *store.Account, name string, prog *SyncProgress, advance func([]*store.Message) error) error {
	for start := 0; start < len(uids); start += initialFetchBatch {
		end := start + initialFetchBatch
		if end > len(uids) {
			end = len(uids)
		}
		want := end - start
		set := uidSetFrom(uids[start:end])
		bufs, err := c.Fetch(set, fullFetchOptions(withBody)).Collect()
		if err != nil {
			return err
		}
		batch := make([]*store.Message, 0, len(bufs))
		for _, buf := range bufs {
			if withBody {
				raw := buf.FindBodySection(&imap.FetchItemBodySection{})
				if raw == nil {
					continue
				}
				pm, perr := ParseMessage(raw, a.ID, name, uint32(buf.UID))
				if perr != nil {
					continue
				}
				applyFlags(pm, buf.Flags)
				batch = append(batch, pm)
			} else {
				batch = append(batch, messageFromFetch(buf, a.ID, name))
			}
		}
		if len(batch) > 0 {
			if err := advance(batch); err != nil {
				return err
			}
		}
		// 以请求的 UID 数推进进度（部分 UID 可能已被服务器删除，解析失败）。
		if prog != nil {
			m.progMu.Lock()
			prog.add(want)
			m.progMu.Unlock()
		}
	}
	return nil
}

func uidSetFrom(uids []uint32) imap.UIDSet {
	set := imap.UIDSet{}
	for _, u := range uids {
		set.AddNum(imap.UID(u))
	}
	return set
}

// classifyFolder 判断文件夹是否为已发送 / 回收站（先看 IMAP 属性，再按名称回退）。
func classifyFolder(f *store.Folder, rawName string) (isSent, isTrash bool) {
	has := func(attrWant, fallbackKey string) bool {
		for _, attr := range strings.Fields(f.Attrs) {
			if strings.EqualFold(attr, attrWant) {
				return true
			}
		}
		d := strings.ToLower(decodeUTF7(rawName))
		for _, n := range nameFallbacks[fallbackKey] {
			if d == strings.ToLower(n) {
				return true
			}
		}
		return false
	}
	isSent = has(string(imap.MailboxAttrSent), "sent")
	isTrash = has(string(imap.MailboxAttrTrash), "trash")
	return
}
