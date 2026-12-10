package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestMoveMessagesWithAndWithoutDestUID(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	const accID int64 = 1
	if err := st.UpsertFolder(&Folder{AccountID: accID, Name: "Junk", Unread: 2}); err != nil {
		t.Fatalf("upsert Junk: %v", err)
	}
	if err := st.UpsertFolder(&Folder{AccountID: accID, Name: "INBOX", Unread: 0}); err != nil {
		t.Fatalf("upsert INBOX: %v", err)
	}

	now := time.Now()
	if err := st.UpsertMessages([]*Message{
		{AccountID: accID, Mailbox: "Junk", UID: 10, Subject: "Not Spam 1", Date: now, Seen: false},
		{AccountID: accID, Mailbox: "Junk", UID: 11, Subject: "Not Spam 2", Date: now, Seen: true},
		{AccountID: accID, Mailbox: "Junk", UID: 12, Subject: "Still Junk", Date: now, Seen: false},
	}); err != nil {
		t.Fatalf("upsert messages: %v", err)
	}

	// UID 10 有 COPYUID 映射（迁至 INBOX UID 201），UID 11 无映射（退化为从源文件夹删除）。
	if err := st.MoveMessages(accID, "Junk", "INBOX", []uint32{10, 11}, map[uint32]uint32{10: 201}); err != nil {
		t.Fatalf("MoveMessages: %v", err)
	}
	if err := st.RefreshUnread(accID, "Junk"); err != nil {
		t.Fatalf("RefreshUnread Junk: %v", err)
	}
	if err := st.RefreshUnread(accID, "INBOX"); err != nil {
		t.Fatalf("RefreshUnread INBOX: %v", err)
	}

	junkMsgs, err := st.ListMessages(accID, "Junk", 10, 0)
	if err != nil {
		t.Fatalf("ListMessages Junk: %v", err)
	}
	if len(junkMsgs) != 1 || junkMsgs[0].UID != 12 {
		t.Fatalf("unexpected Junk messages: %+v", junkMsgs)
	}

	inboxMsgs, err := st.ListMessages(accID, "INBOX", 10, 0)
	if err != nil {
		t.Fatalf("ListMessages INBOX: %v", err)
	}
	if len(inboxMsgs) != 1 || inboxMsgs[0].UID != 201 || inboxMsgs[0].Subject != "Not Spam 1" {
		t.Fatalf("unexpected INBOX messages: %+v", inboxMsgs)
	}

	junkFolder, err := st.GetFolder(accID, "Junk")
	if err != nil {
		t.Fatalf("GetFolder Junk: %v", err)
	}
	if junkFolder.Unread != 1 {
		t.Fatalf("want Junk unread=1, got %d", junkFolder.Unread)
	}

	inboxFolder, err := st.GetFolder(accID, "INBOX")
	if err != nil {
		t.Fatalf("GetFolder INBOX: %v", err)
	}
	if inboxFolder.Unread != 1 {
		t.Fatalf("want INBOX unread=1, got %d", inboxFolder.Unread)
	}
}
