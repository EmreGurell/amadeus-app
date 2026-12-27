package approval

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

// H6.3a fix round 3 (G2): a gate built WithNeverAsk cannot produce an ask for any
// tool, risk class or approval mode. What would open a card is refused on the
// spot, and no mode, grant or pre-approval lets a protected path through.

func TestNeverAskRefusesEveryProtectedReadInEveryMode(t *testing.T) {
	f := envFixture(t)
	paths := []string{".env", ".env.local", filepath.Join(f.root, ".env"), "envlink"}
	type modeCase struct {
		name string
		opts []Option
	}
	modes := []modeCase{
		{"ask", []Option{WithApprovalMode(agents.ApprovalModeAsk)}},
		{"auto_risky", []Option{WithApprovalMode(agents.ApprovalModeAutoRisky)}},
		{"full_auto", []Option{WithApprovalMode(agents.ApprovalModeFullAuto)}},
		{"inherited full_auto", []Option{WithInheritedFullAuto(agents.ApprovalModeAsk)}},
		{"full_auto + pre-approved", []Option{WithApprovalMode(agents.ApprovalModeFullAuto), WithPreApproved([]string{"Read:*"})}},
	}
	for _, mc := range modes {
		for _, tool := range []string{tools.ToolRead, tools.ToolReadMediaFile, "read_file"} {
			for _, path := range paths {
				asker := &recordingAsker{decision: DecisionAlways}
				opts := append([]Option{WithWorkdir(f.root), WithNeverAsk()}, mc.opts...)
				g := NewGate(asker, opts...)
				c := readCall(t, tool, path)
				if _, would := g.WouldAsk(c); would {
					t.Fatalf("%s %s %s: the turn would stop for a card", mc.name, tool, path)
				}
				out := g.Evaluate(context.Background(), "s", "ap", c)
				if out.Allowed {
					t.Fatalf("%s %s %s: let through", mc.name, tool, path)
				}
				if asker.count() != 0 {
					t.Fatalf("%s %s %s: a card was opened", mc.name, tool, path)
				}
				if len(g.SessionGrants()) != 0 {
					t.Fatalf("%s %s %s: left a grant: %v", mc.name, tool, path, g.SessionGrants())
				}
			}
		}
	}
}

func TestNeverAskStillLetsAPlainReadThrough(t *testing.T) {
	f := envFixture(t)
	for _, mode := range []agents.ApprovalMode{agents.ApprovalModeAsk, agents.ApprovalModeAutoRisky, agents.ApprovalModeFullAuto} {
		asker := &recordingAsker{decision: DecisionDeny}
		g := NewGate(asker, WithApprovalMode(mode), WithWorkdir(f.root), WithNeverAsk())
		for _, name := range []string{"a.txt", ".env.example"} {
			if out := g.Evaluate(context.Background(), "s", "ap", readCall(t, tools.ToolRead, name)); !out.Allowed {
				t.Fatalf("%s %s: %+v", mode, name, out)
			}
		}
	}
}

// Anything that is not a read and would need a person (a write, a shell command,
// an unknown tool) is refused too, in full_auto as in ask: the gate has no ask.
func TestNeverAskRefusesWhatNeedsAPerson(t *testing.T) {
	f := envFixture(t)
	for _, mode := range []agents.ApprovalMode{agents.ApprovalModeAsk, agents.ApprovalModeAutoRisky, agents.ApprovalModeFullAuto} {
		for _, c := range []tools.Call{
			call(t, "bash", map[string]any{"command": "touch x && rm -rf y"}),
			call(t, tools.ToolWrite, map[string]any{"path": "n.txt", "content": "x"}),
			call(t, "SomeUnknownTool", map[string]any{}),
		} {
			asker := &recordingAsker{decision: DecisionAlways}
			g := NewGate(asker, WithApprovalMode(mode), WithWorkdir(f.root), WithNeverAsk(), WithPreApproved([]string{"Bash:*", "Write:*"}))
			if out := g.Evaluate(context.Background(), "s", "ap", c); out.Allowed || asker.count() != 0 {
				t.Fatalf("%s %s: allowed=%v asked=%d", mode, c.Name, out.Allowed, asker.count())
			}
		}
	}
}

// An ask rule of the person's rules file is a refusal here, not a card.
func TestNeverAskTurnsAnAskRuleIntoARefusal(t *testing.T) {
	f := envFixture(t)
	path := filepath.Join(t.TempDir(), RulesFileName)
	if err := os.WriteFile(path, []byte(`{"version":1,"rules":[{"id":"sor-grep","tool":"Grep","decision":"ask","reason":"önce sor"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	asker := &recordingAsker{decision: DecisionAlways}
	g := NewGate(asker, WithRules(NewRuleSet(path, nil)), WithApprovalMode(agents.ApprovalModeFullAuto), WithWorkdir(f.root), WithNeverAsk())
	c := call(t, tools.ToolGrep, map[string]any{"pattern": "x"})
	if _, would := g.WouldAsk(c); would {
		t.Fatal("would ask")
	}
	out := g.Evaluate(context.Background(), "s", "ap", c)
	if out.Allowed || asker.count() != 0 || !strings.Contains(out.Result.Output, "onay") {
		t.Fatalf("%+v asked=%d", out, asker.count())
	}
}

// The cards a tool opens itself (Confirm, ConfirmAs) are refused as well.
func TestNeverAskRefusesAToolsOwnCard(t *testing.T) {
	asker := &recordingAsker{decision: DecisionAlways}
	g := NewGate(asker, WithApprovalMode(agents.ApprovalModeFullAuto), WithNeverAsk())
	out := g.Confirm(context.Background(), "s", tools.Call{ID: "c", Name: "CreateGoal"}, "hedef")
	if out.Allowed || asker.count() != 0 {
		t.Fatalf("%+v asked=%d", out, asker.count())
	}
	out = g.ConfirmUnsandboxed(context.Background(), "s", tools.Call{ID: "c", Name: "Bash"}, "dışarıda")
	if out.Allowed || asker.count() != 0 {
		t.Fatalf("%+v asked=%d", out, asker.count())
	}
}
