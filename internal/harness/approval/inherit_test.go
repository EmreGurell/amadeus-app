package approval

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

func inheritedBash() tools.Call {
	return tools.Call{Name: "Bash", Input: json.RawMessage(`{"command":"go build"}`)}
}

func TestInheritedFullAutoGateAllowsAndAuditsTheInheritance(t *testing.T) {
	audit := filepath.Join(t.TempDir(), "audit.jsonl")
	g := NewGate(DenyAll, WithAudit(audit), WithInheritedFullAuto(agents.ApprovalModeAsk))
	out := g.Evaluate(context.Background(), "room.child", "a1", inheritedBash())
	if !out.Allowed || out.Decision != DecisionAuto {
		t.Fatalf("inherited full_auto did not allow: %+v", out)
	}
	data, err := os.ReadFile(audit)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"reason":"mode:full_auto:inherited"`) {
		t.Fatalf("audit does not mark the inheritance: %s", data)
	}
}

func TestOwnFullAutoAuditStaysUnmarked(t *testing.T) {
	audit := filepath.Join(t.TempDir(), "audit.jsonl")
	g := NewGate(DenyAll, WithAudit(audit), WithApprovalMode(agents.ApprovalModeFullAuto))
	g.Evaluate(context.Background(), "s", "a1", inheritedBash())
	data, _ := os.ReadFile(audit)
	if strings.Contains(string(data), "inherited") || !strings.Contains(string(data), `"reason":"mode:full_auto"`) {
		t.Fatalf("own mode audit changed: %s", data)
	}
}

func TestInheritedFullAutoDoesNotWidenBlockedOrAppControl(t *testing.T) {
	g := NewGate(DenyAll, WithInheritedFullAuto(agents.ApprovalModeAsk))
	if g.modeAllows(Request{Tool: "Write", Risk: RiskBlocked}) {
		t.Fatal("RiskBlocked allowed by inherited full_auto")
	}
	if g.modeAllows(Request{Tool: tools.ToolAppChatMoveToProject, Risk: RiskWrite}) {
		t.Fatal("app-control write allowed by inherited full_auto")
	}
	call := tools.Call{Name: "Bash", Input: json.RawMessage(`{"command":"git push --force"}`)}
	if out := g.Evaluate(context.Background(), "s", "b1", call); out.Allowed {
		t.Fatalf("blocked command ran under inherited full_auto: %+v", out)
	}
}

func TestRevokeInheritedRestoresTheBaseModeOnly(t *testing.T) {
	g := NewGate(DenyAll, WithInheritedFullAuto(agents.ApprovalModeAsk))
	if _, asks := g.WouldAsk(inheritedBash()); asks {
		t.Fatal("inherited gate asks")
	}
	if !g.RevokeInherited() {
		t.Fatal("revoke reported nothing to do")
	}
	if _, asks := g.WouldAsk(inheritedBash()); !asks {
		t.Fatal("revoked gate still automatic")
	}
	if g.RevokeInherited() {
		t.Fatal("second revoke must be a no-op")
	}
	base := NewGate(DenyAll, WithApprovalMode(agents.ApprovalModeAutoRisky))
	if base.RevokeInherited() {
		t.Fatal("a gate with its own mode is not revocable")
	}
	own := NewGate(DenyAll, WithInheritedFullAuto(agents.ApprovalModeAutoRisky))
	own.RevokeInherited()
	if own.currentMode() != string(agents.ApprovalModeAutoRisky) {
		t.Fatalf("revoke fell to %q, want the agent's own auto_risky", own.currentMode())
	}
}

func TestBrokerRevokeInheritedDropsRunningGatesAndKeepsPendingFlow(t *testing.T) {
	b := NewBroker()
	g := NewGate(b, WithInheritedFullAuto(agents.ApprovalModeAsk))
	detach := b.AttachInheritedGate("room.child", g)
	defer detach()
	if applied, _ := b.SetChatMode("room.child", agents.ApprovalModeFullAuto); applied {
		t.Fatal("inherited gate must not be reachable through the chat mode path")
	}
	if n := b.RevokeInherited("room.child", "room.unknown"); n != 1 {
		t.Fatalf("revoked %d gates, want 1", n)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	done := make(chan Outcome, 1)
	go func() { done <- g.Evaluate(ctx, "room.child", "after-revoke", inheritedBash()) }()
	waitModePending(t, b, "after-revoke")
	if err := b.Decide("after-revoke", DecisionDeny); err != nil {
		t.Fatal(err)
	}
	if out := <-done; out.Allowed {
		t.Fatalf("call after revoke was automatic: %+v", out)
	}
	detach()
	if n := b.RevokeInherited("room.child"); n != 0 {
		t.Fatalf("detached gate revoked: %d", n)
	}
}
