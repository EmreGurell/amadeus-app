package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// H6.3a review round 2: stop confirmation, the cut-off's coordination with calls
// in flight, and the fallback order across accounts.

// StopSession can return (true, nil) when its wait ran out with the session still
// busy. That is not a stopped worker: nothing is cleaned up under it and it is
// cut off like one whose stop failed.
func TestExploreStopThatLeavesTheSessionBusyIsNotAStop(t *testing.T) {
	rig := newExploreRig(t, map[string]string{"c1": "hang"}, claudeAcc("c1"))
	rig.fake.stayBusy = true
	rig.cfg.Timeouts = map[string]time.Duration{ExploreMedium: 250 * time.Millisecond}
	out, res := rig.call(t, `{"query":"q"}`)
	if out.ExitReason != ExploreExitTimeout {
		t.Fatalf("%s", res.Output)
	}
	if len(rig.fake.stops) != exploreStopTries {
		t.Fatalf("meşgul oturumda durdurma %d kez denendi, beklenen %d", len(rig.fake.stops), exploreStopTries)
	}
	d := rig.fake.calls[0]
	if rig.cfg.Gate.Live(d.SessionID) {
		t.Fatal("durdurulamayan işçi kesilmedi: hâlâ canlı")
	}
	if p, ok, _ := rig.store.ParticipantForSession(context.Background(), d.SessionID); !ok || p.LeftAt != nil {
		t.Fatalf("meşgul oturumun işçisi temizlendi: %+v", p)
	}
	roomID, _, _ := rig.store.RoomForSession(context.Background(), d.SessionID)
	if row, _, _ := rig.store.ResultFor(context.Background(), roomID, d.AgentID); row.Collected {
		t.Fatal("meşgul oturumun sonucu toplanmış işaretlendi")
	}
}

// A failed account's other models are skipped: the three tries go to different
// accounts, so the local one is reached.
func TestExploreThoroughTwoClaudeAccountsLimitedReachesTheLocalOne(t *testing.T) {
	rig := newExploreRig(t, map[string]string{"c1": "limit", "c2": "limit", "o1": "ok"},
		claudeAcc("c1"), claudeAcc("c2"), localAcc("o1", "qwen3:8b"))
	out, res := rig.call(t, `{"query":"q","depth":"thorough"}`)
	if out.Status != ExploreStatusOK || out.Model != "qwen3:8b" || out.Attempts != 3 {
		t.Fatalf("yerel hesap sonuç vermedi: %s", res.Output)
	}
	var got []string
	for _, c := range rig.fake.calls {
		got = append(got, c.AccountID+"/"+c.Model)
	}
	if strings.Join(got, " ") != "c1/claude-sonnet-5-5 c2/claude-sonnet-5-5 o1/qwen3:8b" {
		t.Fatalf("denemeler farklı hesaplara gitmeli: %v", got)
	}
}

func TestExploreThoroughOneClaudeAccountLimitedReachesTheLocalOne(t *testing.T) {
	rig := newExploreRig(t, map[string]string{"c1": "limit", "o1": "ok"}, claudeAcc("c1"), localAcc("o1", "qwen3:8b"))
	out, res := rig.call(t, `{"query":"q","depth":"thorough"}`)
	if out.Status != ExploreStatusOK || out.Model != "qwen3:8b" || out.Attempts != 2 {
		t.Fatalf("yerel hesaba geçilmedi: %s", res.Output)
	}
	if len(rig.fake.calls) != 2 || rig.fake.calls[0].Model != "claude-sonnet-5-5" || rig.fake.calls[1].AccountID != "o1" {
		t.Fatalf("aynı hesabın haiku'su denendi: %+v", rig.fake.calls)
	}
}

