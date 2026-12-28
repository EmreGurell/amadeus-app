package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/harness/room"
)

// H6.3a: the Explore tool end to end with a fake dispatcher standing in for the
// gateway's queue and a scripted worker per account.

type fakeExploreDispatch struct {
	t *testing.T
	// script: account id -> ok | limit | limit-hint | auth | gone | unclassified | bad | hang | error | panic | block
	store  *room.Store
	wd     *Workdir
	gate   *ExploreGate
	script map[string]string
	mu     sync.Mutex
	calls  []ExploreDispatch
	prompt []string
	stops  []string
	// stopFails is how many StopSession calls fail before one succeeds (-1: all).
	stopFails int
	// stopCtxErrs is the context error each StopSession was called with.
	stopCtxErrs []error
	// stayBusy makes SessionIdle say the session still runs after a stop that
	// reported success (the real StopSession's wait can run out).
	stayBusy bool
	// busyUntilStop keeps the session running until a StopSession has been made
	// (a worker that does not end by itself); busyFor keeps it running that long
	// after it was queued (a worker that finishes its turn by itself).
	busyUntilStop bool
	busyFor       time.Duration
	queuedAt      time.Time
	// reasons is the reason each StopSession carried ("" for a plain one).
	reasons []string
}

// SessionIdle is the fake's live state reader.
func (f *fakeExploreDispatch) SessionIdle(ctx context.Context, sessionID string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case f.stayBusy:
		return false
	case f.busyUntilStop:
		return len(f.stops) > 0
	case f.busyFor > 0:
		return time.Since(f.queuedAt) >= f.busyFor
	}
	return true
}

// StopSessionBecause is the reason-carrying stop.
func (f *fakeExploreDispatch) StopSessionBecause(ctx context.Context, sessionID, reason string) (bool, error) {
	f.mu.Lock()
	f.reasons = append(f.reasons, reason)
	f.mu.Unlock()
	return f.StopSession(ctx, sessionID)
}

func (f *fakeExploreDispatch) DispatchExplore(ctx context.Context, d ExploreDispatch) error {
	f.mu.Lock()
	f.calls = append(f.calls, d)
	f.prompt = append(f.prompt, d.Prompt)
	f.queuedAt = time.Now()
	mode := f.script[d.AccountID]
	f.mu.Unlock()
	switch mode {
	case "error":
		return os.ErrNotExist
	case "panic":
		panic("dispatch exploded")
	case "block":
		// A queue write that takes as long as the call's context lets it.
		<-ctx.Done()
		return ctx.Err()
	}
	go f.work(d, mode)
	return nil
}

func (f *fakeExploreDispatch) work(d ExploreDispatch, mode string) {
	time.Sleep(20 * time.Millisecond)
	bg := context.Background()
	roomID, _, _ := f.store.RoomForSession(bg, d.SessionID)
	switch mode {
	case "ok":
		schema, _ := ExploreResultSchema()
		reg := NewExploreWorkerRegistry(ExploreWorkerConfig{Workdir: f.wd, Store: f.store, SessionID: d.SessionID, Schema: schema, Gate: f.gate, Steps: d.MaxTurns})
		in := `{"summary":"found it","findings":[{"path":"a.go","line":2,"quote":"func Hello()","note":"entry"}],"not_found":[],"searched":"grep Hello"}`
		res := reg.Dispatch(bg, Call{ID: "1", Name: ToolReturnResult, Input: json.RawMessage(in)})
		// The result is in the store before the call returns, so on a slow machine
		// the search can already be over and cut this call off. The test that
		// started the search checks the result itself.
		if res.IsError && f.gate.Live(d.SessionID) {
			f.t.Errorf("ReturnResult: %s", res.Output)
		}
	case "limit":
		f.gate.NoteFailure(d.SessionID, ExploreFailure{Class: ExploreFailRateLimited})
		_, _ = f.store.FailResult(bg, roomID, d.AgentID, "no result returned", "")
	case "limit-hint":
		f.gate.NoteFailure(d.SessionID, ExploreFailure{Class: ExploreFailQuotaExhausted, RetryAfter: 90 * time.Minute})
		_, _ = f.store.FailResult(bg, roomID, d.AgentID, "the agent's turn failed: quota", "")
	case "auth":
		f.gate.NoteFailure(d.SessionID, ExploreFailure{Class: ExploreFailAuth})
		_, _ = f.store.FailResult(bg, roomID, d.AgentID, "no result returned", "")
	case "gone":
		f.gate.NoteFailure(d.SessionID, ExploreFailure{Class: ExploreFailAccountGone})
		_, _ = f.store.FailResult(bg, roomID, d.AgentID, "the agent's turn failed", "")
	case "unclassified":
		// Words that the old substring list took for an account failure.
		_, _ = f.store.FailResult(bg, roomID, d.AgentID, "403 permission denied reading foo.go: limit reached, quota of 429 lines", "")
	case "bad":
		_, _ = f.store.FailResult(bg, roomID, d.AgentID, "no result returned", "")
	}
}

