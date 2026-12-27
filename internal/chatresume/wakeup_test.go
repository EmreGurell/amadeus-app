package chatresume

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// missedLog collects what OnMissed reports.
type missedLog struct {
	mu   sync.Mutex
	list []Intent
	why  []string
}

func (m *missedLog) report(in Intent, reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.list = append(m.list, in)
	m.why = append(m.why, reason)
}

func (m *missedLog) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.list)
}

func (m *missedLog) last() (Intent, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.list[len(m.list)-1], m.why[len(m.why)-1]
}

func openWake(t *testing.T, dir string, clock *fakeClock, fire FireFunc, missed *missedLog) *Scheduler {
	t.Helper()
	opts := Options{Fire: fire, Clock: clock, Logf: (&logs{}).logf}
	if missed != nil {
		opts.OnMissed = missed.report
	}
	s, err := Open(dir, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func wakePlan(chat string, delay time.Duration) WakeupPlan {
	return WakeupPlan{ChatID: chat, Delay: delay, Reason: "build bitmesini bekle", Prompt: "build bitti mi bak", Chain: 1,
		Recipe: json.RawMessage(`{"cli_session_id":"s1"}`)}
}

func mustArmWake(t *testing.T, s *Scheduler, p WakeupPlan) (Intent, bool) {
	t.Helper()
	in, replaced, err := s.ArmWakeup(p)
	if err != nil {
		t.Fatalf("arm wakeup %s: %v", p.ChatID, err)
	}
	return in, replaced
}

func TestWakeupFiresOnTimeWithItsFields(t *testing.T) {
	clock := newFakeClock(t0)
	f := &fires{}
	s := openWake(t, t.TempDir(), clock, f.fire, nil)
	in, replaced := mustArmWake(t, s, wakePlan("c1", 10*time.Minute))
	if replaced || in.Kind != KindWakeup || in.Status != StatusArmed || !in.FireAt.Equal(t0.Add(10*time.Minute)) {
		t.Fatalf("armed: %+v replaced=%v", in, replaced)
	}
	if in.Chain != 1 || in.Prompt != "build bitti mi bak" || in.WakeReason != "build bitmesini bekle" || in.ClientMessageID != "wakeup:"+in.WakeID || in.WakeID == "" {
		t.Fatalf("fields: %+v", in)
	}
	s.wake()
	if f.count() != 0 {
		t.Fatal("fired before its time")
	}
	clock.Set(in.FireAt)
	s.wake()
	if f.count() != 1 {
		t.Fatalf("fires %d", f.count())
	}
	got := mustGet(t, s, "c1")
	if got.Status != StatusFired || got.FiredTurnID == "" {
		t.Fatalf("after fire: %+v", got)
	}
	s.wake()
	if f.count() != 1 {
		t.Fatal("fired twice")
	}
}

func TestWakeupDelayBounds(t *testing.T) {
	clock := newFakeClock(t0)
	s := openWake(t, t.TempDir(), clock, (&fires{}).fire, nil)
	if _, _, err := s.ArmWakeup(wakePlan("c1", WakeMinDelay-time.Second)); !errors.Is(err, ErrTooSoon) {
		t.Fatalf("59 s: %v", err)
	}
	if _, _, err := s.ArmWakeup(wakePlan("c1", WakeMaxDelay+time.Second)); !errors.Is(err, ErrTooFar) {
		t.Fatalf("over a day: %v", err)
	}
	mustArmWake(t, s, wakePlan("c1", WakeMinDelay))
	mustArmWake(t, s, wakePlan("c2", WakeMaxDelay))
}

func TestWakeupInputBounds(t *testing.T) {
	clock := newFakeClock(t0)
	s := openWake(t, t.TempDir(), clock, (&fires{}).fire, nil)
	bad := []WakeupPlan{
		func() WakeupPlan { p := wakePlan("c1", time.Hour); p.ChatID = ""; return p }(),
		func() WakeupPlan { p := wakePlan("c1", time.Hour); p.Prompt = ""; return p }(),
		func() WakeupPlan {
			p := wakePlan("c1", time.Hour)
			p.Prompt = strings.Repeat("ş", WakePromptMax+1)
			return p
		}(),
		func() WakeupPlan { p := wakePlan("c1", time.Hour); p.Reason = ""; return p }(),
		func() WakeupPlan {
			p := wakePlan("c1", time.Hour)
			p.Reason = strings.Repeat("a", WakeReasonMax+1)
			return p
		}(),
		func() WakeupPlan { p := wakePlan("c1", time.Hour); p.Chain = 0; return p }(),
		func() WakeupPlan { p := wakePlan("c1", time.Hour); p.Chain = WakeMaxChain + 1; return p }(),
		func() WakeupPlan { p := wakePlan("c1", time.Hour); p.Recipe = json.RawMessage(`{bad`); return p }(),
	}
	for i, p := range bad {
		if _, _, err := s.ArmWakeup(p); !errors.Is(err, ErrInvalid) {
			t.Errorf("plan %d: %v, want ErrInvalid", i, err)
		}
	}
	// Exactly at the bounds is fine.
	p := wakePlan("c1", time.Hour)
	p.Prompt, p.Reason, p.Chain = strings.Repeat("ş", WakePromptMax), strings.Repeat("ş", WakeReasonMax), WakeMaxChain
	mustArmWake(t, s, p)
}

func TestWakeupOnePerChatNewReplacesOld(t *testing.T) {
	clock := newFakeClock(t0)
	dir := t.TempDir()
	s := openWake(t, dir, clock, (&fires{}).fire, nil)
	first, _ := mustArmWake(t, s, wakePlan("c1", 10*time.Minute))
	p := wakePlan("c1", 20*time.Minute)
	p.Prompt = "ikincisi"
	second, replaced := mustArmWake(t, s, p)
	if !replaced || second.WakeID == first.WakeID || second.Revision <= first.Revision || second.Prompt != "ikincisi" {
		t.Fatalf("second: %+v replaced=%v", second, replaced)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	if len(files) != 1 {
		t.Fatalf("%d files, want one per chat", len(files))
	}
	// Another chat is another intent.
	if _, replaced := mustArmWake(t, s, wakePlan("c2", time.Hour)); replaced {
		t.Fatal("another chat's wakeup reported as replaced")
	}
	// A fired one is not "replaced" by the next.
	clock.Set(second.FireAt)
	s.wake()
	if got := mustGet(t, s, "c1"); got.Status != StatusFired {
		t.Fatalf("not fired: %+v", got)
	}
	if _, replaced := mustArmWake(t, s, wakePlan("c1", time.Hour)); replaced {
		t.Fatal("a fired wakeup reported as replaced")
	}
}

func TestWakeupArmedWhileItsOwnFireIsRunning(t *testing.T) {
	// The turn a wakeup started may call the tool before the fire returned.
	clock := newFakeClock(t0)
	var s *Scheduler
	var again Intent
	f := &fires{clock: clock, answer: func(in Intent) Outcome {
		p := wakePlan(in.ChatID, time.Hour)
		p.Chain = in.Chain + 1
		var err error
		again, _, err = s.ArmWakeup(p)
		if err != nil {
			t.Errorf("arm inside fire: %v", err)
		}
		return Fired("turn-1")
	}}
	s = openWake(t, t.TempDir(), clock, f.fire, nil)
	first, _ := mustArmWake(t, s, wakePlan("c1", time.Minute))
	clock.Set(first.FireAt)
	s.wake()
	got := mustGet(t, s, "c1")
	if got.Status != StatusArmed || got.Chain != 2 || got.WakeID != again.WakeID {
		t.Fatalf("the new wakeup must stay: %+v", got)
	}
	clock.Set(got.FireAt)
	s.wake()
	if f.count() != 2 {
		t.Fatalf("fires %d, want 2", f.count())
	}
}

func TestWakeupLateByLessThanAnHourStillRuns(t *testing.T) {
	clock := newFakeClock(t0)
	f := &fires{}
	missed := &missedLog{}
	s := openWake(t, t.TempDir(), clock, f.fire, missed)
	in, _ := mustArmWake(t, s, wakePlan("c1", 10*time.Minute))
	clock.Set(in.FireAt.Add(59 * time.Minute))
	s.wake()
	if f.count() != 1 || missed.count() != 0 {
		t.Fatalf("fires %d, missed %d", f.count(), missed.count())
	}
}

func TestWakeupLateByMoreThanAnHourIsMissed(t *testing.T) {
	clock := newFakeClock(t0)
	f := &fires{}
	missed := &missedLog{}
	s := openWake(t, t.TempDir(), clock, f.fire, missed)
	in, _ := mustArmWake(t, s, wakePlan("c1", 10*time.Minute))
	clock.Set(in.FireAt.Add(61 * time.Minute))
	s.wake()
	if f.count() != 0 {
		t.Fatal("a wakeup 61 minutes late was sent")
	}
	got := mustGet(t, s, "c1")
	if got.Status != StatusStale || got.Reason != ReasonLate {
		t.Fatalf("not stale: %+v", got)
	}
	if missed.count() != 1 {
		t.Fatalf("missed reported %d times", missed.count())
	}
	if m, why := missed.last(); m.WakeID != in.WakeID || why != ReasonLate {
		t.Fatalf("missed: %+v %q", m, why)
	}
	s.wake()
	if missed.count() != 1 {
		t.Fatal("missed reported twice")
	}
}

func TestWakeupWaitsWhileDeferredThenRuns(t *testing.T) {
	clock := newFakeClock(t0)
	busy := true
	f := &fires{answer: func(Intent) Outcome {
		if busy {
			return Defer("chat_busy")
		}
		return Fired("turn-1")
	}}
	missed := &missedLog{}
	s := openWake(t, t.TempDir(), clock, f.fire, missed)
	in, _ := mustArmWake(t, s, wakePlan("c1", 10*time.Minute))
	clock.Set(in.FireAt)
	s.wake()
	got := mustGet(t, s, "c1")
	if f.count() != 1 || got.Status != StatusArmed || !got.NextTry.After(clock.Now()) {
		t.Fatalf("deferred: fires %d, %+v", f.count(), got)
	}
	// Not tried again before its retry time.
	s.wake()
	if f.count() != 1 {
		t.Fatalf("tried again at once: %d", f.count())
	}
	// Still busy half an hour later: tried again, still waiting.
	clock.Set(in.FireAt.Add(30 * time.Minute))
	s.wake()
	if mustGet(t, s, "c1").Status != StatusArmed || missed.count() != 0 {
		t.Fatalf("gave up too early: %+v", mustGet(t, s, "c1"))
	}
	// Free at 59 minutes: runs.
	busy = false
	clock.Set(in.FireAt.Add(59 * time.Minute))
	s.wake()
	if got := mustGet(t, s, "c1"); got.Status != StatusFired {
		t.Fatalf("not fired: %+v", got)
	}
	if missed.count() != 0 {
		t.Fatal("reported missed")
	}
}

func TestWakeupStillBusyAfterAnHourIsMissed(t *testing.T) {
	clock := newFakeClock(t0)
	f := &fires{answer: func(Intent) Outcome { return Defer("chat_busy") }}
	missed := &missedLog{}
	s := openWake(t, t.TempDir(), clock, f.fire, missed)
	in, _ := mustArmWake(t, s, wakePlan("c1", 10*time.Minute))
	clock.Set(in.FireAt)
	s.wake()
	clock.Set(in.FireAt.Add(61 * time.Minute))
	s.wake()
	if got := mustGet(t, s, "c1"); got.Status != StatusStale {
		t.Fatalf("not stale: %+v", got)
	}
	if missed.count() != 1 {
		t.Fatalf("missed %d", missed.count())
	}
}

func TestWakeupFailedFireIsFinalAndNotReported(t *testing.T) {
	// A chat deleted or an agent gone: the wakeup drops quietly (a log line).
	clock := newFakeClock(t0)
	f := &fires{answer: func(Intent) Outcome { return Failed("chat_not_found") }}
	missed := &missedLog{}
	s := openWake(t, t.TempDir(), clock, f.fire, missed)
	in, _ := mustArmWake(t, s, wakePlan("c1", time.Minute))
	clock.Set(in.FireAt)
	s.wake()
	got := mustGet(t, s, "c1")
	if got.Status != StatusFailed || got.Reason != "chat_not_found" || missed.count() != 0 {
		t.Fatalf("%+v missed=%d", got, missed.count())
	}
}

func TestWakeupSurvivesARestartAndFires(t *testing.T) {
	dir := t.TempDir()
	clock := newFakeClock(t0)
	first := openWake(t, dir, clock, nil, nil)
	in, _ := mustArmWake(t, first, wakePlan("c1", 10*time.Minute))
	_ = first.Close()

	f := &fires{}
	s := openWake(t, dir, clock, f.fire, nil)
	got := mustGet(t, s, "c1")
	if got.Status != StatusArmed || got.WakeID != in.WakeID || got.Prompt != in.Prompt || got.Chain != 1 {
		t.Fatalf("rebuilt: %+v", got)
	}
	passes := startLoop(t, s)
	awaitPass(t, passes)
	clock.Set(in.FireAt)
	awaitPass(t, passes)
	if f.count() != 1 || mustGet(t, s, "c1").Status != StatusFired {
		t.Fatalf("fires %d, %+v", f.count(), mustGet(t, s, "c1"))
	}
}

func TestWakeupFoundFiringAtStartIsNeverResentAndIsReported(t *testing.T) {
	dir := t.TempDir()
	clock := newFakeClock(t0)
	crashing := &fires{answer: func(Intent) Outcome { panic("process died") }}
	first := openWake(t, dir, clock, crashing.fire, nil)
	in, _ := mustArmWake(t, first, wakePlan("c1", time.Minute))
	// Leave the file as a crash mid-send would: firing on disk.
	firing := in
	firing.Status, firing.Revision = StatusFiring, in.Revision+1
	data, err := json.Marshal(firing)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, fileKey("c1")+".json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = first.Close()

	f := &fires{}
	missed := &missedLog{}
	clock.Set(in.FireAt.Add(time.Minute))
	s := openWake(t, dir, clock, f.fire, missed)
	passes := startLoop(t, s)
	awaitPass(t, passes)
	got := mustGet(t, s, "c1")
	if f.count() != 0 || got.Status != StatusFailed || got.Reason != ReasonInterrupted {
		t.Fatalf("fires %d, %+v", f.count(), got)
	}
	if missed.count() != 1 {
		t.Fatalf("missed %d", missed.count())
	}
	if m, why := missed.last(); m.Kind != KindWakeup || why != ReasonInterrupted {
		t.Fatalf("missed: %+v %q", m, why)
	}
}

func TestWakeupAndTheLimitResumeKeepSeparateDirectories(t *testing.T) {
	// A limit resume intent is read as it always was (no kind), and a wakeup
	// beside it in the same directory is not mistaken for one.
	dir := t.TempDir()
	clock := newFakeClock(t0)
	old := `{"version":1,"revision":1,"status":"armed","chat_id":"c1","limit_turn_id":"turn-1","retry_at":"2026-11-30T13:00:00Z",` +
		`"retry_source":"provider","account":"acc-1","brand":"claude","fire_at":"2026-11-30T13:00:15Z","created_at":"2026-11-30T12:00:00Z",` +
		`"changed_at":"2026-11-30T12:00:00Z","recipe":{"cli_session_id":"s1"},"client_message_id":"resume:turn-1"}`
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, fileKey("c1")+".json"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fires{}
	s := openWake(t, dir, clock, f.fire, nil)
	got := mustGet(t, s, "c1")
	if got.Kind != "" || got.LimitTurnID != "turn-1" || got.Status != StatusArmed || got.Chain != 0 {
		t.Fatalf("old file read as %+v", got)
	}
	clock.Set(got.FireAt)
	s.wake()
	if f.count() != 1 || f.calls[0].ClientMessageID != "resume:turn-1" {
		t.Fatalf("old intent fired %d times: %+v", f.count(), f.calls)
	}
	// Its re-written form still has no kind key.
	if data := readFile(t, filepath.Join(dir, fileKey("c1")+".json")); strings.Contains(string(data), `"kind"`) {
		t.Fatalf("a limit intent grew a kind: %s", data)
	}
}

func TestWakeupFileWithBrokenFieldsIsLeftAlone(t *testing.T) {
	clock := newFakeClock(t0)
	dir := t.TempDir()
	s := openWake(t, dir, clock, (&fires{}).fire, nil)
	in, _ := mustArmWake(t, s, wakePlan("c1", time.Hour))
	_ = s.Close()
	for name, mutate := range map[string]func(*Intent){
		"chain too long": func(i *Intent) { i.Chain = WakeMaxChain + 1 },
		"no prompt":      func(i *Intent) { i.Prompt = "" },
		"wrong message":  func(i *Intent) { i.ClientMessageID = "wakeup:other" },
		"too far":        func(i *Intent) { i.FireAt = i.CreatedAt.Add(WakeMaxDelay + time.Hour) },
		"before min":     func(i *Intent) { i.FireAt = i.CreatedAt.Add(time.Second) },
		"unknown kind":   func(i *Intent) { i.Kind = "other" },
	} {
		bad := in
		mutate(&bad)
		data, _ := json.Marshal(bad)
		if err := os.WriteFile(filepath.Join(dir, fileKey("c1")+".json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		f := &fires{}
		reopened := openWake(t, dir, clock, f.fire, nil)
		if _, ok, _ := reopened.Get("c1"); ok {
			t.Errorf("%s: a broken wakeup was loaded", name)
		}
		clock.Set(in.FireAt)
		reopened.wake()
		if f.count() != 0 {
			t.Errorf("%s: a broken wakeup was sent", name)
		}
		_ = reopened.Close()
		clock.Set(t0)
	}
}

func TestWakeupResetChainCountsFromOneAgain(t *testing.T) {
	clock := newFakeClock(t0)
	s := openWake(t, t.TempDir(), clock, (&fires{}).fire, nil)
	p := wakePlan("c1", time.Hour)
	p.Chain = 4
	in, _ := mustArmWake(t, s, p)
	if err := s.ResetChain("c1"); err != nil {
		t.Fatal(err)
	}
	got := mustGet(t, s, "c1")
	if got.Chain != 1 || got.Revision <= in.Revision || got.WakeID != in.WakeID || !got.FireAt.Equal(in.FireAt) {
		t.Fatalf("after reset: %+v", got)
	}
	// Nothing to reset is not an error; neither is a chain already at one.
	if err := s.ResetChain("nobody"); err != nil {
		t.Fatal(err)
	}
	rev := got.Revision
	if err := s.ResetChain("c1"); err != nil || mustGet(t, s, "c1").Revision != rev {
		t.Fatalf("reset of a chain at 1 wrote: %v", err)
	}
}

func TestWakeupCancelKeepsTheReasonAndSendsNothing(t *testing.T) {
	clock := newFakeClock(t0)
	f := &fires{}
	s := openWake(t, t.TempDir(), clock, f.fire, nil)
	in, _ := mustArmWake(t, s, wakePlan("c1", time.Minute))
	got, err := s.CancelForChat("c1", "cancelled")
	if err != nil || got.Status != StatusCancelled || got.Reason != "cancelled" {
		t.Fatalf("%+v %v", got, err)
	}
	clock.Set(in.FireAt)
	s.wake()
	if f.count() != 0 {
		t.Fatal("a cancelled wakeup fired")
	}
}

func TestPassiveWakeupSchedulerChangesNothing(t *testing.T) {
	clock := newFakeClock(t0)
	dir := t.TempDir()
	s := openWake(t, dir, clock, nil, nil)
	in, _ := mustArmWake(t, s, wakePlan("c1", time.Minute))
	clock.Set(in.FireAt.Add(5 * time.Hour))
	s.wake()
	if got := mustGet(t, s, "c1"); got.Status != StatusArmed {
		t.Fatalf("passive scheduler changed an intent: %+v", got)
	}
}

// Fix 1: exactly an hour late still runs (the 61st minute is missed, above).
func TestWakeupLateByExactlyAnHourStillRuns(t *testing.T) {
	clock := newFakeClock(t0)
	f := &fires{}
	missed := &missedLog{}
	s := openWake(t, t.TempDir(), clock, f.fire, missed)
	in, _ := mustArmWake(t, s, wakePlan("c1", 10*time.Minute))
	clock.Set(in.FireAt.Add(60 * time.Minute))
	s.wake()
	if f.count() != 1 || missed.count() != 0 {
		t.Fatalf("fires %d, missed %d", f.count(), missed.count())
	}
}

// Fix 1: a failed directory sync AFTER the rename leaves the record on disk, so
// the wakeup counts as kept (memory follows the disk, arming succeeds); a
// failure BEFORE the rename leaves nothing, and arming fails.
func TestArmWakeupAfterTheRenameIsKeptWhenOnlyTheDirectorySyncFails(t *testing.T) {
	dir := t.TempDir()
	clock := newFakeClock(t0)
	lg := &logs{}
	s, err := Open(dir, Options{Clock: clock, Logf: lg.logf})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	first, _ := mustArmWake(t, s, wakePlan("c1", 10*time.Minute))
	s.store.fs = &faultyFS{step: "syncdir"}
	second, replaced, err := s.ArmWakeup(wakePlan("c1", 20*time.Minute))
	if err != nil || !replaced || second.WakeID == first.WakeID {
		t.Fatalf("arm with a failing dir sync: %+v replaced=%v err=%v", second, replaced, err)
	}
	if got := mustGet(t, s, "c1"); got.WakeID != second.WakeID {
		t.Fatalf("memory kept the old wakeup: %+v", got)
	}
	if !strings.Contains(lg.joined(), "sync") {
		t.Fatalf("the sync failure was not logged: %q", lg.joined())
	}
	// What a restart would load is the new record, the one memory holds.
	l, err := s.store.load()
	if err != nil || l.intents["c1"].WakeID != second.WakeID {
		t.Fatalf("disk: %+v %v", l.intents["c1"], err)
	}
}

func TestArmWakeupBeforeTheRenameFailsAndKeepsTheOld(t *testing.T) {
	for _, step := range []string{"chmod", "write", "sync", "close", "rename"} {
		t.Run(step, func(t *testing.T) {
			dir := t.TempDir()
			s, err := Open(dir, Options{Clock: newFakeClock(t0), Logf: (&logs{}).logf})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close() })
			first, _ := mustArmWake(t, s, wakePlan("c1", 10*time.Minute))
			s.store.fs = &faultyFS{step: step}
			if _, _, err := s.ArmWakeup(wakePlan("c1", 20*time.Minute)); !errors.Is(err, errInjected) {
				t.Fatalf("arm: %v, want the injected failure", err)
			}
			if got := mustGet(t, s, "c1"); got.WakeID != first.WakeID {
				t.Fatalf("memory changed: %+v", got)
			}
			l, err := s.store.load()
			if err != nil || l.intents["c1"].WakeID != first.WakeID {
				t.Fatalf("disk changed: %+v %v", l.intents["c1"], err)
			}
		})
	}
}

// The limit resume's own writes keep their rule: a sync failure after the
// rename is still a failed write there.
func TestStoreWriteStillReportsTheDirectorySyncFailure(t *testing.T) {
	s, err := Open(t.TempDir(), Options{Clock: newFakeClock(t0), Logf: (&logs{}).logf})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	in, _ := mustArmWake(t, s, wakePlan("c1", 10*time.Minute))
	s.store.fs = &faultyFS{step: "syncdir"}
	if err := s.store.write(in); !errors.Is(err, errInjected) {
		t.Fatalf("write: %v", err)
	}
}
