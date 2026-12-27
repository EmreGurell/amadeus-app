package approval

// K2/K4 fix 2: a gate that does not know where its turns end (a raw /v1/mcp
// session, WithoutTurnReads) remembers no approved environment file read:
// every read asks. A gate that does (the default: one gate per turn, or a
// caller that calls ForgetTurnReads at each turn) keeps the same-turn memory.
//
// Nothing here runs a shell command: every command is only parsed.

import (
	"context"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

func TestFix2GateWithoutTurnBoundaryAsksEveryRead(t *testing.T) {
	f := envFixture(t)
	asker := &recordingAsker{decision: DecisionOnce}
	g := NewGate(asker, WithApprovalMode(agents.ApprovalModeFullAuto), WithWorkdir(f.root), WithoutTurnReads())
	ctx := context.Background()
	for i, c := range []tools.Call{
		readCall(t, tools.ToolRead, ".env"),
		readCall(t, tools.ToolRead, ".env"),
		bashCall(t, "cat .env"),
		call(t, tools.ToolEdit, map[string]any{"path": ".env", "old_string": "x", "new_string": "y"}),
		readCall(t, tools.ToolRead, ".env"),
	} {
		if _, ask := g.WouldAsk(c); !ask {
			t.Fatalf("call %d (%s): WouldAsk says no card", i+1, c.Input)
		}
		before := asker.count()
		g.Evaluate(ctx, "s", "f2", c)
		if asker.count() != before+1 {
			t.Fatalf("call %d (%s): no card", i+1, c.Input)
		}
	}
	if len(g.SessionGrants()) != 0 {
		t.Fatalf("env cards left session grants: %v", g.SessionGrants())
	}
}

// (c) The native turn's gate (default options) still remembers within the
// turn, and ForgetTurnReads still ends it.
func TestFix2DefaultGateStillRemembersWithinTheTurn(t *testing.T) {
	f := envFixture(t)
	asker := &recordingAsker{decision: DecisionOnce}
	g := NewGate(asker, WithApprovalMode(agents.ApprovalModeFullAuto), WithWorkdir(f.root))
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if out := g.Evaluate(ctx, "s", "f2", readCall(t, tools.ToolRead, ".env")); !out.Allowed || asker.count() != 1 {
			t.Fatalf("read %d: %+v, cards %d; want one card for the turn", i+1, out, asker.count())
		}
	}
	g.ForgetTurnReads()
	if out := g.Evaluate(ctx, "s", "f2", readCall(t, tools.ToolRead, ".env")); !out.Allowed || asker.count() != 2 {
		t.Fatalf("next turn: %+v, cards %d; want a new card", out, asker.count())
	}
}
