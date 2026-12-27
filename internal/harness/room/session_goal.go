package room

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// A chat's long-running goal (H7.1a): what the model proposed and the person
// approved, its limits and what it has used, kept in rooms.db beside the
// chat's plan mark. A session has at most one unfinished goal; finished ones
// (complete, cleared) stay as rows, and the session's goal is its newest row
// unless that one was cleared.
//
// Every write goes through one mutex and one transaction, and lands only if
// the row still has the id, status and updated_at it was read with
// (compare-and-set), so two writers racing never both win.

// Goal statuses.
const (
	GoalActive        = "active"
	GoalPaused        = "paused"
	GoalBlocked       = "blocked"
	GoalBudgetLimited = "budget_limited"
	GoalUsageLimited  = "usage_limited"
	GoalComplete      = "complete"
	GoalCleared       = "cleared"
)

// Who opened a goal.
const (
	GoalSourceModel = "model"
	GoalSourceUser  = "user"
)

// Who changes a goal's status (GoalTransitionAllowed).
const (
	GoalActorModel  = "model"
	GoalActorUser   = "user"
	GoalActorSystem = "system"
)

// Why a goal left active (Goal.ClosedReason); empty while active.
const (
	GoalReasonModel       = "model"
	GoalReasonUser        = "user"
	GoalReasonMaxTurns    = "max_turns"
	GoalReasonTokenBudget = "token_budget"
	GoalReasonEmptyTurns  = "empty_turns"
	// The goal loop's own (H7.1b): a goal turn the person stopped, one that
	// ended on a usage limit, one that failed (or could not start), and the
	// gateway's restart.
	GoalReasonStopped    = "stopped"
	GoalReasonUsageLimit = "usage_limit"
	GoalReasonError      = "error"
	GoalReasonRestart    = "restart"
)

// GoalNoProgressNote is the note of a goal the empty-turn limit blocked.
const GoalNoProgressNote = "ilerleme yok: art arda 3 otomatik turda ne araç çağrısı ne metin"

// Defaults (owner's decision): 20 automatic turns, a configurable ceiling of
// 50, no token budget unless one is asked for, blocked after 3 empty turns in
// a row.
const (
	DefaultGoalMaxTurns        = 20
	DefaultGoalMaxTurnsCeiling = 50
	GoalEmptyTurnLimit         = 3
)

var (
	// ErrNoGoal: the session has no goal (or its goal was cleared).
	ErrNoGoal = errors.New("oturumda hedef yok")
	// ErrGoalExists: the session already has an unfinished goal.
	ErrGoalExists = errors.New("oturumda bitmemiş bir hedef var")
	// ErrGoalConflict: the goal changed between the read and the write.
	ErrGoalConflict = errors.New("hedef bu sırada değişti")
	// ErrGoalTransition: the goal cannot move to that status from where it is.
	ErrGoalTransition = errors.New("hedef bu duruma geçemez")
	// ErrGoalNotActive: RecordGoalTurn on a goal that is not active.
	ErrGoalNotActive = errors.New("hedef etkin değil")
	// ErrGoalBudgetChanged: the limits are no longer the ones the caller read
	// (GoalBudgetChange.Expect). It is an ErrGoalConflict.
	ErrGoalBudgetChanged = fmt.Errorf("%w: bütçe bu sırada değişti", ErrGoalConflict)
	// ErrGoalBudgetRaise: a budget write would grow a limit without the
	// person behind it (GoalBudgetChange.AllowRaise).
	ErrGoalBudgetRaise = errors.New("hedef bütçesi kullanıcı onayı olmadan büyütülemez")
	// ErrGoalBudgetUsed: ReserveGoalTurn on a goal whose limits are used up.
	ErrGoalBudgetUsed = errors.New("hedefin bütçesi doldu")
	// ErrGoalOtherBoot: ReserveGoalTurn on a goal that was not started (or
	// resumed) through this store, i.e. in this process: a goal left active by
	// an earlier gateway run is never carried on by this one.
	ErrGoalOtherBoot = errors.New("hedef bu gateway sürecinde başlatılmadı")
	// ErrGoalActive: AddGoalTokens on a goal still active (its usage is
	// RecordGoalUsage's).
	ErrGoalActive = errors.New("hedef hâlâ etkin")
)

