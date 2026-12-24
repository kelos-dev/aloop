package main

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"
)

func TestMCPReplaceSite(t *testing.T) {
	s := connectMCP(t, testInbox(t), "", map[string]string{})
	create := object{"request_id": "private-create", "files": []object{{"path": "index.html", "text": "one"}}}
	link := s.call("publish_site", create, testOrigin+"/artifacts/")
	var site publication
	if err := json.Unmarshal([]byte(link), &site); err != nil || strings.Contains(link, "private-create") {
		t.Fatal("expected a private link without the creation proof")
	}
	update := object{
		"request_id": "second", "artifact_id": site.ID, "creation_request_id": "private-create",
		"files": []object{{"path": "index.html", "text": "two"}},
	}
	s.call("publish_site", update, link)
	s.call("publish_site", update, link)
	s.call("publish_site", create, link)

	for _, fields := range []object{
		{"artifact_id": site.ID},
		{"creation_request_id": "private-create"},
		{"artifact_id": ""},
		{"artifact_id": nil},
		{"creation_request_id": ""},
		{"artifact_id": "../" + site.ID, "creation_request_id": "private-create"},
		{"artifact_id": strings.Repeat("0", 32), "creation_request_id": "private-create"},
		{"artifact_id": site.ID, "creation_request_id": "wrong"},
		{"artifact_id": site.ID, "creation_request_id": "second"},
	} {
		fields["request_id"] = "third"
		fields["files"] = update["files"]
		s.call("publish_site", fields, "error")
	}
	s.call("publish_site", object{"request_id": "second", "files": update["files"]}, "error")
	conflict := maps.Clone(update)
	conflict["files"] = create["files"]
	s.call("publish_site", conflict, "error")
	conflict["request_id"] = "private-create"
	s.call("publish_site", conflict, "error")
	conflict["request_id"] = "third"
	s.call("publish_site", conflict, link)
	for _, tool := range []string{"read_artifact", "list_artifacts", "delete_artifact"} {
		s.unavailable(tool, object{})
	}
}

func TestMCPReplaceProxy(t *testing.T) {
	s := connectMCP(t, testInbox(t), "", map[string]string{"docs": "https://docs.example.com", "guide": "https://guide.example.com"})
	create := func(key string) publication {
		t.Helper()
		text := s.call("publish_proxy", object{"request_id": key, "origin": "docs"}, testOrigin+"/artifacts/")
		var proxy publication
		if err := json.Unmarshal([]byte(text), &proxy); err != nil {
			t.Fatal(err)
		}
		return proxy
	}
	a, b := create("proxy-a"), create("proxy-b")
	update := object{"request_id": "switch", "artifact_id": a.ID, "creation_request_id": "proxy-b", "origin": "guide"}
	s.call("publish_proxy", update, "error")
	update["creation_request_id"] = "proxy-a"
	update["origin"] = "unlisted"
	s.call("publish_proxy", update, "error")
	update["origin"] = "guide"
	s.call("publish_proxy", update, a.URL)
	update["artifact_id"] = b.ID
	update["creation_request_id"] = "proxy-b"
	s.call("publish_proxy", update, "error")
	update["request_id"] = "another"
	s.call("publish_proxy", update, b.URL)
}
