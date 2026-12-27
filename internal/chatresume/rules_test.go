package chatresume

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestArmRefusesUntrustedSources(t *testing.T) {
	s, _ := openTest(t, t.TempDir(), newFakeClock(t0), nil)
	for _, source := range []string{SourceEstimate, "", "text", "client"} {
		p := plan("c-"+source, "turn-1", t0.Add(time.Hour))
		p.RetrySource = source
		if _, err := s.Arm(p); !errors.Is(err, ErrUntrustedSource) {
			t.Errorf("source %q: %v", source, err)
		}
	}
	for _, source := range []string{SourceProvider, SourceUsageWindow, SourceRetryAfter} {
		p := plan("c-"+source, "turn-1", t0.Add(time.Hour))
		p.RetrySource = source
		if _, err := s.Arm(p); err != nil {
			t.Errorf("source %q: %v", source, err)
		}
	}
}

func TestArmLeadAndHorizon(t *testing.T) {
	s, _ := openTest(t, t.TempDir(), newFakeClock(t0), nil)
	for _, c := range []struct {
		name  string
		reset time.Time
		want  error
	}{
		{"past", t0.Add(-time.Minute), ErrTooSoon},
		{"now", t0, ErrTooSoon},
		{"29s", t0.Add(29 * time.Second), ErrTooSoon},
		{"30s", t0.Add(30 * time.Second), nil},
		{"horizon", t0.Add(MaxHorizon - Grace), nil},
		{"beyond", t0.Add(MaxHorizon - Grace + time.Second), ErrTooFar},
		{"8d", t0.Add(MaxHorizon), ErrTooFar},
	} {
		in, err := s.Arm(plan("c-"+c.name, "turn-1", c.reset))
		if !errors.Is(err, c.want) {
			t.Errorf("%s: err %v, want %v", c.name, err, c.want)
			continue
		}
		if err == nil {
			if !in.FireAt.Equal(c.reset.Add(Grace)) || in.Status != StatusArmed || in.ClientMessageID != "resume:turn-1" || in.Revision != 1 {
				t.Errorf("%s: %+v", c.name, in)
			}
		}
	}
	if _, err := s.Arm(Plan{ChatID: "c", RetryAt: t0.Add(time.Hour), RetrySource: SourceProvider}); !errors.Is(err, ErrInvalid) {
		t.Errorf("no limit turn: %v", err)
	}
}

func TestFiresOnceAfterWritingFiring(t *testing.T) {
	dir := t.TempDir()
	clock := newFakeClock(t0)
	f := &fires{clock: clock}
	var s *Scheduler
	f.answer = func(in Intent) Outcome {
		// The disk says firing before the turn is started.
		var stored Intent
		if err := json.Unmarshal(readFile(t, filepath.Join(dir, fileKey(in.ChatID)+".json")), &stored); err != nil {
			t.Error(err)
		}
		if stored.Status != StatusFiring || in.Status != StatusFiring {
			t.Errorf("fired while the disk says %s (copy %s)", stored.Status, in.Status)
		}
		return Fired("turn-2")
	}
	s, _ = openTest(t, dir, clock, f.fire)
	in := mustArm(t, s, plan("c1", "turn-1", t0.Add(time.Hour)))
	if next := s.wake(); !next.Equal(in.FireAt) || f.count() != 0 {
		t.Fatalf("early: next %v, fires %d", next, f.count())
	}
	clock.Set(in.FireAt.Add(-time.Millisecond))
	s.wake()
	if f.count() != 0 {
		t.Fatal("fired before its time")
	}
	clock.Set(in.FireAt)
	s.wake()
	s.wake()
	clock.Advance(time.Hour)
	s.wake()
	if f.count() != 1 {
		t.Fatalf("fired %d times", f.count())
	}
	got := mustGet(t, s, "c1")
	if got.Status != StatusFired || got.FiredTurnID != "turn-2" || got.Revision != in.Revision+2 {
		t.Fatalf("after firing: %+v", got)
	}
}

