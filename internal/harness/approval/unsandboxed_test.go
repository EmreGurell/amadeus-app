package approval

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/sandbox"
	"amadeus/internal/harness/tools"
)

// H5.2e: the card in front of one Bash command outside the cage. A card in every
// approval mode (full_auto included), once-only, nothing left standing, and the
// audit line says the cage was bypassed.

func unsandboxedCall() tools.Call {
	in, _ := json.Marshal(map[string]any{"command": "touch /x", "unsandboxed": true})
	return tools.Call{ID: "u1", Name: tools.ToolBash, Input: in}
}

func TestUnsandboxedCardAsksInEveryModeAndLeavesNothingStanding(t *testing.T) {
	t.Cleanup(func() { sandbox.Configure(sandbox.Config{}) })
	defer sandbox.SetProbeForTest(func() (bool, string) { return true, "" })()
	sandbox.Configure(sandbox.Config{Mode: sandbox.Auto})

	dir := t.TempDir()
	allow, err := LoadAllowlist(filepath.Join(dir, "allowlist.json"))
	if err != nil {
		t.Fatal(err)
	}
	audit := filepath.Join(dir, "approvals.jsonl")
	for _, mode := range []agents.ApprovalMode{"", agents.ApprovalModeAsk, agents.ApprovalModeAutoRisky, agents.ApprovalModeFullAuto} {
		var asked []Request
		g := NewGate(AskerFunc(func(_ context.Context, r Request) (Decision, error) {
			asked = append(asked, r)
			return DecisionAlways, nil // even "always allow" must not stick
		}), WithApprovalMode(mode), WithAllowlist(allow), WithAudit(audit),
			WithPreApproved([]string{tools.ToolBash + ":touch", tools.ToolBash + ":*"}))
		for i := 0; i < 2; i++ {
			out := g.ConfirmUnsandboxed(context.Background(), "s", unsandboxedCall(), "Güvenlik kafesinin dışında çalıştırılsın mı?")
			if !out.Allowed {
				t.Fatalf("mode %q, %d: %+v", mode, i, out)
			}
		}
		if len(asked) != 2 {
			t.Fatalf("mode %q: asked %d times, want a card each time", mode, len(asked))
		}
		if r := asked[0]; !OnceOnly(r) || r.Rule != UnsandboxedRule || r.Tool != UnsandboxedTool {
			t.Fatalf("mode %q: card %+v", mode, r)
		}
		if len(allow.List()) != 0 || len(g.SessionGrants()) != 0 {
			t.Fatalf("mode %q: always left something standing: %+v %v", mode, allow.List(), g.SessionGrants())
		}
	}
	lines := sandboxAuditRecords(t, audit)
	if len(lines) == 0 {
		t.Fatal("no audit lines")
	}
	for _, l := range lines {
		if l.Rule != UnsandboxedRule || l.Sandbox != "bypassed" || l.Decision == DecisionDeny {
			t.Fatalf("audit line %+v: want rule %q, sandbox bypassed, an approval", l, UnsandboxedRule)
		}
	}
}

func TestUnsandboxedCardRefusedIsAuditedWithoutBypass(t *testing.T) {
	t.Cleanup(func() { sandbox.Configure(sandbox.Config{}) })
	defer sandbox.SetProbeForTest(func() (bool, string) { return true, "" })()
	sandbox.Configure(sandbox.Config{Mode: sandbox.Auto})
	audit := filepath.Join(t.TempDir(), "approvals.jsonl")
	g := NewGate(AskerFunc(func(context.Context, Request) (Decision, error) { return DecisionDeny, nil }),
		WithApprovalMode(agents.ApprovalModeFullAuto), WithAudit(audit))
	if out := g.ConfirmUnsandboxed(context.Background(), "s", unsandboxedCall(), "x"); out.Allowed {
		t.Fatalf("a refusal was allowed: %+v", out)
	}
	lines := sandboxAuditRecords(t, audit)
	if len(lines) != 1 || lines[0].Decision != DecisionDeny || lines[0].Sandbox == "bypassed" {
		t.Fatalf("audit %+v", lines)
	}
}

func TestUnsandboxedCardIsNotAnsweredByTheBrokerForAMode(t *testing.T) {
	b := NewBroker()
	gate := NewGate(b, WithApprovalMode(agents.ApprovalModeFullAuto))
	defer b.AttachChatGate("s", gate)()
	done := make(chan Outcome, 1)
	go func() { done <- gate.ConfirmUnsandboxed(context.Background(), "s", unsandboxedCall(), "x") }()
	p := waitForPending(t, b, 1)
	if err := b.Decide(p[0].ID, DecisionOnce); err != nil {
		t.Fatal(err)
	}
	if out := <-done; !out.Allowed || out.Decision != DecisionOnce {
		t.Fatalf("%+v", out)
	}
}

// The gate's earlier checks decide before Bash ever reaches its own card: a
// blocklisted command with unsandboxed set is refused with no card at all, and
// a deny rule still refuses (the tool is never run, so it never asks).
func TestBlockedCommandWithUnsandboxedIsRefusedBeforeAnyCard(t *testing.T) {
	asked := 0
	g := NewGate(AskerFunc(func(context.Context, Request) (Decision, error) { asked++; return DecisionOnce, nil }),
		WithApprovalMode(agents.ApprovalModeFullAuto))
	in, _ := json.Marshal(map[string]any{"command": "rm -rf /", "unsandboxed": true})
	ok, res := g.Check(context.Background(), "s", tools.Call{ID: "b", Name: tools.ToolBash, Input: in})
	if ok || !res.IsError {
		t.Fatalf("a blocklisted command passed: ok=%v %+v", ok, res)
	}
	if asked != 0 {
		t.Fatalf("a card opened for a blocklisted command (%d)", asked)
	}
}
