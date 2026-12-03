package mailbox

import (
	"strings"
	"testing"
)

func TestWrapHTML(t *testing.T) {
	t.Run("片段正文补充与编辑区一致的基础样式", func(t *testing.T) {
		got := wrapHTML(`<p style="margin:0">你好</p>`)
		for _, want := range []string{
			"<!DOCTYPE html>",
			"font-size:14.5px;",
			"line-height:1.75;",
			"color:#1f2a36;",
			"p{margin:0;}",
			`<p style="margin:0">你好</p>`,
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("wrapHTML 缺少 %q，输出：\n%s", want, got)
			}
		}
	})

	t.Run("回复引用中含完整html片段时仍包裹发信外层", func(t *testing.T) {
		body := `<p style="margin:0">收到</p><blockquote><html><body>原文</body></html></blockquote>`
		got := wrapHTML(body)
		if !strings.HasPrefix(got, "<!DOCTYPE html>") {
			t.Fatalf("引用邮件内含 <html> 时外层也应被 wrapHTML 包裹，实际：\n%s", got)
		}
	})

	t.Run("本身已是完整html文档则原样返回", func(t *testing.T) {
		doc := `<!DOCTYPE html><html><head></head><body>hi</body></html>`
		if got := wrapHTML(doc); got != doc {
			t.Fatalf("完整 HTML 文档不应被二次包裹")
		}
	})
}
