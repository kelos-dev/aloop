package personal

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/kelos-dev/aloop"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestKelosTools(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "kelos")
	env := []string{"HOME=/tmp"}
	if _, err := KelosTools("", env); err == nil {
		t.Error("accepted missing executable path")
	}
	if _, err := KelosTools(binary, nil); err == nil {
		t.Error("accepted inherited environment")
	}
	tools, err := KelosTools(binary, env)
	if err != nil || len(tools) != 3 {
		t.Fatalf("tools: %d, error: %v", len(tools), err)
	}
	for _, tool := range tools {
		call := aloop.Call{}
		if tool.Spec().Name != "kelos_list_sessions" {
			call.Args = map[string]string{"name": "other/review"}
		}
		got, err := tool.Run(t.Context(), call)
		var problem aloop.ToolError
		if got != "" || !errors.As(err, &problem) {
			t.Fatalf("%s: %q, %v", tool.Spec().Name, got, err)
		}
		if tool.Spec().Name == "kelos_list_sessions" {
			if problem != "Could not connect to the local Kelos MCP server." {
				t.Errorf("unexpected startup error: %v", problem)
			}
		} else if problem != "Supply a Kelos resource name without a namespace or path." {
			t.Errorf("unexpected name error: %v", problem)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := tools[0].Run(ctx, aloop.Call{Args: map[string]string{"name": "review"}}); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled lookup: %v", err)
	}
}

func TestKelosStatus(t *testing.T) {
	text := func(data string) *mcp.CallToolResult {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: data}}}
	}
	if got, err := kelosStatus(text(`{"sessions":[]}`), ""); err != nil || got != `{"sessions":[]}` {
		t.Fatalf("empty list: %q, %v", got, err)
	}
	for _, tc := range []struct{ name, data string }{
		{"", `{"sessions":null}`},
		{"", `{"sessions":[{"name":"review"}]}`},
		{"", `{"sessions":[{"name":"other/review","phase":"Ready"}]}`},
		{"review", `{"name":"another","phase":"Ready"}`},
		{"review", `{"name":"review","phase":"private logs"}`},
		{"review", "private logs"},
	} {
		got, err := kelosStatus(text(tc.data), tc.name)
		if got != "" || err != aloop.ToolError("Kelos returned an invalid status response.") {
			t.Errorf("input %q returned %q, %v", tc.data, got, err)
		}
	}
}