// GoalLimits are the gateway's goal limits (flags -goal-max-turns,
// -goal-max-turns-ceiling, -goal-token-budget-ceiling).
type GoalLimits struct {
	// DefaultMaxTurns is a new goal's turn cap when none is asked for.
	DefaultMaxTurns int
	// MaxTurnsCeiling is the highest turn cap anyone may set.
	MaxTurnsCeiling int
	// TokenBudgetCeiling is the highest token budget anyone may set, and the
	// budget of a goal created without one; 0 means none - and then a goal
	// may also run without a token budget.
	TokenBudgetCeiling int64
}

// DefaultGoalLimits are the limits without flags.
func DefaultGoalLimits() GoalLimits {
	return GoalLimits{DefaultMaxTurns: DefaultGoalMaxTurns, MaxTurnsCeiling: DefaultGoalMaxTurnsCeiling}
}

// Validate reports limits that cannot work together.
func (l GoalLimits) Validate() error {
	switch {
	case l.MaxTurnsCeiling < 1:
		return errors.New("hedef tur tavanı en az 1 olmalı")
	case l.DefaultMaxTurns < 1 || l.DefaultMaxTurns > l.MaxTurnsCeiling:
		return fmt.Errorf("varsayılan hedef tur sınırı 1..%d aralığında olmalı", l.MaxTurnsCeiling)
	case l.TokenBudgetCeiling < 0:
		return errors.New("hedef token bütçesi tavanı negatif olamaz (0 = tavan yok)")
	}
	return nil
}

// OrDefault is l, or DefaultGoalLimits when l is the zero value or invalid.
func (l GoalLimits) OrDefault() GoalLimits {
	if l.Validate() != nil {
		return DefaultGoalLimits()
	}
	return l
}

// CheckMaxTurns reports a turn cap outside 1..MaxTurnsCeiling.
func (l GoalLimits) CheckMaxTurns(n int) error {
	if n < 1 || n > l.MaxTurnsCeiling {
		return fmt.Errorf("max_turns 1..%d aralığında olmalı (yapılandırma tavanı %d)", l.MaxTurnsCeiling, l.MaxTurnsCeiling)
	}
	return nil
}

// CheckTokenBudget reports a token budget (nil: none) the limits do not
// allow: not positive, above the ceiling, or none while there is a ceiling.
func (l GoalLimits) CheckTokenBudget(n *int64) error {
	if n == nil {
		if l.TokenBudgetCeiling > 0 {
			return fmt.Errorf("token bütçesi kaldırılamaz: yapılandırma tavanı %d", l.TokenBudgetCeiling)
		}
		return nil
	}
	if *n < 1 {
		return errors.New("token_budget pozitif bir tam sayı olmalı")
	}
	if l.TokenBudgetCeiling > 0 && *n > l.TokenBudgetCeiling {
		return fmt.Errorf("token_budget yapılandırma tavanını (%d) aşıyor", l.TokenBudgetCeiling)
	}
	return nil
}

// Goal is a session's goal as stored.
type Goal struct {
	ID              string
	SessionID       string
	Objective       string
	SuccessCriteria []string
	Status          string
	Source          string
	MaxTurns        int
	// TokenBudget is nil when the goal has none.
	TokenBudget *int64
	TurnsUsed   int
	TokensUsed  int64
	// EmptyTurns counts the empty turns in a row (RecordGoalTurn).
	EmptyTurns   int
	LastNote     string
	LastEvidence []string
	// ClosedReason says why the goal left active (GoalReason*); empty while
	// active.
	ClosedReason string
	CreatedAt    time.Time
	UpdatedAt    time.Time
	StartedAt    time.Time

	updatedRaw string
}

// GoalUnfinished reports whether status is one a goal can still go on from.
func GoalUnfinished(status string) bool {
	switch status {
	case GoalActive, GoalPaused, GoalBlocked, GoalBudgetLimited, GoalUsageLimited:
		return true
	}
	return false
}

// Unfinished reports whether the goal is neither complete nor cleared.
func (g Goal) Unfinished() bool { return GoalUnfinished(g.Status) }

// RemainingTurns is the turns left under the cap, never below zero.
func (g Goal) RemainingTurns() int { return max(g.MaxTurns-g.TurnsUsed, 0) }

