package backend

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestChatCompletions(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer sample" {
			t.Error("incorrect API request")
		}
		var body struct {
			Model    string
			Messages []struct{ Role, Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Model != "small" || len(body.Messages) != 2 || body.Messages[0].Content != "prompt" || body.Messages[1].Content != `{"id":"email"}` {
			t.Errorf("body: %+v %v", body, err)
		}
		w.Write([]byte(`{"choices":[{"message":{"content":"{\"run\":[]}"}}]}`))
	}))
	defer server.Close()
	m, err := NewAPI(server.URL+"/v1", "small", "sample")
	if err != nil {
		t.Fatal(err)
	}
	got, err := m.Complete(t.Context(), "prompt", map[string]string{"id": "email"})
	if err != nil || string(got) != `{"run":[]}` {
		t.Fatalf("%s %v", got, err)
	}
}

func TestCLIAdapters(t *testing.T) {
	for _, provider := range []string{"claude", "codex"} {
		t.Run(provider, func(t *testing.T) {
			dir := t.TempDir()
			exe := filepath.Join(dir, provider)
			script := `#!/bin/sh
set -eu
if test "$1" = debug; then
 test "$2" = models
 printf '%s' '{"models":[{"slug":"test-model","tool_mode":"code_mode","multi_agent_version":"v2","experimental_supported_tools":["clock"],"apply_patch_tool_type":"freeform","context_window":100000}]}'
 exit 0
fi
input=$(cat)
case "$0" in
*claude)
 test "$input" = '{"id":"email"}'
 test "$CLAUDE_CODE_OAUTH_TOKEN" = sample
 test "$1" = -p
 printf '{"dismiss":["email"]}'
 ;;
*codex)
 test -f "$CODEX_HOME/auth.json"
 test "$1" = exec
 test -f models.json
 grep -q '"context_window":100000' models.json
 grep -q '"tool_mode":"direct"' models.json
 grep -q '"shell_type":"disabled"' models.json
 grep -q '"node_repl_disabled":true' models.json
 grep -q '"supports_search_tool":false' models.json
 grep -q '"multi_agent_version":"disabled"' models.json
 grep -Fq '"experimental_supported_tools":[]' models.json
 if grep -q '"apply_patch_tool_type"' models.json; then exit 1; fi
 case "$*" in *'model_catalog_json='*) ;; *) exit 1;; esac
 for opt in '--ephemeral' '--ignore-user-config' '--sandbox read-only' 'approval_policy="never"' 'agents.enabled=false' 'tools.experimental_request_user_input.enabled=false' 'tools.update_plan.enabled=false'; do
   case "$*" in *"$opt"*) ;; *) exit 1;; esac
 done
 for feature in shell_tool apps plugins hooks multi_agent multi_agent_v2 goals view_image image_generation skill_search sleep_tool; do
   case " $* " in *" --disable $feature "*) ;; *) exit 1;; esac
 done
 args="$*"
 while test "$1" != --output-last-message; do shift; done
 case "$args" in
 *'web_search="disabled"'*)
   case "$input" in *'standing prompt'*'"id":"email"'*) ;; *) exit 1;; esac
   printf '{"dismiss":["email"]}' > "$2"
   ;;
 *'web_search="cached"'*)
   for opt in '--json' '--disable memories' skills.include_instructions=false project_doc_max_bytes=0 include_environment_context=false; do
     case "$args" in *"$opt"*) ;; *) exit 1;; esac
   done
   printf '%s' "$input" > "$CODEX_HOME/input"
   echo '{"type":"item.completed","item":{"type":"web_search","results":[{"url":"https://example.invalid/museum"}]}}'
   printf '{"summary":"Opens at ten.","links":["https://example.invalid/museum"]}' > "$2"
   ;;
 *) exit 1;;
 esac
 ;;
esac
`
			if err := os.WriteFile(exe, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			env := []string{"PATH=/bin:/usr/bin"}
			var model *CLI
			var err error
			if provider == "claude" {
				model, err = NewClaude(exe, "", "sample", env)
			} else {
				if err = os.WriteFile(filepath.Join(dir, "auth.json"), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
				model, err = NewCodex(exe, "", dir, env)
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := model.Complete(t.Context(), "standing prompt", map[string]string{"id": "email"})
			if err != nil || !strings.Contains(string(got), "dismiss") {
				t.Fatalf("%s %v", got, err)
			}
			if provider == "codex" {
				result, err := model.SearchWeb(t.Context(), "Museum hours?", "2025-02-01")
				if err != nil || result.Summary != "Opens at ten." || !slices.Equal(result.Links, []string{"https://example.invalid/museum"}) {
					t.Fatalf("expected a cited search response: %v", err)
				}
				input, err := os.ReadFile(filepath.Join(dir, "input"))
				if err != nil || string(input) != searchPrompt+`{"date":"2025-02-01","query":"Museum hours?"}` {
					t.Fatal("expected only the question and date in the search input")
				}
			}
		})
	}
}

func TestWebSearchCitations(t *testing.T) {
	events := []byte(`{"type":"item.completed","item":{"type":"web_search","results":[{"url":"https://a.invalid"},{"url":"file:///test"}]}}
{"type":"item.completed","item":{"type":"agent_message","results":[{"url":"https://fake.invalid"}]}}
{"type":"item.completed","item":{"type":"web_search","action":{"type":"other"},"results":[{"url":"https://b.invalid"},{"url":"http://c.invalid"},{"url":"https://d.invalid"}]}}`)
	result, err := citedResult(events, []byte(`{"summary":"Hours","links":["https://missing.invalid","https://fake.invalid","https://b.invalid","file:///test","https://b.invalid","https://a.invalid","http://c.invalid","https://d.invalid"]}`))
	if err != nil || !slices.Equal(result.Links, []string{"https://b.invalid", "https://a.invalid", "http://c.invalid"}) {
		t.Fatalf("expected only three distinct cited web results: %v", err)
	}
	result, err = citedResult(events, []byte(`{"summary":"Unsupported","links":["https://missing.invalid"]}`))
	if err != nil || result.Summary != "" || len(result.Links) != 0 {
		t.Fatal("expected no answer without sources")
	}
}

func TestWebSearchSizeLimits(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "codex")
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte(`#!/bin/sh
if test "$1" = debug; then
 echo '{"models":[{"slug":"test"}]}'
 exit
fi
cat >/dev/null
while test "$1" != --output-last-message; do shift; done
if test "$LIMIT" = events; then
 head -c 1048577 /dev/zero | tr '\000' ' '
 echo '{}' > "$2"
else
 printf '{"summary":"%08192d"}' 0 > "$2"
fi
`), 0700); err != nil {
		t.Fatal(err)
	}
	for _, limit := range []string{"events", "response"} {
		c, err := NewCodex(exe, "", dir, []string{"PATH=/bin:/usr/bin", "LIMIT=" + limit})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.SearchWeb(t.Context(), "Hours", "2025-02-01"); err == nil {
			t.Fatalf("accepted oversized %s", limit)
		}
	}
}
