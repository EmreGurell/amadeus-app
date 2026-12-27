package approval

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"amadeus/internal/harness/tools"
)

// H2.9b-0: an approval whose asking call ended unanswered is gone - the
// stream that showed it is told so, and a late answer reaches nobody.
func TestAskWithdrawalNotifiesTheStreamAndForgetsTheRequest(t *testing.T) {
	b := NewBroker()
	withdrawn := make(chan Request, 1)
	detach := b.AttachWithWithdrawals("sess-1", func(Request) {}, func(r Request) { withdrawn <- r })
	defer detach()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := b.Ask(ctx, Request{ID: "ap-1", SessionID: "sess-1", Tool: "Bash"})
		done <- err
	}()
	waitForPending(t, b, 1)
	cancel()

	select {
	case r := <-withdrawn:
		if r.ID != "ap-1" {
			t.Fatalf("withdrawn %q, want ap-1", r.ID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the attached stream was not told about the withdrawal")
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("Ask error = %v, want context.Canceled", err)
	}
	if err := b.Decide("ap-1", DecisionOnce); !errors.Is(err, ErrUnknownApproval) {
		t.Fatalf("late Decide = %v, want ErrUnknownApproval", err)
	}
}

func TestPlainAttachIgnoresWithdrawals(t *testing.T) {
	b := NewBroker()
	detach := b.Attach("sess-1", func(Request) {})
	defer detach()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := b.Ask(ctx, Request{ID: "ap-1", SessionID: "sess-1"}); err == nil {
		t.Fatal("Ask on a cancelled context succeeded")
	}
}

// WithdrawCall finds the waiter by the tool call that asked - what a bridge
// does when its CLI reports a result for a call that is still waiting.
func TestWithdrawCallEndsTheGateWaitOfThatCallOnly(t *testing.T) {
	b := NewBroker()
	gate := NewGate(b)
	withdrawn := make(chan Request, 2)
	detach := b.AttachWithWithdrawals("sess-1", func(Request) {}, func(r Request) { withdrawn <- r })
	defer detach()

	call := func(id string) tools.Call {
		return tools.Call{ID: id, Name: "Bash", Input: json.RawMessage(`{"command":"touch x"}`)}
	}
	outcomes := make(chan Outcome, 2)
	go func() { outcomes <- gate.Evaluate(context.Background(), "sess-1", "ap-abandoned", call("toolu_a")) }()
	go func() { outcomes <- gate.Evaluate(context.Background(), "sess-1", "ap-live", call("toolu_b")) }()
	waitForPending(t, b, 2)

	if b.WithdrawCall("other-session", "toolu_a") {
		t.Fatal("WithdrawCall matched a call of another session")
	}
	if !b.WithdrawCall("sess-1", "toolu_a") {
		t.Fatal("WithdrawCall found no waiter for toolu_a")
	}
	out := <-outcomes
	if out.Allowed || out.Request.ID != "ap-abandoned" {
		t.Fatalf("abandoned call outcome = %+v", out)
	}
	if r := <-withdrawn; r.ID != "ap-abandoned" {
		t.Fatalf("withdrawn %q", r.ID)
	}
	if err := b.Decide("ap-abandoned", DecisionOnce); !errors.Is(err, ErrUnknownApproval) {
		t.Fatalf("late Decide = %v, want ErrUnknownApproval", err)
	}
	// The other call is still waiting and still answerable.
	if pending := b.Pending(); len(pending) != 1 || pending[0].ID != "ap-live" {
		t.Fatalf("pending = %+v, want only ap-live", pending)
	}
	if err := b.Decide("ap-live", DecisionOnce); err != nil {
		t.Fatal(err)
	}
	if out := <-outcomes; !out.Allowed {
		t.Fatalf("live call outcome = %+v", out)
	}
	if b.WithdrawCall("sess-1", "") {
		t.Fatal("an empty call id matched")
	}
}

// The end of a pending request is decided once. These tests pin the two
// orders and the free race between a withdrawal (the CLI dropped the call)
// and a human's decision: whichever takes the request first wins, the other
// sees nothing pending; the tool runs at most once and only when the
// decision won, and an "always" grant is written only then.

type raceGate struct {
	b         *Broker
	gate      *Gate
	allow     *Allowlist
	withdrawn chan Request
	detach    func()
}

func newRaceGate(t *testing.T) *raceGate {
	t.Helper()
	b := NewBroker()
	allow, err := LoadAllowlist(filepath.Join(t.TempDir(), "allow.json"))
	if err != nil {
		t.Fatal(err)
	}
	g := &raceGate{b: b, gate: NewGate(b, WithAllowlist(allow)), allow: allow, withdrawn: make(chan Request, 4)}
	g.detach = b.AttachWithWithdrawals("sess-1", func(Request) {}, func(r Request) { g.withdrawn <- r })
	t.Cleanup(g.detach)
	return g
}

// evaluate raises an approval for one Bash call and "runs the tool" (counts)
// when the outcome allows it, as the bridge's executor would.
func (g *raceGate) evaluate(approvalID string, ran *int32, mu *sync.Mutex) chan Outcome {
	out := make(chan Outcome, 1)
	go func() {
		o := g.gate.Evaluate(context.Background(), "sess-1", approvalID,
			tools.Call{ID: "toolu_" + approvalID, Name: "Bash", Input: json.RawMessage(`{"command":"touch x"}`)})
		if o.Allowed {
			mu.Lock()
			*ran++
			mu.Unlock()
		}
		out <- o
	}()
	return out
}

func (g *raceGate) granted(t *testing.T, sigs []string) bool {
	t.Helper()
	for _, s := range sigs {
		if g.allow.Allows("", s) {
			return true
		}
	}
	return false
}

func TestDecisionInsideTheWithdrawalWindowFindsNothingPending(t *testing.T) {
	g := newRaceGate(t)
	var ran int32
	var mu sync.Mutex
	out := g.evaluate("ap-1", &ran, &mu)
	sigs := waitForPending(t, g.b, 1)[0].Signatures

	var decideErr error
	testHookWithdrawSettled = func() { decideErr = g.b.DecideWith("ap-1", DecisionAlways, PlanReply{}) }
	defer func() { testHookWithdrawSettled = nil }()

	if !g.b.WithdrawCall("sess-1", "toolu_ap-1") {
		t.Fatal("WithdrawCall found nothing")
	}
	if !errors.Is(decideErr, ErrUnknownApproval) {
		t.Fatalf("decision after the withdrawal took the request = %v, want ErrUnknownApproval", decideErr)
	}
	if o := <-out; o.Allowed || o.Decision != DecisionDeny {
		t.Fatalf("outcome = %+v, want denied", o)
	}
	if r := <-g.withdrawn; r.ID != "ap-1" {
		t.Fatalf("withdrawn %q", r.ID)
	}
	if ran != 0 {
		t.Fatalf("tool ran %d times after its call was withdrawn", ran)
	}
	if g.granted(t, sigs) {
		t.Fatal("an always grant was written for a withdrawn request")
	}
}

func TestWithdrawalAfterADecisionFindsNothingPending(t *testing.T) {
	g := newRaceGate(t)
	var ran int32
	var mu sync.Mutex
	out := g.evaluate("ap-1", &ran, &mu)
	sigs := waitForPending(t, g.b, 1)[0].Signatures

	if err := g.b.DecideWith("ap-1", DecisionAlways, PlanReply{}); err != nil {
		t.Fatal(err)
	}
	if g.b.WithdrawCall("sess-1", "toolu_ap-1") {
		t.Fatal("a withdrawal after the decision still found the request")
	}
	if o := <-out; !o.Allowed {
		t.Fatalf("outcome = %+v, want allowed", o)
	}
	if ran != 1 || !g.granted(t, sigs) {
		t.Fatalf("ran %d, granted %v; want 1, true", ran, g.granted(t, sigs))
	}
	select {
	case r := <-g.withdrawn:
		t.Fatalf("a decided request was reported withdrawn: %q", r.ID)
	default:
	}
}

// The asking context ending (bridge connection closed) is a withdrawal too.
func TestDecisionAfterTheAskingContextEndedFindsNothingPending(t *testing.T) {
	b := NewBroker()
	withdrawn := make(chan Request, 1)
	detach := b.AttachWithWithdrawals("sess-1", func(Request) {}, func(r Request) { withdrawn <- r })
	defer detach()

	var decideErr error
	testHookAskCtxDone = func() { decideErr = b.Decide("ap-1", DecisionOnce) }
	defer func() { testHookAskCtxDone = nil }()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan Decision, 1)
	go func() {
		d, _ := b.Ask(ctx, Request{ID: "ap-1", SessionID: "sess-1", Tool: "Bash"})
		done <- d
	}()
	waitForPending(t, b, 1)
	cancel()
	if d := <-done; d != DecisionDeny {
		t.Fatalf("Ask = %q, want deny", d)
	}
	if !errors.Is(decideErr, ErrUnknownApproval) {
		t.Fatalf("decision after the context ended = %v, want ErrUnknownApproval", decideErr)
	}
	<-withdrawn
}

