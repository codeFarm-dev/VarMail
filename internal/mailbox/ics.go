package mailbox

import (
	"bufio"
	"bytes"
	"strings"
	"time"

	"varmail/internal/store"
)

// ParseICS 从 .ics / text/calendar 内容中提取首个 VEVENT 的会议信息。
func ParseICS(data []byte) *store.ICSInvite {
	if len(data) == 0 {
		return nil
	}
	// 展开 RFC 5545 折行（CRLF/LF 后紧跟空格或制表符）
	raw := strings.ReplaceAll(string(data), "\r\n", "\n")
	raw = strings.ReplaceAll(raw, "\r", "\n")
	var unfolded []string
	sc := bufio.NewScanner(bytes.NewBufferString(raw))
	sc.Buffer(make([]byte, 0, 64*1024), 512*1024)
	for sc.Scan() {
		line := sc.Text()
		if len(line) > 0 && (line[0] == ' ' || line[0] == '\t') && len(unfolded) > 0 {
			unfolded[len(unfolded)-1] += line[1:]
		} else {
			unfolded = append(unfolded, line)
		}
	}

	inv := &store.ICSInvite{}
	inEvent := false
	foundEvent := false
	for _, line := range unfolded {
		u := strings.ToUpper(strings.TrimSpace(line))
		if u == "BEGIN:VEVENT" {
			inEvent = true
			foundEvent = true
			continue
		}
		if u == "END:VEVENT" {
			break
		}
		idx := strings.IndexByte(line, ':')
		if idx <= 0 {
			continue
		}
		keyPart := line[:idx]
		val := strings.TrimSpace(line[idx+1:])
		keyName := strings.ToUpper(strings.SplitN(keyPart, ";", 2)[0])

		if !inEvent {
			if keyName == "METHOD" {
				inv.Method = val
			}
			continue
		}
		switch keyName {
		case "SUMMARY":
			inv.Summary = unescapeICS(val)
		case "DTSTART":
			inv.Start = formatICSTime(val)
		case "DTEND":
			inv.End = formatICSTime(val)
		case "LOCATION":
			inv.Location = unescapeICS(val)
		case "DESCRIPTION":
			desc := unescapeICS(val)
			if len([]rune(desc)) > 300 {
				desc = string([]rune(desc)[:300]) + "…"
			}
			inv.Description = desc
		case "ORGANIZER":
			inv.Organizer = parseICSOrganizer(keyPart, val)
		}
	}
	if !foundEvent || (inv.Summary == "" && inv.Start == "") {
		return nil
	}
	return inv
}

func unescapeICS(s string) string {
	s = strings.ReplaceAll(s, `\n`, "\n")
	s = strings.ReplaceAll(s, `\N`, "\n")
	s = strings.ReplaceAll(s, `\,`, ",")
	s = strings.ReplaceAll(s, `\;`, ";")
	s = strings.ReplaceAll(s, `\\`, `\`)
	return strings.TrimSpace(s)
}

func parseICSOrganizer(keyPart, val string) string {
	email := strings.TrimPrefix(strings.TrimPrefix(val, "mailto:"), "MAILTO:")
	for _, p := range strings.Split(keyPart, ";")[1:] {
		if strings.HasPrefix(strings.ToUpper(p), "CN=") {
			cn := strings.Trim(p[3:], `"`)
			if cn != "" {
				if email != "" {
					return cn + " <" + email + ">"
				}
				return cn
			}
		}
	}
	return email
}

func formatICSTime(v string) string {
	v = strings.TrimSpace(v)
	layouts := []struct {
		in  string
		out string
	}{
		{"20060102T150405Z", "2006-01-02 15:04"},
		{"20060102T150405", "2006-01-02 15:04"},
		{"20060102", "2006-01-02"},
	}
	for _, l := range layouts {
		if t, err := time.Parse(l.in, v); err == nil {
			if strings.HasSuffix(v, "Z") {
				t = t.Local()
			}
			return t.Format(l.out)
		}
	}
	return v
}