func TestFiringWriteFailureDoesNotFire(t *testing.T) {
	clock := newFakeClock(t0)
	f := &fires{}
	s, _ := openTest(t, t.TempDir(), clock, f.fire)
	in := mustArm(t, s, plan("c1", "turn-1", t0.Add(time.Hour)))
	s.store.failWrite = func(next Intent) error {
		if next.Status == StatusFiring {
			return errors.New("read-only disk")
		}
		return nil
	}
	clock.Set(in.FireAt)
	next := s.wake()
	if f.count() != 0 {
		t.Fatal("fired although firing was not written")
	}
	if got := mustGet(t, s, "c1"); got.Status != StatusArmed {
		t.Fatalf("status %s", got.Status)
	}
	if next.IsZero() || next.After(clock.Now().Add(PollInterval)) {
		t.Fatalf("no retry planned: %v", next)
	}
	s.store.failWrite = nil
	s.wake()
	if f.count() != 1 {
		t.Fatalf("not fired once the disk recovered: %d", f.count())
	}
}

func TestStartFailsAnInterruptedFiring(t *testing.T) {
	dir := t.TempDir()
	clock := newFakeClock(t0)
	seed, _ := openTest(t, dir, clock, nil)
	in := mustArm(t, seed, plan("c1", "turn-1", t0.Add(time.Hour)))
	in.Status, in.Revision = StatusFiring, in.Revision+1
	if err := seed.store.write(in); err != nil {
		t.Fatal(err)
	}
	clock.Set(in.FireAt)
	f := &fires{}
	s, _ := openTest(t, dir, clock, f.fire)
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	s.wake()
	_ = s.Close()
	if f.count() != 0 {
		t.Fatal("an interrupted intent fired again")
	}
	reopened, _ := openTest(t, dir, clock, nil)
	got := mustGet(t, reopened, "c1")
	if got.Status != StatusFailed || got.Reason != ReasonInterrupted {
		t.Fatalf("on disk: %+v", got)
	}
}

func TestLateIntentsGoStale(t *testing.T) {
	clock := newFakeClock(t0)
	f := &fires{}
	s, _ := openTest(t, t.TempDir(), clock, f.fire)
	late := mustArm(t, s, plan("late", "turn-1", t0.Add(time.Hour)))
	edge := mustArm(t, s, plan("edge", "turn-2", t0.Add(2*time.Hour)))
	clock.Set(late.FireAt.Add(MaxLate + time.Second))
	s.wake()
	if got := mustGet(t, s, "late"); got.Status != StatusStale || got.Reason != ReasonLate {
		t.Fatalf("late: %+v", got)
	}
	clock.Set(edge.FireAt.Add(MaxLate))
	s.wake()
	if got := mustGet(t, s, "edge"); got.Status != StatusFired {
		t.Fatalf("exactly an hour late is still on time: %+v", got)
	}
	if f.count() != 1 || f.calls[0].ChatID != "edge" {
		t.Fatalf("fires: %+v", f.calls)
	}
}

func TestClockJumps(t *testing.T) {
	dir := t.TempDir()
	clock := newFakeClock(t0)
	f := &fires{}
	s, _ := openTest(t, dir, clock, f.fire)
	in := mustArm(t, s, plan("c1", "turn-1", t0.Add(time.Hour)))
	// Set back a day: it neither fires nor goes stale, and waits for its time.
	clock.Set(t0.Add(-24 * time.Hour))
	if next := s.wake(); !next.Equal(in.FireAt) || f.count() != 0 || mustGet(t, s, "c1").Status != StatusArmed {
		t.Fatalf("after a jump back: next %v, %+v", next, mustGet(t, s, "c1"))
	}
	// Forward past the hour (a long sleep): stale on the next wake, and on a
	// fresh start too.
	other := mustArm(t, s, plan("c2", "turn-2", t0.Add(time.Hour)))
	_ = s.Close()
	clock.Set(other.FireAt.Add(3 * time.Hour))
	s2, _ := openTest(t, dir, clock, f.fire)
	if err := s2.Start(); err != nil {
		t.Fatal(err)
	}
	s2.wake()
	for _, chat := range []string{"c1", "c2"} {
		if got := mustGet(t, s2, chat); got.Status != StatusStale {
			t.Fatalf("%s after a jump forward: %+v", chat, got)
		}
	}
	if f.count() != 0 {
		t.Fatal("fired after a jump forward")
	}
}

