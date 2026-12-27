package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

func dispatchJSONNoT(r *tools.Registry, name string, args map[string]any) tools.Result {
	input, _ := json.Marshal(args)
	return r.Dispatch(context.Background(), tools.Call{ID: "toolu_1", Name: name, Input: input})
}

func editCall(r *tools.Registry, path, old, new string) tools.Result {
	return dispatchJSONNoT(r, tools.ToolEdit, map[string]any{"path": path, "old_string": old, "new_string": new})
}

func TestFilesCarryAcrossBridgeTurns(t *testing.T) {
	d := &Deps{Files: tools.NewFileStateManager()}
	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, "r.txt"), []byte("bir\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	first, err := d.BuildBridge(Request{SessionID: "sohbet-1", WorkDir: work})
	if err != nil {
		t.Fatal(err)
	}
	if res := editCall(first.Registry, "r.txt", "bir", "iki"); !res.IsError || !strings.HasPrefix(res.Output, tools.ClassNotRead) {
		t.Fatalf("unread Edit = %q", res.Output)
	}
	if res := dispatchJSONNoT(first.Registry, tools.ToolRead, map[string]any{"path": "r.txt"}); res.IsError {
		t.Fatalf("Read = %q", res.Output)
	}

	// Deps is copied per turn by the HTTP layer; a fresh registry per turn.
	local := *d
	second, err := local.BuildBridge(Request{SessionID: "sohbet-1", WorkDir: work})
	if err != nil {
		t.Fatal(err)
	}
	if res := editCall(second.Registry, "r.txt", "bir", "iki"); res.IsError {
		t.Fatalf("second turn's Edit = %q", res.Output)
	}
	third, _ := d.BuildBridge(Request{SessionID: "sohbet-1", WorkDir: work})
	if res := editCall(third.Registry, "r.txt", "iki", "uc"); res.IsError {
		t.Fatalf("third turn's Edit without a Read (the second Edit refreshed the record) = %q", res.Output)
	}

	other, _ := d.BuildBridge(Request{SessionID: "sohbet-2", WorkDir: work})
	if res := editCall(other.Registry, "r.txt", "uc", "dort"); !res.IsError || !strings.HasPrefix(res.Output, tools.ClassNotRead) {
		t.Fatalf("another session's Edit = %q", res.Output)
	}
}

func TestFilesCarryAcrossNativeTurns(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	d.Files = tools.NewFileStateManager()
	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, "r.txt"), []byte("bir\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	build := func(session string) *tools.Registry {
		b, err := d.Build(Request{SessionID: session, AgentID: "hera", WorkDir: work, SkipInstructionFiles: true})
		if err != nil {
			t.Fatal(err)
		}
		return b.Registry
	}
	first := build("s1")
	if res := editCall(first, "r.txt", "bir", "iki"); !res.IsError || !strings.HasPrefix(res.Output, tools.ClassNotRead) {
		t.Fatalf("unread Edit = %q", res.Output)
	}
	dispatchJSONNoT(first, tools.ToolRead, map[string]any{"path": "r.txt", "limit": 1})
	if res := editCall(build("s1"), "r.txt", "bir", "iki"); res.IsError {
		t.Fatalf("next turn's Edit = %q", res.Output)
	}
	if res := editCall(build("s2"), "r.txt", "iki", "uc"); !res.IsError || !strings.HasPrefix(res.Output, tools.ClassNotRead) {
		t.Fatalf("another session's Edit = %q", res.Output)
	}
}

// A native Read and a bridge Read are the same record: one session can switch
// engines between turns.
func TestFilesAreSharedBetweenNativeAndBridgeOfOneSession(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	d.Files = tools.NewFileStateManager()
	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, "r.txt"), []byte("bir\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	native, err := d.Build(Request{SessionID: "s", AgentID: "hera", WorkDir: work, SkipInstructionFiles: true})
	if err != nil {
		t.Fatal(err)
	}
	dispatchJSONNoT(native.Registry, tools.ToolRead, map[string]any{"path": "r.txt"})
	bridge, err := d.BuildBridge(Request{SessionID: "s", WorkDir: work})
	if err != nil {
		t.Fatal(err)
	}
	if res := editCall(bridge.Registry, "r.txt", "bir", "iki"); res.IsError {
		t.Fatalf("bridge Edit after a native Read = %q", res.Output)
	}
}

// Without an id there is no key to find a record by next turn, but the rule
// stays on: a Read counts inside the same Build, not across Builds.
func TestFilesWithoutSessionIDAreScopedToOneBuild(t *testing.T) {
	d := &Deps{Files: tools.NewFileStateManager()}
	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, "r.txt"), []byte("bir\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	first, err := d.BuildBridge(Request{WorkDir: work})
	if err != nil {
		t.Fatal(err)
	}
	if res := editCall(first.Registry, "r.txt", "bir", "iki"); !res.IsError || !strings.HasPrefix(res.Output, tools.ClassNotRead) {
		t.Fatalf("rule is off without a session id: %q", res.Output)
	}
	dispatchJSONNoT(first.Registry, tools.ToolRead, map[string]any{"path": "r.txt"})
	if res := editCall(first.Registry, "r.txt", "bir", "iki"); res.IsError {
		t.Fatalf("Edit after a Read in the same Build = %q", res.Output)
	}
	second, _ := d.BuildBridge(Request{WorkDir: work})
	if res := editCall(second.Registry, "r.txt", "iki", "uc"); !res.IsError || !strings.HasPrefix(res.Output, tools.ClassNotRead) {
		t.Fatalf("a Read leaked into another Build of an id-less session: %q", res.Output)
	}
	if n := d.Files.Sessions(); n != 0 {
		t.Fatalf("the shared manager holds %d sessions for id-less builds", n)
	}
}

func TestFilesRuleIsOffWithoutManager(t *testing.T) {
	d := &Deps{}
	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, "r.txt"), []byte("bir\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := d.BuildBridge(Request{SessionID: "s", WorkDir: work})
	if err != nil {
		t.Fatal(err)
	}
	if res := editCall(b.Registry, "r.txt", "bir", "iki"); res.IsError {
		t.Fatalf("Edit without a manager = %q", res.Output)
	}
}
