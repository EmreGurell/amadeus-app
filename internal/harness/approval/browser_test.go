package approval

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

// H9.1b: the call itself opens no card, and the card BrowserAct opens is a
// person's in every mode, with no standing permission left behind.
func TestBrowserActCardIsAPersonsInEveryMode(t *testing.T) {
	for _, mode := range []agents.ApprovalMode{agents.ApprovalModeAsk, agents.ApprovalModeAutoRisky, agents.ApprovalModeFullAuto} {
		asked := 0
		g := NewGate(AskerFunc(func(_ context.Context, r Request) (Decision, error) {
			asked++
			if r.Rule != BrowserRule || !OnceOnly(r) {
				t.Errorf("%s: %+v", mode, r)
			}
			return DecisionAlways, nil
		}), WithApprovalMode(mode))
		call := tools.Call{ID: "c", Name: tools.ToolBrowserAct, Input: json.RawMessage(`{"action":"click","element":1}`)}
		if ok, res := g.Check(context.Background(), "s", call); !ok || asked != 0 {
			t.Fatalf("%s: %v %+v, asked %d", mode, ok, res, asked)
		}
		for i := 1; i <= 2; i++ {
			if out := g.ConfirmAs(context.Background(), "s", BrowserRule, RiskExternal, call, "Site: a.com"); !out.Allowed || asked != i {
				t.Fatalf("%s: %+v, asked %d", mode, out, asked)
			}
		}
		if len(g.SessionGrants()) != 0 {
			t.Fatal(g.SessionGrants())
		}
	}
}

// H9.1c-2: a download is written where the person's rules let Write write.
func TestWriteRefused(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wd, err := tools.NewWorkdir(root)
	if err != nil {
		t.Fatal(err)
	}
	c := tools.Call{ID: "c", Name: tools.ToolBrowserAct, Input: json.RawMessage(`{"action":"download","element":1}`)}
	for _, r := range []struct {
		rules, path string
		refused     bool
	}{
		{`[]`, "indirilenler/a.pdf", false},
		{`[]`, ".ssh/config", true},
		{`[{"id":"no-write","tool":"Write","decision":"deny","reason":"yazma yok"}]`, "indirilenler/a.pdf", true},
		{`[{"id":"ask-write","tool":"Write","decision":"ask","reason":"sor"}]`, "indirilenler/a.pdf", false},
	} {
		rs, _ := ruleSetFrom(t, r.rules)
		g := NewGate(AskerFunc(func(context.Context, Request) (Decision, error) {
			t.Fatal("asked")
			return DecisionDeny, nil
		}), WithPathAccess(wd), WithRules(rs), WithWorkdir(root))
		if got := g.WriteRefused("s", c, r.path); (got != nil) != r.refused || (got != nil && !got.IsError) {
			t.Errorf("%s %s: %+v", r.rules, r.path, got)
		}
	}
}