// StopSession is the fake AgentControl: it closes the result the way the real
// one does (interrupted).
func (f *fakeExploreDispatch) StopSession(ctx context.Context, sessionID string) (bool, error) {
	f.mu.Lock()
	f.stops = append(f.stops, sessionID)
	f.stopCtxErrs = append(f.stopCtxErrs, ctx.Err())
	fails := f.stopFails
	if f.stopFails > 0 {
		f.stopFails--
	}
	f.mu.Unlock()
	if fails != 0 {
		return false, errors.New("stop failed")
	}
	roomID, found, _ := f.store.RoomForSession(ctx, sessionID)
	if !found {
		return false, nil
	}
	p, ok, _ := f.store.ParticipantForSession(ctx, sessionID)
	if ok {
		_, _ = f.store.CloseResult(ctx, roomID, p.AgentID, room.ResultInterrupted, "stopped", "elde kalan metin")
	}
	return true, nil
}

type exploreRig struct {
	store  *room.Store
	wd     *Workdir
	root   string
	fake   *fakeExploreDispatch
	cfg    ExploreConfig
	cool   map[string]bool
	mu     sync.Mutex
	failed []string
	// failures is the class each AccountFailed call carried, by account.
	failures map[string]ExploreFailure
}

func newExploreRig(t *testing.T, script map[string]string, list ...accounts.Account) *exploreRig {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package a\nfunc Hello() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wd, err := NewWorkdir(root)
	if err != nil {
		t.Fatal(err)
	}
	store := newRoomStore(t)
	gate := NewExploreGate()
	fake := &fakeExploreDispatch{t: t, store: store, wd: wd, gate: gate, script: script}
	rig := &exploreRig{store: store, wd: wd, root: root, fake: fake, cool: map[string]bool{}, failures: map[string]ExploreFailure{}}
	rig.cfg = ExploreConfig{
		Store: store, Dispatcher: fake, Control: fake, Accounts: exploreTable(t, list...), Gate: gate, Workdir: wd,
		AgentID: "hera", SessionID: "chat-1", TurnID: "turn-1", MaxTurns: 10, MaxCostUSD: 5,
		Cooling: func(id string) bool { return rig.cool[id] },
		AccountFailed: func(id string, f ExploreFailure) {
			rig.mu.Lock()
			defer rig.mu.Unlock()
			rig.failed = append(rig.failed, id)
			rig.failures[id] = f
		},
		CleanupTimeout: 2 * time.Second,
	}
	hideExploreWorkers(store, nil)
	// A successful search cleans up in the background: wait for it before the
	// room store goes (cleanups run last in, first out).
	t.Cleanup(func() { gate.Shutdown(5 * time.Second) })
	return rig
}

func (r *exploreRig) call(t *testing.T, input string) (ExploreOutput, Result) {
	t.Helper()
	res := NewExplore(r.cfg).Execute(context.Background(), json.RawMessage(input))
	var out ExploreOutput
	if err := json.Unmarshal([]byte(res.Output), &out); err != nil {
		t.Fatalf("çıktı JSON değil: %v\n%s", err, res.Output)
	}
	return out, res
}

