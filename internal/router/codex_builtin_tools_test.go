package router

import (
	"context"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/receipt"
)

// K3: Codex's own tools are switched off only on a bridged turn (httpapi's
// codexBridgeIsolationArgs). A Codex turn without the bridge (a chat with no
// session record, the task queue, /v1/run) is called to work with them, so
// the router adds none of those settings itself.
func TestUnbridgedCodexTurnKeepsCodexBuiltinTools(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	pool := testPool(t)
	roster := agents.New()
	if err := roster.Add(agents.Agent{ID: "codex-agent", Name: "Codex agent", Brand: "codex"}); err != nil {
		t.Fatal(err)
	}
	exec := newFakeStreamExecutor()
	exec.eventsByAccount["codex-1"] = []StreamEvent{{Type: "done"}}
	exec.byAccount["codex-1"] = Result{ExitCode: 0}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(roster), withTestCodexHome(t))
	if err := r.RouteStream(context.Background(), StreamRequest{AgentID: "codex-agent", Prompt: "hi"}, func(StreamEvent) {}); err != nil {
		t.Fatalf("RouteStream: %v", err)
	}
	joined := strings.Join(exec.lastArgs, " ")
	for _, key := range []string{"features.shell_tool", "features.view_image", "web_search"} {
		if strings.Contains(joined, key) {
			t.Fatalf("unbridged Codex argv carries %s: %q", key, exec.lastArgs)
		}
	}
}
