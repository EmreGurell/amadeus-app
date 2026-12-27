package engine

import (
	"context"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
	"amadeus/internal/memory/notes"
	"amadeus/internal/memory/vaultread"
)

type noNotes struct{}

func (noNotes) WriteNote(context.Context, func(*notes.Store) (notes.Change, error)) (notes.Change, error) {
	return notes.Change{}, nil
}

func TestNoteToolsAreTheMainChats(t *testing.T) {
	reader, kapali := nativeAgent("okur", "ollama"), nativeAgent("kapali", "ollama")
	reader.Memory.WritePolicy = agents.MemoryWritePolicyNone
	kapali.Memory.Isolated = true
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama"), reader, kapali})
	d.VaultReader = vaultread.New(t.TempDir(), nil)
	d.Notes = noNotes{}
	for name, c := range map[string]struct {
		agent       string
		main, plan  bool
		read, write bool // on the bridge
	}{
		"main chat":  {"hera", true, false, true, true},
		"room":       {"hera", false, false, false, false},
		"plan":       {"hera", true, true, true, false},
		"read only":  {"okur", true, false, true, false},
		"isolated":   {"kapali", true, false, false, false},
		"brand chat": {"", true, false, true, true},
	} {
		req := Request{SessionID: "s", AgentID: c.agent, WorkDir: t.TempDir(), MainChat: c.main, PlanMode: c.plan}
		b, err := d.BuildBridge(req)
		if err != nil {
			t.Fatal(name, err)
		}
		has := func(r *tools.Registry, tool string) bool { _, ok := r.Get(tool); return ok }
		if has(b.Registry, tools.ToolMemorySearch) != c.read || has(b.Registry, tools.ToolMemoryRead) != c.read || has(b.Registry, tools.ToolMemoryWrite) != c.write {
			t.Errorf("%s: bridge has %v", name, b.Registry.Names())
		}
		if c.agent == "" || c.plan {
			continue
		}
		n, err := d.Build(req)
		if err != nil {
			t.Fatal(name, err)
		}
		if !has(n.Registry, tools.ToolMemorySearch) || has(n.Registry, tools.ToolMemoryWrite) != c.write {
			t.Errorf("%s: native has %v", name, n.Registry.Names())
		}
	}
}