// RemainingTokens is the tokens left under the budget, never below zero; nil
// without a budget.
func (g Goal) RemainingTokens() *int64 {
	if g.TokenBudget == nil {
		return nil
	}
	n := max(*g.TokenBudget-g.TokensUsed, 0)
	return &n
}

// Elapsed is the wall time since the goal started, as of now.
func (g Goal) Elapsed(now time.Time) time.Duration {
	if g.StartedAt.IsZero() || now.Before(g.StartedAt) {
		return 0
	}
	return now.Sub(g.StartedAt)
}

// limitReached is the reason the goal's limits are used up, empty when they
// are not.
func (g Goal) limitReached() string {
	if g.TurnsUsed >= g.MaxTurns {
		return GoalReasonMaxTurns
	}
	if g.TokenBudget != nil && g.TokensUsed >= *g.TokenBudget {
		return GoalReasonTokenBudget
	}
	return ""
}

// GoalTransitionAllowed reports whether actor may move a goal from one status
// to another:
//
//   - the model completes an unfinished goal, and pauses or blocks one that is
//     active, paused or blocked - never one a limit stopped, which only the
//     person's budget or clear moves on (a paused or blocked goal may be
//     resumed);
//   - the person pauses an active or blocked goal, resumes (active) a paused,
//     blocked or usage-limited one, and clears any goal not yet cleared. A
//     usage-limited goal is not paused: resuming it is the person's explicit
//     call, and a pause would make that a back door for anyone who may
//     resume a paused goal; the model never resumes it;
//   - the system limits or blocks an active goal (RecordGoalTurn,
//     RecordGoalUsage), and the goal loop (H7.1b) pauses one whose turn the
//     person stopped, usage-limits one whose turn hit a usage limit and
//     blocks one whose turn failed - always from active only.
//
// A budget change moves between active and budget_limited on its own
// (SetGoalBudget).
func GoalTransitionAllowed(from, to, actor string) bool {
	in := func(set ...string) bool {
		for _, s := range set {
			if from == s {
				return true
			}
		}
		return false
	}
	switch actor {
	case GoalActorModel:
		switch to {
		case GoalComplete:
			return GoalUnfinished(from)
		case GoalPaused, GoalBlocked:
			return in(GoalActive, GoalPaused, GoalBlocked)
		}
	case GoalActorUser:
		switch to {
		case GoalPaused:
			return in(GoalActive, GoalPaused, GoalBlocked)
		case GoalActive:
			return in(GoalActive, GoalPaused, GoalBlocked, GoalUsageLimited)
		case GoalCleared:
			return from != GoalCleared && from != ""
		}
	case GoalActorSystem:
		switch to {
		case GoalBudgetLimited, GoalBlocked, GoalPaused, GoalUsageLimited:
			return from == GoalActive
		}
	}
	return false
}

// NewGoal is a goal about to start: the person approved it.
type NewGoal struct {
	SessionID       string
	Objective       string
	SuccessCriteria []string
	Source          string
	MaxTurns        int
	TokenBudget     *int64
}

const goalColumns = `id, session_id, objective, success_criteria, status, source, max_turns, token_budget,
	turns_used, tokens_used, empty_turns, last_note, last_evidence, closed_reason, created_at, updated_at, started_at`