func TestExploreReturnsVerifiedFindings(t *testing.T) {
	rig := newExploreRig(t, map[string]string{"c1": "ok"}, claudeAcc("c1"))
	out, res := rig.call(t, `{"query":"where is Hello"}`)
	if res.IsError || out.Status != ExploreStatusOK || out.Verified != 1 || len(out.Findings) != 1 || !out.Findings[0].Verified {
		t.Fatalf("beklenmeyen çıktı: %s", res.Output)
	}
	if out.Model != "claude-haiku-5-5" || out.Attempts != 1 || out.ExitReason != ExploreExitCompleted {
		t.Fatalf("model/deneme: %s", res.Output)
	}
	if len(res.Output) > exploreMaxOutputBytes {
		t.Fatalf("çıktı %d bayt", len(res.Output))
	}
	if strings.Contains(res.Output, "c1") && strings.Contains(res.Output, `"account`) {
		t.Fatalf("hesap kimliği sızdı: %s", res.Output)
	}
	// Fresh identity, seat released, result collected.
	if len(rig.fake.calls) != 1 || !IsExploreWorker(nil, rig.fake.calls[0].AgentID) {
		t.Fatalf("işçi kimliği: %+v", rig.fake.calls)
	}
	d := rig.fake.calls[0]
	if rig.fake.calls[0].Model != "claude-haiku-5-5" || d.AccountID != "c1" {
		t.Fatalf("kuyruk yükü: %+v", d)
	}
	// The cleanup of a successful search runs in the background.
	rig.cleanupDone(t)
	if rig.cfg.Gate.Live(d.SessionID) {
		t.Fatal("oturum hâlâ canlı")
	}
	roomID, _, _ := rig.store.RoomForSession(context.Background(), d.SessionID)
	row, found, _ := rig.store.ResultFor(context.Background(), roomID, d.AgentID)
	if !found || !row.Collected {
		t.Fatalf("sonuç toplanmış değil: %+v", row)
	}
	pending, err := rig.store.UncollectedResults(context.Background())
	if err != nil || len(pending) != 0 {
		t.Fatalf("uyandırma listesi boş olmalı: %v %v", pending, err)
	}
	if p, ok, _ := rig.store.ParticipantForSession(context.Background(), d.SessionID); !ok || p.LeftAt == nil {
		t.Fatalf("işçi odadan çıkmadı: %+v", p)
	}
	// The worker's prompt carries the question and nothing of the chat.
	if !strings.Contains(rig.fake.prompt[0], "where is Hello") {
		t.Fatalf("prompt soruyu içermiyor: %s", rig.fake.prompt[0])
	}
}

func TestExploreFallsBackOnInfraErrorOnly(t *testing.T) {
	rig := newExploreRig(t, map[string]string{"c1": "limit", "c2": "ok"}, claudeAcc("c1"), claudeAcc("c2"))
	out, res := rig.call(t, `{"query":"q"}`)
	if out.Status != ExploreStatusOK || out.Attempts != 2 {
		t.Fatalf("yedek hesaba geçmedi: %s", res.Output)
	}
	if len(rig.failed) != 1 || rig.failed[0] != "c1" {
		t.Fatalf("başarısız hesap bildirilmedi: %v", rig.failed)
	}
	if len(rig.fake.calls) != 2 || rig.fake.calls[0].AgentID == rig.fake.calls[1].AgentID || rig.fake.calls[0].SessionID == rig.fake.calls[1].SessionID {
		t.Fatalf("her deneme temiz kimlik ve oturum almalı: %+v", rig.fake.calls)
	}
}

func TestExploreDoesNotFallBackOnABadResult(t *testing.T) {
	rig := newExploreRig(t, map[string]string{"c1": "bad", "c2": "ok"}, claudeAcc("c1"), claudeAcc("c2"))
	out, res := rig.call(t, `{"query":"q"}`)
	if out.Status != ExploreStatusFailed || out.Attempts != 1 || len(rig.fake.calls) != 1 {
		t.Fatalf("kötü sonuçta ikinci hesaba geçildi: %s", res.Output)
	}
	if len(rig.failed) != 0 {
		t.Fatalf("hesap soğutulmamalı: %v", rig.failed)
	}
}

func TestExploreStopsAtThreeAttempts(t *testing.T) {
	rig := newExploreRig(t, map[string]string{"c1": "limit", "c2": "limit", "c3": "limit", "c4": "ok"},
		claudeAcc("c1"), claudeAcc("c2"), claudeAcc("c3"), claudeAcc("c4"))
	out, res := rig.call(t, `{"query":"q"}`)
	if out.Attempts != 3 || out.Status != ExploreStatusFailed || len(rig.fake.calls) != 3 {
		t.Fatalf("en çok 3 deneme olmalı: %s", res.Output)
	}
}

