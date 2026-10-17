package push

import (
	"strings"
	"testing"

	"varmail/internal/store"
)

func TestServerChanEndpoint(t *testing.T) {
	cases := []struct {
		key    string
		wantOK bool
		want   string
	}{
		{"SCT123456abcdef", true, "https://sctapi.ftqq.com/SCT123456abcdef.send"},
		{"sctp123456tKd8xx", true, "https://123456.push.ft07.com/send/sctp123456tKd8xx.send"},
		{"SCUoldkey", false, ""},
		{"sctpNoDigits", false, ""},
	}
	for _, c := range cases {
		var got string
		ok := serverChanEndpoint(c.key, &got)
		if ok != c.wantOK {
			t.Errorf("key %q: ok=%v want %v", c.key, ok, c.wantOK)
		}
		if ok && got != c.want {
			t.Errorf("key %q: endpoint=%q want %q", c.key, got, c.want)
		}
	}
}

func TestSplitUIDs(t *testing.T) {
	got := splitUIDs("UID_a, UID_b；UID_c\nUID_d garbage UID_e")
	want := []string{"UID_a", "UID_b", "UID_c", "UID_d", "UID_e"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestValidate(t *testing.T) {
	if err := Validate(Config{Channel: store.PushChannelPushPlus, Token: "abcdefgh123456"}); err != nil {
		t.Errorf("pushplus: %v", err)
	}
	if err := Validate(Config{Channel: store.PushChannelServerChan, Token: "SCTabc"}); err != nil {
		t.Errorf("serverchan: %v", err)
	}
	if err := Validate(Config{Channel: store.PushChannelWxPusher, Token: "AT_x", Target: "UID_x"}); err != nil {
		t.Errorf("wxpusher: %v", err)
	}
	if err := Validate(Config{Channel: store.PushChannelWxPusher, Token: "AT_x", Target: "none"}); err == nil {
		t.Error("wxpusher 缺少 UID 应校验失败")
	}
}

func TestBuildMessages(t *testing.T) {
	mails := []Mail{
		{AccountEmail: "me@a.com", From: "张三", Subject: "<会议通知>"},
	}
	title, htmlBody, mdBody := buildMessages(mails, true)
	if title != "新邮件｜张三" {
		t.Errorf("title=%q", title)
	}
	if !strings.Contains(htmlBody, "me@a.com") || !strings.Contains(htmlBody, "&lt;会议通知&gt;") {
		t.Errorf("html body 未包含账号或未转义：%s", htmlBody)
	}
	if !strings.Contains(mdBody, "**张三**") || !strings.Contains(mdBody, "<会议通知>") {
		t.Errorf("markdown body 异常：%s", mdBody)
	}

	// 隐私模式：正文不得出现发件人与主题
	_, htmlPrivate, mdPrivate := buildMessages(mails, false)
	if strings.Contains(htmlPrivate, "张三") || strings.Contains(mdPrivate, "会议") {
		t.Errorf("隐私模式泄露了邮件内容：%s / %s", htmlPrivate, mdPrivate)
	}

	// 聚合：多封只出一个标题，超过上限折叠
	var many []Mail
	for i := 0; i < maxDetailMails+3; i++ {
		many = append(many, Mail{From: "p", Subject: "s"})
	}
	title, htmlBody, _ = buildMessages(many, true)
	if !strings.Contains(title, "13 封") || !strings.Contains(htmlBody, "其余 3 封") {
		t.Errorf("聚合标题/折叠异常：%s / %s", title, htmlBody)
	}
}