func TestPlanDecisionInsideTheWithdrawalWindowFindsNothingPending(t *testing.T) {
	b := NewBroker()
	type result struct {
		reply PlanReply
		err   error
	}
	done := make(chan result, 1)
	go func() {
		r, err := b.AskPlan(context.Background(), Request{ID: "plan-1", SessionID: "s", Tool: ToolExitPlanMode, CallID: "toolu_plan"})
		done <- result{r, err}
	}()
	waitForPending(t, b, 1)

	var decideErr error
	testHookWithdrawSettled = func() {
		decideErr = b.DecideWith("plan-1", DecisionOnce, PlanReply{Mode: PlanModeAcceptEdits})
	}
	defer func() { testHookWithdrawSettled = nil }()
	if !b.WithdrawCall("s", "toolu_plan") {
		t.Fatal("WithdrawCall found nothing")
	}
	got := <-done
	if !errors.Is(decideErr, ErrUnknownApproval) {
		t.Fatalf("plan decision = %v, want ErrUnknownApproval", decideErr)
	}
	if !errors.Is(got.err, ErrCallAbandoned) || got.reply.Decision != DecisionDeny || got.reply.Mode != "" {
		t.Fatalf("AskPlan = %+v, %v; want deny, ErrCallAbandoned, no mode", got.reply, got.err)
	}
	if len(b.planReplies) != 0 {
		t.Fatalf("a reply was left behind: %v", b.planReplies)
	}
}