// Our own queue failing (a database) is not the account's fault: no cooldown, no
// retry on another model, and the error is said openly.
func TestExploreQueueFailureIsNotTheAccountsFault(t *testing.T) {
	rig := newExploreRig(t, map[string]string{"c1": "error", "c2": "ok"}, claudeAcc("c1"), claudeAcc("c2"))
	out, res := rig.call(t, `{"query":"q"}`)
	if out.Status != ExploreStatusFailed || out.ExitReason != ExploreExitError || out.Attempts != 1 || len(rig.fake.calls) != 1 {
		t.Fatalf("kuyruk hatasında yeniden denendi: %s", res.Output)
	}
	if len(rig.failed) != 0 {
		t.Fatalf("hesap soğutuldu: %v", rig.failed)
	}
	if !strings.Contains(out.Note, "gateway hatası") {
		t.Fatalf("hata açık söylenmedi: %q", out.Note)
	}
}

// Only a class the gateway typed is a reason to move on; words in an error that
// look like a limit or a refusal are not.
func TestExploreUnclassifiedErrorIsNeverAReasonToSwitch(t *testing.T) {
	rig := newExploreRig(t, map[string]string{"c1": "unclassified", "c2": "ok"}, claudeAcc("c1"), claudeAcc("c2"))
	out, res := rig.call(t, `{"query":"q"}`)
	if out.Status != ExploreStatusFailed || out.Attempts != 1 || len(rig.fake.calls) != 1 {
		t.Fatalf("sınıflanamayan hatada ikinci hesaba geçildi: %s", res.Output)
	}
	if len(rig.failed) != 0 {
		t.Fatalf("sınıflanamayan hata hesabı soğuttu: %v", rig.failed)
	}
}

func TestExploreEachTypedClassSwitchesAndCarriesItsHint(t *testing.T) {
	for mode, want := range map[string]ExploreFailure{
		"limit":      {Class: ExploreFailRateLimited},
		"limit-hint": {Class: ExploreFailQuotaExhausted, RetryAfter: 90 * time.Minute},
		"auth":       {Class: ExploreFailAuth},
		"gone":       {Class: ExploreFailAccountGone},
	} {
		rig := newExploreRig(t, map[string]string{"c1": mode, "c2": "ok"}, claudeAcc("c1"), claudeAcc("c2"))
		out, res := rig.call(t, `{"query":"q"}`)
		if out.Status != ExploreStatusOK || out.Attempts != 2 {
			t.Fatalf("%s: yedeğe geçilmedi: %s", mode, res.Output)
		}
		if got := rig.failures["c1"]; got != want {
			t.Fatalf("%s: soğutmaya giden sınıf %+v, beklenen %+v", mode, got, want)
		}
	}
}

// The worker is stopped before anything is cleaned up, and a stop that failed is
// tried again a bounded number of times.
func TestExploreStopRetriesThenCleansUp(t *testing.T) {
	// A failed search stops its worker on the spot (a successful one waits for the
	// worker to end by itself, see explore_fix3_test.go).
	rig := newExploreRig(t, map[string]string{"c1": "bad"}, claudeAcc("c1"))
	rig.fake.stopFails = 2
	out, res := rig.call(t, `{"query":"q"}`)
	if out.Status != ExploreStatusFailed {
		t.Fatalf("%s", res.Output)
	}
	if len(rig.fake.stops) != 3 {
		t.Fatalf("durdurma %d kez denendi, beklenen 3: %v", len(rig.fake.stops), rig.fake.stops)
	}
	d := rig.fake.calls[0]
	if p, ok, _ := rig.store.ParticipantForSession(context.Background(), d.SessionID); !ok || p.LeftAt == nil {
		t.Fatalf("durdurma sonunda tutarsa katılımcı çıkarılmalıydı: %+v", p)
	}
}

