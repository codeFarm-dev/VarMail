//go:build windows

package main

import (
	"fmt"
	"testing"
)

func TestBuildAccountMenuItems(t *testing.T) {
	noop := func() {}

	t.Run("empty", func(t *testing.T) {
		got := buildAccountMenuItems(nil, noop)
		if len(got) != 1 || !got[0].info || got[0].text != "（暂无邮箱账号）" {
			t.Fatalf("unexpected items: %+v", got)
		}
	})

	t.Run("within limit shows all", func(t *testing.T) {
		accs := []accountUnread{
			{Email: "a@example.com", Remark: "工作", Unread: 3},
			{Email: "b@example.com", Unread: 0},
		}
		got := buildAccountMenuItems(accs, noop)
		if len(got) != 2 {
			t.Fatalf("want 2 items, got %d", len(got))
		}
		if got[0].text != "工作：3 封未读" || got[1].text != "b@example.com：无未读" {
			t.Fatalf("unexpected texts: %q, %q", got[0].text, got[1].text)
		}
	})

	t.Run("many accounts none unread", func(t *testing.T) {
		accs := make([]accountUnread, 100)
		for i := range accs {
			accs[i] = accountUnread{Email: fmt.Sprintf("u%d@example.com", i)}
		}
		got := buildAccountMenuItems(accs, noop)
		if len(got) != 1 || !got[0].info || got[0].text != "全部 100 个邮箱均无未读" {
			t.Fatalf("unexpected items: %+v", got)
		}
	})

	t.Run("many accounts few unread", func(t *testing.T) {
		accs := make([]accountUnread, 100)
		for i := range accs {
			accs[i] = accountUnread{Email: fmt.Sprintf("u%d@example.com", i)}
		}
		accs[2].Remark = "主力"
		accs[2].Unread = 5
		accs[50].Unread = 1

		got := buildAccountMenuItems(accs, noop)
		if len(got) != 3 {
			t.Fatalf("want 3 items (2 unread + 1 summary), got %d: %+v", len(got), got)
		}
		if got[0].text != "主力：5 封未读" || got[1].text != "u50@example.com：1 封未读" {
			t.Fatalf("unexpected unread items: %+v", got[:2])
		}
		if !got[2].info || got[2].text != "其余 98 个邮箱无未读" {
			t.Fatalf("unexpected summary item: %+v", got[2])
		}
	})

	t.Run("many accounts more unread than limit", func(t *testing.T) {
		accs := make([]accountUnread, 100)
		for i := range accs {
			u := 0
			if i < 12 {
				u = i + 1
			}
			accs[i] = accountUnread{Email: fmt.Sprintf("u%d@example.com", i), Unread: u}
		}
		got := buildAccountMenuItems(accs, noop)
		if len(got) != maxMenuAccounts+1 {
			t.Fatalf("want %d items, got %d", maxMenuAccounts+1, len(got))
		}
		last := got[len(got)-1]
		if last.info || last.fn == nil || last.text != "另有 4 个未读，共 100 个邮箱…" {
			t.Fatalf("unexpected overflow summary: %+v", last)
		}
	})
}
