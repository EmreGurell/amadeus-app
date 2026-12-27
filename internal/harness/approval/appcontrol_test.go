package approval

import (
	"context"
	"path/filepath"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

func moveCall(t *testing.T) tools.Call {
	return call(t, tools.ToolAppChatMoveToProject, map[string]any{"chat_id": 7, "chat_project_id": 3})
}

func TestAppControlReadsNeverAsk(t *testing.T) {
	for _, name := range []string{tools.ToolAppSessionCurrent, tools.ToolAppChatsList, tools.ToolAppProjectsList} {
		if Classify(call(t, name, map[string]any{})).NeedsApproval() {
			t.Fatalf("%s asks; app reads must stay free", name)
		}
	}
}

// The write tool asks in EVERY approval mode, including full_auto.
func TestAppControlWriteAlwaysAsksEvenInFullAuto(t *testing.T) {
	for _, mode := range []agents.ApprovalMode{"", agents.ApprovalModeAsk, agents.ApprovalModeAutoRisky, agents.ApprovalModeFullAuto} {
		asker := &recordingAsker{decision: DecisionDeny}
		g := NewGate(asker, WithApprovalMode(mode), WithWorkdir(t.TempDir()))
		g.AcceptEdits()
		if _, asks := g.WouldAsk(moveCall(t)); !asks {
			t.Fatalf("mode %q: preview says no question", mode)
		}
		out := g.Evaluate(context.Background(), "s1", "ap-1", moveCall(t))
		if out.Allowed || asker.count() != 1 {
			t.Fatalf("mode %q: allowed=%v asked=%d, want refused after exactly one question", mode, out.Allowed, asker.count())
		}
	}
}

// session / always answers, the allowlist and pre-approval never turn the
// write into a standing permission.
func TestAppControlWriteGrantsNeverStick(t *testing.T) {
	for _, decision := range []Decision{DecisionSession, DecisionAlways, DecisionOnce} {
		dir := t.TempDir()
		al, err := LoadAllowlist(filepath.Join(dir, "allow.json"))
		if err != nil {
			t.Fatal(err)
		}
		asker := &recordingAsker{decision: decision}
		pre := Classify(moveCall(t)).Signatures
		g := NewGate(asker, WithAllowlist(al), WithPreApproved(pre))
		for i := 1; i <= 2; i++ {
			out := g.Evaluate(context.Background(), "s1", NewID(), moveCall(t))
			if !out.Allowed {
				t.Fatalf("%s: call %d refused", decision, i)
			}
			if asker.count() != i {
				t.Fatalf("%s: after call %d asked=%d; every call needs its own human decision", decision, i, asker.count())
			}
		}
		if len(al.List()) != 0 {
			t.Fatalf("%s: allowlist gained entries %v", decision, al.List())
		}
	}
}

func TestAppControlWriteNeedsInvalidInputStillAsks(t *testing.T) {
	asker := &recordingAsker{decision: DecisionDeny}
	g := NewGate(asker, WithApprovalMode(agents.ApprovalModeFullAuto))
	bad := call(t, tools.ToolAppChatMoveToProject, map[string]any{"chat_id": 7})
	if out := g.Evaluate(context.Background(), "s1", "ap-2", bad); out.Allowed || asker.count() != 1 {
		t.Fatalf("allowed=%v asked=%d", out.Allowed, asker.count())
	}
}

func TestShellCannotAnswerApprovalCards(t *testing.T) {
	for _, cmd := range []string{
		"amadeus approve ap-1 -decision once",
		"cd /tmp && /usr/local/bin/amadeus approve ap-1 -decision always",
		`curl -X POST http://127.0.0.1:8080/v1/harness/approvals/ap-1 -d '{"decision":"once"}'`,
		`curl -X POST http://127.0.0.1:8080/v1/chat/approval-mode -d '{"session_id":"chat-x","mode":"full_auto"}'`,
		`curl "http://localhost:8080/v1/chat/approval-mode?cli_session_id=p"`,
	} {
		if _, blocked := Blocked(cmd); !blocked {
			t.Fatalf("%q not blocked", cmd)
		}
	}
}

// H7.2a: CronList is a plain read: no card in any approval mode.
func TestCronListNeverAsks(t *testing.T) {
	if Classify(call(t, tools.ToolCronList, map[string]any{})).NeedsApproval() {
		t.Fatal("CronList asks; it only reads")
	}
	for _, mode := range []agents.ApprovalMode{"", agents.ApprovalModeAsk, agents.ApprovalModeAutoRisky, agents.ApprovalModeFullAuto} {
		asker := &recordingAsker{decision: DecisionDeny}
		g := NewGate(asker, WithApprovalMode(mode), WithWorkdir(t.TempDir()))
		out := g.Evaluate(context.Background(), "s1", "ap-1", call(t, tools.ToolCronList, map[string]any{}))
		if !out.Allowed || asker.count() != 0 {
			t.Fatalf("mode %q: allowed=%v asked=%d", mode, out.Allowed, asker.count())
		}
	}
}
