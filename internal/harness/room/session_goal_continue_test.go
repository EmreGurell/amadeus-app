package room

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
)

// H7.1b: what the goal loop asks of the store - a turn reserved before an
// automatic turn starts (the count is the one truth for the cap), the usage
// of a finished turn, the system's own moves, and the restart guard.

// The system pauses (a stopped turn), usage-limits and blocks an active goal,
// and nothing else; the reason is the one it gives.
func TestGoalSystemTransitions(t *testing.T) {
	for _, c := range []struct {
		from, to string
		ok       bool
	}{
		{GoalActive, GoalPaused, true},
		{GoalActive, GoalUsageLimited, true},
		{GoalActive, GoalBlocked, true},
		{GoalActive, GoalBudgetLimited, true},
		{GoalPaused, GoalUsageLimited, false},
		{GoalPaused, GoalBlocked, false},
		{GoalBlocked, GoalPaused, false},
		{GoalActive, GoalActive, false},
		{GoalActive, GoalComplete, false},
		{GoalActive, GoalCleared, false},
	} {
		if got := GoalTransitionAllowed(c.from, c.to, GoalActorSystem); got != c.ok {
			t.Errorf("%s -> %s by the system = %v, want %v", c.from, c.to, got, c.ok)
		}
	}
	s, _ := openGoalStore(t)
	ctx := context.Background()
	newTestGoal(t, s, "chat-a", 5, nil)
	g, err := s.SetGoalStatus(ctx, GoalStatusChange{SessionID: "chat-a", Status: GoalUsageLimited, Actor: GoalActorSystem,
		Reason: GoalReasonUsageLimit, Note: strp("kullanım limiti")})
	if err != nil || g.Status != GoalUsageLimited || g.ClosedReason != GoalReasonUsageLimit || g.LastNote != "kullanım limiti" {
		t.Fatalf("usage limited %+v %v", g, err)
	}
}

// Acceptance 2's core and the safety cap: a turn is reserved before it
// starts, never past max_turns, whoever asks how often; a reservation that
// did not start is given back.
func TestReserveGoalTurn(t *testing.T) {
	s, _ := openGoalStore(t)
	ctx := context.Background()
	g := newTestGoal(t, s, "chat-a", 2, nil)
	r, err := s.ReserveGoalTurn(ctx, "chat-a", g.ID)
	if err != nil || r.TurnsUsed != 1 || r.Status != GoalActive {
		t.Fatalf("first reservation %+v %v", r, err)
	}
	if _, err := s.ReleaseGoalTurn(ctx, "chat-a", g.ID); err != nil {
		t.Fatal(err)
	}
	if cur, _, _ := s.SessionGoal(ctx, "chat-a"); cur.TurnsUsed != 0 {
		t.Fatalf("released %+v", cur)
	}
	if _, err := s.ReserveGoalTurn(ctx, "chat-a", "goal_eski"); !errors.Is(err, ErrGoalConflict) {
		t.Fatalf("stale id: %v", err)
	}
	s.ReserveGoalTurn(ctx, "chat-a", g.ID)
	r, err = s.ReserveGoalTurn(ctx, "chat-a", g.ID)
	if err != nil || r.TurnsUsed != 2 || r.Status != GoalActive {
		t.Fatalf("second reservation %+v %v", r, err)
	}
	// The cap is reached: the last turn still runs, no third is reserved.
	if _, err := s.ReserveGoalTurn(ctx, "chat-a", g.ID); !errors.Is(err, ErrGoalBudgetUsed) {
		t.Fatalf("third reservation: %v", err)
	}
	// Its usage, recorded when it ends, closes the goal.
	g2, err := s.RecordGoalUsage(ctx, "chat-a", GoalUsage{GoalID: g.ID, Tokens: 10, Automatic: true})
	if err != nil || g2.Status != GoalBudgetLimited || g2.ClosedReason != GoalReasonMaxTurns || g2.TurnsUsed != 2 || g2.TokensUsed != 10 {
		t.Fatalf("usage at the cap %+v %v", g2, err)
	}
	if _, err := s.ReserveGoalTurn(ctx, "chat-a", g.ID); !errors.Is(err, ErrGoalNotActive) {
		t.Fatalf("reservation on a limited goal: %v", err)
	}

	// Many at once: exactly the cap.
	h := newTestGoal(t, s, "chat-b", 7, nil)
	var wg sync.WaitGroup
	var won atomic.Int32
	for range 30 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.ReserveGoalTurn(ctx, "chat-b", h.ID); err == nil {
				won.Add(1)
			}
		}()
	}
	wg.Wait()
	if won.Load() != 7 {
		t.Fatalf("%d reservations, want 7", won.Load())
	}
	if cur, _, _ := s.SessionGoal(ctx, "chat-b"); cur.TurnsUsed != 7 {
		t.Fatalf("count %+v", cur)
	}
}

