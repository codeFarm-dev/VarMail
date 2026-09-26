// Package contacts 通过 CardDAV 协议从邮箱服务器同步联系人。
package contacts

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/emersion/go-vcard"
	"github.com/emersion/go-webdav"
	"github.com/emersion/go-webdav/carddav"

	"varmail/internal/preset"
	"varmail/internal/store"
)

// Fetch 拉取邮箱服务器上的全部联系人。服务商配置了多个 CardDAV 主机时，
// 按顺序尝试，第一个成功即返回。
func Fetch(a *store.Account, password string) ([]store.Contact, error) {
	p := preset.Detect(a.Email)
	if len(p.CardDAVHosts) == 0 {
		return nil, fmt.Errorf("该邮箱服务商不支持 CardDAV 通讯录同步")
	}

	username := a.Username
	if username == "" {
		username = a.Email
	}
	httpClient := &http.Client{Timeout: 30 * time.Second}
	authed := webdav.HTTPClientWithBasicAuth(httpClient, username, password)

	var lastErr error
	for _, endpoint := range p.CardDAVHosts {
		items, err := fetchOne(authed, endpoint)
		if err == nil {
			return items, nil
		}
		lastErr = err
	}
	return nil, fmt.Errorf("%w（%s）", lastErr, strings.Join(p.CardDAVHosts, " / "))
}

func fetchOne(c webdav.HTTPClient, endpoint string) ([]store.Contact, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	client, err := carddav.NewClient(c, endpoint)
	if err != nil {
		return nil, err
	}

	// 找到地址簿主页与全部地址簿
	home, err := client.FindAddressBookHomeSet(ctx, "")
	if err != nil {
		return nil, err
	}
	books, err := client.FindAddressBooks(ctx, home)
	if err != nil {
		return nil, err
	}

	items := make([]store.Contact, 0)
	seenMails := map[string]bool{}

	for _, b := range books {
		objs, err := client.QueryAddressBook(ctx, b.Path, &carddav.AddressBookQuery{
			DataRequest: carddav.AddressDataRequest{AllProp: true},
		})
		if err != nil {
			// 单个地址簿失败不阻塞其余地址簿
			continue
		}
		for _, o := range objs {
			for _, item := range contactsFromCard(o) {
				key := strings.ToLower(item.Email)
				if seenMails[key] {
					continue
				}
				seenMails[key] = true
				items = append(items, item)
			}
		}
	}
	return items, nil
}

// contactsFromCard 从一张 vCard 提取联系人；一张卡可能有多个邮箱，
// 每个邮箱生成一条（共享姓名等信息，UID 加序号区分）。
func contactsFromCard(o carddav.AddressObject) []store.Contact {
	card := o.Card

	name := strings.TrimSpace(card.PreferredValue(vcard.FieldFormattedName))
	if name == "" {
		if n := card.Name(); n != nil {
			name = strings.TrimSpace(n.GivenName + " " + n.FamilyName)
		}
	}
	phone := card.PreferredValue(vcard.FieldTelephone)
	company := card.PreferredValue(vcard.FieldOrganization)
	note := card.PreferredValue(vcard.FieldNote)

	emails := card.Values(vcard.FieldEmail)
	out := make([]store.Contact, 0, len(emails))
	for i, raw := range emails {
		email := strings.ToLower(strings.TrimSpace(raw))
		if !strings.Contains(email, "@") {
			continue
		}
		uid := o.Path
		if len(emails) > 1 {
			uid = fmt.Sprintf("%s#%d", o.Path, i)
		}
		out = append(out, store.Contact{
			UID: uid, Name: name, Email: email,
			Phone: phone, Company: company, Note: note,
		})
	}
	return out
}
