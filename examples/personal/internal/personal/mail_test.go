package personal

import (
	"strings"
	"testing"
)

func TestMailBodyAlternatives(t *testing.T) {
	const headers = "From: =?UTF-8?B?7ISc7Jq4?= <team@example.org>\r\nTo: me@example.org\r\nCc: cc@example.org\r\nContent-Type: multipart/alternative; boundary=parts\r\n\r\n"
	html := "<html><head><style>" + strings.Repeat(".hidden { display:none }", 1000) + "</style></head><body><script>ignore()</script><p>Check &amp; confirm<br><a href=\"https://example.org/?a=1&amp;b=2\">Agenda</a></p></body></html>"
	for _, tc := range []struct{ plain, want string }{
		{"Plain version", "Plain version"},
		{"  ", "Check & confirm\nAgenda (https://example.org/?a=1&b=2)"},
	} {
		raw := headers + "--parts\r\nContent-Type: text/plain\r\n\r\n" + tc.plain + "\r\n--parts\r\nContent-Type: text/html\r\n\r\n" + html + "\r\n--parts--\r\n"
		msg, err := parseMail(strings.NewReader(raw), 0)
		if err != nil || strings.TrimSpace(msg.body) != tc.want || msg.nextOffset != 0 {
			t.Fatalf("body: %.100q, %v", msg.body, err)
		}
		for _, header := range []string{"From: 서울 <team@example.org>", "To: me@example.org", "Cc: cc@example.org"} {
			if !strings.Contains(msg.text(), header) {
				t.Fatalf("missing %s in %s", header, msg.text())
			}
		}
	}
}
