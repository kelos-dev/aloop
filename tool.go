package aloop

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Tool describes a worker capability and executes validated calls to it.
// The agent reads Spec once at registration.
type Tool interface {
	Spec() ToolSpec
	Run(context.Context, Call) (string, error)
}

// ChatRead registers a tool for use in both signal work and chat. Chat calls
// are tied to a referenced entry. New rejects tools declared as effects.
func ChatRead(tool Tool) Tool {
	if tool == nil {
		return nil
	}
	return chatReadTool{Tool: tool}
}

// ChatLookup registers a read-only tool for chat questions that need no source entry.
// Chat calls receive a zero Entry. Signal workers can call the tool with a triggering entry.
func ChatLookup(tool Tool) Tool {
	if tool == nil {
		return nil
	}
	return chatReadTool{Tool: tool, lookup: true}
}

type chatReadTool struct {
	Tool
	lookup bool
}

type chatToolSpec struct {
	ToolSpec
	Lookup bool `json:"lookup,omitempty"`
}

// ToolSpec is the metadata advertised to the worker. Parameters are required
// strings. An effect uses a durable receipt keyed by entry ID and tool name.
type ToolSpec struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Parameters  []string `json:"parameters"`
	Effect      bool     `json:"effect"`
}

func (s ToolSpec) validateArgs(args map[string]string) error {
	if len(args) != len(s.Parameters) {
		return errors.New("incorrect tool arguments")
	}
	for _, name := range s.Parameters {
		if strings.TrimSpace(args[name]) == "" {
			return fmt.Errorf("missing tool argument %q", name)
		}
	}
	return nil
}

// Bind implements a tool using a function or bound method.
func (s ToolSpec) Bind(run func(context.Context, Call) (string, error)) Tool {
	if run == nil {
		return nil
	}
	return boundTool{s, run}
}

type boundTool struct {
	ToolSpec
	run func(context.Context, Call) (string, error)
}

func (t boundTool) Spec() ToolSpec { return t.ToolSpec }
func (t boundTool) Run(ctx context.Context, c Call) (string, error) {
	return t.run(ctx, c)
}
