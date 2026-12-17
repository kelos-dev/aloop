package personal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	_ "github.com/emersion/go-message/charset"
	"github.com/emersion/go-message/mail"
	"github.com/kelos-dev/aloop"
	"golang.org/x/net/html"
)

type Maildir struct {
	root  string
	known map[string]bool
}

func OpenMaildir(root string) (*Maildir, error) {
	for _, dir := range []string{"new", "cur"} {
		st, err := os.Stat(filepath.Join(root, dir))
		if err != nil || !st.IsDir() {
			return nil, fmt.Errorf("expected a Maildir at %q", root)
		}
	}
	return &Maildir{root, map[string]bool{}}, nil
}

func snippet(s string, n int) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > n {
		r = r[:n]
	}
	return string(r)
}

type mailMessage struct {
	id, from, to, cc, subject, body, date string
	nextOffset                            int
}

func (m mailMessage) text() string {
	header := fmt.Sprintf("From: %s\nSubject: %s", m.from, m.subject)
	if m.to != "" {
		header += "\nTo: " + m.to
	}
	if m.cc != "" {
		header += "\nCc: " + m.cc
	}
	if m.date != "" {
		header += "\nDate: " + m.date
	}
	return header + "\n\n" + m.body
}

func readMail(path string) (mailMessage, error) {
	f, err := os.Open(path)
	if err != nil {
		return mailMessage{}, err
	}
	defer f.Close()
	return parseMail(f, 0)
}

const mailBodyLimit = 16 * 1024

func parseMail(r io.Reader, offset int) (mailMessage, error) {
	var message mailMessage
	m, err := mail.CreateReader(r)
	if err != nil {
		return mailMessage{}, err
	}
	defer m.Close()
	message.id, _ = m.Header.MessageID()
	message.subject, _ = m.Header.Subject()
	message.from, _ = m.Header.Text("From")
	message.to, _ = m.Header.Text("To")
	message.cc, _ = m.Header.Text("Cc")
	if date, err := m.Header.Date(); err == nil && !date.IsZero() {
		message.date = date.Format(time.RFC3339)
	}
	for {
		part, err := m.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return mailMessage{}, err
		}
		h, ok := part.Header.(*mail.InlineHeader)
		if !ok {
			continue
		}
		typ, _, _ := h.ContentType()
		if typ != "text/plain" && typ != "text/html" {
			continue
		}
		limit := offset + mailBodyLimit + 1
		var body string
		if typ == "text/html" {
			body, err = htmlMailText(part.Body, limit)
		} else {
			var data []byte
			data, err = io.ReadAll(io.LimitReader(part.Body, int64(limit)))
			body = string(data)
		}
		if err != nil {
			return mailMessage{}, err
		}
		if strings.TrimSpace(body) == "" {
			continue
		}
		message.body = body
		if typ == "text/plain" {
			break
		}
	}
	body := message.body[min(offset, len(message.body)):]
	if len(body) > mailBodyLimit {
		end := mailBodyLimit
		for end > 0 && !utf8.RuneStart(body[end]) {
			end--
		}
		body = body[:end]
		message.nextOffset = offset + end
	}
	message.body = strings.ToValidUTF8(body, string(utf8.RuneError))
	return message, nil
}

// HTML mail often has more than a page of styles before the first visible text.
func htmlMailText(r io.Reader, limit int) (string, error) {
	z := html.NewTokenizer(r)
	var text strings.Builder
	var link string
	var skipText bool
	for text.Len() < limit {
		switch z.Next() {
		case html.ErrorToken:
			if err := z.Err(); err != io.EOF {
				return "", err
			}
			return text.String(), nil
		case html.TextToken:
			if !skipText {
				text.Write(z.Text())
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			tag := z.Token()
			switch tag.Data {
			case "script", "style", "title":
				skipText = true
			case "br", "p", "div", "tr", "li", "h1", "h2", "h3", "h4", "h5", "h6":
				text.WriteByte('\n')
			case "td", "th":
				text.WriteByte(' ')
			case "a", "img":
				for _, attr := range tag.Attr {
					if tag.Data == "a" && attr.Key == "href" {
						link = attr.Val
					}
					if tag.Data == "img" && attr.Key == "alt" {
						text.WriteString(attr.Val)
					}
				}
			}
		case html.EndTagToken:
			skipText = false
			name, _ := z.TagName()
			if string(name) == "a" && link != "" {
				text.WriteString(" (" + link + ")")
				link = ""
			}
		}
	}
	return text.String(), nil
}

// Collect reads stable Maildir filenames. The same key survives a new-to-cur move.
func (m *Maildir) Collect(ctx context.Context, inbox aloop.SignalSink) ([]aloop.Entry, error) {
	var out []aloop.Entry
	var errs []error
	for _, dir := range []string{"new", "cur"} {
		files, err := os.ReadDir(filepath.Join(m.root, dir))
		if err != nil {
			return out, err
		}
		for _, f := range files {
			if err := ctx.Err(); err != nil {
				return out, err
			}
			if !f.Type().IsRegular() || strings.HasPrefix(f.Name(), ".") {
				continue
			}
			key, _, _ := strings.Cut(f.Name(), ":2,")
			if m.known[key] {
				continue
			}
			msg, err := readMail(filepath.Join(m.root, dir, f.Name()))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("read mail %q: %w", key, err))
				continue
			}
			eventID := "maildir:" + key
			if msg.id != "" {
				eventID = "email:" + msg.id
			}
			seen, err := inbox.Received(eventID)
			if err != nil {
				return out, err
			}
			if seen {
				m.known[key] = true
				continue
			}
			summary := fmt.Sprintf("From %s. Subject %s. %s", snippet(msg.from, 100), snippet(msg.subject, 160), snippet(msg.body, 200))
			if msg.date != "" {
				summary = "Date " + msg.date + ". " + summary
			}
			out = append(out, aloop.Entry{ID: eventID, Source: "email", Ref: key, Summary: summary})
		}
	}
	return out, errors.Join(errs...)
}

func (m *Maildir) Read(ctx context.Context, c aloop.Call) (string, error) {
	if c.Entry.Source != "email" {
		return "", aloop.ToolError("read_email requires an email entry")
	}
	matchID := c.Entry.Ref == "" && strings.HasPrefix(c.Entry.ID, "email:")
	for _, dir := range []string{"new", "cur"} {
		files, err := os.ReadDir(filepath.Join(m.root, dir))
		if err != nil {
			return "", err
		}
		for _, f := range files {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			key, _, _ := strings.Cut(f.Name(), ":2,")
			if (key == c.Entry.Ref || matchID) && f.Type().IsRegular() {
				msg, err := readMail(filepath.Join(m.root, dir, f.Name()))
				if err != nil {
					if matchID || errors.Is(err, os.ErrNotExist) {
						continue
					}
					return "", err
				}
				if strings.HasPrefix(c.Entry.ID, "email:") && c.Entry.ID != "email:"+msg.id {
					continue
				}
				if msg.nextOffset != 0 {
					return msg.text() + "\n[Message truncated]", nil
				}
				return msg.text(), nil
			}
		}
	}
	return "", aloop.ToolError("referenced email is no longer available")
}