// A worker that cannot be stopped is cut off instead: no cleanup under a running
// worker, the live mark gone so every call it still makes is refused by the
// registry, the failure logged, the slot freed.
func TestExploreUnstoppableWorkerIsCutOffNotCleanedUp(t *testing.T) {
	rig := newExploreRig(t, map[string]string{"c1": "hang"}, claudeAcc("c1"))
	rig.fake.stopFails = -1
	rig.cfg.Timeouts = map[string]time.Duration{ExploreMedium: 250 * time.Millisecond}
	out, res := rig.call(t, `{"query":"q"}`)
	if out.ExitReason != ExploreExitTimeout {
		t.Fatalf("%s", res.Output)
	}
	if len(rig.fake.stops) != exploreStopTries {
		t.Fatalf("durdurma %d kez denendi, beklenen %d", len(rig.fake.stops), exploreStopTries)
	}
	d := rig.fake.calls[0]
	if rig.cfg.Gate.Live(d.SessionID) {
		t.Fatal("canlı işareti kalktı mı: hâlâ canlı")
	}
	if rig.cfg.Gate.Running("chat-1") != 0 {
		t.Fatal("yer bırakılmadı")
	}
	// Still seated: nothing was cleaned up under a worker that may be running.
	if p, ok, _ := rig.store.ParticipantForSession(context.Background(), d.SessionID); !ok || p.LeftAt != nil {
		t.Fatalf("durdurulamayan işçinin kaydı silindi: %+v", p)
	}
	// Its next tool calls, queued or later, are refused by the registry.
	reg := NewExploreWorkerRegistry(ExploreWorkerConfig{Workdir: rig.wd, Store: rig.store, SessionID: d.SessionID, Schema: "{}", Gate: rig.cfg.Gate, Steps: 20})
	for _, name := range []string{ToolRead, ToolGrep, ToolGlob} {
		r := reg.Dispatch(context.Background(), Call{ID: "1", Name: name, Input: json.RawMessage(`{"path":"a.go","pattern":"Hello"}`)})
		if !r.IsError || !strings.Contains(r.Output, "arama bitti") {
			t.Fatalf("%s kesilen işçiye açık: %s", name, r.Output)
		}
	}
	if r := reg.Dispatch(context.Background(), Call{ID: "2", Name: ToolReturnResult, Input: json.RawMessage(`{}`)}); !r.IsError {
		t.Fatalf("kesilen işçi sonuç döndürebildi: %s", r.Output)
	}
}

// A panic on the way still stops the worker, cleans up and frees the slot.
func TestExplorePanicStillStopsTheWorkerAndFreesTheSlot(t *testing.T) {
	rig := newExploreRig(t, map[string]string{"c1": "panic"}, claudeAcc("c1"))
	func() {
		defer func() {
			if recover() == nil {
				t.Error("panik yutuldu")
			}
		}()
		NewExplore(rig.cfg).Execute(context.Background(), json.RawMessage(`{"query":"q"}`))
	}()
	if len(rig.fake.stops) == 0 {
		t.Fatal("panikte işçi durdurulmadı")
	}
	if rig.cfg.Gate.Running("chat-1") != 0 {
		t.Fatal("panikte yer bırakılmadı")
	}
	d := rig.fake.calls[0]
	if rig.cfg.Gate.Live(d.SessionID) {
		t.Fatal("panikte canlı işareti kaldı")
	}
	if p, ok, _ := rig.store.ParticipantForSession(context.Background(), d.SessionID); !ok || p.LeftAt == nil {
		t.Fatalf("panikte katılımcı ortada kaldı: %+v", p)
	}
}