func TestAccountGap(t *testing.T) {
	clock := newFakeClock(t0)
	f := &fires{clock: clock}
	s, _ := openTest(t, t.TempDir(), clock, f.fire)
	reset := t0.Add(time.Hour)
	for _, chat := range []string{"a1", "a2", "a3"} {
		mustArm(t, s, plan(chat, "turn-"+chat, reset))
	}
	other := plan("b1", "turn-b1", reset)
	other.Account = "acc-2"
	mustArm(t, s, other)
	clock.Set(reset.Add(Grace))
	next := s.wake()
	if f.count() != 2 {
		t.Fatalf("first wave: %d fires (%+v)", f.count(), f.calls)
	}
	if !next.Equal(clock.Now().Add(AccountGap)) {
		t.Fatalf("next wake %v, want the gap", next)
	}
	clock.Advance(AccountGap - time.Second)
	s.wake()
	if f.count() != 2 {
		t.Fatal("the account's next intent did not wait its gap")
	}
	clock.Advance(time.Second)
	s.wake()
	clock.Advance(AccountGap)
	s.wake()
	if f.count() != 4 {
		t.Fatalf("fires %d", f.count())
	}
	var acc1 []time.Time
	for i, in := range f.calls {
		if in.Account == "acc-1" {
			acc1 = append(acc1, f.times[i])
		}
	}
	for i := 1; i < len(acc1); i++ {
		if acc1[i].Sub(acc1[i-1]) < AccountGap {
			t.Fatalf("acc-1 fired %v apart", acc1[i].Sub(acc1[i-1]))
		}
	}
}

func TestAccountWaveDropsAfterAFailedStart(t *testing.T) {
	clock := newFakeClock(t0)
	f := &fires{clock: clock}
	f.answer = func(in Intent) Outcome {
		if in.Account == "acc-1" {
			return Failed("account not usable")
		}
		return Fired("turn-x")
	}
	s, _ := openTest(t, t.TempDir(), clock, f.fire)
	reset := t0.Add(time.Hour)
	for _, chat := range []string{"a1", "a2", "a3"} {
		mustArm(t, s, plan(chat, "turn-"+chat, reset))
	}
	other := plan("b1", "turn-b1", reset)
	other.Account = "acc-2"
	mustArm(t, s, other)
	// One of the same account due later is not in the wave.
	mustArm(t, s, plan("a4", "turn-a4", reset.Add(time.Hour)))
	clock.Set(reset.Add(Grace))
	s.wake()
	if f.count() != 2 {
		t.Fatalf("fires: %+v", f.calls)
	}
	if got := mustGet(t, s, "a1"); got.Status != StatusFailed || got.Reason != "account not usable" {
		t.Fatalf("a1: %+v", got)
	}
	for _, chat := range []string{"a2", "a3"} {
		if got := mustGet(t, s, chat); got.Status != StatusFailed || got.Reason != ReasonAccountWaveDrop {
			t.Fatalf("%s: %+v", chat, got)
		}
	}
	if mustGet(t, s, "b1").Status != StatusFired || mustGet(t, s, "a4").Status != StatusArmed {
		t.Fatal("the drop reached another account or a later wave")
	}
}

func TestBlockedNeverFiresOnItsOwn(t *testing.T) {
	clock := newFakeClock(t0)
	f := &fires{}
	blocked := true
	f.answer = func(Intent) Outcome {
		if blocked {
			return Blocked("unattended_not_allowed")
		}
		return Fired("turn-2")
	}
	s, _ := openTest(t, t.TempDir(), clock, f.fire)
	in := mustArm(t, s, plan("c1", "turn-1", t0.Add(time.Hour)))
	clock.Set(in.FireAt)
	s.wake()
	got := mustGet(t, s, "c1")
	if got.Status != StatusBlocked || got.Reason != "unattended_not_allowed" {
		t.Fatalf("blocked: %+v", got)
	}
	for i := 0; i < 3; i++ {
		clock.Advance(time.Minute)
		s.wake()
	}
	if f.count() != 1 {
		t.Fatalf("a blocked intent fired again on its own: %d", f.count())
	}
	if _, err := s.SetUnattended("c1", got.Revision-1, true); !errors.Is(err, ErrRevision) {
		t.Fatalf("stale revision: %v", err)
	}
	blocked = false
	armed, err := s.SetUnattended("c1", got.Revision, true)
	if err != nil || armed.Status != StatusArmed || !armed.Unattended {
		t.Fatalf("allowed: %+v, %v", armed, err)
	}
	s.wake()
	if f.count() != 2 || mustGet(t, s, "c1").Status != StatusFired {
		t.Fatalf("not fired once allowed: %d", f.count())
	}
}

