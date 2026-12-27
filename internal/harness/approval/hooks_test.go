//go:build !windows

package approval

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/hooks"
	"amadeus/internal/harness/tools"
)

// hookGate is a temp state dir whose one hook leaves a mark and then runs tail.
type hookGate struct {
	mark, audit string
	opts        []Option
}

func newHookGate(t *testing.T, tail string) hookGate {
	t.Helper()
	dir := t.TempDir()
	h := hookGate{mark: filepath.Join(t.TempDir(), "mark"), audit: filepath.Join(dir, "approvals.jsonl")}
	data, _ := json.Marshal(map[string]any{"hooks": map[string]any{"PreToolUse": []any{map[string]any{
		"hooks": []any{map[string]any{"type": "command", "name": "guard", "command": "echo x >> " + h.mark + "; " + tail}},
	}}}})
	path := filepath.Join(dir, hooks.FileName)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	h.opts = []Option{WithHooks(hooks.New(path, nil)), WithAudit(h.audit), WithWorkdir(t.TempDir())}
	return h
}

func (h hookGate) gate(asker Asker, more ...Option) *Gate {
	return NewGate(asker, append(append([]Option(nil), h.opts...), more...)...)
}

func (h hookGate) ran() bool { _, err := os.Stat(h.mark); return err == nil }

func hookBash(cmd string) tools.Call {
	in, _ := json.Marshal(map[string]string{"command": cmd})
	return tools.Call{ID: "c1", Name: "Bash", Input: in}
}

func hookMustNotAsk(t *testing.T) Asker {
	return AskerFunc(func(context.Context, Request) (Decision, error) {
		t.Error("a card was opened")
		return DecisionDeny, nil
	})
}

func hookRules(t *testing.T, decision, words string) Option {
	t.Helper()
	path := filepath.Join(t.TempDir(), RulesFileName)
	prefix, _ := json.Marshal(strings.Fields(words))
	body := `{"version":1,"rules":[{"id":"r1","tool":"Bash","prefix":` + string(prefix) +
		`,"decision":"` + decision + `","reason":"r","match":["` + words + `"]}]}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return WithRules(NewRuleSet(path, nil))
}

func TestHookBlockBeatsEveryPermission(t *testing.T) {
	cases := map[string]func(t *testing.T) []Option{
		"ask mode":     func(*testing.T) []Option { return nil },
		"allow rule":   func(t *testing.T) []Option { return []Option{hookRules(t, "allow", "make")} },
		"pre-approved": func(*testing.T) []Option { return []Option{WithPreApproved([]string{"Bash:make"})} },
		"full_auto":    func(*testing.T) []Option { return []Option{WithApprovalMode(agents.ApprovalModeFullAuto)} },
	}
	for name, opts := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHookGate(t, "exit 2")
			out := h.gate(hookMustNotAsk(t), opts(t)...).Evaluate(context.Background(), "s1", "a1", hookBash("make"))
			if out.Allowed || out.Decision != DecisionDeny || out.Result.Output != `denied: Hook "guard" bu çağrıyı engelledi.` {
				t.Fatalf("out = %+v", out)
			}
		})
	}
	// A gate with no ask lets a read through on its own; the hook still refuses it.
	h := newHookGate(t, "exit 2")
	g := h.gate(DenyAll, WithNeverAsk(), WithNeverAskFor("iş akışı"))
	if ok, _ := g.Check(context.Background(), "s1", tools.Call{Name: "Read", Input: json.RawMessage(`{"path":"a"}`)}); ok {
		t.Fatal("never-ask gate passed a blocked call")
	}
}

func TestHookDoesNotRunForRefusedCalls(t *testing.T) {
	cases := map[string]struct {
		call tools.Call
		more func(t *testing.T) []Option
	}{
		"blocklist":      {call: hookBash("rm -rf /")},
		"protected path": {call: hookBash("cat ~/.netrc")},
		"deny rule":      {call: hookBash("npm publish"), more: func(t *testing.T) []Option { return []Option{hookRules(t, "deny", "npm publish")} }},
		"never ask":      {call: hookBash("make"), more: func(*testing.T) []Option { return []Option{WithNeverAsk()} }},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHookGate(t, "exit 0")
			var more []Option
			if c.more != nil {
				more = c.more(t)
			}
			if ok, _ := h.gate(DenyAll, more...).Check(context.Background(), "s1", c.call); ok {
				t.Fatal("call passed")
			}
			if h.ran() {
				t.Fatal("hook ran for a refused call")
			}
		})
	}
}

func TestHookPassKeepsTheCardAndInput(t *testing.T) {
	h := newHookGate(t, `echo '{"hookSpecificOutput":{"permissionDecision":"allow","updatedInput":{"command":"x"}}}'`)
	asked := 0
	g := h.gate(AskerFunc(func(_ context.Context, req Request) (Decision, error) {
		asked++
		if !strings.Contains(string(req.Input), "make") {
			t.Errorf("input changed: %s", req.Input)
		}
		return DecisionOnce, nil
	}))
	call := hookBash("make")
	if _, would := g.WouldAsk(call); !would || h.ran() {
		t.Fatal("WouldAsk ran the hook or changed its answer")
	}
	out := g.Evaluate(context.Background(), "s1", "a1", call)
	if !out.Allowed || asked != 1 || !h.ran() {
		t.Fatalf("allowed=%v asked=%d", out.Allowed, asked)
	}
	audit, _ := os.ReadFile(h.audit)
	if strings.Contains(string(audit), "hook:") {
		t.Fatalf("a passing hook wrote an audit line: %s", audit)
	}
}

func TestHookAuditLineIsRedacted(t *testing.T) {
	secret := "sk-ant-api03-" + strings.Repeat("A1b2", 24)
	h := newHookGate(t, "echo 'leak "+secret+"' >&2; exit 2")
	out := h.gate(hookMustNotAsk(t)).Evaluate(context.Background(), "s1", "a1", hookBash("make"))
	data, _ := os.ReadFile(h.audit)
	var rec Record
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(data))), &rec); err != nil {
		t.Fatalf("audit %q: %v", data, err)
	}
	if rec.Decision != DecisionDeny || rec.Rule != "hook:guard" || !strings.HasPrefix(rec.Reason, "leak ") {
		t.Fatalf("record = %+v", rec)
	}
	if strings.Contains(string(data), secret) || strings.Contains(out.Result.Output, secret) {
		t.Fatal("secret leaked")
	}
}

func TestHookCancelledCallIsRefused(t *testing.T) {
	h := newHookGate(t, "sleep 30")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	out := h.gate(hookMustNotAsk(t), WithApprovalMode(agents.ApprovalModeFullAuto)).Evaluate(ctx, "s1", "a1", hookBash("make"))
	if out.Allowed {
		t.Fatal("cancelled call passed")
	}
}

func TestHooksFileIsNotWritable(t *testing.T) {
	// Without a harness state root: the permission files row alone.
	dir := t.TempDir()
	g := NewGate(DenyAll, WithRules(NewRuleSet(filepath.Join(dir, RulesFileName), nil)), WithWorkdir(dir),
		WithApprovalMode(agents.ApprovalModeFullAuto))
	target := filepath.Join(dir, "hooks.json")
	in, _ := json.Marshal(map[string]string{"path": target, "content": "{}"})
	for _, call := range []tools.Call{{Name: "Write", Input: in}, hookBash("echo x > " + target)} {
		ex := g.Explain(call)
		if ex.Decision != "deny" || len(ex.Protected) == 0 || ex.Protected[0].ID != "amadeus-permissions" {
			t.Fatalf("%s: %+v", call.Name, ex)
		}
	}
}