// Free race, for -race -count: both arrive at once; exactly one wins and
// everything downstream agrees with the winner.
func TestWithdrawAndDecideRaceSettleOnce(t *testing.T) {
	for i := 0; i < 200; i++ {
		g := newRaceGate(t)
		var ran int32
		var mu sync.Mutex
		out := g.evaluate("ap-1", &ran, &mu)
		sigs := waitForPending(t, g.b, 1)[0].Signatures

		start := make(chan struct{})
		var wg sync.WaitGroup
		var withdrew bool
		var decideErr error
		wg.Add(2)
		go func() { defer wg.Done(); <-start; withdrew = g.b.WithdrawCall("sess-1", "toolu_ap-1") }()
		go func() { defer wg.Done(); <-start; decideErr = g.b.DecideWith("ap-1", DecisionAlways, PlanReply{}) }()
		close(start)
		wg.Wait()
		o := <-out

		decided := decideErr == nil
		if decided == withdrew {
			t.Fatalf("iteration %d: decided %v, withdrew %v; want exactly one winner", i, decided, withdrew)
		}
		if decideErr != nil && !errors.Is(decideErr, ErrUnknownApproval) {
			t.Fatalf("iteration %d: decision error %v", i, decideErr)
		}
		if o.Allowed != decided || int(ran) != map[bool]int{true: 1}[decided] {
			t.Fatalf("iteration %d: decided %v, allowed %v, ran %d", i, decided, o.Allowed, ran)
		}
		if g.granted(t, sigs) != decided {
			t.Fatalf("iteration %d: decided %v but granted %v", i, decided, g.granted(t, sigs))
		}
		select {
		case <-g.withdrawn:
			if !withdrew {
				t.Fatalf("iteration %d: a decided request was reported withdrawn", i)
			}
		default:
			if withdrew {
				t.Fatalf("iteration %d: the withdrawal was not reported", i)
			}
		}
		g.detach()
	}
}