func TestRevisionAndFinalStates(t *testing.T) {
	clock := newFakeClock(t0)
	f := &fires{}
	s, _ := openTest(t, t.TempDir(), clock, f.fire)
	in := mustArm(t, s, plan("c1", "turn-1", t0.Add(time.Hour)))
	if _, err := s.Cancel("c1", in.Revision+1, "user"); !errors.Is(err, ErrRevision) {
		t.Fatalf("wrong revision: %v", err)
	}
	if _, err := s.Cancel("missing", 1, "user"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	cancelled, err := s.Cancel("c1", in.Revision, "user")
	if err != nil || cancelled.Status != StatusCancelled || cancelled.Revision != in.Revision+1 {
		t.Fatalf("cancel: %+v, %v", cancelled, err)
	}
	if _, err := s.Cancel("c1", cancelled.Revision, "user"); !errors.Is(err, ErrFinal) {
		t.Fatalf("cancel twice: %v", err)
	}
	if _, err := s.SetUnattended("c1", cancelled.Revision, true); !errors.Is(err, ErrFinal) {
		t.Fatalf("change a final intent: %v", err)
	}
	clock.Set(in.FireAt)
	s.wake()
	if f.count() != 0 {
		t.Fatal("a cancelled intent fired")
	}
	// Fired is final too: nothing reopens it, nor arms the same limit again.
	fired := mustArm(t, s, plan("c2", "turn-2", clock.Now().Add(time.Hour)))
	clock.Set(fired.FireAt)
	s.wake()
	fired = mustGet(t, s, "c2")
	if fired.Status != StatusFired {
		t.Fatalf("c2: %+v", fired)
	}
	if got, err := s.CancelForChat("c2", ReasonNewTurn); err != nil || got.Status != StatusFired {
		t.Fatalf("cancel after firing: %+v, %v", got, err)
	}
	if _, err := s.Cancel("c2", fired.Revision, "user"); !errors.Is(err, ErrFinal) {
		t.Fatalf("cancel a fired intent: %v", err)
	}
	if _, err := s.Arm(plan("c2", "turn-2", clock.Now().Add(time.Hour))); !errors.Is(err, ErrAlreadyUsed) {
		t.Fatalf("arm a used limit again: %v", err)
	}
	if mustGet(t, s, "c2").Revision != fired.Revision {
		t.Fatal("a final intent changed")
	}
}

func TestArmReplacementRules(t *testing.T) {
	clock := newFakeClock(t0)
	s, _ := openTest(t, t.TempDir(), clock, nil)
	first := mustArm(t, s, plan("c1", "turn-1", t0.Add(time.Hour)))
	// Same limit, still open: the same intent.
	again := mustArm(t, s, plan("c1", "turn-1", t0.Add(2*time.Hour)))
	if again.Revision != first.Revision || !again.FireAt.Equal(first.FireAt) {
		t.Fatalf("arming twice changed it: %+v", again)
	}
	// Another limit: takes its place.
	second := mustArm(t, s, plan("c1", "turn-2", t0.Add(2*time.Hour)))
	if second.LimitTurnID != "turn-2" || second.Revision != first.Revision+1 || second.Status != StatusArmed {
		t.Fatalf("replace: %+v", second)
	}
	// Cancelled, then the same limit armed again (switched back on).
	cancelled, err := s.CancelForChat("c1", ReasonNewTurn)
	if err != nil || cancelled.Status != StatusCancelled || cancelled.Reason != ReasonNewTurn {
		t.Fatalf("cancel for chat: %+v, %v", cancelled, err)
	}
	if again, err := s.CancelForChat("c1", ReasonNewTurn); err != nil || again.Revision != cancelled.Revision {
		t.Fatalf("cancel for chat is not idempotent: %+v, %v", again, err)
	}
	if _, err := s.CancelForChat("nobody", ReasonNewTurn); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no intent: %v", err)
	}
	rearmed := mustArm(t, s, plan("c1", "turn-2", t0.Add(2*time.Hour)))
	if rearmed.Status != StatusArmed || rearmed.Revision != cancelled.Revision+1 {
		t.Fatalf("re-arm: %+v", rearmed)
	}
}

