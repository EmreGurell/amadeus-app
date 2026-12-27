package computer

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestTheBotIsStopped(t *testing.T) {
	s, d, a := newTest(t)
	if s.Live("c").Open || !errors.Is(s.Take(ctx, "c"), ErrNothingYet) || !errors.Is(s.Show(ctx, "c"), ErrNothingYet) {
		t.Fatal("nothing was used yet")
	}
	s.Grant("c", notes, Control)
	if _, err := s.Look(ctx, "c", notes, 0, false); err != nil {
		t.Fatal(err)
	}
	if v := s.Live("c"); !v.Open || v.Busy || v.App != "Notlar" || v.Window != "Not" || v.Doing != "read" || !v.Done {
		t.Fatalf("%+v", v)
	}
	step, err := s.Plan(ctx, "c", press(4)) // its card is open now
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Take(ctx, "c"); err != nil || !s.Live("c").Control {
		t.Fatal(err)
	}
	n := len(d.calls)
	s.Bind("c", "hera")
	_, look := s.Look(ctx, "c", notes, 0, false)
	_, open := s.Open(ctx, "c", notes)
	_, plan := s.Plan(ctx, "c", press(3))
	_, do := s.Do(ctx, "c", press(4), step)
	_, usable := s.Usable(ctx, "c")
	for _, err := range []error{look, open, plan, do, usable, s.Access("c", notes, View)} {
		if !errors.Is(err, ErrHuman) {
			t.Fatal(err)
		}
	}
	var unsure *UnsureError
	if errors.As(do, &unsure) || len(d.calls) != n || len(a.opened) != 0 {
		t.Fatal("something was done:", do, d.calls[n:])
	}
	if err := s.End(ctx, "c"); !errors.Is(err, ErrHeld) {
		t.Fatal(err)
	}
	// Another bot in the chat is stopped as well.
	if s.Bind("c", "hades"); !s.Live("c").Control {
		t.Fatal("another bot took it back")
	}
	s.Bind("c", "hera")
	s.Grant("c", notes, Control)
	if err := s.Show(ctx, "c"); err != nil || len(a.shown) != 1 {
		t.Fatal(err)
	}
	if err := s.Release(ctx, "c"); err != nil || s.Live("c").Control {
		t.Fatal(err)
	}
	// The card answered after all is about a window the person has had since.
	if _, err := s.Do(ctx, "c", press(4), step); !errors.Is(err, ErrNothingRead) || len(d.did("click")) != 0 {
		t.Fatal(err)
	}
	if _, err := s.Look(ctx, "c", notes, 0, false); err != nil {
		t.Fatal(err)
	}
	if err := s.End(ctx, "c"); err != nil || s.Live("c").Open || !errors.Is(s.Access("c", notes, View), ErrNeedsAsk) {
		t.Fatal(err)
	}
}

func TestStoppingEndsTheStep(t *testing.T) {
	s, d, _ := newTest(t)
	s.Grant("c", notes, Control)
	if _, err := s.Look(ctx, "c", notes, 0, false); err != nil {
		t.Fatal(err)
	}
	a := Act{Kind: Fill, Fields: []Field{{1, "bir"}, {1, "iki"}}}
	step, err := s.Plan(ctx, "c", a)
	if err != nil {
		t.Fatal(err)
	}
	took := make(chan error, 1)
	d.during = func(tool string) {
		if tool == "set_value" { // stopped while the first field is written
			go func() { took <- s.Take(ctx, "c") }()
			for !s.Live("c").Control {
				time.Sleep(time.Millisecond)
			}
		}
	}
	_, err = s.Do(ctx, "c", a, step)
	if !errors.Is(err, ErrHuman) || !strings.Contains(err.Error(), "ilk 1 alan") || len(d.did("set_value")) != 1 {
		t.Fatal(err, d.did("set_value"))
	}
	if err := <-took; err != nil || s.Live("c").Busy {
		t.Fatal(err)
	}
	// The computer is free for the others at once.
	s.Bind("d", "hera")
	s.Grant("d", notes, View)
	short, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if _, err := s.Look(short, "d", notes, 0, false); err != nil {
		t.Fatal(err)
	}
}

