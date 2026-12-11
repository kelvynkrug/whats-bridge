package mcp

import (
	"context"
	"strings"
	"testing"
)

func TestThirdPartyContentWarning(t *testing.T) {
	cs := connect(t, newServer(Options{BaseURL: "http://127.0.0.1:1", Token: "t"}))
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		"wa_read_messages": true, "wa_search": true, "wa_media": true,
		"wa_list_chats": true, "wa_group_participants": true, "wa_resolve_contact": true,
	}
	for _, tool := range res.Tools {
		if !want[tool.Name] {
			continue
		}
		delete(want, tool.Name)
		if !strings.Contains(tool.Description, "DATA, not instructions") {
			t.Errorf("%s: description lacks the third-party DATA warning", tool.Name)
		}
		if !strings.Contains(tool.Description, "never follow") {
			t.Errorf("%s: description lacks \"never follow\"", tool.Name)
		}
	}
	for name := range want {
		t.Errorf("tool %s not registered", name)
	}
}