// The room being closed while a search runs ends the search, stops the worker and
// seats it out even though Leave cannot run in a closed room; a room reopened
// later finds no worker.
func TestExploreRoomClosedDuringTheSearch(t *testing.T) {
	rig := newExploreRig(t, map[string]string{"c1": "hang"}, claudeAcc("c1"))
	ctx := context.Background()
	go func() {
		for range 400 {
			if id, found, _ := rig.store.RoomForSession(ctx, "chat-1"); found {
				if p, _ := rig.store.Participants(ctx, id); len(p) >= 2 {
					time.Sleep(50 * time.Millisecond)
					_ = rig.store.CloseRoom(ctx, id, room.CallerUser, "kapatıldı")
					return
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	out, res := rig.call(t, `{"query":"q"}`)
	if out.ExitReason != ExploreExitInterrupted || out.Status != ExploreStatusFailed || len(rig.fake.calls) != 1 {
		t.Fatalf("oda kapanınca arama bitmedi: %s", res.Output)
	}
	if len(rig.fake.stops) == 0 {
		t.Fatal("işçi durdurulmadı")
	}
	d := rig.fake.calls[0]
	roomID, _, _ := rig.store.RoomForSession(ctx, d.SessionID)
	if p, ok, _ := rig.store.ParticipantForSession(ctx, d.SessionID); !ok || p.LeftAt == nil {
		t.Fatalf("kapalı odada katılımcı ortada kaldı: %+v", p)
	}
	if reopened, err := rig.store.ReopenRoom(ctx, roomID, "hera"); err != nil || !reopened {
		t.Fatalf("oda yeniden açılamadı: %v %v", reopened, err)
	}
	participants, _ := rig.store.Participants(ctx, roomID)
	for _, p := range participants {
		if p.AgentID == d.AgentID && p.LeftAt == nil {
			t.Fatalf("yeniden açılan oda gitmiş işçiyi etkin buldu: %+v", p)
		}
	}
}

// One wall-clock limit covers preparing, queueing and waiting; the cleanup has
// its own short context, so the stop is not made with a context that already
// ran out.
func TestExploreOneDeadlineForTheCallAndASeparateCleanupContext(t *testing.T) {
	rig := newExploreRig(t, map[string]string{"c1": "block"}, claudeAcc("c1"))
	rig.cfg.Timeouts = map[string]time.Duration{ExploreMedium: 200 * time.Millisecond}
	start := time.Now()
	out, res := rig.call(t, `{"query":"q"}`)
	if out.ExitReason != ExploreExitTimeout || out.Status != ExploreStatusFailed {
		t.Fatalf("kuyruklama süreyi aşınca zaman aşımı dönmedi: %s", res.Output)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("çağrı süre sınırını aştı: %v", time.Since(start))
	}
	if len(rig.fake.stops) == 0 {
		t.Fatal("işçi durdurulmadı")
	}
	for _, err := range rig.fake.stopCtxErrs {
		if err != nil {
			t.Fatalf("durdurma süresi dolmuş bağlamla çağrıldı: %v", err)
		}
	}
	if len(rig.fake.calls) != 1 {
		t.Fatalf("süre dolduktan sonra yedek denendi: %d", len(rig.fake.calls))
	}
}

func TestExploreNoCandidateNeverUsesTheMainModel(t *testing.T) {
	for name, list := range map[string][]accounts.Account{
		"hesap yok":    nil,
		"yalnız codex": {{ID: "x1", Brand: "codex", Command: "codex", Active: true}},
	} {
		rig := newExploreRig(t, nil, list...)
		out, res := rig.call(t, `{"query":"q"}`)
		if !res.IsError || out.ExitReason != ExploreExitNoModel || !strings.Contains(out.Note, "uygun model yok, aramayı kendin yap") {
			t.Fatalf("%s: %s", name, res.Output)
		}
		if len(rig.fake.calls) != 0 {
			t.Fatalf("%s: işçi başlatıldı", name)
		}
	}
}

func TestExploreTimeoutStopsTheWorkerAndReturnsPartial(t *testing.T) {
	rig := newExploreRig(t, map[string]string{"c1": "hang", "c2": "ok"}, claudeAcc("c1"), claudeAcc("c2"))
	rig.cfg.Timeouts = map[string]time.Duration{ExploreMedium: 300 * time.Millisecond}
	out, res := rig.call(t, `{"query":"q"}`)
	if out.Status != ExploreStatusPartial || out.ExitReason != ExploreExitTimeout || !strings.Contains(out.Summary, "elde kalan metin") {
		t.Fatalf("zaman aşımı kısmi dönmedi: %s", res.Output)
	}
	if len(rig.fake.stops) != 1 {
		t.Fatalf("işçi durdurulmadı: %v", rig.fake.stops)
	}
	if len(rig.fake.calls) != 1 {
		t.Fatalf("zaman aşımında yedek denenmemeli: %d", len(rig.fake.calls))
	}
}

func TestExploreCancellingTheTurnStopsTheWorker(t *testing.T) {
	rig := newExploreRig(t, map[string]string{"c1": "hang"}, claudeAcc("c1"))
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(150 * time.Millisecond); cancel() }()
	res := NewExplore(rig.cfg).Execute(ctx, json.RawMessage(`{"query":"q"}`))
	var out ExploreOutput
	if err := json.Unmarshal([]byte(res.Output), &out); err != nil {
		t.Fatal(err)
	}
	if out.ExitReason != ExploreExitInterrupted || len(rig.fake.stops) != 1 {
		t.Fatalf("iptal işçiyi durdurmadı: %s stops=%v", res.Output, rig.fake.stops)
	}
}

func TestExploreFourthParallelCallIsBusy(t *testing.T) {
	rig := newExploreRig(t, map[string]string{"c1": "hang"}, claudeAcc("c1"))
	rig.cfg.Timeouts = map[string]time.Duration{ExploreMedium: 600 * time.Millisecond}
	var wg sync.WaitGroup
	outs := make([]Result, 4)
	for i := range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			outs[i] = NewExplore(rig.cfg).Execute(context.Background(), json.RawMessage(`{"query":"q"}`))
		}()
	}
	deadline := time.Now().Add(2 * time.Second)
	for rig.cfg.Gate.Running("chat-1") < 3 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	outs[3] = NewExplore(rig.cfg).Execute(context.Background(), json.RawMessage(`{"query":"q"}`))
	if !outs[3].IsError || !strings.Contains(outs[3].Output, "meşgul") {
		t.Fatalf("4. çağrı meşgul dönmedi: %s", outs[3].Output)
	}
	wg.Wait()
	if rig.cfg.Gate.Running("chat-1") != 0 {
		t.Fatal("yer bırakılmadı")
	}
	seen := map[string]bool{}
	for _, c := range rig.fake.calls {
		if seen[c.SessionID] {
			t.Fatalf("iki arama aynı oturumu paylaştı: %s", c.SessionID)
		}
		seen[c.SessionID] = true
	}
	if len(seen) != 3 {
		t.Fatalf("3 ayrı oturum bekleniyordu: %d", len(seen))
	}
}

func TestExploreRefusesBadInput(t *testing.T) {
	rig := newExploreRig(t, map[string]string{"c1": "ok"}, claudeAcc("c1"))
	for _, in := range []string{`{}`, `{"query":"q","depth":"deep"}`, `{"query":"q","scope":"../x"}`, `{"query":"q","scope":"/etc"}`, `{"query":"q","scope":"nope"}`} {
		res := NewExplore(rig.cfg).Execute(context.Background(), json.RawMessage(in))
		if !res.IsError {
			t.Fatalf("%s kabul edildi: %s", in, res.Output)
		}
	}
	if len(rig.fake.calls) != 0 {
		t.Fatal("geçersiz girdide işçi başlatıldı")
	}
}

// The answer is valid JSON under 8 KiB whatever text reaches it, the model name
// and the other metadata included; at the extreme a minimal object is answered.
func TestExploreMarshalBoundsEveryFieldAndKeepsAFloor(t *testing.T) {
	huge := strings.Repeat("ş", 50_000)
	cases := map[string]ExploreOutput{
		"model adı":    {Status: ExploreStatusOK, Model: huge, Brand: huge, Note: huge, ExitReason: ExploreExitCompleted},
		"uç":           {Status: ExploreStatusPartial, Summary: huge, Searched: huge, NotFound: []string{huge, huge, huge, huge}, Model: huge, Note: huge},
		"dev bulgu":    {Status: ExploreStatusOK, Findings: []ExploreFinding{{Path: huge, Line: 1, Quote: huge, Note: huge, Verified: true}}},
		"dev bulgular": {Status: ExploreStatusOK, Verified: 3, Findings: []ExploreFinding{{Path: huge}, {Path: huge}, {Path: huge}}},
	}
	for name, out := range cases {
		got := exploreMarshal(out)
		if len(got) > exploreMaxOutputBytes {
			t.Errorf("%s: %d bayt", name, len(got))
		}
		var back ExploreOutput
		if err := json.Unmarshal([]byte(got), &back); err != nil {
			t.Errorf("%s: geçerli JSON değil: %v", name, err)
		}
		if len(back.Model) > exploreModelMax || len(back.Brand) > exploreBrandMax {
			t.Errorf("%s: üst veri kırpılmadı: model %d marka %d", name, len(back.Model), len(back.Brand))
		}
	}
	// The constant floor is itself valid and small.
	var floor ExploreOutput
	if err := json.Unmarshal([]byte(exploreFloorJSON), &floor); err != nil || len(exploreFloorJSON) > exploreMaxOutputBytes {
		t.Fatalf("taban JSON bozuk: %v", err)
	}
}

// A local account's model name of any length reaches the worker whole and the
// answer clipped.
func TestExploreLongLocalModelNameStaysUnderTheLimit(t *testing.T) {
	long := strings.Repeat("m", 20_000)
	rig := newExploreRig(t, map[string]string{"o1": "ok"}, localAcc("o1", long))
	out, res := rig.call(t, `{"query":"q"}`)
	if len(res.Output) > exploreMaxOutputBytes || len(out.Model) > exploreModelMax {
		t.Fatalf("model adı sınırı aştı: çıktı %d, model %d", len(res.Output), len(out.Model))
	}
	if len(rig.fake.calls) != 1 || rig.fake.calls[0].Model != long {
		t.Fatal("işçiye model adı kırpılmış gitti")
	}
}

func TestExploreWorkerRegistryExactToolsAndNoCardOutsideRoot(t *testing.T) {
	rig := newExploreRig(t, nil)
	reg := NewExploreWorkerRegistry(ExploreWorkerConfig{Workdir: rig.wd, Store: rig.store, SessionID: "s", Schema: "{}", Gate: rig.cfg.Gate, Steps: 3})
	rig.cfg.Gate.MarkLive("s")
	got := reg.Names()
	want := ExploreWorkerToolNames(false)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("araçlar %v, beklenen %v", got, want)
	}
	rig.wd.ConfigurePathAccess(nil)
	res := reg.Dispatch(context.Background(), Call{ID: "1", Name: ToolRead, Input: json.RawMessage(`{"path":"/etc/hosts"}`)})
	if !res.IsError {
		t.Fatalf("kök dışı okuma reddedilmedi: %s", res.Output)
	}
	// The budget: calls past it are refused, ReturnResult never.
	for i := range 3 {
		reg.Dispatch(context.Background(), Call{ID: "x", Name: ToolRead, Input: json.RawMessage(`{"path":"a.go"}`)})
		_ = i
	}
	res = reg.Dispatch(context.Background(), Call{ID: "y", Name: ToolRead, Input: json.RawMessage(`{"path":"a.go"}`)})
	if !res.IsError || !strings.Contains(res.Output, "adım sınırı") {
		t.Fatalf("adım sınırı uygulanmadı: %s", res.Output)
	}
}