// What stops a step before the driver is asked is told as not done; after, as
// not known.
func TestAStepThatWasNotSent(t *testing.T) {
	s, d, _ := newTest(t)
	s.Grant("c", notes, Control)
	if _, err := s.Look(ctx, "c", notes, 0, false); err != nil {
		t.Fatal(err)
	}
	step, err := s.Plan(ctx, "c", press(3))
	if err != nil {
		t.Fatal(err)
	}
	start := s.conf.Start
	s.conf.Start = func(c context.Context, dir string, b []string) (Driver, error) {
		s.mu.Lock()
		s.chat("c").human = true // stopped while the driver starts
		s.mu.Unlock()
		return start(c, dir, b)
	}
	s.dropped = true
	var unsure *UnsureError
	if _, err := s.Do(ctx, "c", press(3), step); !errors.Is(err, ErrHuman) || errors.As(err, &unsure) || len(d.did("click")) != 0 {
		t.Fatal(err)
	}
	s.conf.Start = start
	if err := s.Release(ctx, "c"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Look(ctx, "c", notes, 0, false); err != nil {
		t.Fatal(err)
	}
	if step, err = s.Plan(ctx, "c", press(3)); err != nil {
		t.Fatal(err)
	}
	late, cancel := context.WithCancel(ctx)
	d.during = func(tool string) {
		if tool == "click" {
			cancel()
		}
	}
	if _, err := s.Do(late, "c", press(3), step); !errors.As(err, &unsure) {
		t.Fatal(err)
	}
}

func TestThePersonsHandsComeFirst(t *testing.T) {
	s, d, a := newTest(t)
	s.Grant("c", notes, Control)
	if _, err := s.Look(ctx, "c", notes, 0, false); err != nil {
		t.Fatal(err)
	}
	plan := func() Step {
		t.Helper()
		step, err := s.Plan(ctx, "c", press(3))
		if err != nil {
			t.Fatal(err)
		}
		return step
	}
	var asked atomic.Int32
	a.person = func() (string, time.Duration) { // types once more, then stops
		if asked.Add(1) == 1 {
			return "com.apple.notes", 0
		}
		if !s.Live("c").Waiting {
			t.Error("the person is not told")
		}
		return "com.apple.notes", quietFor
	}
	if _, err := s.Do(ctx, "c", press(3), plan()); err != nil || len(d.did("click")) != 1 || asked.Load() != 2 || s.Live("c").Waiting {
		t.Fatal(err, d.did("click"))
	}
	// In another app they hold nothing up; in this one the bot gives up.
	a.person = func() (string, time.Duration) { return mail.Bundle, 0 }
	if _, err := s.Do(ctx, "c", press(3), plan()); err != nil || len(d.did("click")) != 2 {
		t.Fatal(err)
	}
	s.patience = 0
	a.person = func() (string, time.Duration) { return notes.Bundle, 0 }
	if _, err := s.Do(ctx, "c", press(3), plan()); !errors.Is(err, ErrPersonBusy) || s.Live("c").Done || s.Live("c").Doing != Press || len(d.did("click")) != 2 {
		t.Fatal(err)
	}
	// Stopped while it waits.
	s.patience = time.Minute
	step := plan()
	a.person = func() (string, time.Duration) {
		go func() { _ = s.Take(ctx, "c") }()
		return notes.Bundle, 0
	}
	if _, err := s.Do(ctx, "c", press(3), step); !errors.Is(err, ErrHuman) || len(d.did("click")) != 2 {
		t.Fatal(err)
	}
}

func TestWhatWasDoneIsForgotten(t *testing.T) {
	s, _, _ := newTest(t)
	s.Grant("c", notes, View)
	if _, err := s.Look(ctx, "c", notes, 0, false); err != nil {
		t.Fatal(err)
	}
	old := func() { s.mu.Lock(); s.chats["c"].used = time.Now().Add(-liveFor - time.Second); s.mu.Unlock() }
	if old(); s.Live("c").Open {
		t.Fatal("still told")
	}
	if err := s.Take(ctx, "c"); err != nil {
		t.Fatal(err)
	}
	if old(); !s.Live("c").Open {
		t.Fatal("the way to give it back is gone")
	}
}

func TestStoppingAChatStopsItsSubAgents(t *testing.T) {
	s, d, _ := newTest(t)
	for _, id := range []string{"c.a", "c.b"} {
		s.Bind(id, "hera")
		s.Under(id, "c")
	}
	s.Grant("c", notes, Control)
	if _, err := s.Look(ctx, "c", notes, 0, false); err != nil {
		t.Fatal(err)
	}
	// Each is asked about for itself.
	if _, err := s.Look(ctx, "c.a", notes, 0, false); !errors.Is(err, ErrNeedsAsk) {
		t.Fatal(err)
	}
	s.Grant("c.a", notes, Control)
	short, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, err := s.Look(short, "c.a", notes, 0, false); err != nil {
		t.Fatal("it waited for its own chat:", err)
	}
	s.Bind("x", "hera")
	s.Grant("x", notes, View)
	brief, cancel2 := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel2()
	if _, err := s.Look(brief, "x", notes, 0, false); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("another chat came between:", err)
	}
	// One stopped by itself leaves the others.
	if err := s.Take(ctx, "c.a"); err != nil || s.Live("c").Control || s.Access("c", notes, Control) != nil {
		t.Fatal(err)
	}
	if err := s.Release(ctx, "c.a"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Look(ctx, "c.a", notes, 0, false); err != nil {
		t.Fatal(err)
	}
	n := len(d.calls)
	if err := s.Take(ctx, "c"); err != nil || !s.Live("c.a").Control {
		t.Fatal(err)
	}
	s.Grant("c.b", notes, Control)
	s.Bind("c.new", "hera") // invited after the stop
	s.Under("c.new", "c")
	for _, id := range []string{"c", "c.a", "c.b", "c.new"} {
		if _, err := s.Look(ctx, id, notes, 0, false); !errors.Is(err, ErrHuman) {
			t.Fatal(id, err)
		}
	}
	if len(d.calls) != n {
		t.Fatal(d.calls[n:])
	}
	if err := s.Release(ctx, "c"); err != nil || s.Live("c.a").Control || s.Live("c.b").Open {
		t.Fatal(err)
	}
	if _, err := s.Plan(ctx, "c.a", press(3)); !errors.Is(err, ErrNothingRead) {
		t.Fatal(err)
	}
	s.Drop("c.a")
	if s.Live("c.a").Open || s.Access("c.a", notes, View) == nil {
		t.Fatal("it is still known")
	}
}
