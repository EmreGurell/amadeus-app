package approval

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"amadeus/internal/harness/tools"
)

// waitForPending blocks until the broker reports n parked requests, so tests
// never race the goroutine that is about to park.
func waitForPending(t *testing.T, b *Broker, n int) []PendingRequest {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if p := b.Pending(); len(p) == n {
			return p
		}
		if time.Now().After(deadline) {
			t.Fatalf("bekleyen istek sayısı %d olmadı (şu an %d)", n, len(b.Pending()))
		}
		time.Sleep(time.Millisecond)
	}
}

func TestAskBlocksUntilDecideAnswers(t *testing.T) {
	b := NewBroker()
	req := Request{ID: "ap-1", SessionID: "sess-1", Tool: "Bash", Risk: RiskExec}

	type outcome struct {
		d   Decision
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		d, err := b.Ask(context.Background(), req)
		done <- outcome{d, err}
	}()

	waitForPending(t, b, 1)
	select {
	case o := <-done:
		t.Fatalf("Ask karar gelmeden döndü: %+v", o)
	default:
	}

	if err := b.Decide("ap-1", DecisionSession); err != nil {
		t.Fatalf("Decide: %v", err)
	}

	select {
	case o := <-done:
		if o.err != nil {
			t.Fatalf("Ask err = %v", o.err)
		}
		if o.d != DecisionSession {
			t.Errorf("karar = %q, want session", o.d)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Ask karardan sonra da dönmedi")
	}

	if p := b.Pending(); len(p) != 0 {
		t.Errorf("cevaplanan istek bekleyenlerde kaldı: %+v", p)
	}
}

// A live stream sees the request the moment it is raised, without polling.
func TestAskNotifiesTheAttachedStream(t *testing.T) {
	b := NewBroker()

	seen := make(chan Request, 1)
	detach := b.Attach("sess-1", func(r Request) { seen <- r })
	defer detach()

	go b.Ask(context.Background(), Request{ID: "ap-1", SessionID: "sess-1", Tool: "Bash"})

	select {
	case r := <-seen:
		if r.ID != "ap-1" {
			t.Errorf("bildirilen istek = %+v", r)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("bağlı akış bilgilendirilmedi")
	}
	_ = b.Decide("ap-1", DecisionDeny)
}

// The dashboard being closed is not an error: a night task with nobody
// watching still parks, and its request stays answerable from anywhere.
func TestAskWaitsEvenWithNoAttachedStream(t *testing.T) {
	b := NewBroker()
	done := make(chan Decision, 1)
	go func() {
		d, _ := b.Ask(context.Background(), Request{ID: "ap-1", SessionID: "sess-unwatched", Tool: "Bash"})
		done <- d
	}()

	p := waitForPending(t, b, 1)
	if p[0].ID != "ap-1" {
		t.Errorf("Pending = %+v", p)
	}

	if err := b.Decide("ap-1", DecisionOnce); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	select {
	case d := <-done:
		if d != DecisionOnce {
			t.Errorf("karar = %q", d)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Ask dönmedi")
	}
}

// A stream that ends after a newer one has attached to the same session must
// not detach the newer one - a client reconnecting faster than its old request
// unwinds would otherwise end up unwatched.
func TestDetachDoesNotRemoveANewerStream(t *testing.T) {
	b := NewBroker()

	oldDetach := b.Attach("sess-1", func(Request) { t.Error("eski akış bilgilendirildi") })
	seen := make(chan Request, 1)
	b.Attach("sess-1", func(r Request) { seen <- r })

	oldDetach()

	go b.Ask(context.Background(), Request{ID: "ap-1", SessionID: "sess-1", Tool: "Bash"})
	select {
	case <-seen:
	case <-time.After(2 * time.Second):
		t.Fatal("yeni akış eski detach tarafından koparıldı")
	}
	_ = b.Decide("ap-1", DecisionDeny)
}

func TestDecideUnknownApproval(t *testing.T) {
	b := NewBroker()
	if err := b.Decide("ap-yok", DecisionOnce); !errors.Is(err, ErrUnknownApproval) {
		t.Errorf("err = %v, want ErrUnknownApproval", err)
	}
}

// A double-clicked approve button must be one answer, not two.
func TestDecideTwiceIsRefusedTheSecondTime(t *testing.T) {
	b := NewBroker()
	go b.Ask(context.Background(), Request{ID: "ap-1", SessionID: "sess-1", Tool: "Bash"})
	waitForPending(t, b, 1)

	if err := b.Decide("ap-1", DecisionOnce); err != nil {
		t.Fatalf("ilk Decide: %v", err)
	}
	if err := b.Decide("ap-1", DecisionAlways); !errors.Is(err, ErrUnknownApproval) {
		t.Errorf("ikinci Decide err = %v, want ErrUnknownApproval", err)
	}
}

// Concurrent decisions on one request: exactly one wins, the rest are refused.
func TestDecideIsSingleWinnerUnderConcurrency(t *testing.T) {
	b := NewBroker()
	answered := make(chan Decision, 1)
	go func() {
		d, _ := b.Ask(context.Background(), Request{ID: "ap-1", SessionID: "sess-1", Tool: "Bash"})
		answered <- d
	}()
	waitForPending(t, b, 1)

	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		wins int
	)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := b.Decide("ap-1", DecisionOnce); err == nil {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	if wins != 1 {
		t.Errorf("kazanan karar sayısı = %d, want 1", wins)
	}
	select {
	case <-answered:
	case <-time.After(2 * time.Second):
		t.Fatal("Ask dönmedi")
	}
}

// Auto and blocked are outcomes the gate records itself. Accepting either over
// the wire would let a caller rewrite the audit trail to say nobody was asked.
func TestDecideRejectsNonHumanDecisions(t *testing.T) {
	b := NewBroker()
	go b.Ask(context.Background(), Request{ID: "ap-1", SessionID: "sess-1", Tool: "Bash"})
	waitForPending(t, b, 1)

	for _, d := range []Decision{DecisionAuto, DecisionBlocked, Decision("evet"), Decision("")} {
		if err := b.Decide("ap-1", d); err == nil {
			t.Errorf("Decide(%q) kabul edildi", d)
		}
	}
	if len(b.Pending()) != 1 {
		t.Error("geçersiz karar bekleyen isteği tüketti")
	}
	_ = b.Decide("ap-1", DecisionDeny)
}

// Cancelling the run must not leave a goroutine parked forever, and silence
// must never read as consent.
func TestAskReturnsOnContextCancel(t *testing.T) {
	b := NewBroker()
	ctx, cancel := context.WithCancel(context.Background())

	type outcome struct {
		d   Decision
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		d, err := b.Ask(ctx, Request{ID: "ap-1", SessionID: "sess-1", Tool: "Bash"})
		done <- outcome{d, err}
	}()
	waitForPending(t, b, 1)

	cancel()
	select {
	case o := <-done:
		if !errors.Is(o.err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", o.err)
		}
		if o.d != DecisionDeny {
			t.Errorf("karar = %q, want deny", o.d)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("iptal sonrası Ask dönmedi")
	}

	waitForPending(t, b, 0)
}

// Without an id there is no address a decision could be sent to, so parking
// would hang forever.
func TestAskWithoutIDRefusesInsteadOfHanging(t *testing.T) {
	b := NewBroker()
	d, err := b.Ask(context.Background(), Request{SessionID: "sess-1", Tool: "Bash"})
	if err == nil {
		t.Fatal("kimliksiz istek kabul edildi")
	}
	if d != DecisionDeny {
		t.Errorf("karar = %q, want deny", d)
	}
}

func TestAskRejectsDuplicateID(t *testing.T) {
	b := NewBroker()
	go b.Ask(context.Background(), Request{ID: "ap-1", SessionID: "sess-1", Tool: "Bash"})
	waitForPending(t, b, 1)

	if _, err := b.Ask(context.Background(), Request{ID: "ap-1", SessionID: "sess-2", Tool: "Bash"}); err == nil {
		t.Error("aynı kimlikle ikinci istek kabul edildi")
	}
	_ = b.Decide("ap-1", DecisionDeny)
}

// The listing is a queue: the request that has been waiting longest comes
// first, because that is the one most likely to be holding work up.
func TestPendingIsOldestFirst(t *testing.T) {
	b := NewBroker()

	// Parked one at a time so arrival order is known rather than raced.
	for i, id := range []string{"ap-c", "ap-a", "ap-b"} {
		go b.Ask(context.Background(), Request{ID: id, SessionID: "sess-1", Tool: "Bash"})
		waitForPending(t, b, i+1)
	}

	p := b.Pending()
	if len(p) != 3 {
		t.Fatalf("bekleyen = %d", len(p))
	}
	if p[0].ID != "ap-c" || p[1].ID != "ap-a" || p[2].ID != "ap-b" {
		t.Errorf("sıra = %q %q %q, want geliş sırası", p[0].ID, p[1].ID, p[2].ID)
	}
	// Since is what a listing uses to say how long something has been stuck.
	if p[0].Since.IsZero() {
		t.Error("Since boş - ne kadardır beklediği görünmüyor")
	}
	if p[0].Since.After(p[2].Since) {
		t.Error("Since sıralamayla tutarsız")
	}

	for _, id := range []string{"ap-a", "ap-b", "ap-c"} {
		_ = b.Decide(id, DecisionDeny)
	}
}

// The broker is an Asker, so a Gate can be built on it directly.
func TestBrokerSatisfiesAskerThroughGate(t *testing.T) {
	b := NewBroker()
	g := NewGate(b)

	call := tools.Call{ID: "c1", Name: "Bash", Input: json.RawMessage(`{"command":"go test ./..."}`)}

	type outcome struct {
		allowed bool
		res     tools.Result
	}
	done := make(chan outcome, 1)
	go func() {
		allowed, res := g.CheckWithID(context.Background(), "sess-1", "ap-1", call)
		done <- outcome{allowed, res}
	}()

	p := waitForPending(t, b, 1)
	// The gate fills in the routing fields before handing the request over -
	// without them the broker cannot find the stream or the decision endpoint.
	if p[0].ID != "ap-1" || p[0].SessionID != "sess-1" {
		t.Errorf("Gate yönlendirme alanlarını doldurmadı: %+v", p[0])
	}
	if len(p[0].Signatures) != 1 || p[0].Signatures[0] != "Bash:go test" {
		t.Errorf("imza = %v", p[0].Signatures)
	}

	if err := b.Decide("ap-1", DecisionOnce); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	select {
	case o := <-done:
		if !o.allowed {
			t.Errorf("onaylanan çağrı reddedildi: %+v", o.res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Gate.CheckWithID dönmedi")
	}
}

func TestM10105UnownedApprovalNeverNotifiesRoot(t *testing.T) {
	b := NewBroker()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	notified := make(chan Request, 1)
	defer b.Attach("root", func(r Request) { notified <- r })()
	done := make(chan error, 1)
	go func() { _, err := b.Ask(ctx, Request{ID: "unowned", Tool: "Bash"}); done <- err }()
	requests := waitForPending(t, b, 1)
	if requests[0].SessionID != "" {
		t.Fatal("unowned approval attributed to a session")
	}
	select {
	case <-notified:
		t.Fatal("unowned approval published on root")
	default:
	}
	cancel()
	<-done
}
func TestM10105OldReplyCannotReachNewGeneration(t *testing.T) {
	b := NewBroker()
	oldCtx, cancelOld := context.WithCancel(context.Background())
	oldDone := make(chan error, 1)
	detachOld := b.Attach("s", func(Request) {})
	go func() { _, err := b.Ask(oldCtx, Request{ID: "old-id", SessionID: "s"}); oldDone <- err }()
	waitForPending(t, b, 1)
	cancelOld()
	<-oldDone
	notified := make(chan Request, 1)
	defer b.Attach("s", func(r Request) { notified <- r })()
	detachOld()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan Decision, 1)
	go func() { d, _ := b.Ask(ctx, Request{ID: "new-id", SessionID: "s"}); done <- d }()
	select {
	case <-notified:
	case <-time.After(time.Second):
		t.Fatal("old detach removed new stream")
	}
	if err := b.Decide("old-id", DecisionOnce); !errors.Is(err, ErrUnknownApproval) {
		t.Fatalf("stale reply=%v", err)
	}
	select {
	case <-done:
		t.Fatal("stale reply reached new provider")
	default:
	}
	if err := b.Decide("new-id", DecisionOnce); err != nil {
		t.Fatal(err)
	}
	if err := b.Decide("new-id", DecisionOnce); !errors.Is(err, ErrUnknownApproval) {
		t.Fatal("duplicate reply accepted")
	}
	if d := <-done; d != DecisionOnce {
		t.Fatalf("decision=%s", d)
	}
}
func TestM10105CancelDuringPublicationNeverAllows(t *testing.T) {
	for i := 0; i < 64; i++ {
		b := NewBroker()
		ctx, cancel := context.WithCancel(context.Background())
		detach := b.Attach("s", func(r Request) { cancel(); _ = b.Decide(r.ID, DecisionOnce) })
		d, err := b.Ask(ctx, Request{ID: "card", SessionID: "s"})
		detach()
		cancel()
		if d != DecisionDeny || !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel became %s err=%v", d, err)
		}
	}
}

func TestBrokerAskPlanCarriesTheModeAndNote(t *testing.T) {
	b := NewBroker()
	type result struct {
		reply PlanReply
		err   error
	}
	done := make(chan result, 1)
	go func() {
		r, err := b.AskPlan(context.Background(), Request{ID: "plan-1", SessionID: "s", Tool: ToolExitPlanMode})
		done <- result{r, err}
	}()
	for i := 0; len(b.Pending()) == 0; i++ {
		if i > 200 {
			t.Fatal("the plan request never became pending")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := b.DecideWith("plan-1", DecisionOnce, PlanReply{Mode: PlanModeAcceptEdits}); err != nil {
		t.Fatal(err)
	}
	got := <-done
	if got.err != nil || got.reply.Decision != DecisionOnce || got.reply.Mode != PlanModeAcceptEdits || got.reply.Message != "" {
		t.Fatalf("reply = %+v, err %v", got.reply, got.err)
	}
	if len(b.planReplies) != 0 {
		t.Fatalf("a reply was left behind: %v", b.planReplies)
	}
	if err := b.DecideWith("plan-1", DecisionDeny, PlanReply{Message: "x"}); !errors.Is(err, ErrUnknownApproval) {
		t.Fatalf("a second decision = %v, want ErrUnknownApproval", err)
	}
	if len(b.planReplies) != 0 {
		t.Fatalf("a late decision left a reply behind: %v", b.planReplies)
	}
}

func TestPlanApprovalIsOnceOnly(t *testing.T) {
	if !OnceOnly(Request{Tool: ToolExitPlanMode}) {
		t.Fatal("a plan approval may be granted beyond one call")
	}
	if !ValidPlanMode("") || !ValidPlanMode("default") || !ValidPlanMode("acceptEdits") || ValidPlanMode("auto") || ValidPlanMode("plan") {
		t.Fatal("ValidPlanMode accepts the wrong set")
	}
}
