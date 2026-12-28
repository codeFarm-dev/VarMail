package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestRulesCRUDAndMatch(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	u := &User{Username: "alice", DisplayName: "Alice", PasswordHash: "hash", CreatedAt: time.Now()}
	if err := st.CreateUser(u); err != nil {
		t.Fatal(err)
	}

	r := &MailRule{
		UserID:     u.ID,
		AccountID:  0,
		Name:       "账单自动已读",
		Enabled:    true,
		MatchField: "subject",
		MatchOp:    "contains",
		MatchValue: "账单",
		Action:     "read",
	}
	if err := st.CreateRule(r); err != nil {
		t.Fatal(err)
	}
	if r.ID == 0 {
		t.Fatal("expected rule ID to be set")
	}

	list, err := st.ListRules(u.ID)
	if err != nil || len(list) != 1 {
		t.Fatalf("expected 1 rule, got %d (err=%v)", len(list), err)
	}

	m1 := &Message{Subject: "您的 12 月信用卡账单已出", FromAddr: "bank@example.com"}
	m2 := &Message{Subject: "周末聚餐通知", FromAddr: "friend@example.com"}
	if !MatchRule(list[0], m1) {
		t.Fatal("expected m1 to match rule")
	}
	if MatchRule(list[0], m2) {
		t.Fatal("expected m2 not to match rule")
	}

	if err := st.DeleteRule(u.ID, r.ID); err != nil {
		t.Fatal(err)
	}
	list, _ = st.ListRules(u.ID)
	if len(list) != 0 {
		t.Fatalf("expected 0 rules after delete, got %d", len(list))
	}
}