func TestArmAndCancelLoseToAFiringIntent(t *testing.T) {
	clock := newFakeClock(t0)
	f := &fires{}
	var s *Scheduler
	f.answer = func(in Intent) Outcome {
		if _, err := s.CancelForChat(in.ChatID, ReasonNewTurn); !errors.Is(err, ErrFiring) {
			t.Errorf("cancel during firing: %v", err)
		}
		if _, err := s.Cancel(in.ChatID, in.Revision, "user"); !errors.Is(err, ErrFiring) {
			t.Errorf("person's cancel during firing: %v", err)
		}
		if _, err := s.Arm(plan(in.ChatID, "turn-other", clock.Now().Add(time.Hour))); !errors.Is(err, ErrFiring) {
			t.Errorf("arm during firing: %v", err)
		}
		return Fired("turn-2")
	}
	s, _ = openTest(t, t.TempDir(), clock, f.fire)
	in := mustArm(t, s, plan("c1", "turn-1", t0.Add(time.Hour)))
	clock.Set(in.FireAt)
	s.wake()
	if mustGet(t, s, "c1").Status != StatusFired {
		t.Fatal("not fired")
	}
}

// Cancel and fire race: exactly one wins, never both.
func TestCancelFireRace(t *testing.T) {
	for i := 0; i < 200; i++ {
		clock := newFakeClock(t0)
		f := &fires{}
		s, _ := openTest(t, t.TempDir(), clock, f.fire)
		in := mustArm(t, s, plan("c1", "turn-1", t0.Add(time.Hour)))
		clock.Set(in.FireAt)
		var wg sync.WaitGroup
		var cancelErr error
		wg.Add(2)
		go func() { defer wg.Done(); s.wake() }()
		go func() { defer wg.Done(); _, cancelErr = s.CancelForChat("c1", ReasonNewTurn) }()
		wg.Wait()
		got := mustGet(t, s, "c1")
		switch {
		case f.count() == 1 && got.Status == StatusFired:
			if cancelErr != nil && !errors.Is(cancelErr, ErrFiring) {
				t.Fatalf("round %d: cancel after firing: %v", i, cancelErr)
			}
		case f.count() == 0 && got.Status == StatusCancelled:
			if cancelErr != nil {
				t.Fatalf("round %d: winning cancel: %v", i, cancelErr)
			}
		default:
			t.Fatalf("round %d: fires %d, status %s, cancel %v", i, f.count(), got.Status, cancelErr)
		}
		_ = s.Close()
	}
}

func TestPanickingFireFailsTheIntent(t *testing.T) {
	clock := newFakeClock(t0)
	f := &fires{answer: func(Intent) Outcome { panic("boom") }}
	s, _ := openTest(t, t.TempDir(), clock, f.fire)
	in := mustArm(t, s, plan("c1", "turn-1", t0.Add(time.Hour)))
	clock.Set(in.FireAt)
	s.wake()
	if got := mustGet(t, s, "c1"); got.Status != StatusFailed || got.Reason != ReasonPanic {
		t.Fatalf("after a panic: %+v", got)
	}
}

func TestEmptyOutcomeIsAFailure(t *testing.T) {
	clock := newFakeClock(t0)
	f := &fires{answer: func(Intent) Outcome { return Outcome{} }}
	s, _ := openTest(t, t.TempDir(), clock, f.fire)
	in := mustArm(t, s, plan("c1", "turn-1", t0.Add(time.Hour)))
	clock.Set(in.FireAt)
	s.wake()
	if got := mustGet(t, s, "c1"); got.Status != StatusFailed || got.Reason != ReasonNoTurn {
		t.Fatalf("%+v", got)
	}
}

func TestTransitionTable(t *testing.T) {
	all := []Status{StatusArmed, StatusFiring, StatusFired, StatusFailed, StatusCancelled, StatusStale, StatusBlocked}
	for _, from := range all {
		for _, to := range all {
			if from.Final() && transitionAllowed(from, to) {
				t.Errorf("final %s may become %s", from, to)
			}
		}
	}
	if transitionAllowed(StatusBlocked, StatusFiring) {
		t.Error("blocked may fire without being armed again")
	}
	if !StatusBlocked.Open() || StatusBlocked.Final() || StatusFiring.Open() || StatusFiring.Final() {
		t.Error("open / final")
	}
}

func TestIntentsSurviveAWriteThatDidNotHappen(t *testing.T) {
	// A Get after a refused Arm finds nothing on disk either.
	dir := t.TempDir()
	s, _ := openTest(t, dir, newFakeClock(t0), nil)
	s.store.failWrite = func(Intent) error { return errors.New("no space") }
	if _, err := s.Arm(plan("c1", "turn-1", t0.Add(time.Hour))); err == nil {
		t.Fatal("arm succeeded without a write")
	}
	if _, ok, _ := s.Get("c1"); ok {
		t.Fatal("kept in memory without the disk")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("files: %v", entries)
	}
}