// CreateSessionGoal starts an active goal for its session. ErrGoalExists when
// the session already has an unfinished one. The caller has checked the
// limits (GoalLimits); here only what no goal can be.
func (s *Store) CreateSessionGoal(ctx context.Context, n NewGoal) (Goal, error) {
	if s.db == nil {
		return Goal{}, ErrClosed
	}
	switch {
	case n.SessionID == "":
		return Goal{}, errors.New("room: session id is required")
	case strings.TrimSpace(n.Objective) == "":
		return Goal{}, errors.New("room: goal objective is required")
	case n.Source != GoalSourceModel && n.Source != GoalSourceUser:
		return Goal{}, errors.New("room: unknown goal source")
	case n.MaxTurns < 1:
		return Goal{}, errors.New("room: goal max_turns must be at least 1")
	case n.TokenBudget != nil && *n.TokenBudget < 1:
		return Goal{}, errors.New("room: goal token budget must be positive")
	}
	s.goalMu.Lock()
	defer s.goalMu.Unlock()
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return Goal{}, err
	}
	defer tx.Rollback()
	if cur, ok, err := latestGoal(ctx, tx, n.SessionID); err != nil {
		return Goal{}, err
	} else if ok && cur.Unfinished() {
		return Goal{}, ErrGoalExists
	}
	now := time.Now()
	stamp := now.Format(timeFormat)
	g := Goal{
		ID: newGoalID(), SessionID: n.SessionID, Objective: n.Objective, SuccessCriteria: nonNil(n.SuccessCriteria),
		Status: GoalActive, Source: n.Source, MaxTurns: n.MaxTurns, TokenBudget: n.TokenBudget,
		LastEvidence: []string{}, CreatedAt: now, UpdatedAt: now, StartedAt: now, updatedRaw: stamp,
	}
	criteria, _ := json.Marshal(g.SuccessCriteria)
	_, err = tx.ExecContext(ctx, `INSERT INTO session_goals (`+goalColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, 0, 0, '', '[]', '', ?, ?, ?)`,
		g.ID, g.SessionID, g.Objective, string(criteria), g.Status, g.Source, g.MaxTurns, nullableInt64(g.TokenBudget), stamp, stamp, stamp)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return Goal{}, ErrGoalExists
		}
		return Goal{}, err
	}
	if err := tx.Commit(); err != nil {
		return Goal{}, err
	}
	s.markGoalHereLocked(g.ID)
	return g, nil
}

// markGoalHereLocked records that goal id became active in this process. The
// caller holds goalMu.
func (s *Store) markGoalHereLocked(id string) {
	if s.goalsHere == nil {
		s.goalsHere = map[string]struct{}{}
	}
	s.goalsHere[id] = struct{}{}
}

// GoalStartedHere reports whether goal id was started, resumed or made active
// again by a budget through this store, i.e. in this gateway process.
func (s *Store) GoalStartedHere(id string) bool {
	s.goalMu.Lock()
	defer s.goalMu.Unlock()
	_, ok := s.goalsHere[id]
	return ok
}

// SessionGoal is the session's goal: its newest one, unless that was
// cleared. ok false when there is none.
func (s *Store) SessionGoal(ctx context.Context, sessionID string) (Goal, bool, error) {
	if s.db == nil {
		return Goal{}, false, ErrClosed
	}
	g, ok, err := latestGoal(ctx, s.db, sessionID)
	if err != nil || !ok || g.Status == GoalCleared {
		return Goal{}, false, err
	}
	return g, true, nil
}

// GoalStatusChange moves a session's goal to Status on Actor's behalf.
type GoalStatusChange struct {
	SessionID string
	// GoalID, when set, is the goal the caller read: a different current goal
	// is ErrGoalConflict.
	GoalID string
	Status string
	Actor  string
	// Note replaces the goal's last note when set.
	Note *string
	// Evidence replaces the goal's last evidence when not nil.
	Evidence []string
	// Reason, when set, is the closed reason a move away from active gets
	// (the system's: GoalReasonStopped, ...); empty is the actor's own.
	Reason string
}

// SetGoalStatus applies c: ErrNoGoal without a goal, ErrGoalTransition when
// the actor may not make that move (GoalTransitionAllowed), the goal as it
// was left otherwise. A move to the status the goal is already in is allowed
// where the table allows it and changes only the note and evidence.
func (s *Store) SetGoalStatus(ctx context.Context, c GoalStatusChange) (Goal, error) {
	return s.mutateGoal(ctx, c.SessionID, c.GoalID, func(g *Goal) error {
		if !GoalTransitionAllowed(g.Status, c.Status, c.Actor) {
			return fmt.Errorf("%w: %s -> %s", ErrGoalTransition, g.Status, c.Status)
		}
		if g.Status != c.Status {
			g.Status = c.Status
			g.ClosedReason = ""
			switch {
			case c.Status == GoalActive:
				g.EmptyTurns = 0
			case c.Reason != "":
				g.ClosedReason = c.Reason
			case c.Actor == GoalActorModel:
				g.ClosedReason = GoalReasonModel
			default:
				g.ClosedReason = GoalReasonUser
			}
		}
		if c.Note != nil {
			g.LastNote = *c.Note
		}
		if c.Evidence != nil {
			g.LastEvidence = c.Evidence
		}
		return nil
	})
}

// GoalBudgetChange changes an unfinished goal's limits.
type GoalBudgetChange struct {
	SessionID string
	// GoalID, when set, is the goal the caller read (ErrGoalConflict).
	GoalID string
	// MaxTurns, when set, is the new turn cap (at least 1).
	MaxTurns *int
	// TokenBudget, when set, is the new token budget (positive);
	// ClearTokenBudget removes the budget instead.
	TokenBudget      *int64
	ClearTokenBudget bool
	// Expect, when set, are the limits the caller read and decided on: limits
	// that changed meanwhile are ErrGoalBudgetChanged and nothing is written.
	// The model's writes (SetGoalBudget tool) always set it.
	Expect *GoalBudgetExpect
	// AllowRaise lets the change grow a limit (a higher turn cap or token
	// budget, or no token budget where there was one). Only the person sets
	// it: their budget endpoint, or a raise they approved on a card. Without
	// it a growing change is ErrGoalBudgetRaise, whatever the caller read.
	AllowRaise bool
}

// GoalBudgetExpect are a goal's limits as a caller read them.
type GoalBudgetExpect struct {
	MaxTurns    int
	TokenBudget *int64
}

// SetGoalBudget applies c to the session's unfinished goal
// (ErrGoalTransition for a finished one) and reads the limits again: an
// active goal whose limits are now used up is budget_limited, a
// budget_limited one with room again is active. The caller has checked the
// ceilings; a raise lands only with AllowRaise (ErrGoalBudgetRaise), and
// only while the limits are still Expect (ErrGoalBudgetChanged).
func (s *Store) SetGoalBudget(ctx context.Context, c GoalBudgetChange) (Goal, error) {
	if c.MaxTurns != nil && *c.MaxTurns < 1 {
		return Goal{}, errors.New("room: goal max_turns must be at least 1")
	}
	if c.TokenBudget != nil && *c.TokenBudget < 1 {
		return Goal{}, errors.New("room: goal token budget must be positive")
	}
	return s.mutateGoal(ctx, c.SessionID, c.GoalID, func(g *Goal) error {
		if !g.Unfinished() {
			return fmt.Errorf("%w: %s hedefin bütçesi değişmez", ErrGoalTransition, g.Status)
		}
		if e := c.Expect; e != nil && (e.MaxTurns != g.MaxTurns || !sameBudget(e.TokenBudget, g.TokenBudget)) {
			return ErrGoalBudgetChanged
		}
		oldTurns, oldBudget := g.MaxTurns, g.TokenBudget
		if c.MaxTurns != nil {
			g.MaxTurns = *c.MaxTurns
		}
		switch {
		case c.ClearTokenBudget:
			g.TokenBudget = nil
		case c.TokenBudget != nil:
			n := *c.TokenBudget
			g.TokenBudget = &n
		}
		if !c.AllowRaise && budgetGrows(oldTurns, oldBudget, g.MaxTurns, g.TokenBudget) {
			return ErrGoalBudgetRaise
		}
		reached := g.limitReached()
		switch {
		case g.Status == GoalBudgetLimited && reached == "":
			g.Status, g.ClosedReason, g.EmptyTurns = GoalActive, "", 0
		case g.Status == GoalActive && reached != "":
			g.Status, g.ClosedReason = GoalBudgetLimited, reached
		case g.Status == GoalBudgetLimited:
			g.ClosedReason = reached
		}
		return nil
	})
}

// RecordGoalTurn counts one turn of the session's active goal (H7.1b calls it
// when a goal turn ends): tokens it used and whether it was empty (no tool
// call and no text). The goal becomes budget_limited when the count reaches
// its turn cap or token budget, else blocked after GoalEmptyTurnLimit empty
// turns in a row; a turn that was not empty resets that count. ErrNoGoal
// without a goal, ErrGoalNotActive (and nothing counted) when it is not
// active.
func (s *Store) RecordGoalTurn(ctx context.Context, sessionID string, tokens int64, empty bool) (Goal, error) {
	return s.recordGoal(ctx, sessionID, GoalUsage{Tokens: tokens, Empty: empty, Automatic: true}, true)
}

// GoalUsage is what one finished turn of a chat with an active goal used
// (H7.1b, RecordGoalUsage).
type GoalUsage struct {
	// GoalID, when set, is the goal the turn ran for: a different current
	// goal is ErrGoalConflict and nothing is counted.
	GoalID string
	// Tokens the turn used (input + output + cache writes; never negative).
	Tokens int64
	// Automatic: the goal loop's own turn. Only such a turn counts as empty
	// or resets the empty count; the person's turns leave it as it is.
	Automatic bool
	// Empty: no tool call and no text (read only with Automatic).
	Empty bool
}

// RecordGoalUsage counts a finished turn's usage on the session's active goal
// without counting a turn: the goal loop's turns are counted when they are
// reserved (ReserveGoalTurn), the person's are not counted at all. The goal
// becomes budget_limited when its turn cap or token budget is reached, else
// blocked after GoalEmptyTurnLimit empty automatic turns in a row (with
// GoalNoProgressNote). ErrNoGoal without a goal, ErrGoalNotActive (nothing
// counted) when it is not active.
func (s *Store) RecordGoalUsage(ctx context.Context, sessionID string, u GoalUsage) (Goal, error) {
	return s.recordGoal(ctx, sessionID, u, false)
}

func (s *Store) recordGoal(ctx context.Context, sessionID string, u GoalUsage, countTurn bool) (Goal, error) {
	if u.Tokens < 0 {
		return Goal{}, errors.New("room: negative token count")
	}
	return s.mutateGoal(ctx, sessionID, u.GoalID, func(g *Goal) error {
		if g.Status != GoalActive {
			return ErrGoalNotActive
		}
		// Saturating: a count at its top stays there instead of wrapping
		// negative, so the limits still trip.
		if countTurn {
			g.TurnsUsed = satAdd(g.TurnsUsed, 1)
		}
		g.TokensUsed = satAdd64(max(g.TokensUsed, 0), u.Tokens)
		switch {
		case !u.Automatic:
		case u.Empty:
			g.EmptyTurns = satAdd(g.EmptyTurns, 1)
		default:
			g.EmptyTurns = 0
		}
		if reason := g.limitReached(); reason != "" {
			g.Status, g.ClosedReason = GoalBudgetLimited, reason
		} else if g.EmptyTurns >= GoalEmptyTurnLimit {
			g.Status, g.ClosedReason, g.LastNote = GoalBlocked, GoalReasonEmptyTurns, GoalNoProgressNote
		}
		return nil
	})
}

// AddGoalTokens adds a finished turn's tokens to goal goalID of sessionID
// after the goal stopped being active during that turn (H7.1e, live finding
// B2: the model's UpdateGoal, or the person's pause or clear): only
// tokens_used changes (saturating); the status, the turn and empty-turn
// counts and the update time stay as the close left them. A cleared goal
// takes them too; another goal of the chat never does (the id). An active
// goal is ErrGoalActive: its usage is RecordGoalUsage's.
func (s *Store) AddGoalTokens(ctx context.Context, sessionID, goalID string, tokens int64) (Goal, error) {
	if s.db == nil {
		return Goal{}, ErrClosed
	}
	if sessionID == "" || goalID == "" {
		return Goal{}, errors.New("room: session id and goal id are required")
	}
	if tokens < 0 {
		return Goal{}, errors.New("room: negative token count")
	}
	s.goalMu.Lock()
	defer s.goalMu.Unlock()
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return Goal{}, err
	}
	defer tx.Rollback()
	g, ok, err := scanGoal(tx.QueryRowContext(ctx, `SELECT `+goalColumns+` FROM session_goals WHERE id = ? AND session_id = ?`, goalID, sessionID))
	switch {
	case err != nil:
		return Goal{}, err
	case !ok:
		return Goal{}, ErrNoGoal
	case g.Status == GoalActive:
		return Goal{}, ErrGoalActive
	}
	g.TokensUsed = satAdd64(max(g.TokensUsed, 0), tokens)
	res, err := tx.ExecContext(ctx, `UPDATE session_goals SET tokens_used = ? WHERE id = ? AND status = ? AND updated_at = ?`,
		g.TokensUsed, g.ID, g.Status, g.updatedRaw)
	if err != nil {
		return Goal{}, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return Goal{}, err
	} else if n != 1 {
		return Goal{}, ErrGoalConflict
	}
	if err := tx.Commit(); err != nil {
		return Goal{}, err
	}
	return g, nil
}

// ReserveGoalTurn takes one of the goal's turns before the goal loop starts
// an automatic turn (H7.1b): the count is the one truth for the turn cap, so
// no path can start more turns than max_turns, however many ask at once. Only
// an active goal of this process (GoalStartedHere; ErrGoalOtherBoot) with
// turns and tokens left (ErrGoalBudgetUsed) gives one; goalID is the goal the
// caller decided on (ErrGoalConflict). The goal stays active while its last
// reserved turn runs; its usage, recorded when it ends, closes it.
func (s *Store) ReserveGoalTurn(ctx context.Context, sessionID, goalID string) (Goal, error) {
	if goalID == "" {
		return Goal{}, errors.New("room: goal id is required")
	}
	return s.mutateGoal(ctx, sessionID, goalID, func(g *Goal) error {
		if g.Status != GoalActive {
			return ErrGoalNotActive
		}
		if _, here := s.goalsHere[g.ID]; !here {
			return ErrGoalOtherBoot
		}
		if g.limitReached() != "" {
			return ErrGoalBudgetUsed
		}
		g.TurnsUsed = satAdd(g.TurnsUsed, 1)
		return nil
	})
}

// ReleaseGoalTurn gives back a turn ReserveGoalTurn took for a turn that
// never started (the chat was busy, the goal changed before the turn was
// accepted). Bound to goalID: a cleared goal is ErrNoGoal and a newer one
// ErrGoalConflict, and neither is touched. Any unfinished goal; the count
// never goes below zero. A budget_limited goal whose limits have room again
// without the reservation (the person cut max_turns to the reserved count
// while the turn was being set up) is active again: the reservation alone
// filled the cap.
func (s *Store) ReleaseGoalTurn(ctx context.Context, sessionID, goalID string) (Goal, error) {
	if goalID == "" {
		return Goal{}, errors.New("room: goal id is required")
	}
	return s.mutateGoal(ctx, sessionID, goalID, func(g *Goal) error {
		if !g.Unfinished() {
			return ErrGoalNotActive
		}
		if g.TurnsUsed > 0 {
			g.TurnsUsed--
		}
		if g.Status == GoalBudgetLimited && g.limitReached() == "" {
			g.Status, g.ClosedReason = GoalActive, ""
		}
		return nil
	})
}

// PauseActiveGoals pauses every active goal (closed reason GoalReasonRestart,
// note as given), as the gateway does when it starts (H7.1b): nothing an
// earlier run was carrying on goes on by itself; the person resumes it. It
// returns how many it paused.
func (s *Store) PauseActiveGoals(ctx context.Context, note string) (int, error) {
	if s.db == nil {
		return 0, ErrClosed
	}
	s.goalMu.Lock()
	defer s.goalMu.Unlock()
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT id FROM session_goals WHERE status = ?`, GoalActive)
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	stamp := time.Now().Format(timeFormat)
	res, err := tx.ExecContext(ctx, `UPDATE session_goals SET status = ?, closed_reason = ?, last_note = ?, updated_at = ? WHERE status = ?`,
		GoalPaused, GoalReasonRestart, note, stamp, GoalActive)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	for _, id := range ids {
		delete(s.goalsHere, id)
	}
	return int(n), nil
}

