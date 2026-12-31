package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestNormalizeThreadSubject(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"Re: 项目进度同步", "项目进度同步"},
		{"回复：Re: Fwd: 项目进度同步", "项目进度同步"},
		{"答复: 转发：  Weekly   Sync  ", "weekly sync"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := NormalizeThreadSubject(tc.in); got != tc.want {
			t.Errorf("NormalizeThreadSubject(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestListThreadMessagesAndCounts(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "thread_test.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	accID := int64(1)
	_ = st.UpsertFolder(&Folder{AccountID: accID, Name: "INBOX"})
	_ = st.UpsertFolder(&Folder{AccountID: accID, Name: "Sent", Attrs: `\Sent`})
	_ = st.UpsertFolder(&Folder{AccountID: accID, Name: "Trash", Attrs: `\Trash`})
	_ = st.UpsertFolder(&Folder{AccountID: accID, Name: "All Mail"})

	base := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	msgs := []*Message{
		// 1) 首封收件（INBOX）
		{
			AccountID: accID, Mailbox: "INBOX", UID: 101,
			Subject: "合作方案确认", FromAddr: "alice@example.com",
			MessageID: "<m1@example.com>", Date: base, Seen: true, BodyLoaded: true,
		},
		// 2) 我的回复（Sent，通过 InReplyTo 关联，且主题略有改写）
		{
			AccountID: accID, Mailbox: "Sent", UID: 201,
			Subject: "Re: 合作方案确认（已修改标题）", FromAddr: "me@example.com",
			MessageID: "<m2@example.com>", InReplyTo: "<m1@example.com>",
			References: []string{"<m1@example.com>"}, Date: base.Add(10 * time.Minute), Seen: true,
		},
		// 3) 对方再次回复（INBOX，通过 References 关联，未读）
		{
			AccountID: accID, Mailbox: "INBOX", UID: 102,
			Subject: "回复：合作方案确认（已修改标题）", FromAddr: "alice@example.com",
			MessageID: "<m3@example.com>", InReplyTo: "<m2@example.com>",
			References: []string{"<m1@example.com>", "<m2@example.com>"}, Date: base.Add(20 * time.Minute), Seen: false,
		},
		// 4) 仅靠主题关联的旧邮件（无 InReplyTo/References）
		{
			AccountID: accID, Mailbox: "INBOX", UID: 103,
			Subject: "Re: 合作方案确认", FromAddr: "bob@example.com",
			MessageID: "<m4@example.com>", Date: base.Add(30 * time.Minute), Seen: true,
		},
		// 5) 重复镜像（All Mail 中同 Message-ID 的副本，应去重）
		{
			AccountID: accID, Mailbox: "All Mail", UID: 301,
			Subject: "合作方案确认", FromAddr: "alice@example.com",
			MessageID: "<m1@example.com>", Date: base, Seen: true,
		},
		// 6) 回收站中的同主题邮件（锚点不在回收站时应排除）
		{
			AccountID: accID, Mailbox: "Trash", UID: 401,
			Subject: "Re: 合作方案确认", FromAddr: "alice@example.com",
			MessageID: "<m-trash@example.com>", InReplyTo: "<m1@example.com>",
			Date: base.Add(40 * time.Minute), Seen: true,
		},
		// 7) 无关邮件
		{
			AccountID: accID, Mailbox: "INBOX", UID: 199,
			Subject: "另一件事", FromAddr: "other@example.com",
			MessageID: "<other@example.com>", Date: base.Add(50 * time.Minute), Seen: true,
		},
	}
	if err := st.UpsertMessages(msgs); err != nil {
		t.Fatalf("UpsertMessages: %v", err)
	}

	// 从最新未读邮件打开会话，应串起 m1(INBOX) -> m2(Sent) -> m3(INBOX) -> m4(INBOX)，不含 Trash 且 All Mail 去重
	thread, err := st.ListThreadMessages(accID, "INBOX", 102)
	if err != nil {
		t.Fatalf("ListThreadMessages: %v", err)
	}
	if len(thread) != 4 {
		t.Fatalf("expected 4 messages in thread, got %d: %+v", len(thread), thread)
	}
	wantUIDs := []uint32{101, 201, 102, 103}
	for i, w := range wantUIDs {
		if thread[i].UID != w {
			t.Errorf("thread[%d].UID = %d, want %d", i, thread[i].UID, w)
		}
	}

	// 列表会话计数：INBOX 中的 m1 应计为 4 封且含未读，other 应计为 1 封且已读
	list, err := st.ListMessages(accID, "INBOX", 50, 0)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if err := st.FillThreadCounts(list); err != nil {
		t.Fatalf("FillThreadCounts: %v", err)
	}
	byUID := map[uint32]*Message{}
	for _, m := range list {
		byUID[m.UID] = m
	}
	if byUID[101].ThreadCount != 4 || !byUID[101].ThreadUnread {
		t.Errorf("uid 101 threadCount=%d threadUnread=%v, want 4/true", byUID[101].ThreadCount, byUID[101].ThreadUnread)
	}
	if byUID[199].ThreadCount != 1 || byUID[199].ThreadUnread {
		t.Errorf("uid 199 threadCount=%d threadUnread=%v, want 1/false", byUID[199].ThreadCount, byUID[199].ThreadUnread)
	}
}
