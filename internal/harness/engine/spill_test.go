package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

var spillMarkerPath = regexp.MustCompile(`tam çıktı: (\S+) — Read ile`)

func dispatchJSON(t *testing.T, r *tools.Registry, name string, args map[string]any) tools.Result {
	t.Helper()
	input, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return r.Dispatch(context.Background(), tools.Call{ID: "toolu_1", Name: name, Input: input})
}

const spillTestCommand = `awk 'BEGIN { for (i = 1; i <= 6000; i++) printf "satir %06d\n", i }'`

// TestBuildBridgeWiresSpillIntoBash: the registry BuildBridge hands to both
// engines (the native loop through Build, Claude Code / Codex through the
// MCP bridge) spills Bash output into the session's directory and lets the
// same session's Read page through it.
func TestBuildBridgeWiresSpillIntoBash(t *testing.T) {
	root, err := tools.OpenSpillRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	d := &Deps{Spill: root}
	bridge, err := d.BuildBridge(Request{SessionID: "sohbet-42", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	res := dispatchJSON(t, bridge.Registry, tools.ToolBash, map[string]any{"command": spillTestCommand})
	m := spillMarkerPath.FindStringSubmatch(res.Output)
	if res.IsError || m == nil {
		t.Fatalf("Bash = %.300q", res.Output)
	}
	// The session dir is "<readable prefix>-<hash of the id>" (tools.spillSessionName).
	if dir := filepath.Dir(m[1]); filepath.Dir(dir) != root.Dir() || !strings.HasPrefix(filepath.Base(dir), "sohbet-42-") {
		t.Fatalf("spill file %s, want it in %s/sohbet-42-<hash>", m[1], root.Dir())
	}
	read := dispatchJSON(t, bridge.Registry, tools.ToolRead, map[string]any{"path": m[1], "offset": 3000, "limit": 1})
	if read.IsError || !strings.Contains(read.Output, "satir 003000") {
		t.Fatalf("Read = %q", read.Output)
	}

	// The next turn of the same session (a fresh BuildBridge) still reads it.
	again, err := d.BuildBridge(Request{SessionID: "sohbet-42", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if res := dispatchJSON(t, again.Registry, tools.ToolRead, map[string]any{"path": m[1], "offset": 1, "limit": 1}); res.IsError {
		t.Fatalf("next turn Read = %q", res.Output)
	}
	// Another session does not.
	other, err := d.BuildBridge(Request{SessionID: "sohbet-43", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if res := dispatchJSON(t, other.Registry, tools.ToolRead, map[string]any{"path": m[1]}); !res.IsError {
		t.Fatalf("another session read the spill file: %.100q", res.Output)
	}
}

func TestBuildBridgeWithoutSpillStillTruncates(t *testing.T) {
	for name, d := range map[string]*Deps{"nil deps": nil, "no spill": {}} {
		bridge, err := d.BuildBridge(Request{SessionID: "s", WorkDir: t.TempDir()})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		res := dispatchJSON(t, bridge.Registry, tools.ToolBash, map[string]any{"command": spillTestCommand})
		if res.IsError || !strings.Contains(res.Output, "atlandı") || strings.Contains(res.Output, "tam çıktı") {
			t.Fatalf("%s: Bash = %.200q", name, res.Output)
		}
	}
}

// A workdir that contains the spill root (a session opened on the harness
// state dir's parent) cannot also have it as a read-only root; the session
// still starts, Bash just names no file.
func TestBuildBridgeSpillOverlappingWorkdirDegrades(t *testing.T) {
	work := t.TempDir()
	root, err := tools.OpenSpillRoot(filepath.Join(work, "state", "spill"))
	if err != nil {
		t.Fatal(err)
	}
	bridge, err := (&Deps{Spill: root}).BuildBridge(Request{SessionID: "s", WorkDir: work})
	if err != nil {
		t.Fatalf("BuildBridge: %v", err)
	}
	res := dispatchJSON(t, bridge.Registry, tools.ToolBash, map[string]any{"command": spillTestCommand})
	if res.IsError || strings.Contains(res.Output, "tam çıktı") {
		t.Fatalf("Bash = %.200q", res.Output)
	}
}

// Registries without Bash get no spill directory at all.
func TestBuildBridgeReadOnlyAgentGetsNoSpillDir(t *testing.T) {
	root, err := tools.OpenSpillRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	d := &Deps{Spill: root}
	for _, access := range []agents.FilesystemAccess{agents.FilesystemAccessReadOnly, agents.FilesystemAccessNone} {
		if _, err := d.BuildBridge(Request{SessionID: "ro-" + string(access), WorkDir: t.TempDir(), FilesystemAccess: access}); err != nil {
			t.Fatal(err)
		}
	}
	if entries, _ := os.ReadDir(root.Dir()); len(entries) != 0 {
		t.Fatalf("spill dirs created for registries without Bash: %v", entries)
	}
}
