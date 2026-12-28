package mailbox

import (
	"encoding/base64"
	"strings"
	"unicode/utf16"
)

// DisplayName 返回文件夹的 UTF-8 显示名（解码 IMAP 修改版 UTF-7）。
func DisplayName(raw string) string { return decodeUTF7(raw) }

// EncodeUTF7 将 UTF-8 文件夹名编码为 IMAP 修改版 UTF-7（RFC 3501）。
func EncodeUTF7(s string) string {
	var b strings.Builder
	var nonASCII []rune
	flush := func() {
		if len(nonASCII) == 0 {
			return
		}
		u16 := utf16.Encode(nonASCII)
		raw := make([]byte, len(u16)*2)
		for i, v := range u16 {
			raw[2*i] = byte(v >> 8)
			raw[2*i+1] = byte(v)
		}
		enc := base64.RawStdEncoding.EncodeToString(raw)
		enc = strings.ReplaceAll(enc, "/", ",")
		b.WriteByte('&')
		b.WriteString(enc)
		b.WriteByte('-')
		nonASCII = nonASCII[:0]
	}
	for _, r := range s {
		if r >= 0x20 && r <= 0x7e {
			flush()
			if r == '&' {
				b.WriteString("&-")
			} else {
				b.WriteRune(r)
			}
		} else {
			nonASCII = append(nonASCII, r)
		}
	}
	flush()
	return b.String()
}

// decodeUTF7 解码 IMAP 修改版 UTF-7 文件夹名（RFC 3501）。
// 非 ASCII 文件夹（如中文"已发送"）在 IMAP 协议中以 &...- 形式传输。
func decodeUTF7(s string) string {
	if !strings.Contains(s, "&") {
		return s
	}

	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] != '&' {
			b.WriteByte(s[i])
			i++
			continue
		}

		end := strings.IndexByte(s[i:], '-')
		if end < 0 {
			// 非法序列，原样输出
			b.WriteString(s[i:])
			break
		}

		encoded := s[i+1 : i+end]
		if encoded == "" {
			b.WriteByte('&') // "&-" 表示字面量 &
		} else {
			b.WriteString(utf7SegmentToString(encoded))
		}
		i += end + 1
	}
	return b.String()
}

func utf7SegmentToString(encoded string) string {
	// 修改版 Base64：用 ',' 代替标准 Base64 的 '/'
	std := strings.ReplaceAll(encoded, ",", "/")
	data, err := base64.RawStdEncoding.DecodeString(std)
	if err != nil || len(data)%2 != 0 {
		return encoded
	}

	u16 := make([]uint16, len(data)/2)
	for i := range u16 {
		u16[i] = uint16(data[2*i])<<8 | uint16(data[2*i+1])
	}
	return string(utf16.Decode(u16))
}