// mutateGoal reads the session's current goal, lets change edit it and
// writes it back, under the goal mutex and in one transaction, only if the
// row is still as it was read.
func (s *Store) mutateGoal(ctx context.Context, sessionID, goalID string, change func(*Goal) error) (Goal, error) {
	if s.db == nil {
		return Goal{}, ErrClosed
	}
	if sessionID == "" {
		return Goal{}, errors.New("room: session id is required")
	}
	s.goalMu.Lock()
	defer s.goalMu.Unlock()
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return Goal{}, err
	}
	defer tx.Rollback()
	g, ok, err := latestGoal(ctx, tx, sessionID)
	if err != nil {
		return Goal{}, err
	}
	if !ok || g.Status == GoalCleared {
		return Goal{}, ErrNoGoal
	}
	if goalID != "" && g.ID != goalID {
		return Goal{}, ErrGoalConflict
	}
	prevStatus, prevUpdated := g.Status, g.updatedRaw
	if err := change(&g); err != nil {
		return Goal{}, err
	}
	now := time.Now()
	g.UpdatedAt, g.updatedRaw = now, now.Format(timeFormat)
	evidence, _ := json.Marshal(nonNil(g.LastEvidence))
	res, err := tx.ExecContext(ctx, `UPDATE session_goals SET status = ?, max_turns = ?, token_budget = ?, turns_used = ?, tokens_used = ?,
		empty_turns = ?, last_note = ?, last_evidence = ?, closed_reason = ?, updated_at = ?
		WHERE id = ? AND status = ? AND updated_at = ?`,
		g.Status, g.MaxTurns, nullableInt64(g.TokenBudget), g.TurnsUsed, g.TokensUsed, g.EmptyTurns, g.LastNote, string(evidence),
		g.ClosedReason, g.updatedRaw, g.ID, prevStatus, prevUpdated)
	if err != nil {
		return Goal{}, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return Goal{}, err
	} else if n != 1 {
		return Goal{}, ErrGoalConflict
	}
	if err := tx.Commit(); err != nil {
		return Goal{}, err
	}
	if g.Status == GoalActive && prevStatus != GoalActive {
		// Resumed, or made active again by a budget: from now on this
		// process carries it (ReserveGoalTurn).
		s.markGoalHereLocked(g.ID)
	}
	return g, nil
}

