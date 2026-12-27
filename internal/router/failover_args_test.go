package router

import (
	"context"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/receipt"
)

// Amadeus#27 1a: automatic same-provider-only failover removed the tier-3
// "any active account" fallback this test used to exercise (Brand:
// "claude" falling through to codex-1 once both claude accounts were
// exhausted - see router_test.go's TestRouteNeverCrossesBrandsWhenBrandExhausted).
// The one surviving way Route() can still reach a genuinely cross-brand
// candidate is an explicit pin (AccountID) to an account of a different
// brand than the request's own - a human's own deliberate configuration
// choice, not automatic failover, so 1a leaves it untouched (see
// docs/specs/01a-ayni-provider-failover-tasarim.md's own note on this
// edge case). This still exercises the exact same failoverArgs claude→
// codex translation, just through the pin instead of exhaustion-driven
// fallback.
func TestCrossBrandPermissionFallbackIsReadOnly(t *testing.T) {
	table := agents.New()
	if err := table.Add(agents.Agent{ID: "hera", Name: "Hera", Brand: "claude", AccountID: "codex-1"}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	exec := &fakeExecutor{byAccount: map[string]Result{
		"codex-1": {Stdout: "ok"},
	}}
	r := New(testPool(t), exec, receipt.NewWriter(t.TempDir()), WithAgents(table), withTestCodexHome(t))
	_, err := r.Route(context.Background(), Request{AgentID: "hera", Args: []string{"--permission-mode", "acceptEdits"}})
	if err != nil {
		t.Fatal(err)
	}
	if !equalSlices(exec.argCalls[0], []string{"--sandbox", "read-only", "--profile", "hera"}) {
		t.Fatal(exec.argCalls)
	}
}

func TestFailoverRejectsUnmappedOptions(t *testing.T) {
	for _, args := range [][]string{
		{"--model", "sonnet"}, {"--mcp-config", "tools.json"},
		{"--permission-mode"}, {"--permission-mode", "bypassPermissions"},
		{"--permission-mode", "acceptEdits", "--unknown"},
	} {
		if _, err := failoverArgs("claude", "codex", args); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}
