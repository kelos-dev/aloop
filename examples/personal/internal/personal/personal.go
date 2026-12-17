package personal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/kelos-dev/aloop"
)

type Notifications struct {
	dir    string
	output io.Writer
}

var notificationName = regexp.MustCompile(`^[0-9a-f]{64}\.txt$`)

// Recent reads the newest published notifications from the durable outbox.
func (n *Notifications) Recent(limit int) ([]aloop.Notification, error) {
	entries, err := os.ReadDir(n.dir)
	if err != nil {
		return nil, err
	}
	var files []os.FileInfo
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !notificationName.MatchString(entry.Name()) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return nil, err
		}
		files = append(files, info)
	}
	sort.SliceStable(files, func(i, j int) bool { return files[i].ModTime().After(files[j].ModTime()) })
	var messages []aloop.Notification
	for _, file := range files[:min(len(files), max(limit, 0))] {
		data, err := os.ReadFile(filepath.Join(n.dir, file.Name()))
		if err != nil {
			return nil, err
		}
		messages = append(messages, aloop.Notification{Key: strings.TrimSuffix(file.Name(), ".txt"), Sent: file.ModTime(), Message: strings.TrimSuffix(string(data), "\n")})
	}
	return messages, nil
}

// ImportChat adds published notifications to the conversation on first startup.
func (n *Notifications) ImportChat(inbox *aloop.Inbox) error {
	const cursor = "dashboard:notification-import"
	done, err := inbox.Cursor(cursor)
	if err != nil || done != "" {
		return err
	}
	notes, err := n.Recent(math.MaxInt)
	if err != nil {
		return err
	}
	for j := len(notes) - 1; j >= 0; j-- {
		m := notes[j]
		if err := inbox.ImportNotification(m.Key, m.Message, m.Sent); err != nil {
			return err
		}
	}
	return inbox.AppendWithCursor(cursor, "complete")
}

