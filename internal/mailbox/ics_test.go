package mailbox

import "testing"

func TestEncodeDecodeUTF7(t *testing.T) {
	cases := []string{
		"INBOX",
		"工作/项目A",
		"重要 & 紧急",
		"收件箱归档2026",
	}
	for _, c := range cases {
		enc := EncodeUTF7(c)
		dec := DisplayName(enc)
		if dec != c {
			t.Fatalf("roundtrip mismatch: input=%q encoded=%q decoded=%q", c, enc, dec)
		}
	}
}

func TestParseICS(t *testing.T) {
	ics := "BEGIN:VCALENDAR\r\n" +
		"METHOD:REQUEST\r\n" +
		"BEGIN:VEVENT\r\n" +
		"SUMMARY:产品评审会\r\n" +
		"DTSTART:20261229T093000\r\n" +
		"DTEND:20261229T103000\r\n" +
		"LOCATION:3号会议室\r\n" +
		"ORGANIZER;CN=\"张三\":mailto:zhangsan@example.com\r\n" +
		"DESCRIPTION:讨论新版本\\n发布计划\r\n" +
		"END:VEVENT\r\n" +
		"END:VCALENDAR\r\n"
	inv := ParseICS([]byte(ics))
	if inv == nil {
		t.Fatal("expected non-nil invite")
	}
	if inv.Summary != "产品评审会" {
		t.Fatalf("unexpected summary: %q", inv.Summary)
	}
	if inv.Start != "2026-12-29 09:30" || inv.End != "2026-12-29 10:30" {
		t.Fatalf("unexpected time: %q - %q", inv.Start, inv.End)
	}
	if inv.Location != "3号会议室" {
		t.Fatalf("unexpected location: %q", inv.Location)
	}
	if inv.Organizer != "张三 <zhangsan@example.com>" {
		t.Fatalf("unexpected organizer: %q", inv.Organizer)
	}
}