// DecideRecorded: the record runs only for a decision that won, and a
// withdrawal arriving while it runs finds nothing; a record that fails drops
// the decision, so nothing runs and no grant is written.
func TestDecideRecordedRecordsOnlyAWinningDecision(t *testing.T) {
	t.Run("withdrawal while recording finds nothing", func(t *testing.T) {
		g := newRaceGate(t)
		var ran int32
		var mu sync.Mutex
		out := g.evaluate("ap-1", &ran, &mu)
		waitForPending(t, g.b, 1)
		withdrew := true
		testHookDecisionClaimed = func() { withdrew = g.b.WithdrawCall("sess-1", "toolu_ap-1") }
		defer func() { testHookDecisionClaimed = nil }()
		records := 0
		if err := g.b.DecideRecorded("ap-1", DecisionOnce, PlanReply{}, func(Request) error { records++; return nil }); err != nil {
			t.Fatal(err)
		}
		if withdrew || records != 1 {
			t.Fatalf("withdrew = %v, records = %d; want the decision alone, recorded once", withdrew, records)
		}
		if o := <-out; !o.Allowed {
			t.Fatalf("outcome = %+v, want allowed", o)
		}
	})
	t.Run("withdrawn first, no record", func(t *testing.T) {
		g := newRaceGate(t)
		var ran int32
		var mu sync.Mutex
		out := g.evaluate("ap-1", &ran, &mu)
		waitForPending(t, g.b, 1)
		g.b.WithdrawCall("sess-1", "toolu_ap-1")
		records := 0
		err := g.b.DecideRecorded("ap-1", DecisionOnce, PlanReply{}, func(Request) error { records++; return nil })
		if !errors.Is(err, ErrUnknownApproval) || records != 0 {
			t.Fatalf("err = %v, records = %d; want ErrUnknownApproval and no record", err, records)
		}
		if o := <-out; o.Allowed || ran != 0 {
			t.Fatalf("outcome = %+v, ran = %d", o, ran)
		}
	})
	t.Run("failed record drops the decision", func(t *testing.T) {
		g := newRaceGate(t)
		var ran int32
		var mu sync.Mutex
		out := g.evaluate("ap-1", &ran, &mu)
		sigs := waitForPending(t, g.b, 1)[0].Signatures
		diskErr := errors.New("disk full")
		err := g.b.DecideRecorded("ap-1", DecisionAlways, PlanReply{}, func(Request) error { return diskErr })
		if !errors.Is(err, ErrDecisionNotRecorded) || !errors.Is(err, diskErr) {
			t.Fatalf("err = %v, want ErrDecisionNotRecorded wrapping the record error", err)
		}
		if o := <-out; o.Allowed || o.Decision != DecisionDeny {
			t.Fatalf("outcome = %+v, want denied", o)
		}
		if ran != 0 || g.granted(t, sigs) {
			t.Fatalf("ran = %d, granted = %v after an unrecorded decision", ran, g.granted(t, sigs))
		}
		if err := g.b.Decide("ap-1", DecisionOnce); !errors.Is(err, ErrUnknownApproval) {
			t.Fatalf("second decision = %v, want ErrUnknownApproval", err)
		}
	})
}
