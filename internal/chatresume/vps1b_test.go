package chatresume

import (
	"errors"
	"testing"
	"time"
)

// An intent kept off (Plan.Off) is on disk under every rule an armed one
// meets, never fires, and is turned on again by Rearm.
func TestOffIntentIsKeptCancelledAndRearmed(t *testing.T) {
	dir := t.TempDir()
	clock := newFakeClock(t0)
	f := &fires{clock: clock}
	s, _ := openTest(t, dir, clock, f.fire)
	p := plan("chat-1", "turn-1", t0.Add(time.Hour))
	p.Recipe = []byte(`{"cli_session_id":"x"}`)
	p.Off = true
	in := mustArm(t, s, p)
	if in.Status != StatusCancelled || in.Reason != ReasonNotRequested || string(in.Recipe) != `{"cli_session_id":"x"}` {
		t.Fatalf("off intent: %+v", in)
	}
	passes := startLoop(t, s)
	awaitPass(t, passes)
	clock.Set(in.FireAt.Add(time.Second))
	awaitPass(t, passes)
	if f.count() != 0 {
		t.Fatal("an intent kept off fired")
	}
	// Read back from disk: consistent (not broken).
	s2, _ := openTest(t, dir, clock, nil)
	if got := mustGet(t, s2, "chat-1"); got.Status != StatusCancelled || got.Revision != in.Revision {
		t.Fatalf("reloaded: %+v", got)
	}
	_ = s2.Close()

	// Too late to turn on now: the reset is behind.
	if _, err := s.Rearm("chat-1", in.Revision); !errors.Is(err, ErrTooSoon) {
		t.Fatalf("rearm after the reset: %v", err)
	}
}

func TestRearmRules(t *testing.T) {
	clock := newFakeClock(t0)
	s, _ := openTest(t, t.TempDir(), clock, nil)
	p := plan("chat-1", "turn-1", t0.Add(time.Hour))
	p.Off = true
	off := mustArm(t, s, p)

	if _, err := s.Rearm("chat-1", off.Revision+1); !errors.Is(err, ErrRevision) {
		t.Fatalf("stale revision: %v", err)
	}
	if _, err := s.Rearm("nope", 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown chat: %v", err)
	}
	clock.Advance(time.Minute)
	armed, err := s.Rearm("chat-1", off.Revision)
	if err != nil || armed.Status != StatusArmed || armed.Reason != "" || armed.Revision != off.Revision+1 ||
		!armed.CreatedAt.Equal(t0.Add(time.Minute)) || !armed.FireAt.Equal(off.FireAt) || armed.problem() != nil {
		t.Fatalf("rearmed: %+v %v (problem %v)", armed, err, armed.problem())
	}
	if again, err := s.Rearm("chat-1", armed.Revision); err != nil || again.Revision != armed.Revision {
		t.Fatalf("rearm of an armed intent: %+v %v", again, err)
	}
	// A person's cancel can be undone; a new turn's cannot.
	cancelled, err := s.Cancel("chat-1", armed.Revision, "cancelled")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Rearm("chat-1", cancelled.Revision); err != nil {
		t.Fatalf("rearm after a person's cancel: %v", err)
	}
	byTurn, err := s.CancelForChat("chat-1", ReasonNewTurn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Rearm("chat-1", byTurn.Revision); !errors.Is(err, ErrObsolete) {
		t.Fatalf("rearm after a new turn: %v", err)
	}
}

func TestRearmUnblocksAndNotesFiredTurns(t *testing.T) {
	clock := newFakeClock(t0)
	f := &fires{clock: clock, answer: func(Intent) Outcome { return Blocked("unattended_required") }}
	s, _ := openTest(t, t.TempDir(), clock, f.fire)
	in := mustArm(t, s, plan("chat-1", "turn-1", t0.Add(time.Hour)))
	passes := startLoop(t, s)
	awaitPass(t, passes)
	clock.Set(in.FireAt)
	awaitPass(t, passes)
	blocked := mustGet(t, s, "chat-1")
	if blocked.Status != StatusBlocked {
		t.Fatalf("not blocked: %+v", blocked)
	}
	f.mu.Lock()
	f.answer = nil
	f.mu.Unlock()
	if _, err := s.Rearm("chat-1", blocked.Revision); err != nil {
		t.Fatal(err)
	}
	awaitPass(t, passes)
	fired := mustGet(t, s, "chat-1")
	if fired.Status != StatusFired || fired.FiredTurnID != "turn-fired-chat-1" {
		t.Fatalf("not fired: %+v", fired)
	}
	if _, err := s.Rearm("chat-1", fired.Revision); !errors.Is(err, ErrAlreadyUsed) {
		t.Fatalf("rearm of a fired intent: %v", err)
	}
	if _, err := s.NoteFiredTurn("chat-1", "another-turn", ReasonResumeLimited); !errors.Is(err, ErrNotFound) {
		t.Fatalf("note on another turn: %v", err)
	}
	noted, err := s.NoteFiredTurn("chat-1", fired.FiredTurnID, ReasonResumeLimited)
	if err != nil || noted.Status != StatusFired || noted.Reason != ReasonResumeLimited || noted.Revision != fired.Revision+1 ||
		!noted.FireAt.Equal(fired.FireAt) || noted.problem() != nil {
		t.Fatalf("noted: %+v %v", noted, err)
	}
	if again, err := s.NoteFiredTurn("chat-1", fired.FiredTurnID, ReasonResumeLimited); err != nil || again.Revision != noted.Revision {
		t.Fatalf("noted twice: %+v %v", again, err)
	}
	if f.count() != 2 {
		t.Fatalf("fired %d times", f.count())
	}
}

func TestSetFireOnlyBeforeStart(t *testing.T) {
	s, _ := openTest(t, t.TempDir(), newFakeClock(t0), nil)
	if !s.Passive() || s.Running() {
		t.Fatal("a new scheduler without a callback is passive and not running")
	}
	f := &fires{}
	if err := s.SetFire(f.fire); err != nil {
		t.Fatal(err)
	}
	if s.Passive() {
		t.Fatal("still passive after SetFire")
	}
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	if !s.Running() {
		t.Fatal("not running after Start")
	}
	if err := s.SetFire(f.fire); !errors.Is(err, ErrStarted) {
		t.Fatalf("SetFire after Start: %v", err)
	}
	_ = s.Close()
	if s.Running() {
		t.Fatal("running after Close")
	}
	var nilScheduler *Scheduler
	if nilScheduler.Running() || !nilScheduler.Passive() {
		t.Fatal("nil scheduler")
	}
}
