package notifiercore

import (
	"bytes"
	"fmt"
	"image/png"
	"strings"
	"testing"
)

func TestBuildAccountMenuEntries(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		got := BuildAccountMenuEntries(nil)
		if len(got) != 1 || !got[0].Info || got[0].Clickable || got[0].Text != "（暂无邮箱账号）" {
			t.Fatalf("unexpected entries: %+v", got)
		}
	})

	t.Run("within limit shows all", func(t *testing.T) {
		accs := []AccountUnread{
			{Email: "a@example.com", Remark: "工作", Unread: 3},
			{Email: "b@example.com", Unread: 0},
		}
		got := BuildAccountMenuEntries(accs)
		if len(got) != 2 {
			t.Fatalf("want 2 entries, got %d", len(got))
		}
		if got[0].Text != "工作：3 封未读" || !got[0].Clickable || got[1].Text != "b@example.com：无未读" || !got[1].Clickable {
			t.Fatalf("unexpected entries: %+v", got)
		}
	})

	t.Run("many accounts none unread", func(t *testing.T) {
		accs := make([]AccountUnread, 100)
		for i := range accs {
			accs[i] = AccountUnread{Email: fmt.Sprintf("u%d@example.com", i)}
		}
		got := BuildAccountMenuEntries(accs)
		if len(got) != 1 || !got[0].Info || got[0].Text != "全部 100 个邮箱均无未读" {
			t.Fatalf("unexpected entries: %+v", got)
		}
	})

	t.Run("many accounts few unread", func(t *testing.T) {
		accs := make([]AccountUnread, 100)
		for i := range accs {
			accs[i] = AccountUnread{Email: fmt.Sprintf("u%d@example.com", i)}
		}
		accs[2].Remark = "主力"
		accs[2].Unread = 5
		accs[50].Unread = 1

		got := BuildAccountMenuEntries(accs)
		if len(got) != 3 {
			t.Fatalf("want 3 entries, got %d: %+v", len(got), got)
		}
		if got[0].Text != "主力：5 封未读" || got[1].Text != "u50@example.com：1 封未读" {
			t.Fatalf("unexpected unread entries: %+v", got[:2])
		}
		if !got[2].Info || got[2].Clickable || got[2].Text != "其余 98 个邮箱无未读" {
			t.Fatalf("unexpected summary entry: %+v", got[2])
		}
	})

	t.Run("many accounts more unread than limit", func(t *testing.T) {
		accs := make([]AccountUnread, 100)
		for i := range accs {
			u := 0
			if i < 12 {
				u = i + 1
			}
			accs[i] = AccountUnread{Email: fmt.Sprintf("u%d@example.com", i), Unread: u}
		}
		got := BuildAccountMenuEntries(accs)
		if len(got) != MaxMenuAccounts+1 {
			t.Fatalf("want %d entries, got %d", MaxMenuAccounts+1, len(got))
		}
		last := got[len(got)-1]
		if last.Info || !last.Clickable || last.Text != "另有 4 个未读，共 100 个邮箱…" {
			t.Fatalf("unexpected overflow summary: %+v", last)
		}
	})
}

func TestFormatHelpers(t *testing.T) {
	if got := FormatToolTip("1.0.0.3", "已连接", 0); got != "万脉邮件提醒 1.0.0.3 · 已连接" {
		t.Fatalf("unexpected tooltip: %q", got)
	}
	if got := FormatToolTip("1.0.0.3", "已连接", 5); got != "万脉邮件提醒 1.0.0.3 · 已连接 · 5 封未读" {
		t.Fatalf("unexpected tooltip with unread: %q", got)
	}

	title, body := FormatNotification(MailMessage{
		AccountEmail: "me@example.com",
		From:         "Alice",
		FromAddr:     "alice@example.com",
		Subject:      "",
	})
	if title != "新邮件 → me@example.com：Alice" || body != "（无主题）" {
		t.Fatalf("unexpected notification: title=%q body=%q", title, body)
	}
}

func TestReadEvents(t *testing.T) {
	raw := strings.Join([]string{
		": heartbeat",
		"event: hello",
		"data: {}",
		"",
		"id: 42",
		"event: mail",
		`data: {"accountEmail":"a@example.com","from":"Bob","subject":"Hi"}`,
		"",
	}, "\n")

	var gotID int64
	var gotMail []MailMessage
	ok := readEvents(strings.NewReader(raw), func(m MailMessage) {
		gotMail = append(gotMail, m)
	}, func(id int64) {
		gotID = id
	})
	if !ok {
		t.Fatal("expected heloed=true")
	}
	if gotID != 42 {
		t.Fatalf("want id=42, got %d", gotID)
	}
	if len(gotMail) != 1 || gotMail[0].Subject != "Hi" || gotMail[0].From != "Bob" {
		t.Fatalf("unexpected mails: %+v", gotMail)
	}
}

func TestRenderTrayIconPNG(t *testing.T) {
	for _, unread := range []bool{false, true} {
		data, err := RenderTrayIconPNG(32, unread)
		if err != nil {
			t.Fatalf("RenderTrayIconPNG(unread=%v) error: %v", unread, err)
		}
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("decode png error: %v", err)
		}
		if b := img.Bounds(); b.Dx() != 32 || b.Dy() != 32 {
			t.Fatalf("unexpected png size: %v", b)
		}
	}
}