func OpenNotifications(dir string, output io.Writer) (*Notifications, error) {
	if dir == "" || output == nil {
		return nil, errors.New("notification directory and output are required")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	return &Notifications{dir, output}, nil
}

func (n *Notifications) Send(ctx context.Context, c aloop.Call) (string, error) {
	// Publish a complete file once; retries reuse the existing notification.
	name := c.Key + ".txt"
	f, err := os.CreateTemp(n.dir, ".pending-")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(c.Args["message"] + "\n")
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	if err = os.Link(f.Name(), filepath.Join(n.dir, name)); err != nil {
		if errors.Is(err, os.ErrExist) {
			return name, nil
		}
		return "", err
	}
	if _, err := fmt.Fprintln(n.output, c.Args["message"]); err != nil {
		return "", err
	}
	return name, nil
}

type MailSources struct {
	Maildir *Maildir
	Google  *GoogleConnection
}

func (m MailSources) read(ctx context.Context, c aloop.Call) (string, error) {
	if c.Entry.Source != "email" {
		return "", aloop.ToolError("read_email requires an email entry")
	}
	if strings.HasPrefix(c.Entry.ID, "gmail:") {
		if account := m.Google.Current(); account != nil {
			if c.Entry.ID != "gmail:"+account.email+":"+c.Entry.Ref {
				return "", aloop.ToolError("this message belongs to a different Gmail account")
			}
			return account.readGmail(ctx, c.Entry.Ref, 0)
		}
	} else if m.Maildir != nil {
		return m.Maildir.Read(ctx, c)
	}
	return "", aloop.ToolError("the mail source for this message is disconnected")
}

func (m MailSources) readDoc(ctx context.Context, c aloop.Call) (string, error) {
	account := m.Google.Current()
	if account == nil || !account.drive {
		return "", aloop.ToolError("Google Drive access has not been granted")
	}
	return account.readDoc(ctx, c)
}

func Tools(m MailSources, t *Tasks, n *Notifications) []aloop.Tool {
	tools := []aloop.Tool{
		aloop.ToolSpec{Name: "notify", Description: "Send the user a text notification", Parameters: []string{"message"}, Effect: true}.Bind(n.Send),
	}
	if m.Maildir != nil || m.Google != nil {
		tools = append(tools, aloop.ChatRead(aloop.ToolSpec{Name: "read_email", Description: "Read the referenced email"}.Bind(m.read)))
	}
	if m.Google != nil {
		tools = append(tools,
			aloop.ChatLookup(aloop.ToolSpec{Name: "list_recent_gmail", Description: "List the ten latest messages in the connected Gmail inbox. Use this for recent mail instead of relying on notifications or the partial recent_gmail sample."}.Bind(m.Google.listGmail)),
			aloop.ChatLookup(aloop.ToolSpec{Name: "search_gmail", Description: "Search the connected mailbox using Gmail query syntax (from:, subject:, is:unread, in:sent, after:, etc.), including archived messages. Returns up to ten previews with IDs. Use read_gmail_message for contents.", Parameters: []string{"query"}}.Bind(m.Google.listGmail)),
			aloop.ChatLookup(aloop.ToolSpec{Name: "search_gmail_page", Description: "Continue a Gmail listing or search with the returned query and nextPageToken.", Parameters: []string{"query", "page_token"}}.Bind(m.Google.listGmail)),
			aloop.ChatLookup(aloop.ToolSpec{Name: "read_gmail_message", Description: "Read a Gmail body by its full gmail:account:message ID from a listing, search, recent_gmail or signal. Use offset '0' to start, then the returned byte offset if the body continues.", Parameters: []string{"id", "offset"}}.Bind(m.Google.readGmailMessage)),
			aloop.ChatLookup(aloop.ToolSpec{Name: "list_recent_google_docs", Description: "List the ten most recently modified Google Docs with their titles, modification times and links"}.Bind(m.Google.listDocs)),
			aloop.ChatLookup(aloop.ToolSpec{Name: "search_google_docs", Description: "Find accessible Google Docs by a title or text term and return up to ten matches with IDs and links", Parameters: []string{"query"}}.Bind(m.Google.listDocs)),
			aloop.ChatLookup(aloop.ToolSpec{Name: "read_google_doc", Description: "Read the text of a Google Doc by its Drive file ID from a document link", Parameters: []string{"id"}}.Bind(m.readDoc)),
			aloop.ChatLookup(aloop.ToolSpec{Name: "list_google_calendar_events", Description: "Get the user's schedule from their primary Google Calendar. Supply RFC3339 start and end times with offsets. Returns up to 25 overlapping events in start order. All-day end dates are exclusive. Narrow the range if truncated.", Parameters: []string{"start", "end"}}.Bind(m.Google.listCalendarEvents)),
			aloop.ChatLookup(aloop.ToolSpec{Name: "read_google_calendar_event", Description: "Read a primary Google Calendar event including its description and meeting link by ID from a listing or signal ref", Parameters: []string{"id"}}.Bind(m.Google.readCalendarEvent)),
		)
	}
	if t == nil {
		return tools
	}
	return append(tools, []aloop.Tool{
		aloop.ToolSpec{Name: "list_tasks", Description: "List current open tasks with IDs and due dates"}.Bind(t.List),
		aloop.ToolSpec{Name: "create_task", Description: "Create a new task in Todoist", Parameters: []string{"title"}, Effect: true}.Bind(t.Create),
		aloop.ToolSpec{Name: "update_due", Description: "Change an existing Todoist task's due date (YYYY-MM-DD)", Parameters: []string{"id", "date"}, Effect: true}.Bind(t.Update),
	}...)
}

func Daily(now time.Time, hour, minute int) []aloop.Entry {
	if now.Hour()*60+now.Minute() < hour*60+minute {
		return nil
	}
	day := now.Format(time.DateOnly)
	return []aloop.Entry{{ID: "daily:" + day, Source: "schedule", Ref: day, Summary: "Daily digest due for " + day}}
}
