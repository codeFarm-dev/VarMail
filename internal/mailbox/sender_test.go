package mailbox

import (
	"reflect"
	"testing"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

func TestSenderUIDsFromEnvelopes(t *testing.T) {
	bufs := []*imapclient.FetchMessageBuffer{
		// 精确命中
		{UID: 10, Envelope: &imap.Envelope{From: []imap.Address{{Mailbox: "foo", Host: "example.com"}}}},
		// 发件人不同
		{UID: 11, Envelope: &imap.Envelope{From: []imap.Address{{Mailbox: "bar", Host: "example.com"}}}},
		// 大小写不同的同一地址
		{UID: 12, Envelope: &imap.Envelope{From: []imap.Address{{Mailbox: "FOO", Host: "EXAMPLE.COM"}}}},
		// 多地址中命中一个
		{UID: 13, Envelope: &imap.Envelope{From: []imap.Address{
			{Mailbox: "other", Host: "example.org"},
			{Mailbox: "foo", Host: "example.com"},
		}}},
		// 仅包含子串，不应误判
		{UID: 14, Envelope: &imap.Envelope{From: []imap.Address{{Mailbox: "foo+tag", Host: "example.com"}}}},
		// 缺少 Envelope 的邮件忽略
		{UID: 15},
		nil,
	}

	got := senderUIDsFromEnvelopes(bufs, " Foo@Example.com ")
	want := []uint32{10, 12, 13}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("senderUIDsFromEnvelopes = %v, want %v", got, want)
	}

	if got := senderUIDsFromEnvelopes(bufs, "   "); len(got) != 0 {
		t.Fatalf("空发件人地址应返回空，实际 %v", got)
	}
}