// H7.1b fix 1, finding 2: a reservation given back is bound to its goal (a
// cleared or replaced goal is not touched), and a cap the reservation alone
// filled (the person cut max_turns to the reserved count while the turn was
// being set up) opens again; one the real use fills stays shut.
func TestReleaseGoalTurnAfterACut(t *testing.T) {
	s, _ := openGoalStore(t)
	ctx := context.Background()
	g := newTestGoal(t, s, "chat-a", 20, nil)
	if _, err := s.RecordGoalTurn(ctx, "chat-a", 5, false); err != nil {
		t.Fatal(err)
	}
	// One turn used; the reservation makes it two; the person cuts to two.
	if _, err := s.ReserveGoalTurn(ctx, "chat-a", g.ID); err != nil {
		t.Fatal(err)
	}
	two := 2
	cut, err := s.SetGoalBudget(ctx, GoalBudgetChange{SessionID: "chat-a", GoalID: g.ID, MaxTurns: &two})
	if err != nil || cut.Status != GoalBudgetLimited {
		t.Fatalf("cut %+v %v", cut, err)
	}
	back, err := s.ReleaseGoalTurn(ctx, "chat-a", g.ID)
	if err != nil || back.TurnsUsed != 1 || back.Status != GoalActive || back.ClosedReason != "" {
		t.Fatalf("given back after a cut to the reserved count %+v %v", back, err)
	}
	// Cut to what was really used: the cap stays shut.
	if _, err := s.ReserveGoalTurn(ctx, "chat-a", g.ID); err != nil {
		t.Fatal(err)
	}
	one := 1
	if _, err := s.SetGoalBudget(ctx, GoalBudgetChange{SessionID: "chat-a", GoalID: g.ID, MaxTurns: &one}); err != nil {
		t.Fatal(err)
	}
	back, err = s.ReleaseGoalTurn(ctx, "chat-a", g.ID)
	if err != nil || back.TurnsUsed != 1 || back.Status != GoalBudgetLimited || back.ClosedReason != GoalReasonMaxTurns {
		t.Fatalf("given back after a cut to the used count %+v %v", back, err)
	}
	// Cleared, then a new goal: the old reservation's release touches neither.
	h := newTestGoal(t, s, "chat-b", 20, nil)
	if _, err := s.ReserveGoalTurn(ctx, "chat-b", h.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetGoalStatus(ctx, GoalStatusChange{SessionID: "chat-b", GoalID: h.ID, Status: GoalCleared, Actor: GoalActorUser}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReleaseGoalTurn(ctx, "chat-b", h.ID); !errors.Is(err, ErrNoGoal) {
		t.Fatalf("release of a cleared goal: %v", err)
	}
	k := newTestGoal(t, s, "chat-b", 20, nil)
	if _, err := s.ReleaseGoalTurn(ctx, "chat-b", h.ID); !errors.Is(err, ErrGoalConflict) {
		t.Fatalf("release onto a new goal: %v", err)
	}
	if cur, _, _ := s.SessionGoal(ctx, "chat-b"); cur.ID != k.ID || cur.TurnsUsed != 0 {
		t.Fatalf("new goal %+v", cur)
	}
}

// Acceptance 3 and 4 at the store: tokens count for every turn and close the
// goal at its budget; only automatic turns count as empty, three in a row
// block it with the reason; a person's turn counts no turn.
func TestRecordGoalUsage(t *testing.T) {
	s, _ := openGoalStore(t)
	ctx := context.Background()
	g := newTestGoal(t, s, "chat-a", 10, int64p(100))
	u, err := s.RecordGoalUsage(ctx, "chat-a", GoalUsage{Tokens: 60})
	if err != nil || u.TurnsUsed != 0 || u.TokensUsed != 60 || u.Status != GoalActive {
		t.Fatalf("person's turn %+v %v", u, err)
	}
	u, err = s.RecordGoalUsage(ctx, "chat-a", GoalUsage{GoalID: g.ID, Tokens: 40, Automatic: true})
	if err != nil || u.Status != GoalBudgetLimited || u.ClosedReason != GoalReasonTokenBudget {
		t.Fatalf("budget %+v %v", u, err)
	}
	if _, err := s.RecordGoalUsage(ctx, "chat-a", GoalUsage{Tokens: 1}); !errors.Is(err, ErrGoalNotActive) {
		t.Fatalf("usage on a limited goal: %v", err)
	}
	if _, err := s.RecordGoalUsage(ctx, "chat-a", GoalUsage{Tokens: -1}); err == nil {
		t.Fatal("negative tokens accepted")
	}

	newTestGoal(t, s, "chat-b", 10, nil)
	for i := 0; i < 2; i++ {
		if u, _ := s.RecordGoalUsage(ctx, "chat-b", GoalUsage{Automatic: true, Empty: true}); u.Status != GoalActive || u.EmptyTurns != i+1 {
			t.Fatalf("empty %d: %+v", i, u)
		}
	}
	// The person's empty turn neither counts nor resets.
	if u, _ := s.RecordGoalUsage(ctx, "chat-b", GoalUsage{Empty: true}); u.EmptyTurns != 2 {
		t.Fatalf("person's turn %+v", u)
	}
	u, _ = s.RecordGoalUsage(ctx, "chat-b", GoalUsage{Automatic: true, Empty: true})
	if u.Status != GoalBlocked || u.ClosedReason != GoalReasonEmptyTurns || u.LastNote == "" {
		t.Fatalf("third empty %+v", u)
	}
	// Usage for a goal that is no longer the one the turn ran for is not counted.
	newTestGoal(t, s, "chat-c", 10, nil)
	if _, err := s.RecordGoalUsage(ctx, "chat-c", GoalUsage{GoalID: "goal_eski", Tokens: 5}); !errors.Is(err, ErrGoalConflict) {
		t.Fatalf("stale goal: %v", err)
	}
}

// H7.1e item 3 at the store: the tokens of the turn that closed its goal
// (complete, blocked, paused by the model or the person, cleared) are added
// to that goal by its id: only tokens - status, turns, empty turns and the
// update time stay; never to another goal of the chat; an active goal's are
// RecordGoalUsage's.
func TestAddGoalTokens(t *testing.T) {
	s, _ := openGoalStore(t)
	ctx := context.Background()
	g := newTestGoal(t, s, "chat-a", 10, int64p(100))
	if _, err := s.ReserveGoalTurn(ctx, "chat-a", g.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddGoalTokens(ctx, "chat-a", g.ID, 5); !errors.Is(err, ErrGoalActive) {
		t.Fatalf("active goal: %v", err)
	}
	note := "bitti"
	done, err := s.SetGoalStatus(ctx, GoalStatusChange{SessionID: "chat-a", GoalID: g.ID, Status: GoalComplete, Actor: GoalActorModel,
		Note: &note, Evidence: []string{"ok"}})
	if err != nil {
		t.Fatal(err)
	}
	// Past the budget too: the status stays.
	u, err := s.AddGoalTokens(ctx, "chat-a", g.ID, 150)
	if err != nil || u.ID != g.ID || u.TokensUsed != 150 || u.Status != GoalComplete || u.TurnsUsed != 1 || u.EmptyTurns != 0 ||
		u.ClosedReason != done.ClosedReason || !u.UpdatedAt.Equal(done.UpdatedAt) {
		t.Fatalf("complete goal %+v %v", u, err)
	}
	if _, err := s.AddGoalTokens(ctx, "chat-a", g.ID, -1); err == nil {
		t.Fatal("negative tokens accepted")
	}
	if _, err := s.AddGoalTokens(ctx, "chat-b", g.ID, 1); !errors.Is(err, ErrNoGoal) {
		t.Fatalf("another chat: %v", err)
	}
	if _, err := s.AddGoalTokens(ctx, "chat-a", "", 1); err == nil {
		t.Fatal("no goal id accepted")
	}
	// Cleared and replaced while the turn ran: the cleared goal gets them,
	// the new one nothing.
	if _, err := s.SetGoalStatus(ctx, GoalStatusChange{SessionID: "chat-a", Status: GoalCleared, Actor: GoalActorUser}); err != nil {
		t.Fatal(err)
	}
	next := newTestGoal(t, s, "chat-a", 10, nil)
	if u, err := s.AddGoalTokens(ctx, "chat-a", g.ID, 7); err != nil || u.Status != GoalCleared || u.TokensUsed != 157 {
		t.Fatalf("cleared goal %+v %v", u, err)
	}
	if cur, _, _ := s.SessionGoal(ctx, "chat-a"); cur.ID != next.ID || cur.TokensUsed != 0 {
		t.Fatalf("the new goal %+v", cur)
	}
}

// Acceptance 10 at the store: a goal active when the store was opened is
// paused by the boot sweep, and one active in an earlier process is never
// reserved by this one even when the sweep did not run.
func TestGoalsAfterARestart(t *testing.T) {
	s, path := openGoalStore(t)
	ctx := context.Background()
	a := newTestGoal(t, s, "chat-a", 5, nil)
	newTestGoal(t, s, "chat-b", 5, nil)
	p := newTestGoal(t, s, "chat-c", 5, nil)
	s.SetGoalStatus(ctx, GoalStatusChange{SessionID: "chat-c", Status: GoalPaused, Actor: GoalActorUser})
	if !s.GoalStartedHere(a.ID) {
		t.Fatal("a goal created here is not known as this process's")
	}
	s.Close()

	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if s2.GoalStartedHere(a.ID) {
		t.Fatal("a reopened store knows an earlier process's goal")
	}
	if _, err := s2.ReserveGoalTurn(ctx, "chat-a", a.ID); !errors.Is(err, ErrGoalOtherBoot) {
		t.Fatalf("reservation of an earlier process's goal: %v", err)
	}
	n, err := s2.PauseActiveGoals(ctx, "gateway yeniden başladı")
	if err != nil || n != 2 {
		t.Fatalf("sweep %d %v", n, err)
	}
	for _, id := range []string{"chat-a", "chat-b"} {
		g, _, _ := s2.SessionGoal(ctx, id)
		if g.Status != GoalPaused || g.ClosedReason != GoalReasonRestart || g.LastNote != "gateway yeniden başladı" {
			t.Fatalf("%s after the sweep %+v", id, g)
		}
	}
	if g, _, _ := s2.SessionGoal(ctx, "chat-c"); g.Status != GoalPaused || g.ClosedReason != GoalReasonUser || g.ID != p.ID {
		t.Fatalf("paused goal touched %+v", g)
	}
	// The person resumes it here: from now on it is this process's.
	if _, err := s2.SetGoalStatus(ctx, GoalStatusChange{SessionID: "chat-a", Status: GoalActive, Actor: GoalActorUser}); err != nil {
		t.Fatal(err)
	}
	if !s2.GoalStartedHere(a.ID) {
		t.Fatal("a goal resumed here is not this process's")
	}
	if r, err := s2.ReserveGoalTurn(ctx, "chat-a", a.ID); err != nil || r.TurnsUsed != 1 {
		t.Fatalf("reservation after resume %+v %v", r, err)
	}
	// A budget raise that makes a limited goal active is this process's too.
	newTestGoal(t, s2, "chat-d", 1, nil)
	s2.RecordGoalTurn(ctx, "chat-d", 0, false)
	d, _, _ := s2.SessionGoal(ctx, "chat-d")
	s2.goalMu.Lock()
	delete(s2.goalsHere, d.ID) // as if an earlier process had started it
	s2.goalMu.Unlock()
	if _, err := s2.SetGoalBudget(ctx, GoalBudgetChange{SessionID: "chat-d", MaxTurns: intp(3), AllowRaise: true}); err != nil {
		t.Fatal(err)
	}
	if !s2.GoalStartedHere(d.ID) {
		t.Fatal("a goal a raise made active is not this process's")
	}
}
