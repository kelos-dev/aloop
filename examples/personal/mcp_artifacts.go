package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"

	"github.com/kelos-dev/aloop/console"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type artifactPublisher struct {
	handler http.Handler
	token   string
	origin  string
	origins map[string]string
}

type siteFile struct {
	Path   string  `json:"path"`
	Text   *string `json:"text,omitempty"`
	Base64 *string `json:"base64,omitempty"`
}

func siteBody(files []siteFile) (*bytes.Buffer, string, error) {
	invalid := errors.New("supply up to 128 relative paths including index.html with exactly one of text or base64 per file")
	if len(files) == 0 || len(files) > 128 {
		return nil, "", invalid
	}
	body := new(bytes.Buffer)
	writer := multipart.NewWriter(body)
	for _, file := range files {
		// Validate before interpolating a path into a multipart header.
		if !console.ValidSitePath(file.Path) || (file.Text == nil) == (file.Base64 == nil) {
			return nil, "", invalid
		}
		part, err := writer.CreateFormField(file.Path)
		if err != nil {
			return nil, "", err
		}
		if file.Text != nil {
			_, err = part.Write([]byte(*file.Text))
		} else {
			data, decodeErr := base64.StdEncoding.DecodeString(*file.Base64)
			if decodeErr != nil {
				return nil, "", errors.New("invalid base64 file")
			}
			_, err = part.Write(data)
		}
		if err != nil {
			return nil, "", err
		}
	}
	return body, writer.FormDataContentType(), writer.Close()
}

var artifactID = regexp.MustCompile(`^[0-9a-f]{32}$`)

type publication struct {
	ID  string `json:"id"`
	URL string `json:"url"`
}

// Dispatch to the authenticated console routes without forwarding caller
// headers or sending the publisher credential over the network.
func (p *artifactPublisher) publish(ctx context.Context, key, path string, body *bytes.Buffer, contentType string) (*mcp.CallToolResult, publication, error) {
	if !requestID.MatchString(key) {
		return nil, publication{}, errors.New("use a unique request_id of 1-64 ASCII letters, digits, underscores or hyphens")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, path, body)
	if err != nil {
		return nil, publication{}, errors.New("invalid publication request")
	}
	req.Header.Set("Authorization", "Bearer "+p.token)
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Idempotency-Key", "kelos-"+key)
	w := httptest.NewRecorder()
	p.handler.ServeHTTP(w, req)
	switch w.Code {
	case http.StatusConflict:
		return nil, publication{}, errors.New("request_id already used for another publication")
	case http.StatusGone:
		return nil, publication{}, errors.New("the owner removed this artifact")
	case http.StatusServiceUnavailable, http.StatusInsufficientStorage:
		return nil, publication{}, errors.New("artifact server busy or full. Contact the owner or retry later with the same request_id")
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge:
		return nil, publication{}, errors.New("publication rejected. Check relative paths, index.html and the 4 MiB multipart limit")
	}
	var result publication
	if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &result) != nil || !artifactID.MatchString(result.ID) {
		return nil, publication{}, errors.New("publication failed. Retry only with the same request_id")
	}
	result.URL = p.origin + "/artifacts/" + result.ID
	return nil, result, nil
}

func (p *artifactPublisher) addTools(s *mcp.Server) {
	type siteInput struct {
		RequestID string     `json:"request_id" jsonschema:"Unique ID of 1-64 ASCII letters digits underscores or hyphens. Reuse only for identical retries."`
		Files     []siteFile `json:"files"`
	}
	mcp.AddTool(s, &mcp.Tool{
		Name: "publish_site", Description: "Publish a private site (index.html required, max 128 files, 4 MiB multipart). Supply relative path and either text or standard base64 per file.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in siteInput) (*mcp.CallToolResult, publication, error) {
		body, contentType, err := siteBody(in.Files)
		if err != nil {
			return nil, publication{}, err
		}
		return p.publish(ctx, in.RequestID, "/api/artifacts", body, contentType)
	})
	if len(p.origins) == 0 {
		return
	}
	type proxyInput struct {
		RequestID string `json:"request_id" jsonschema:"Unique ID of 1-64 ASCII letters digits underscores or hyphens. Reuse only for identical retries."`
		Origin    string `json:"origin"`
	}
	mcp.AddTool(s, &mcp.Tool{
		Name: "publish_proxy", Description: "Publish a private proxy using one of these origin names. " + strings.Join(slices.Sorted(maps.Keys(p.origins)), ", "),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in proxyInput) (*mcp.CallToolResult, publication, error) {
		if p.origins[in.Origin] == "" {
			return nil, publication{}, errors.New("unknown proxy name")
		}
		return p.publish(ctx, in.RequestID, "/api/artifacts/proxy/"+in.Origin, new(bytes.Buffer), "")
	})
}
