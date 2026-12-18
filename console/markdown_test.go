package console

import (
	"strings"
	"testing"
)

func TestMessageMarkdown(t *testing.T) {
	const dest = "https://example.org/docs?a=1&b=2#setup"
	const anchor = `<a rel="noreferrer" href="https://example.org/docs?a=1&amp;b=2#setup">https://example.org/docs?a=1&amp;b=2#setup</a>`
	for _, tc := range []struct{ input, want string }{
		{"• 11:30~12:30 점심\n• 12:30~14:30 미팅", "• 11:30~12:30 점심<br>\n• 12:30~14:30 미팅"},
		{"~text~ and ~~text~~", "~text~ and <del>text</del>"},
		{"See " + dest + ".", "See " + anchor + "."},
		{"[**guide**](" + dest + ")", "<strong>guide</strong> (" + anchor + ")"},
		{"[" + dest + "](" + dest + ")", "<p>" + anchor + "</p>"},
		{"![](" + dest + ")", "<p>" + anchor + "</p>"},
		{"- `" + dest + "`", "<li><code>https://example.org/docs?a=1&amp;b=2#setup</code></li>"},
		{"[go](javascript:alert(1))", "<p>go (javascript:alert(1))</p>"},
		{"<div>\n  Details\n</div>", "<pre>&lt;div&gt;\n  Details\n&lt;/div&gt;</pre>"},
		{"See <b>details</b>.", "<p>See &lt;b&gt;details&lt;/b&gt;.</p>"},
		{"<script>alert(1)</script>", "&lt;script&gt;alert(1)&lt;/script&gt;"},
	} {
		got, err := renderMarkdown(tc.input)
		if err != nil || !strings.Contains(string(got), tc.want) {
			t.Errorf("renderMarkdown(%q) = %q, %v; want %q", tc.input, got, err, tc.want)
		}
	}
}
