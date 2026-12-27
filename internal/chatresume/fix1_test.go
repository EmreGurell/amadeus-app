package chatresume

import (
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// A new turn marks a cancelled intent that could still be turned on (kept off,
// or cancelled by the person) obsolete for good, on disk: Rearm refuses it,
// also after a restart. Any other reason leaves a cancelled intent alone.
func TestNewTurnMakesACancelledIntentObsolete(t *testing.T) {
	for _, c := range []struct {
		name   string
		cancel func(t *testing.T, s *Scheduler, in Intent) Intent
	}{
		{"kept off", func(t *testing.T, s *Scheduler, in Intent) Intent { return in }},
		{"cancelled by the person", func(t *testing.T, s *Scheduler, in Intent) Intent {
			armed, err := s.Rearm(in.ChatID, in.Revision)
			if err != nil {
				t.Fatal(err)
			}
			cancelled, err := s.Cancel(in.ChatID, armed.Revision, "cancelled")
			if err != nil {
				t.Fatal(err)
			}
			return cancelled
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			clock := newFakeClock(t0)
			s, _ := openTest(t, dir, clock, nil)
			p := plan("chat-1", "turn-1", t0.Add(time.Hour))
			p.Off = true
			cancelled := c.cancel(t, s, mustArm(t, s, p))
			if cancelled.Status != StatusCancelled {
				t.Fatalf("not cancelled: %+v", cancelled)
			}
			if same, err := s.CancelForChat("chat-1", "chat_deleted"); err != nil || same.Revision != cancelled.Revision || same.Reason != cancelled.Reason {
				t.Fatalf("another reason changed it: %+v %v", same, err)
			}
			obsolete, err := s.CancelForChat("chat-1", ReasonNewTurn)
			if err != nil || obsolete.Status != StatusCancelled || obsolete.Reason != ReasonNewTurn || obsolete.Revision != cancelled.Revision+1 ||
				!obsolete.FireAt.Equal(cancelled.FireAt) || obsolete.problem() != nil {
				t.Fatalf("after a new turn: %+v %v", obsolete, err)
			}
			if again, err := s.CancelForChat("chat-1", ReasonNewTurn); err != nil || again.Revision != obsolete.Revision {
				t.Fatalf("not idempotent: %+v %v", again, err)
			}
			if _, err := s.Rearm("chat-1", obsolete.Revision); !errors.Is(err, ErrObsolete) {
				t.Fatalf("rearm: %v", err)
			}
			_ = s.Close()
			s2, _ := openTest(t, dir, clock, nil)
			got := mustGet(t, s2, "chat-1")
			if got.Reason != ReasonNewTurn || got.Revision != obsolete.Revision {
				t.Fatalf("reloaded: %+v", got)
			}
			if _, err := s2.Rearm("chat-1", got.Revision); !errors.Is(err, ErrObsolete) {
				t.Fatalf("rearm after a restart: %v", err)
			}
		})
	}
}

// A resume turn noted (NoteFiredTurn) before its fire returned keeps the
// note once the intent is fired, whatever the order; a note for another turn,
// or a fire that did not start one, drops it.
func TestNoteBeforeFiredIsKept(t *testing.T) {
	run := func(t *testing.T, answer func(s *Scheduler, in Intent) Outcome) Intent {
		t.Helper()
		clock := newFakeClock(t0)
		var s *Scheduler
		f := &fires{answer: func(in Intent) Outcome { return answer(s, in) }}
		s, _ = openTest(t, t.TempDir(), clock, f.fire)
		in := mustArm(t, s, plan("chat-1", "turn-1", t0.Add(time.Hour)))
		clock.Set(in.FireAt)
		s.wake()
		return mustGet(t, s, "chat-1")
	}
	t.Run("before", func(t *testing.T) {
		got := run(t, func(s *Scheduler, in Intent) Outcome {
			if _, err := s.NoteFiredTurn(in.ChatID, "turn-x", ReasonResumeLimited); err != nil {
				t.Errorf("note while firing: %v", err)
			}
			return Fired("turn-x")
		})
		if got.Status != StatusFired || got.FiredTurnID != "turn-x" || got.Reason != ReasonResumeLimited || got.problem() != nil {
			t.Fatalf("fired: %+v", got)
		}
	})
	t.Run("another turn", func(t *testing.T) {
		got := run(t, func(s *Scheduler, in Intent) Outcome {
			_, _ = s.NoteFiredTurn(in.ChatID, "turn-y", ReasonResumeLimited)
			return Fired("turn-x")
		})
		if got.Status != StatusFired || got.Reason != "" {
			t.Fatalf("fired: %+v", got)
		}
	})
	t.Run("blocked", func(t *testing.T) {
		got := run(t, func(s *Scheduler, in Intent) Outcome {
			_, _ = s.NoteFiredTurn(in.ChatID, "turn-x", ReasonResumeLimited)
			return Blocked("unattended_required")
		})
		if got.Status != StatusBlocked || got.Reason != "unattended_required" {
			t.Fatalf("blocked: %+v", got)
		}
	})
	t.Run("any order", func(t *testing.T) {
		for i := 0; i < 100; i++ {
			var wg sync.WaitGroup
			var s2 *Scheduler
			got := run(t, func(s *Scheduler, in Intent) Outcome {
				s2 = s
				wg.Add(1)
				go func() {
					defer wg.Done()
					if _, err := s.NoteFiredTurn(in.ChatID, "turn-x", ReasonResumeLimited); err != nil {
						t.Errorf("note: %v", err)
					}
				}()
				return Fired("turn-x")
			})
			wg.Wait()
			got = mustGet(t, s2, "chat-1")
			if got.Status != StatusFired || got.Reason != ReasonResumeLimited {
				t.Fatalf("run %d: %+v", i, got)
			}
		}
	})
}

// A write that fails with a path in its error is logged by class only: no
// path reaches the log.
func TestLogsCarryNoPath(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(dir, "secret-dir")
	clock := newFakeClock(t0)
	f := &fires{}
	s, l := openTest(t, dir, clock, f.fire)
	in := mustArm(t, s, plan("chat-1", "turn-1", t0.Add(time.Hour)))
	s.store.failWrite = func(Intent) error {
		return &fs.PathError{Op: "open", Path: secret, Err: fs.ErrPermission}
	}
	clock.Set(in.FireAt)
	s.wake()
	if f.count() != 0 {
		t.Fatal("sent though not marked firing")
	}
	logged := l.joined()
	if !strings.Contains(logged, "(fs_permission)") || strings.Contains(logged, dir) || strings.Contains(logged, "chat-1") {
		t.Fatalf("log: %s", logged)
	}
	for _, c := range []struct {
		err  error
		want string
	}{
		{&fs.PathError{Op: "rename", Path: secret, Err: errors.New("disk full")}, "fs"},
		{ErrObsolete, "obsolete"},
		{errors.Join(errors.New(secret), ErrRevision), "revision"},
		{errors.New(secret), "other"},
	} {
		if got := ErrorClass(c.err); got != c.want || strings.Contains(got, dir) {
			t.Fatalf("class of %v: %q", c.err, got)
		}
	}
}
