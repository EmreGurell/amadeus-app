package room

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"path/filepath"
	"sync"
	"testing"
)

// H7.1a: a chat's long-running goal, kept in rooms.db beside its plan mark.

func openGoalStore(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rooms.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path
}

func int64p(n int64) *int64 { return &n }
func intp(n int) *int       { return &n }

func newTestGoal(t *testing.T, s *Store, session string, maxTurns int, budget *int64) Goal {
	t.Helper()
	g, err := s.CreateSessionGoal(context.Background(), NewGoal{
		SessionID: session, Objective: "Testleri yeşile çek", SuccessCriteria: []string{"go test geçiyor", "vet temiz"},
		Source: GoalSourceModel, MaxTurns: maxTurns, TokenBudget: budget,
	})
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// Acceptance 6: the goal outlives a reopen, field for field.
func TestSessionGoalSurvivesAReopen(t *testing.T) {
	s, path := openGoalStore(t)
	ctx := context.Background()
	if g, ok, err := s.SessionGoal(ctx, "chat-a"); err != nil || ok {
		t.Fatalf("no goal yet: %+v %v %v", g, ok, err)
	}
	created := newTestGoal(t, s, "chat-a", 7, int64p(5000))
	if created.Status != GoalActive || created.Source != GoalSourceModel || created.ID == "" || created.StartedAt.IsZero() {
		t.Fatalf("created %+v", created)
	}
	if _, err := s.RecordGoalTurn(ctx, "chat-a", 1200, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	g, ok, err := s2.SessionGoal(ctx, "chat-a")
	if err != nil || !ok {
		t.Fatalf("after reopen: %v %v", ok, err)
	}
	if g.ID != created.ID || g.Objective != "Testleri yeşile çek" || len(g.SuccessCriteria) != 2 || g.SuccessCriteria[1] != "vet temiz" ||
		g.MaxTurns != 7 || g.TokenBudget == nil || *g.TokenBudget != 5000 || g.TurnsUsed != 1 || g.TokensUsed != 1200 ||
		g.Status != GoalActive || !g.StartedAt.Equal(created.StartedAt) {
		t.Fatalf("reopened %+v", g)
	}
	if g.RemainingTurns() != 6 || g.RemainingTokens() == nil || *g.RemainingTokens() != 3800 {
		t.Fatalf("remaining %d %v", g.RemainingTurns(), g.RemainingTokens())
	}
	if _, ok, _ := s2.SessionGoal(ctx, "chat-b"); ok {
		t.Fatal("another session sees the goal")
	}
}

// Acceptance 6: a rooms.db from before H7.1a (no session_goals table) opens
// and takes a goal.
func TestSessionGoalOpensAnOldDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rooms.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetSessionPlanMode(context.Background(), "chat-a", PlanSourceUser, ""); err != nil {
		t.Fatal(err)
	}
	s.Close()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TABLE session_goals`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatalf("old database: %v", err)
	}
	defer s.Close()
	if p, err := s.SessionPlanMode(context.Background(), "chat-a"); err != nil || !p.On {
		t.Fatalf("plan mark lost: %+v %v", p, err)
	}
	newTestGoal(t, s, "chat-a", 3, nil)
}

// Acceptance 2: one unfinished goal per session; a complete or cleared one
// makes room for the next.
func TestSessionGoalOneUnfinishedPerSession(t *testing.T) {
	s, _ := openGoalStore(t)
	ctx := context.Background()
	first := newTestGoal(t, s, "chat-a", 5, nil)
	_, err := s.CreateSessionGoal(ctx, NewGoal{SessionID: "chat-a", Objective: "ikinci", Source: GoalSourceModel, MaxTurns: 3})
	if !errors.Is(err, ErrGoalExists) {
		t.Fatalf("second unfinished goal: %v", err)
	}
	newTestGoal(t, s, "chat-b", 5, nil) // another session is free
	for _, st := range []string{GoalPaused, GoalBlocked} {
		if _, err := s.SetGoalStatus(ctx, GoalStatusChange{SessionID: "chat-a", Status: st, Actor: GoalActorModel}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.CreateSessionGoal(ctx, NewGoal{SessionID: "chat-a", Objective: "x", Source: GoalSourceModel, MaxTurns: 3}); !errors.Is(err, ErrGoalExists) {
			t.Fatalf("%s goal still unfinished: %v", st, err)
		}
	}
	done, err := s.SetGoalStatus(ctx, GoalStatusChange{SessionID: "chat-a", GoalID: first.ID, Status: GoalComplete, Actor: GoalActorModel,
		Evidence: []string{"go test ./... ok"}, Note: strp("bitti")})
	if err != nil || done.Status != GoalComplete || done.LastNote != "bitti" || len(done.LastEvidence) != 1 || done.ClosedReason != GoalReasonModel {
		t.Fatalf("complete %+v %v", done, err)
	}
	if g, ok, _ := s.SessionGoal(ctx, "chat-a"); !ok || g.Status != GoalComplete {
		t.Fatalf("a complete goal stays readable: %+v %v", g, ok)
	}
	second, err := s.CreateSessionGoal(ctx, NewGoal{SessionID: "chat-a", Objective: "ikinci", Source: GoalSourceModel, MaxTurns: 3})
	if err != nil {
		t.Fatal(err)
	}
	if g, _, _ := s.SessionGoal(ctx, "chat-a"); g.ID != second.ID {
		t.Fatalf("current goal %+v", g)
	}
	if _, err := s.SetGoalStatus(ctx, GoalStatusChange{SessionID: "chat-a", Status: GoalCleared, Actor: GoalActorUser}); err != nil {
		t.Fatal(err)
	}
	if g, ok, _ := s.SessionGoal(ctx, "chat-a"); ok {
		t.Fatalf("cleared goal still read: %+v", g)
	}
	if _, err := s.CreateSessionGoal(ctx, NewGoal{SessionID: "chat-a", Objective: "üçüncü", Source: GoalSourceModel, MaxTurns: 3}); err != nil {
		t.Fatal(err)
	}
}

func strp(s string) *string { return &s }

// The transitions each actor may make; anything else leaves the goal as it
// was.
func TestSessionGoalTransitions(t *testing.T) {
	cases := []struct {
		from, to, actor string
		ok              bool
	}{
		{GoalActive, GoalComplete, GoalActorModel, true},
		{GoalActive, GoalBlocked, GoalActorModel, true},
		{GoalActive, GoalPaused, GoalActorModel, true},
		{GoalActive, GoalActive, GoalActorModel, false},
		{GoalActive, GoalBudgetLimited, GoalActorModel, false},
		{GoalActive, GoalUsageLimited, GoalActorModel, false},
		{GoalActive, GoalCleared, GoalActorModel, false},
		{GoalBudgetLimited, GoalComplete, GoalActorModel, true},
		{GoalBudgetLimited, GoalPaused, GoalActorModel, false},
		{GoalBudgetLimited, GoalBlocked, GoalActorModel, false},
		{GoalPaused, GoalActive, GoalActorUser, true},
		{GoalBlocked, GoalActive, GoalActorUser, true},
		{GoalBudgetLimited, GoalActive, GoalActorUser, false},
		{GoalUsageLimited, GoalActive, GoalActorUser, true},
		{GoalUsageLimited, GoalPaused, GoalActorUser, false},
		{GoalActive, GoalPaused, GoalActorUser, true},
		{GoalBudgetLimited, GoalPaused, GoalActorUser, false},
		{GoalBudgetLimited, GoalCleared, GoalActorUser, true},
		{GoalComplete, GoalCleared, GoalActorUser, true},
		{GoalComplete, GoalActive, GoalActorUser, false},
		{GoalCleared, GoalCleared, GoalActorUser, false},
		{GoalActive, GoalComplete, GoalActorUser, false},
	}
	for _, c := range cases {
		if got := GoalTransitionAllowed(c.from, c.to, c.actor); got != c.ok {
			t.Errorf("%s -> %s by %s = %v, want %v", c.from, c.to, c.actor, got, c.ok)
		}
	}
	s, _ := openGoalStore(t)
	ctx := context.Background()
	newTestGoal(t, s, "chat-a", 1, nil)
	if g, err := s.RecordGoalTurn(ctx, "chat-a", 0, false); err != nil || g.Status != GoalBudgetLimited {
		t.Fatalf("budget %+v %v", g, err)
	}
	_, err := s.SetGoalStatus(ctx, GoalStatusChange{SessionID: "chat-a", Status: GoalActive, Actor: GoalActorUser})
	if !errors.Is(err, ErrGoalTransition) {
		t.Fatalf("resume of a budget_limited goal: %v", err)
	}
	if g, _, _ := s.SessionGoal(ctx, "chat-a"); g.Status != GoalBudgetLimited {
		t.Fatalf("status changed: %+v", g)
	}
	if _, err := s.SetGoalStatus(ctx, GoalStatusChange{SessionID: "chat-x", Status: GoalPaused, Actor: GoalActorUser}); !errors.Is(err, ErrNoGoal) {
		t.Fatalf("no goal: %v", err)
	}
	// A stale id: the goal was replaced meanwhile.
	if _, err := s.SetGoalStatus(ctx, GoalStatusChange{SessionID: "chat-a", GoalID: "goal_eski", Status: GoalComplete, Actor: GoalActorModel, Evidence: []string{"x"}}); !errors.Is(err, ErrGoalConflict) {
		t.Fatalf("stale id: %v", err)
	}
}

// Acceptance 5: RecordGoalTurn counts turns and tokens; the cap is reached
// at equality; three empty turns in a row block; a turn with work resets the
// empty count.
func TestRecordGoalTurn(t *testing.T) {
	ctx := context.Background()
	t.Run("max_turns", func(t *testing.T) {
		s, _ := openGoalStore(t)
		newTestGoal(t, s, "chat-a", 2, nil)
		g, err := s.RecordGoalTurn(ctx, "chat-a", 10, false)
		if err != nil || g.Status != GoalActive || g.TurnsUsed != 1 {
			t.Fatalf("first %+v %v", g, err)
		}
		g, err = s.RecordGoalTurn(ctx, "chat-a", 10, false)
		if err != nil || g.Status != GoalBudgetLimited || g.TurnsUsed != 2 || g.ClosedReason != GoalReasonMaxTurns {
			t.Fatalf("second %+v %v", g, err)
		}
		if _, err := s.RecordGoalTurn(ctx, "chat-a", 10, false); !errors.Is(err, ErrGoalNotActive) {
			t.Fatalf("after the cap: %v", err)
		}
		if g, _, _ := s.SessionGoal(ctx, "chat-a"); g.TurnsUsed != 2 || g.TokensUsed != 20 {
			t.Fatalf("counted past the cap: %+v", g)
		}
	})
	t.Run("token_budget", func(t *testing.T) {
		s, _ := openGoalStore(t)
		newTestGoal(t, s, "chat-a", 20, int64p(1000))
		if g, _ := s.RecordGoalTurn(ctx, "chat-a", 999, false); g.Status != GoalActive {
			t.Fatalf("under budget %+v", g)
		}
		g, err := s.RecordGoalTurn(ctx, "chat-a", 1, false)
		if err != nil || g.Status != GoalBudgetLimited || g.ClosedReason != GoalReasonTokenBudget || g.TokensUsed != 1000 {
			t.Fatalf("at budget %+v %v", g, err)
		}
		if r := g.RemainingTokens(); r == nil || *r != 0 {
			t.Fatalf("remaining %v", r)
		}
	})
	t.Run("empty_turns", func(t *testing.T) {
		s, _ := openGoalStore(t)
		newTestGoal(t, s, "chat-a", 20, nil)
		for i, empty := range []bool{true, true, false, true, true} {
			g, err := s.RecordGoalTurn(ctx, "chat-a", 5, empty)
			if err != nil || g.Status != GoalActive {
				t.Fatalf("turn %d: %+v %v", i, g, err)
			}
		}
		g, _, _ := s.SessionGoal(ctx, "chat-a")
		if g.EmptyTurns != 2 {
			t.Fatalf("empty count %d", g.EmptyTurns)
		}
		g, err := s.RecordGoalTurn(ctx, "chat-a", 5, true)
		if err != nil || g.Status != GoalBlocked || g.ClosedReason != GoalReasonEmptyTurns || g.EmptyTurns != 3 {
			t.Fatalf("third empty %+v %v", g, err)
		}
	})
	t.Run("concurrent", func(t *testing.T) {
		s, _ := openGoalStore(t)
		newTestGoal(t, s, "chat-a", 30, nil)
		var wg sync.WaitGroup
		errs := make(chan error, 40)
		for i := 0; i < 40; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := s.RecordGoalTurn(ctx, "chat-a", 3, false); err != nil && !errors.Is(err, ErrGoalNotActive) {
					errs <- err
				}
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}
		g, _, _ := s.SessionGoal(ctx, "chat-a")
		if g.TurnsUsed != 30 || g.TokensUsed != 90 || g.Status != GoalBudgetLimited {
			t.Fatalf("after 40 racing turns on a cap of 30: %+v", g)
		}
	})
	t.Run("no_goal", func(t *testing.T) {
		s, _ := openGoalStore(t)
		if _, err := s.RecordGoalTurn(ctx, "chat-a", 1, false); !errors.Is(err, ErrNoGoal) {
			t.Fatalf("%v", err)
		}
	})
}

// Acceptance 4 (store half): a budget change re-reads the cap; a raise takes
// a budget_limited goal back to active, a cut to or below what was used
// limits it; an expectation that no longer holds is a conflict.
func TestSetGoalBudget(t *testing.T) {
	s, _ := openGoalStore(t)
	ctx := context.Background()
	g := newTestGoal(t, s, "chat-a", 2, nil)
	s.RecordGoalTurn(ctx, "chat-a", 0, false)
	g, _ = s.RecordGoalTurn(ctx, "chat-a", 0, false)
	if g.Status != GoalBudgetLimited {
		t.Fatalf("%+v", g)
	}
	g, err := s.SetGoalBudget(ctx, GoalBudgetChange{SessionID: "chat-a", GoalID: g.ID, MaxTurns: intp(4), AllowRaise: true,
		Expect: &GoalBudgetExpect{MaxTurns: 2}})
	if err != nil || g.Status != GoalActive || g.MaxTurns != 4 || g.ClosedReason != "" {
		t.Fatalf("raise %+v %v", g, err)
	}
	g, err = s.SetGoalBudget(ctx, GoalBudgetChange{SessionID: "chat-a", TokenBudget: int64p(500)})
	if err != nil || g.TokenBudget == nil || *g.TokenBudget != 500 || g.Status != GoalActive {
		t.Fatalf("token budget %+v %v", g, err)
	}
	if _, err := s.SetGoalBudget(ctx, GoalBudgetChange{SessionID: "chat-a", MaxTurns: intp(9), Expect: &GoalBudgetExpect{MaxTurns: 2}}); !errors.Is(err, ErrGoalConflict) {
		t.Fatalf("stale expectation: %v", err)
	}
	g, err = s.SetGoalBudget(ctx, GoalBudgetChange{SessionID: "chat-a", MaxTurns: intp(2)})
	if err != nil || g.Status != GoalBudgetLimited || g.ClosedReason != GoalReasonMaxTurns {
		t.Fatalf("cut to the used count %+v %v", g, err)
	}
	g, err = s.SetGoalBudget(ctx, GoalBudgetChange{SessionID: "chat-a", MaxTurns: intp(3), ClearTokenBudget: true, AllowRaise: true,
		Expect: &GoalBudgetExpect{MaxTurns: 2, TokenBudget: int64p(500)}})
	if err != nil || g.TokenBudget != nil || g.Status != GoalActive {
		t.Fatalf("clear token budget %+v %v", g, err)
	}
	if _, err := s.SetGoalBudget(ctx, GoalBudgetChange{SessionID: "chat-a", MaxTurns: intp(0)}); err == nil {
		t.Fatal("max_turns 0 accepted")
	}
	s.SetGoalStatus(ctx, GoalStatusChange{SessionID: "chat-a", Status: GoalComplete, Actor: GoalActorModel, Evidence: []string{"x"}})
	if _, err := s.SetGoalBudget(ctx, GoalBudgetChange{SessionID: "chat-a", MaxTurns: intp(9)}); !errors.Is(err, ErrGoalTransition) {
		t.Fatalf("budget of a complete goal: %v", err)
	}
}

// Fix 1 (store half): a budget write never grows a limit unless the person
// stands behind it (AllowRaise: their endpoint, or a card they approved), and
// a write tied to the limits it read fails once they changed. The review's
// order: the model reads 20, the person cuts to 10, the model's cut to 15
// arrives - it must not land.
func TestSetGoalBudgetNeverGrowsWithoutThePerson(t *testing.T) {
	s, _ := openGoalStore(t)
	ctx := context.Background()
	g := newTestGoal(t, s, "chat-a", 20, int64p(5000))
	if _, err := s.SetGoalBudget(ctx, GoalBudgetChange{SessionID: "chat-a", GoalID: g.ID, MaxTurns: intp(10), AllowRaise: true}); err != nil {
		t.Fatal(err)
	}
	_, err := s.SetGoalBudget(ctx, GoalBudgetChange{SessionID: "chat-a", GoalID: g.ID, MaxTurns: intp(15),
		Expect: &GoalBudgetExpect{MaxTurns: 20, TokenBudget: int64p(5000)}})
	if !errors.Is(err, ErrGoalBudgetChanged) || !errors.Is(err, ErrGoalConflict) {
		t.Fatalf("stale read: %v", err)
	}
	// Without an expectation, the store still refuses to grow it.
	for _, c := range []GoalBudgetChange{
		{MaxTurns: intp(15)},
		{TokenBudget: int64p(6000)},
		{ClearTokenBudget: true},
	} {
		c.SessionID = "chat-a"
		if _, err := s.SetGoalBudget(ctx, c); !errors.Is(err, ErrGoalBudgetRaise) {
			t.Fatalf("%+v: %v", c, err)
		}
	}
	if cur, _, _ := s.SessionGoal(ctx, "chat-a"); cur.MaxTurns != 10 || cur.TokenBudget == nil || *cur.TokenBudget != 5000 {
		t.Fatalf("limits grew: %+v", cur)
	}
	// A cut needs no flag; a raise with it lands.
	if cur, err := s.SetGoalBudget(ctx, GoalBudgetChange{SessionID: "chat-a", MaxTurns: intp(8), TokenBudget: int64p(4000)}); err != nil || cur.MaxTurns != 8 {
		t.Fatalf("cut %+v %v", cur, err)
	}
	if cur, err := s.SetGoalBudget(ctx, GoalBudgetChange{SessionID: "chat-a", MaxTurns: intp(12), ClearTokenBudget: true, AllowRaise: true,
		Expect: &GoalBudgetExpect{MaxTurns: 8, TokenBudget: int64p(4000)}}); err != nil || cur.MaxTurns != 12 || cur.TokenBudget != nil {
		t.Fatalf("approved raise %+v %v", cur, err)
	}
}

// Fix 2: the counters saturate instead of wrapping, so a limit still trips
// near MaxInt64.
func TestRecordGoalTurnSaturates(t *testing.T) {
	ctx := context.Background()
	s, _ := openGoalStore(t)
	newTestGoal(t, s, "chat-a", 20, nil)
	if _, err := s.RecordGoalTurn(ctx, "chat-a", math.MaxInt64-5, false); err != nil {
		t.Fatal(err)
	}
	g, err := s.RecordGoalTurn(ctx, "chat-a", 10, false)
	if err != nil || g.TokensUsed != math.MaxInt64 || g.Status != GoalActive {
		t.Fatalf("saturated %+v %v", g, err)
	}
	if g, err = s.SetGoalBudget(ctx, GoalBudgetChange{SessionID: "chat-a", TokenBudget: int64p(100)}); err != nil ||
		g.Status != GoalBudgetLimited || g.ClosedReason != GoalReasonTokenBudget {
		t.Fatalf("budget under a saturated count %+v %v", g, err)
	}
	if r := g.RemainingTokens(); r == nil || *r != 0 {
		t.Fatalf("remaining %v", r)
	}

	s2, _ := openGoalStore(t)
	newTestGoal(t, s2, "chat-a", 20, int64p(math.MaxInt64))
	s2.RecordGoalTurn(ctx, "chat-a", math.MaxInt64-1, false)
	if g, err := s2.RecordGoalTurn(ctx, "chat-a", math.MaxInt64, false); err != nil || g.Status != GoalBudgetLimited || g.TokensUsed != math.MaxInt64 {
		t.Fatalf("budget at MaxInt64 %+v %v", g, err)
	}
	if _, err := s2.RecordGoalTurn(ctx, "chat-a", -1, false); err == nil {
		t.Fatal("negative tokens accepted")
	}

	// A turn count at its top does not wrap either.
	s3, _ := openGoalStore(t)
	g = newTestGoal(t, s3, "chat-a", math.MaxInt, nil)
	if _, err := s3.db.Exec(`UPDATE session_goals SET turns_used = ? WHERE id = ?`, math.MaxInt-1, g.ID); err != nil {
		t.Fatal(err)
	}
	if g, err := s3.RecordGoalTurn(ctx, "chat-a", 0, false); err != nil || g.TurnsUsed != math.MaxInt || g.Status != GoalBudgetLimited {
		t.Fatalf("turns at MaxInt %+v %v", g, err)
	}
}

// Fix 4: a usage-limited goal is not paused (that would make resume a way
// round the limit); the person resumes it directly, the model cannot.
func TestUsageLimitedGoal(t *testing.T) {
	for _, c := range []struct {
		from, to, actor string
		ok              bool
	}{
		{GoalUsageLimited, GoalPaused, GoalActorUser, false},
		{GoalUsageLimited, GoalActive, GoalActorUser, true},
		{GoalUsageLimited, GoalActive, GoalActorModel, false},
		{GoalUsageLimited, GoalPaused, GoalActorModel, false},
		{GoalUsageLimited, GoalCleared, GoalActorUser, true},
		{GoalUsageLimited, GoalComplete, GoalActorModel, true},
	} {
		if got := GoalTransitionAllowed(c.from, c.to, c.actor); got != c.ok {
			t.Errorf("%s -> %s by %s = %v, want %v", c.from, c.to, c.actor, got, c.ok)
		}
	}
	s, _ := openGoalStore(t)
	ctx := context.Background()
	g := newTestGoal(t, s, "chat-a", 5, nil)
	if _, err := s.db.Exec(`UPDATE session_goals SET status = ?, closed_reason = 'usage' WHERE id = ?`, GoalUsageLimited, g.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetGoalStatus(ctx, GoalStatusChange{SessionID: "chat-a", Status: GoalPaused, Actor: GoalActorUser}); !errors.Is(err, ErrGoalTransition) {
		t.Fatalf("pause of a usage_limited goal: %v", err)
	}
	if _, err := s.SetGoalStatus(ctx, GoalStatusChange{SessionID: "chat-a", Status: GoalPaused, Actor: GoalActorModel}); !errors.Is(err, ErrGoalTransition) {
		t.Fatalf("model pause of a usage_limited goal: %v", err)
	}
	g, err := s.SetGoalStatus(ctx, GoalStatusChange{SessionID: "chat-a", Status: GoalActive, Actor: GoalActorUser})
	if err != nil || g.Status != GoalActive || g.ClosedReason != "" {
		t.Fatalf("resume %+v %v", g, err)
	}
}

func TestGoalLimits(t *testing.T) {
	l := DefaultGoalLimits()
	if l.DefaultMaxTurns != 20 || l.MaxTurnsCeiling != 50 || l.TokenBudgetCeiling != 0 {
		t.Fatalf("defaults %+v", l)
	}
	if err := l.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []GoalLimits{{DefaultMaxTurns: 0, MaxTurnsCeiling: 50}, {DefaultMaxTurns: 60, MaxTurnsCeiling: 50}, {DefaultMaxTurns: 20, MaxTurnsCeiling: 50, TokenBudgetCeiling: -1}} {
		if bad.Validate() == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
	if l.CheckMaxTurns(50) != nil || l.CheckMaxTurns(51) == nil || l.CheckMaxTurns(0) == nil {
		t.Fatal("max turns bounds")
	}
	if l.CheckTokenBudget(nil) != nil || l.CheckTokenBudget(int64p(1<<40)) != nil || l.CheckTokenBudget(int64p(0)) == nil {
		t.Fatal("token budget without a ceiling")
	}
	c := GoalLimits{DefaultMaxTurns: 20, MaxTurnsCeiling: 50, TokenBudgetCeiling: 1000}
	if c.CheckTokenBudget(nil) == nil || c.CheckTokenBudget(int64p(1001)) == nil || c.CheckTokenBudget(int64p(1000)) != nil {
		t.Fatal("token budget with a ceiling")
	}
}