type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func latestGoal(ctx context.Context, q rowQuerier, sessionID string) (Goal, bool, error) {
	return scanGoal(q.QueryRowContext(ctx, `SELECT `+goalColumns+` FROM session_goals WHERE session_id = ? ORDER BY rowid DESC LIMIT 1`, sessionID))
}

// scanGoal reads one goal row (goalColumns); false with no row.
func scanGoal(row *sql.Row) (Goal, bool, error) {
	var (
		g                         Goal
		criteria, evidence        string
		budget                    sql.NullInt64
		created, updated, started string
	)
	err := row.Scan(&g.ID, &g.SessionID, &g.Objective, &criteria, &g.Status, &g.Source, &g.MaxTurns, &budget,
		&g.TurnsUsed, &g.TokensUsed, &g.EmptyTurns, &g.LastNote, &evidence, &g.ClosedReason, &created, &updated, &started)
	if errors.Is(err, sql.ErrNoRows) {
		return Goal{}, false, nil
	}
	if err != nil {
		return Goal{}, false, err
	}
	if budget.Valid {
		n := budget.Int64
		g.TokenBudget = &n
	}
	if err := json.Unmarshal([]byte(criteria), &g.SuccessCriteria); err != nil || g.SuccessCriteria == nil {
		g.SuccessCriteria = []string{}
	}
	if err := json.Unmarshal([]byte(evidence), &g.LastEvidence); err != nil || g.LastEvidence == nil {
		g.LastEvidence = []string{}
	}
	g.CreatedAt, _ = time.Parse(timeFormat, created)
	g.UpdatedAt, _ = time.Parse(timeFormat, updated)
	g.StartedAt, _ = time.Parse(timeFormat, started)
	g.updatedRaw = updated
	return g, true, nil
}

func newGoalID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("goal_%d", time.Now().UnixNano())
	}
	return "goal_" + hex.EncodeToString(b[:])
}

func nullableInt64(n *int64) any {
	if n == nil {
		return nil
	}
	return *n
}

// budgetGrows reports whether the new limits give more room than the old: a
// higher turn cap, a higher token budget, or none where there was one.
func budgetGrows(oldTurns int, oldBudget *int64, newTurns int, newBudget *int64) bool {
	if newTurns > oldTurns {
		return true
	}
	if oldBudget == nil {
		return false
	}
	return newBudget == nil || *newBudget > *oldBudget
}

// satAdd and satAdd64 are a+b for non-negative b, stopping at the type's top
// instead of wrapping.
func satAdd(a, b int) int {
	if a > math.MaxInt-b {
		return math.MaxInt
	}
	return a + b
}

func satAdd64(a, b int64) int64 {
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

func sameBudget(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func nonNil(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}
