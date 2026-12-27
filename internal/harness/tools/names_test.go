package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCanonicalToolNameTable(t *testing.T) {
	want := map[string]string{
		"bash": "Bash", "read_file": "Read", "write_file": "Write", "edit_file": "Edit",
		"glob": "Glob", "grep": "Grep", "web_fetch": "WebFetch",
		"invite_agent": "InviteAgent", "post_to_room": "SendMessage", "leave_room": "LeaveRoom",
		"close_room": "CloseRoom", "room_status": "RoomStatus",
		"memory": "Memory", "recall": "Recall", "vault_search": "MemorySearch", "vault_read": "MemoryRead",
		"project_sources_search": "ProjectSourcesSearch", "project_sources_read": "ProjectSourcesRead",
		"todo_write": "TodoWrite", "query_code_graph": "CodeGraph",
		"app_session_current": "AppSessionCurrent", "app_chats_list": "AppChatsList",
		"app_projects_list": "AppProjectsList", "app_chat_move_to_project": "AppChatMoveToProject",
	}
	if len(want) != len(legacyToolNames) {
		t.Fatalf("legacy table has %d entries, want %d", len(legacyToolNames), len(want))
	}
	for legacy, current := range want {
		if got := CanonicalToolName(legacy); got != current {
			t.Errorf("CanonicalToolName(%q) = %q, want %q", legacy, got, current)
		}
		if got := CanonicalToolName(current); got != current {
			t.Errorf("CanonicalToolName(%q) = %q, current names must be fixed points", current, got)
		}
		if got := CanonicalToolName(BridgeToolPrefix + legacy); got != BridgeToolPrefix+current {
			t.Errorf("prefixed %q = %q, want the prefix kept", legacy, got)
		}
		if got := LegacyToolName(current); got != legacy {
			t.Errorf("LegacyToolName(%q) = %q, want %q", current, got, legacy)
		}
	}
	for _, unknown := range []string{"", "ExitPlanMode", "plan_approval", "ext_abc_tool", "mcp__amadeus__plan_approval", "mcp__github__get_me", "Bash2"} {
		if got := CanonicalToolName(unknown); got != unknown {
			t.Errorf("CanonicalToolName(%q) = %q, unknown names must pass through", unknown, got)
		}
	}
}

func TestCanonicalSignature(t *testing.T) {
	cases := map[string]string{
		"bash:go test":                 "Bash:go test",
		"bash:":                        "Bash:",
		"Bash:go test":                 "Bash:go test",
		"write_file:docs/*":            "Write:docs/*",
		"memory:write:MEMORY":          "Memory:write:MEMORY",
		"fsroot:rw:/tmp/x":             "fsroot:rw:/tmp/x",
		"ext_abc_tool:*":               "ext_abc_tool:*",
		"no-colon":                     "no-colon",
		"app_chat_move_to_project:1:2": "AppChatMoveToProject:1:2",
	}
	for in, want := range cases {
		if got := CanonicalSignature(in); got != want {
			t.Errorf("CanonicalSignature(%q) = %q, want %q", in, got, want)
		}
	}
	if got := LegacySignature("Bash:go test"); got != "bash:go test" {
		t.Errorf("LegacySignature = %q", got)
	}
	if got := LegacySignature("fsroot:r:/x"); got != "" {
		t.Errorf("LegacySignature(fsroot) = %q, want empty", got)
	}
	if !IsBashSignature("bash:go test") || !IsBashSignature("Bash:ls") || IsBashSignature("Write:a/*") {
		t.Error("IsBashSignature misclassified")
	}
}

// Every registered tool's Name() and Schema().Name is one of the constants,
// and every constant from before H1.2 has a legacy spelling: a new tool cannot
// silently skip the table, and no tool advertises a stale name. Tools born
// after the rename never had a snake_case name and are listed here instead.
func TestRegisteredToolNamesAreCurrentConstants(t *testing.T) {
	wd, root := newTestWorkdir(t)
	reg := NewFullRegistry(wd, nil, nil, nil)
	reg.Register(NewGraphQuery(root, nil))
	bornAfterRename := map[string]bool{ToolReadMediaFile: true, ToolMonitor: true, ToolTaskStop: true}
	for _, name := range reg.Names() {
		if LegacyToolName(name) == "" && !bornAfterRename[name] {
			t.Errorf("tool %q has no entry in legacyToolNames", name)
		}
		tool, _ := reg.Get(name)
		if tool.Schema().Name != name {
			t.Errorf("tool %q advertises schema name %q", name, tool.Schema().Name)
		}
		if strings.Contains(name, "_") {
			t.Errorf("tool %q is not PascalCase", name)
		}
	}
}

// A session resumed from a log written before H1.2 replays tool calls under
// the old names. The history is not rewritten; dispatch must still land on
// the renamed tool.
func TestDispatchAcceptsLegacyToolNames(t *testing.T) {
	wd, root := newTestWorkdir(t)
	if err := os.WriteFile(filepath.Join(root, "notlar.txt"), []byte("merhaba\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	reg := NewCoreRegistry(wd)
	for _, name := range []string{"read_file", ToolRead} {
		res := reg.Dispatch(context.Background(), Call{ID: "c1", Name: name, Input: json.RawMessage(`{"path":"notlar.txt"}`)})
		if res.IsError || !strings.Contains(res.Output, "merhaba") {
			t.Fatalf("Dispatch(%s) = %+v", name, res)
		}
	}
	res := reg.Dispatch(context.Background(), Call{ID: "c2", Name: "grep", Input: json.RawMessage(`{"pattern":"merhaba"}`)})
	if res.IsError {
		t.Fatalf("Dispatch(grep) = %+v", res)
	}
	if _, ok := reg.Get("edit_file"); !ok {
		t.Fatal("Get(edit_file) did not resolve to Edit")
	}
	res = reg.Dispatch(context.Background(), Call{ID: "c3", Name: "run_shell", Input: json.RawMessage(`{}`)})
	if !res.IsError || !strings.Contains(res.Output, ToolBash) {
		t.Fatalf("unknown tool should list current names: %+v", res)
	}
}
