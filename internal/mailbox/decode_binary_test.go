package mailbox

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"mime/quotedprintable"
	"testing"
)

// TestDecodePartDataBinary 验证解码对所有二进制格式字节级无损：
// 随机二进制（模拟 xlsx/png/exe 等）经 76 字符 CRLF 折行的 base64 编码后，
// 解码结果必须与原字节完全一致。
func TestDecodePartDataBinary(t *testing.T) {
	mimeHdr := []byte("Content-Type: application/octet-stream\r\nContent-Transfer-Encoding: base64\r\n\r\n")

	for _, size := range []int{0, 1, 100, 1024, 65536, 1 << 20} {
		raw := make([]byte, size)
		if _, err := rand.Read(raw); err != nil {
			t.Fatal(err)
		}
		// 模拟真实 MIME：base64 后按 76 字符 + CRLF 折行
		b64 := base64.StdEncoding.EncodeToString(raw)
		var folded bytes.Buffer
		for i := 0; i < len(b64); i += 76 {
			end := i + 76
			if end > len(b64) {
				end = len(b64)
			}
			folded.WriteString(b64[i:end])
			folded.WriteString("\r\n")
		}
		got, err := decodePartData(folded.Bytes(), mimeHdr)
		if err != nil {
			t.Fatalf("size=%d 解码失败: %v", size, err)
		}
		if !bytes.Equal(got, raw) {
			t.Fatalf("size=%d 解码后字节不一致", size)
		}
	}

	// quoted-printable 用于文本类附件（CSV/TXT/HTML），验证含中文文本无损。
	// （QP 规范不用于任意二进制——裸 CR/LF 字节无法表示，二进制一律走 base64）
	raw := []byte("主机状态,主机IP,备注\r\n在线,107.200.200.43,漏洞检测报告 2026-10-14\r\n" +
		"English plain text with = signs and \"quotes\" 100% 正常\r\n")
	var qpBuf bytes.Buffer
	w := quotedprintable.NewWriter(&qpBuf)
	_, _ = w.Write(raw)
	_ = w.Close()
	got, err := decodePartData(qpBuf.Bytes(),
		[]byte("Content-Transfer-Encoding: quoted-printable\r\n\r\n"))
	if err != nil {
		t.Fatal("qp 解码失败:", err)
	}
	if !bytes.Equal(got, raw) {
		t.Fatal("quoted-printable 解码后字节不一致")
	}
}
