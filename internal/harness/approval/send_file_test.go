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

// H7.3c-1: the call itself opens no card in any mode (the tool opens its own,
// ConfirmAs), and ReadRules is what the gate says of reading a file.

func TestSendFileToUserIsReadOnly(t *testing.T) {
	c := call(t, tools.ToolSendFileToUser, map[string]any{"paths": []string{"a.txt"}})
	for _, mode := range []agents.ApprovalMode{"", agents.ApprovalModeAsk, agents.ApprovalModeAutoRisky, agents.ApprovalModeFullAuto} {
		g := NewGate(nil, WithApprovalMode(mode))
		if _, ask := g.WouldAsk(c); ask {
			t.Fatalf("%q: the gate would ask", mode)
		}
		if out := g.Evaluate(context.Background(), "s", "a1", c); !out.Allowed {
			t.Fatalf("%q: %+v", mode, out)
		}
	}
}

func TestReadRules(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("A=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	wd, err := tools.NewWorkdir(root)
	if err != nil {
		t.Fatal(err)
	}
	c := call(t, tools.ToolSendFileToUser, map[string]any{"paths": []string{"a.txt"}})
	gate := func(rules string) (*Gate, string) {
		audit := filepath.Join(t.TempDir(), "audit.jsonl")
		rs, _ := ruleSetFrom(t, rules)
		return NewGate(AskerFunc(func(context.Context, Request) (Decision, error) {
			t.Fatal("ReadRules asked")
			return DecisionDeny, nil
		}), WithPathAccess(wd), WithRules(rs), WithWorkdir(root), WithAudit(audit), WithApprovalMode(agents.ApprovalModeFullAuto)), audit
	}

	g, _ := gate(`[]`)
	if v := g.ReadRules("s", c, "a.txt", true); v != (tools.ReadVerdict{}) {
		t.Fatalf("no rule: %+v", v)
	}
	// An environment file's card (K4) is a reason found at the path.
	if v := g.ReadRules("s", c, ".env", true); v.Found == "" || v.Ask != "" || v.Denied != nil || v.Blocked != nil {
		t.Fatalf(".env: %+v", v)
	}
	// What the path policy refuses, Read's reason.
	if v := g.ReadRules("s", c, ".ssh/config", true); v.Blocked == nil || !strings.Contains(v.Blocked.Output, "gizli dosya") {
		t.Fatalf(".ssh: %+v", v)
	}

	g, audit := gate(`[{"id":"no-read","tool":"Read","decision":"deny","reason":"okuma yok"}]`)
	for _, path := range []string{"a.txt", "a.png"} {
		if v := g.ReadRules("s", c, path, false); v.Denied == nil || !strings.Contains(v.Denied.Output, "no-read") {
			t.Fatalf("deny Read, %s: %+v", path, v)
		}
	}
	line, err := os.ReadFile(audit)
	if err != nil || !strings.Contains(string(line), `"rule":"no-read"`) || !strings.Contains(string(line), tools.ToolSendFileToUser) {
		t.Fatalf("audit %s (%v)", line, err)
	}

	// ReadMediaFile's rules are about images.
	g, _ = gate(`[{"id":"no-media","tool":"ReadMediaFile","decision":"deny","reason":"görsel yok"}]`)
	if v := g.ReadRules("s", c, "a.txt", false); v.Denied != nil {
		t.Fatalf("a text file met ReadMediaFile's rule: %+v", v)
	}
	for _, path := range []string{"a.png", "B.JPEG"} {
		if v := g.ReadRules("s", c, path, false); v.Denied == nil {
			t.Fatalf("%s passed ReadMediaFile's deny rule", path)
		}
	}

	g, _ = gate(`[{"id":"ask-read","tool":"Read","decision":"ask","reason":"okumadan sor"}]`)
	// A path that is not there, one that is, and one the path policy refuses
	// for what it points to: the rule is told for each (fix round 1).
	if err := os.WriteFile(filepath.Join(root, "var.txt"), []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "disari")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"a.txt", "var.txt", "disari"} {
		for _, look := range []bool{false, true} {
			v := g.ReadRules("s", c, path, look)
			if !strings.Contains(v.Ask, "ask-read") || !strings.Contains(v.Ask, "okumadan sor") || v.Denied != nil || (v.Blocked != nil) != (look && path == "disari") {
				t.Fatalf("ask, %s, look %v: %+v", path, look, v)
			}
		}
	}
}

// The tool's card: opened in full_auto too, once-only, and an always answer
// leaves nothing behind.
func TestConfirmAsIsOnceOnlyInEveryMode(t *testing.T) {
	var asked []Request
	g := NewGate(AskerFunc(func(_ context.Context, r Request) (Decision, error) {
		asked = append(asked, r)
		return DecisionAlways, nil
	}), WithApprovalMode(agents.ApprovalModeFullAuto))
	c := call(t, tools.ToolSendFileToUser, map[string]any{"paths": []string{"/x/a.txt"}})
	for i := 1; i <= 2; i++ {
		if out := g.ConfirmAs(context.Background(), "s", SendFileRule, RiskPathRead, c, "gönder"); !out.Allowed || len(asked) != i {
			t.Fatalf("%d: %+v, asked %d", i, out, len(asked))
		}
	}
	if r := asked[0]; !OnceOnly(r) || r.Rule != SendFileRule || r.Risk != RiskPathRead || r.Tool != tools.ToolSendFileToUser || r.Summary != "gönder" {
		t.Fatalf("request %+v", r)
	}
	if grants := g.SessionGrants(); len(grants) != 0 {
		t.Fatalf("grants %v", grants)
	}
}