// A call that passed the guard and waits inside its tool when the search is cut
// off returns no result; the cut neither waits on it for ever nor holds the
// gate's lock while it does.
func TestExploreCutOffDiscardsACallThatPassedTheGuard(t *testing.T) {
	rig := newExploreRig(t, nil, claudeAcc("c1"))
	gate := rig.cfg.Gate
	gate.cutWait = 150 * time.Millisecond
	const session = "rm.explore-cut"
	gate.MarkLive(session)
	reg := NewExploreWorkerRegistry(ExploreWorkerConfig{Workdir: rig.wd, Store: rig.store, SessionID: session, Schema: "{}", Gate: gate, Steps: 20})
	blocker := &blockingTool{name: "Block", started: make(chan struct{}), release: make(chan struct{})}
	reg.Register(blocker)
	got := make(chan Result, 1)
	go func() {
		got <- reg.Dispatch(context.Background(), Call{ID: "1", Name: "Block", Input: json.RawMessage(`{}`)})
	}()
	<-blocker.started
	cutDone := make(chan time.Duration, 1)
	go func() {
		start := time.Now()
		gate.Forget(session)
		cutDone <- time.Since(start)
	}()
	select {
	case took := <-cutDone:
		if took > 2*time.Second {
			t.Fatalf("kesme %v sürdü", took)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("kesme kilitlendi")
	}
	close(blocker.release)
	select {
	case r := <-got:
		if !r.IsError || strings.Contains(r.Output, "leaked") {
			t.Fatalf("kesilen işçi çağrısının sonucunu aldı: %+v", r)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("çağrı dönmedi")
	}
}

// The cut cancels the context an in-flight call runs on, and a call that reads
// the gate while it winds down cannot deadlock the cut.
func TestExploreCutOffCancelsTheCallsContextWithoutDeadlock(t *testing.T) {
	rig := newExploreRig(t, nil, claudeAcc("c1"))
	gate := rig.cfg.Gate
	gate.cutWait = 2 * time.Second
	const session = "rm.explore-cut2"
	gate.MarkLive(session)
	reg := NewExploreWorkerRegistry(ExploreWorkerConfig{Workdir: rig.wd, Store: rig.store, SessionID: session, Schema: "{}", Gate: gate, Steps: 20})
	sawCancel := make(chan bool, 1)
	started := make(chan struct{})
	reg.Register(&funcTool{name: "Wait", fn: func(ctx context.Context) Result {
		close(started)
		<-ctx.Done()
		gate.Live(session)
		gate.StepsExhausted(session)
		sawCancel <- true
		return Result{Output: "late"}
	}})
	got := make(chan Result, 1)
	go func() {
		got <- reg.Dispatch(context.Background(), Call{ID: "1", Name: "Wait", Input: json.RawMessage(`{}`)})
	}()
	<-started
	done := make(chan struct{})
	go func() { gate.Forget(session); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("kesme kilitlendi")
	}
	select {
	case <-sawCancel:
	default:
		t.Fatal("çağrının bağlamı iptal edilmedi ya da kesme çağrıyı beklemedi")
	}
	if r := <-got; !r.IsError || strings.Contains(r.Output, "late") {
		t.Fatalf("kesilen çağrının sonucu atılmadı: %+v", r)
	}
}

// After the cut every read tool answers an error, never file text.
func TestExploreWorkerReadToolsRefuseAfterTheCut(t *testing.T) {
	rig := newExploreRig(t, nil, claudeAcc("c1"))
	gate := rig.cfg.Gate
	const session = "rm.explore-cut3"
	gate.MarkLive(session)
	reg := NewExploreWorkerRegistry(ExploreWorkerConfig{Workdir: rig.wd, Store: rig.store, SessionID: session, Schema: "{}", Gate: gate, Steps: 20})
	gate.Forget(session)
	for _, c := range []Call{
		{ID: "1", Name: ToolRead, Input: json.RawMessage(`{"path":"a.go"}`)},
		{ID: "2", Name: ToolGrep, Input: json.RawMessage(`{"pattern":"Hello"}`)},
		{ID: "3", Name: ToolGlob, Input: json.RawMessage(`{"pattern":"*.go"}`)},
	} {
		if r := reg.Dispatch(context.Background(), c); !r.IsError || strings.Contains(r.Output, "Hello()") {
			t.Fatalf("%s kesilen işçiye okudu: %+v", c.Name, r)
		}
	}
}

type blockingTool struct {
	name             string
	started, release chan struct{}
}

func (b *blockingTool) Name() string { return b.name }
func (b *blockingTool) Schema() Schema {
	return Schema{Name: b.name, Description: "test", Parameters: json.RawMessage(`{"type":"object"}`)}
}
func (b *blockingTool) Execute(ctx context.Context, _ json.RawMessage) Result {
	close(b.started)
	<-b.release
	return Result{Output: "leaked read"}
}

type funcTool struct {
	name string
	fn   func(ctx context.Context) Result
}

func (f *funcTool) Name() string { return f.name }
func (f *funcTool) Schema() Schema {
	return Schema{Name: f.name, Description: "test", Parameters: json.RawMessage(`{"type":"object"}`)}
}
func (f *funcTool) Execute(ctx context.Context, _ json.RawMessage) Result { return f.fn(ctx) }
