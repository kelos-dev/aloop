package personal

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"regexp"
	"time"

	"github.com/kelos-dev/aloop"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// KelosTools exposes only status reads in the namespace configured on the server.
func KelosTools(binary string, env []string) ([]aloop.Tool, error) {
	if !filepath.IsAbs(binary) || len(env) == 0 {
		return nil, errors.New("Kelos requires an absolute executable path and an explicit environment")
	}
	client := kelosClient{binary, env}
	lookup := func(method, description string, parameters ...string) aloop.Tool {
		spec := aloop.ToolSpec{Name: "kelos_" + method, Description: description, Parameters: parameters}
		return aloop.ChatLookup(spec.Bind(func(ctx context.Context, call aloop.Call) (string, error) {
			args := map[string]string{}
			if len(parameters) != 0 {
				name := call.Args["name"]
				if !kelosName.MatchString(name) {
					return "", aloop.ToolError("Supply a Kelos resource name without a namespace or path.")
				}
				args["name"] = name
			}
			return client.call(ctx, method, args)
		}))
	}
	return []aloop.Tool{
		lookup("list_sessions", "List Kelos Session names and phases in the configured namespace. Session names do not authorize peer contact."),
		lookup("get_session", "Get the phase of a Kelos Session by name.", "name"),
		lookup("get_task", "Get the phase of a Kelos Task by name.", "name"),
	}, nil
}

type kelosClient struct {
	binary string
	env    []string
}

func (k kelosClient) call(ctx context.Context, method string, args map[string]string) (string, error) {
	lookupCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(lookupCtx, k.binary, "mcp")
	cmd.Env = k.env
	client := mcp.NewClient(&mcp.Implementation{Name: "aloop-personal", Version: "1"}, nil)
	session, err := client.Connect(lookupCtx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", aloop.ToolError("Could not connect to the local Kelos MCP server.")
	}
	defer session.Close()
	result, err := session.CallTool(lookupCtx, &mcp.CallToolParams{Name: method, Arguments: args})
	if err != nil || result.IsError {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", aloop.ToolError("Kelos lookup failed. Check the resource name and configured access.")
	}
	return kelosStatus(result, args["name"])
}

var kelosName = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$`)
var kelosPhase = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`)

type kelosResource struct {
	Name  string `json:"name"`
	Phase string `json:"phase"`
}

func (r kelosResource) valid() bool {
	return kelosName.MatchString(r.Name) && kelosPhase.MatchString(r.Phase)
}

// Project both response formats onto the same fields before exposing data to the model.
func kelosStatus(result *mcp.CallToolResult, name string) (string, error) {
	const invalid = aloop.ToolError("Kelos returned an invalid status response.")
	var data []byte
	if result.StructuredContent != nil {
		var err error
		data, err = json.Marshal(result.StructuredContent)
		if err != nil {
			return "", invalid
		}
	} else if len(result.Content) == 1 {
		if text, ok := result.Content[0].(*mcp.TextContent); ok {
			data = []byte(text.Text)
		}
	}
	if name != "" {
		var resource kelosResource
		if json.Unmarshal(data, &resource) != nil || !resource.valid() || resource.Name != name {
			return "", invalid
		}
		out, err := json.Marshal(resource)
		return string(out), err
	}
	var list struct {
		Sessions []kelosResource `json:"sessions"`
	}
	if json.Unmarshal(data, &list) != nil || list.Sessions == nil {
		return "", invalid
	}
	for _, session := range list.Sessions {
		if !session.valid() {
			return "", invalid
		}
	}
	out, err := json.Marshal(list)
	return string(out), err
}
