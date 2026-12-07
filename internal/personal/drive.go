package personal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/kelos-dev/aloop"
)

const googleDocMIME = "application/vnd.google-apps.document"

func (g *Google) driveJSON(ctx context.Context, path string, query url.Values, out any) error {
	body, err := g.get(ctx, "https://www.googleapis.com/drive/v3/"+path, query)
	if err != nil {
		return err
	}
	defer body.Close()
	return json.NewDecoder(body).Decode(out)
}

func (g *GoogleConnection) listDocs(ctx context.Context, c aloop.Call) (string, error) {
	account := g.Current()
	if account == nil || !account.drive {
		return "", aloop.ToolError("Reconnect Google in the signal inbox with Google Docs access enabled.")
	}
	const limit = 10
	query := url.Values{
		"fields":                    {"nextPageToken,files(id,name,modifiedTime,webViewLink)"},
		"includeItemsFromAllDrives": {"true"},
		"supportsAllDrives":         {"true"},
	}
	filter := "trashed = false and mimeType = '" + googleDocMIME + "'"
	if term := c.Args["query"]; term != "" {
		term = strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(term)
		filter += " and (name contains '" + term + "' or fullText contains '" + term + "')"
	} else {
		query.Set("orderBy", "modifiedTime desc")
	}
	query.Set("q", filter)
	type document struct {
		ID           string `json:"id"`
		Name         string `json:"name"`
		ModifiedTime string `json:"modifiedTime"`
		WebViewLink  string `json:"webViewLink"`
	}
	docs := make([]document, 0, limit)
	for len(docs) < limit {
		query.Set("pageSize", strconv.Itoa(limit-len(docs)))
		var page struct {
			Files         []document
			NextPageToken string
		}
		err := account.driveJSON(ctx, "files", query, &page)
		if errors.Is(err, googleStatus(http.StatusBadRequest)) {
			return "", aloop.ToolError("Google Drive rejected the document lookup. Try a different search term.")
		}
		if errors.Is(err, googleStatus(http.StatusForbidden)) {
			return "", aloop.ToolError("Google Drive denied the listing. Check that the Drive API is enabled and the account has Drive access.")
		}
		if err != nil {
			return "", err
		}
		docs = append(docs, page.Files...)
		if page.NextPageToken == "" {
			break
		}
		query.Set("pageToken", page.NextPageToken)
	}
	data, err := json.Marshal(docs)
	return string(data), err
}

// Drive change tokens are account-specific. Each page is committed with its
// successor so a later page can be retried without replaying delivered changes.
func (g *Google) collectDocs(ctx context.Context, sink aloop.SignalSink) error {
	source := "drive:" + g.email
	cursor, err := sink.Cursor(source)
	if err != nil {
		return err
	}
	query := url.Values{"supportsAllDrives": {"true"}}
	if cursor == "" {
		var start struct{ StartPageToken string }
		if err := g.driveJSON(ctx, "changes/startPageToken", query, &start); err != nil {
			return err
		}
		return sink.AppendWithCursor(source, start.StartPageToken)
	}
	query.Set("includeItemsFromAllDrives", "true")
	query.Set("includeRemoved", "false")
	query.Set("spaces", "drive")
	query.Set("fields", "nextPageToken,newStartPageToken,changes(file(id,name,mimeType,trashed,version,webViewLink))")
	for {
		query.Set("pageToken", cursor)
		var page struct {
			NextPageToken, NewStartPageToken string
			Changes                          []struct {
				File struct {
					ID, Name, MimeType, Version, WebViewLink string
					Trashed                                  bool
				}
			}
		}
		if err := g.driveJSON(ctx, "changes", query, &page); err != nil {
			return err
		}
		var entries []aloop.Entry
		for _, change := range page.Changes {
			f := change.File
			if f.MimeType != googleDocMIME {
				continue
			}
			if f.ID == "" || f.Version == "" {
				return errors.New("Google Drive returned a document change without an ID or version")
			}
			action := "updated"
			if f.Trashed {
				action = "moved to trash"
			}
			entries = append(entries, aloop.Entry{
				ID:     source + ":" + f.ID + ":" + f.Version,
				Source: "google_doc", Ref: f.ID,
				Summary: fmt.Sprintf("Google Doc %s: %s. %s", action, snippet(f.Name, 200), f.WebViewLink),
			})
		}
		next := page.NextPageToken
		if next == "" {
			next = page.NewStartPageToken
		}
		if next == cursor && len(entries) == 0 && page.NextPageToken == "" {
			return nil
		}
		if err := sink.AppendWithCursor(source, next, entries...); err != nil {
			return err
		}
		if page.NextPageToken == "" {
			return nil
		}
		cursor = next
	}
}
