package mailbox

import (
	"errors"
	"strings"
	"testing"

	"github.com/emersion/go-imap/v2"
)

func TestPrioritizeInboxListData(t *testing.T) {
	list := []*imap.ListData{
		{Mailbox: "Sent Messages"},
		{Mailbox: "Drafts"},
		{Mailbox: "INBOX"},
		{Mailbox: "Junk"},
	}
	prioritizeInboxListData(list)
	if list[0].Mailbox != "INBOX" {
		t.Fatalf("expected INBOX first, got %q", list[0].Mailbox)
	}
	if list[1].Mailbox != "Sent Messages" || list[2].Mailbox != "Drafts" || list[3].Mailbox != "Junk" {
		t.Fatalf("unexpected order after prioritize: %v", []string{list[0].Mailbox, list[1].Mailbox, list[2].Mailbox, list[3].Mailbox})
	}
}

func TestPrioritizeInboxNames(t *testing.T) {
	names := []string{"Sent", "inbox", "Trash"}
	prioritizeInboxNames(names)
	if !strings.EqualFold(names[0], "INBOX") {
		t.Fatalf("expected inbox first, got %q", names[0])
	}
	if names[1] != "Sent" || names[2] != "Trash" {
		t.Fatalf("unexpected order: %v", names)
	}
}

func TestSummarizeSyncErrors(t *testing.T) {
	if got := summarizeSyncErrors(nil); got != "" {
		t.Fatalf("expected empty, got %q", got)
	}
	if got := summarizeSyncErrors([]string{"INBOX: eof"}); got != "INBOX: eof" {
		t.Fatalf("unexpected single error: %q", got)
	}
	got := summarizeSyncErrors([]string{"INBOX: eof", "Sent: closed", "Junk: closed"})
	if !strings.Contains(got, "INBOX: eof") || !strings.Contains(got, "共 3 处错误") {
		t.Fatalf("unexpected multi error summary: %q", got)
	}
}

func TestFinishProgressSurfacesFolderErrors(t *testing.T) {
	m := NewManager(nil, nil)
	m.startProgress(1)
	m.finishProgress(1, &SyncResult{
		Fetched: 0,
		Errors:  []string{"INBOX: unexpected EOF"},
	}, nil)

	p := m.GetSyncProgress(1)
	if p.Running {
		t.Fatalf("expected Running=false")
	}
	if !strings.Contains(p.Error, "INBOX: unexpected EOF") {
		t.Fatalf("expected folder error surfaced in SyncProgress.Error, got %q", p.Error)
	}

	// 明确顶层错误优先展示
	m.startProgress(2)
	m.finishProgress(2, nil, errors.New("连接已断开"))
	p2 := m.GetSyncProgress(2)
	if p2.Error != "连接已断开" {
		t.Fatalf("expected top-level error, got %q", p2.Error)
	}

	// 无错误时 Error 为空
	m.startProgress(3)
	m.finishProgress(3, &SyncResult{Fetched: 10}, nil)
	p3 := m.GetSyncProgress(3)
	if p3.Error != "" || p3.Percent != 100 {
		t.Fatalf("expected clean finish, got %+v", p3)
	}
}
