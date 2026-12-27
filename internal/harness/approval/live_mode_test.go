package approval

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

func waitModePending(t *testing.T, b *Broker, id string) {
	t.Helper()
	timeout := time.After(3 * time.Second)
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		for _, req := range b.Pending() {
			if req.ID == id {
				return
			}
		}
		select {
		case <-timeout:
			t.Fatal("call did not wait")
		case <-ticker.C:
		}
	}
}

func TestSetModeRejectsInvalidAndConcurrentReads(t *testing.T) {
	g := NewGate(DenyAll)
	for _, mode := range []agents.ApprovalMode{"", "invalid"} {
		if g.SetMode(mode) == nil {
			t.Fatal("invalid mode accepted")
		}
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Go(func() {
			for range 100 {
				for _, mode := range []agents.ApprovalMode{agents.ApprovalModeAsk, agents.ApprovalModeAutoRisky, agents.ApprovalModeFullAuto} {
					if err := g.SetMode(mode); err != nil {
						t.Error(err)
					}
					c := tools.Call{Name: "Bash", Input: json.RawMessage(`{"command":"go build"}`)}
					g.WouldAsk(c)
					g.Evaluate(context.Background(), "s", NewID(), c)
				}
			}
		})
	}
	wg.Wait()
}

func TestLiveModeCrossingAskInsertionPreservesDecidingMode(t *testing.T) {
	broker := NewBroker()
	entered, release := make(chan struct{}), make(chan struct{})
	g := NewGate(AskerFunc(func(ctx context.Context, req Request) (Decision, error) {
		close(entered)
		<-release
		return broker.Ask(ctx, req)
	}), WithAudit(filepath.Join(t.TempDir(), "audit.jsonl")))
	defer broker.AttachChatGate("chat", g)()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	done := make(chan Outcome, 1)
	go func() {
		done <- g.Evaluate(ctx, "chat", "crossing", tools.Call{Name: "Bash", Input: json.RawMessage(`{"command":"go build"}`)})
	}()
	<-entered
	if applied, err := broker.SetChatMode("chat", agents.ApprovalModeFullAuto); err != nil || !applied {
		t.Fatal("mode not applied")
	}
	close(release)
	select {
	case out := <-done:
		if !out.Allowed || out.Decision != DecisionAuto {
			t.Fatalf("crossing call stuck: %+v", out)
		}
	case <-ctx.Done():
		t.Fatal("crossing call left pending")
	}
	if len(broker.Pending()) != 0 || len(g.automatic) != 0 {
		t.Fatal("waiter or automation metadata leaked")
	}
}

func TestLiveModeFilesystemPendingReadWriteAndBlocked(t *testing.T) {
	for _, mode := range []agents.ApprovalMode{agents.ApprovalModeAutoRisky, agents.ApprovalModeFullAuto} {
		for _, write := range []bool{false, true} {
			t.Run(string(mode)+map[bool]string{false: "/read", true: "/write"}[write], func(t *testing.T) {
				f := newAccessFixture(t)
				b := NewBroker()
				g := f.gate(b)
				defer b.AttachChatGate("session", g)()
				c := call(t, "Read", map[string]any{"path": f.first})
				if write {
					c = call(t, "Write", map[string]any{"path": f.first, "content": "updated"})
				}
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				done := make(chan Outcome, 1)
				go func() { done <- g.Evaluate(ctx, "session", "path", c) }()
				waitModePending(t, b, "path")
				if applied, err := b.SetChatMode("session", mode); err != nil || !applied {
					t.Fatal("mode not applied")
				}
				allowed := !write || mode == agents.ApprovalModeFullAuto
				if !allowed {
					if len(b.Pending()) != 1 {
						t.Fatal("auto_risky allowed outside write")
					}
					if err := b.Decide("path", DecisionDeny); err != nil {
						t.Fatal(err)
					}
				}
				out := <-done
				if out.Allowed != allowed {
					t.Fatalf("path outcome: %+v", out)
				}
				if allowed {
					if out.Decision != DecisionAuto {
						t.Fatal("not automatic")
					}
					if res := tools.NewCoreRegistry(f.wd).Dispatch(ctx, c); res.IsError {
						t.Fatalf("path permission missing: %s", res.Output)
					}
				}
				// PathAccess rejects paths outside its permitted roots, even in full_auto.
				outside := filepath.Join(t.TempDir(), "forbidden.txt")
				if err := os.WriteFile(outside, []byte("secret"), 0600); err != nil {
					t.Fatal(err)
				}
				if out := g.Evaluate(ctx, "session", "blocked", call(t, "Read", map[string]any{"path": outside})); out.Allowed || out.Decision != DecisionBlocked {
					t.Fatal("path policy bypassed")
				}
			})
		}
	}
}