func TestExploreMarshalStaysValidAndUnderTheLimit(t *testing.T) {
	out := ExploreOutput{Status: ExploreStatusOK, Summary: strings.Repeat("ö", 1500), Searched: strings.Repeat("s", 300)}
	for i := range 30 {
		out.Findings = append(out.Findings, ExploreFinding{Path: strings.Repeat("p/", 20) + "f.go", Line: i + 1,
			Quote: strings.Repeat("q", 200), Note: strings.Repeat("n", 300), Verified: i%2 == 0})
	}
	got := exploreMarshal(out)
	if len(got) > exploreMaxOutputBytes {
		t.Fatalf("%d bayt", len(got))
	}
	var back ExploreOutput
	if err := json.Unmarshal([]byte(got), &back); err != nil {
		t.Fatalf("geçerli JSON değil: %v", err)
	}
	if back.Verified+back.Unverified > 0 && len(back.Findings) == 0 {
		t.Fatal("bulgular tümüyle silinmiş")
	}
	for _, f := range back.Findings {
		_ = f
	}
	// Unverified ones go first.
	seenUnverified := false
	for _, f := range back.Findings {
		if !f.Verified {
			seenUnverified = true
		}
	}
	verifiedLeft := 0
	for _, f := range back.Findings {
		if f.Verified {
			verifiedLeft++
		}
	}
	if seenUnverified && verifiedLeft < 15 {
		t.Fatalf("doğrulanmış bulgular doğrulanmamışlardan önce atıldı: %d kaldı", verifiedLeft)
	}
}
