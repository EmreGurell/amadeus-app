package engine

// K2/K4 fix 2: Request.TurnBoundaryUnknown (a raw /v1/mcp session) reaches
// the gate: an approved .env read is not remembered. Without it (every turn
// built for one turn: native, bridged Claude/Codex) the gate remembers it for
// its life. The file is a made-up one in a temp dir.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
)

func TestFix2TurnBoundaryUnknownReachesTheGate(t *testing.T) {
	wd := t.TempDir()
	if err := os.WriteFile(filepath.Join(wd, ".env"), []byte("API_KEY=sk-uydurma\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	read := tools.Call{Name: tools.ToolRead, Input: json.RawMessage(`{"path":".env"}`)}

	cards := func(build func(d *Deps) *approval.Gate) int {
		t.Helper()
		asked := 0
		d := testDeps(t, nil, nil)
		d.Asker = approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
			asked++
			return approval.DecisionOnce, nil
		})
		g := build(d)
		for i := 0; i < 2; i++ {
			if ok, _ := g.Check(context.Background(), "s", read); !ok {
				t.Fatal("approved read refused")
			}
		}
		return asked
	}

	raw := cards(func(d *Deps) *approval.Gate {
		b, err := d.BuildBridge(Request{SessionID: "s", WorkDir: wd, TurnBoundaryUnknown: true})
		if err != nil {
			t.Fatal(err)
		}
		return b.Gate
	})
	if raw != 2 {
		t.Fatalf("raw MCP session: %d cards for two reads, want 2", raw)
	}
	bridged := cards(func(d *Deps) *approval.Gate {
		b, err := d.BuildBridge(Request{SessionID: "s", WorkDir: wd})
		if err != nil {
			t.Fatal(err)
		}
		return b.Gate
	})
	if bridged != 1 {
		t.Fatalf("one-turn bridge: %d cards for two reads, want 1", bridged)
	}
}