func TestLiveModePendingExternalPoliciesAndBlockedRequests(t *testing.T) {
	for _, mode := range []agents.ApprovalMode{agents.ApprovalModeAutoRisky, agents.ApprovalModeFullAuto} {
		b := NewBroker()
		classifier := ExternalClassifierFunc(func(c tools.Call) (Request, bool) {
			return Request{Tool: c.Name, Input: c.Input, Risk: RiskExternal, Summary: "external read", Signatures: []string{"mcp_exact:one"}}, true
		})
		g := NewGate(b, WithExternalClassifier(classifier))
		detach := b.AttachChatGate("chat", g)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		done := make(chan Outcome, 1)
		go func() { done <- g.Evaluate(ctx, "chat", "external", tools.Call{Name: "external_read"}) }()
		waitModePending(t, b, "external")
		if _, err := b.SetChatMode("chat", mode); err != nil {
			t.Fatal(err)
		}
		if mode == agents.ApprovalModeAutoRisky {
			if len(b.Pending()) != 1 {
				t.Fatal("external prompt policy bypassed")
			}
			if err := b.Decide("external", DecisionDeny); err != nil {
				t.Fatal(err)
			}
		}
		out := <-done
		if out.Allowed != (mode == agents.ApprovalModeFullAuto) {
			t.Fatal("wrong external policy")
		}
		// A blocked request must remain unapprovable, including a defensive broker entry.
		blocked := make(chan Decision, 1)
		go func() {
			d, _ := b.Ask(ctx, Request{ID: "blocked", SessionID: "chat", Tool: "Bash", Risk: RiskBlocked, gate: g})
			blocked <- d
		}()
		waitModePending(t, b, "blocked")
		if _, err := b.SetChatMode("chat", agents.ApprovalModeFullAuto); err != nil {
			t.Fatal(err)
		}
		if len(b.Pending()) != 1 {
			t.Fatal("blocked pending request resolved")
		}
		cancel()
		<-blocked
		detach()
	}
}

func TestLiveModeDecisionKeepsItsAuditModeAfterAnotherChange(t *testing.T) {
	b := NewBroker()
	decided, release := make(chan struct{}), make(chan struct{})
	audit := filepath.Join(t.TempDir(), "audit.jsonl")
	g := NewGate(AskerFunc(func(ctx context.Context, req Request) (Decision, error) {
		d, err := b.Ask(ctx, req)
		close(decided)
		<-release
		return d, err
	}), WithAudit(audit))
	defer b.AttachChatGate("chat", g)()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	done := make(chan Outcome, 1)
	go func() {
		done <- g.Evaluate(ctx, "chat", "pending", tools.Call{Name: "Bash", Input: json.RawMessage(`{"command":"go build"}`)})
	}()
	waitModePending(t, b, "pending")
	if _, err := b.SetChatMode("chat", agents.ApprovalModeFullAuto); err != nil {
		t.Fatal(err)
	}
	<-decided
	if _, err := b.SetChatMode("chat", agents.ApprovalModeAsk); err != nil {
		t.Fatal(err)
	}
	close(release)
	if out := <-done; !out.Allowed || out.Decision != DecisionAuto {
		t.Fatal("automatic decision lost")
	}
	data, err := os.ReadFile(audit)
	if err != nil {
		t.Fatal(err)
	}
	var record Record
	if json.Unmarshal(data, &record) != nil || record.Decision != DecisionAuto || record.Reason != "mode:full_auto" {
		t.Fatal("audit used a later mode")
	}
}

func TestLiveModeReplacementLeavesOldWaiterAlone(t *testing.T) {
	b := NewBroker()
	old, next := NewGate(b), NewGate(b)
	detachOld := b.AttachChatGate("chat", old)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	done := make(chan Outcome, 1)
	go func() {
		done <- old.Evaluate(ctx, "chat", "old", tools.Call{Name: "Bash", Input: json.RawMessage(`{"command":"go build"}`)})
	}()
	waitModePending(t, b, "old")
	defer b.AttachChatGate("chat", next)()
	detachOld()
	if _, err := b.SetChatMode("chat", agents.ApprovalModeFullAuto); err != nil {
		t.Fatal(err)
	}
	if len(b.Pending()) != 1 {
		t.Fatal("replacement changed an older turn")
	}
	if err := b.Decide("old", DecisionDeny); err != nil {
		t.Fatal(err)
	}
	if out := <-done; out.Allowed {
		t.Fatal("older call allowed")
	}
}
