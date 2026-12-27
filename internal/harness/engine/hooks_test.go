//go:build !windows

package engine

// H8.1a: every gate a Deps builds asks the hooks - each kind of session, both
// kinds of search worker and a Workflow run's inner gate.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/hooks"
	"amadeus/internal/harness/tools"
)

// hookOn gives d one hook that blocks what matcher names.
func hookOn(t *testing.T, d *Deps, matcher string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), hooks.FileName)
	body := `{"hooks":{"PreToolUse":[{"matcher":"` + matcher + `","hooks":[{"type":"command","name":"guard","command":"exit 2"}]}]}}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	d.Hooks = hooks.New(path, nil)
}

func TestHookReachesEveryBuiltGate(t *testing.T) {
	f := newSharedTasksFixture(t)
	exploreOn(f)
	f.d.Explore.Web = true
	hookOn(t, f.d, "Read")
	refused := func(t *testing.T, gate *approval.Gate, session string) {
		t.Helper()
		ok, res := gate.Check(context.Background(), session,
			tools.Call{ID: "c", Name: tools.ToolRead, Input: json.RawMessage(`{"path":"a.txt"}`)})
		if ok || !strings.Contains(res.Output, `Hook "guard"`) {
			t.Fatalf("Read passed the gate: ok=%v %s", ok, res.Output)
		}
	}
	check := func(t *testing.T, req Request, bridge bool) {
		t.Helper()
		if bridge {
			b, err := f.d.BuildBridge(req)
			if err != nil {
				t.Fatal(err)
			}
			refused(t, b.Gate, req.SessionID)
			return
		}
		b, err := f.d.Build(req)
		if err != nil {
			t.Fatal(err)
		}
		refused(t, b.Gate, req.SessionID)
	}
	for _, k := range sharedTasksKinds() {
		t.Run(k.name, func(t *testing.T) { check(t, k.req(f), k.bridge) })
	}
	worker := f.seatWorker(t, "explore-aaaa111111")
	for name, web := range map[string]bool{"explore-project": false, "explore-web": true} {
		t.Run(name, func(t *testing.T) {
			req := worker
			req.ExploreWeb = web
			check(t, req, true)
		})
	}
}

func TestHookBlocksWorkflowInnerCalls(t *testing.T) {
	c := newWorkflowChat(t, agents.ApprovalModeFullAuto, map[string]string{"a.txt": "ic-metin"})
	// The run's inner gate is built when the script starts, from Deps as it is.
	hookOn(t, c.f.d, "Read")
	res := c.raw(`try { return await tools.Read({path: "a.txt"}) } catch (e) { return e.message }`)
	if !strings.Contains(res.Output, "guard") || strings.Contains(res.Output, "ic-metin") {
		t.Fatalf("%s", res.Output)
	}
}
