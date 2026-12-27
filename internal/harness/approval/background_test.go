package approval

import (
	"context"
	"reflect"
	"testing"

	"amadeus/internal/agents"
)

// TestBashClassifyWithoutBackgroundIsPinned pins what a Bash call WITHOUT
// run_in_background classifies to. Written before H2.4 touched Classify and
// run against the old code: the flag must not move a byte of the signature
// (the key every stored grant matches on) or of the summary a card shows.
func TestBashClassifyWithoutBackgroundIsPinned(t *testing.T) {
	cases := []struct {
		args map[string]any
		want Request
	}{
		{
			args: map[string]any{"command": "go test ./..."},
			want: Request{Tool: "Bash", Risk: RiskExec, Summary: "go test ./...", Signatures: []string{"Bash:go test"}},
		},
		{
			args: map[string]any{"command": "npm run build && git commit -m x", "description": "derle", "timeout_ms": 5000},
			want: Request{Tool: "Bash", Risk: RiskExec, Summary: "npm run build && git commit -m x",
				Signatures: []string{"Bash:npm run", "Bash:git commit"}},
		},
		{
			args: map[string]any{"command": "ls -la", "workdir": "alt dizin"},
			want: Request{Tool: "Bash", Risk: RiskExec, Summary: `[dizin: "alt dizin"] ls -la`, Signatures: []string{"Bash:ls"},
				Command: "ls -la", CommandWorkdir: "alt dizin"},
		},
		{
			args: map[string]any{"command": "go test ./...", "run_in_background": false},
			want: Request{Tool: "Bash", Risk: RiskExec, Summary: "go test ./...", Signatures: []string{"Bash:go test"}},
		},
	}
	for _, tc := range cases {
		got := Classify(call(t, "Bash", tc.args))
		got.Input = nil
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Classify(%v)\n got  %#v\n want %#v", tc.args, got, tc.want)
		}
	}
}

// A background call is marked on the card; its signature is the command's,
// byte for byte, so a grant for `go test` covers it in the background too.
func TestBashBackgroundSummaryAndSignature(t *testing.T) {
	plain := Classify(call(t, "Bash", map[string]any{"command": "npm run dev"}))
	bg := Classify(call(t, "Bash", map[string]any{"command": "npm run dev", "run_in_background": true}))
	if bg.Summary != "[arka planda] npm run dev" || bg.Command != "npm run dev" || bg.CommandWorkdir != "" {
		t.Fatalf("background request = %#v", bg)
	}
	if !reflect.DeepEqual(bg.Signatures, plain.Signatures) || bg.Risk != RiskExec {
		t.Fatalf("signatures %v vs %v", bg.Signatures, plain.Signatures)
	}
	withDir := Classify(call(t, "Bash", map[string]any{"command": "npm run dev", "workdir": "web", "run_in_background": true}))
	if withDir.Summary != `[dizin: "web"] [arka planda] npm run dev` || withDir.Command != "npm run dev" || withDir.CommandWorkdir != "web" {
		t.Fatalf("background request with workdir = %#v", withDir)
	}
	if blocked := Classify(call(t, "Bash", map[string]any{"command": "rm -rf /", "run_in_background": true})); blocked.Risk != RiskBlocked {
		t.Fatalf("blocklisted command in the background: %#v", blocked)
	}
}

// RiskyIn judges the command, not the marked summary: a risky command stays
// risky in the background, a harmless one stays automatic under auto_risky.
func TestBashBackgroundRiskUnderAutoRisky(t *testing.T) {
	for _, tc := range []struct {
		command string
		auto    bool
	}{
		{"go test ./...", true},
		{"rm note.md", false},
	} {
		for _, args := range []map[string]any{
			{"command": tc.command, "run_in_background": true},
			{"command": tc.command, "run_in_background": true, "workdir": "."},
		} {
			asker := &recordingAsker{decision: DecisionDeny}
			g := NewGate(asker, WithApprovalMode(agents.ApprovalModeAutoRisky), WithWorkdir(t.TempDir()))
			_, asks := g.WouldAsk(call(t, "Bash", args))
			out := g.Evaluate(context.Background(), "s", "p", call(t, "Bash", args))
			if asks == tc.auto || out.Allowed != tc.auto {
				t.Fatalf("%v: asks=%v allowed=%v, want automatic=%v", args, asks, out.Allowed, tc.auto)
			}
		}
	}
}

// Monitor and TaskStop never raise a card, in any mode.
func TestJobToolsNeverAsk(t *testing.T) {
	for _, name := range []string{"Monitor", "TaskStop"} {
		req := Classify(call(t, name, map[string]any{"job_id": "bg-123456"}))
		if req.NeedsApproval() || req.Risk != RiskNone {
			t.Fatalf("%s needs approval: %#v", name, req)
		}
		for _, mode := range []agents.ApprovalMode{agents.ApprovalModeAsk, agents.ApprovalModeAutoRisky, agents.ApprovalModeFullAuto} {
			asker := &recordingAsker{decision: DecisionDeny}
			g := NewGate(asker, WithApprovalMode(mode))
			if _, asks := g.WouldAsk(call(t, name, map[string]any{"job_id": "bg-123456"})); asks {
				t.Fatalf("%s asks in %s", name, mode)
			}
			if out := g.Evaluate(context.Background(), "s", "p", call(t, name, map[string]any{})); !out.Allowed || asker.count() != 0 {
				t.Fatalf("%s in %s: allowed=%v asked=%d", name, mode, out.Allowed, asker.count())
			}
		}
	}
}
