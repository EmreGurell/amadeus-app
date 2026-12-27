package sessionlog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Tests for AbsorbQueuedSteers (H2.8a): queued steer messages move into the
// running turn atomically, in order, and never also run as a turn of their
// own.

func steerCmd(id, session, text string) Command {
	return Command{ID: id, SessionID: session, Type: "turn.steer", ActorKind: ActorClient, ActorID: "hera",
		Origin:  json.RawMessage(`{"transport":"http"}`),
		Payload: json.RawMessage(fmt.Sprintf(`{"prompt":%q,"turn_id":"turn-%s"}`, text, id))}
}

// acceptAll takes every steer whose prompt is not "hayır".
func acceptAll(cmd Command) (json.RawMessage, bool) {
	var p struct {
		Prompt string `json:"prompt"`
	}
	if err := json.Unmarshal(cmd.Payload, &p); err != nil || p.Prompt == "hayır" {
		return nil, false
	}
	return json.RawMessage(fmt.Sprintf(`{"content":%q,"command_id":%q}`, p.Prompt, cmd.ID)), true
}

// runningTurn enqueues and claims a turn.start for session and records its
// start, the state a worker is in while the turn runs.
func runningTurn(t *testing.T, s *Store, session, commandID, turnID string) Claim {
	t.Helper()
	ctx := context.Background()
	if _, err := s.Enqueue(ctx, Command{ID: commandID, SessionID: session, Type: "turn.start",
		Payload: json.RawMessage(fmt.Sprintf(`{"turn_id":%q}`, turnID))}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	claim, err := s.ClaimNext(ctx, "worker", time.Now(), time.Minute)
	if err != nil || claim.Item.Command.ID != commandID {
		t.Fatalf("claim = %+v, %v", claim, err)
	}
	if _, err := s.Append(ctx, Event{SessionID: session, TurnID: turnID, Type: TurnStarted}); err != nil {
		t.Fatal(err)
	}
	return claim
}

func enqueue(t *testing.T, s *Store, cmds ...Command) {
	t.Helper()
	for _, c := range cmds {
		if _, err := s.Enqueue(context.Background(), c, time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
}

func commandStatus(t *testing.T, s *Store, id string) string {
	t.Helper()
	item, err := s.readInboxByCommand(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return item.Status
}

func absorbedIDs(list []AbsorbedCommand) []string {
	out := []string{}
	for _, a := range list {
		out = append(out, a.Item.Command.ID)
	}
	return out
}

func TestAbsorbMovesQueuedSteersIntoTheRunningTurn(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	claim := runningTurn(t, s, "s1", "run", "turn-run")
	enqueue(t, s, steerCmd("a", "s1", "dur"), steerCmd("b", "s1", "lint"), steerCmd("other", "s2", "başka oturum"))

	got, err := s.AbsorbQueuedSteers(ctx, AbsorbRequest{SessionID: "s1", TurnID: "turn-run", Anchor: &claim, Accept: acceptAll})
	if err != nil {
		t.Fatal(err)
	}
	if ids := absorbedIDs(got); fmt.Sprint(ids) != "[a b]" {
		t.Fatalf("absorbed = %v", ids)
	}
	for _, id := range []string{"a", "b"} {
		if st := commandStatus(t, s, id); st != StatusAbsorbed {
			t.Fatalf("%s status = %q", id, st)
		}
	}
	if st := commandStatus(t, s, "other"); st != "queued" {
		t.Fatalf("other session's command = %q", st)
	}
	// One user.message per command, under the running turn, carrying the
	// command's id, actor and origin and Accept's payload.
	events, _ := s.After(ctx, "s1", 0, 100)
	var users []Event
	for _, e := range events {
		if e.Type == UserMessage {
			users = append(users, e)
		}
		if e.TurnID == "turn-a" || e.TurnID == "turn-b" {
			t.Fatalf("an event was written for the absorbed command's own turn: %+v", e)
		}
	}
	if len(users) != 2 || users[0].CommandID != "a" || users[1].CommandID != "b" {
		t.Fatalf("user.message events = %+v", users)
	}
	for _, e := range users {
		if e.TurnID != "turn-run" || e.ActorKind != ActorClient || e.ActorID != "hera" || string(e.Origin) != `{"transport":"http"}` {
			t.Fatalf("event = %+v", e)
		}
	}
	if string(users[0].Payload) != `{"content":"dur","command_id":"a"}` {
		t.Fatalf("payload = %s", users[0].Payload)
	}
	// The queue views no longer show them; the projection still has one
	// running turn.
	if q, _ := s.QueuedTurnCommands(ctx, "s1"); len(q) != 0 {
		t.Fatalf("queued = %+v", q)
	}
	if r, _ := s.RunningTurnCommands(ctx, "s1"); len(r) != 1 || r[0].Command.ID != "run" {
		t.Fatalf("running = %+v", r)
	}
	p, _ := s.ReadProjection(ctx, "s1")
	if p.Status != "running" || p.ActiveTurnID != "turn-run" || p.Turns != 1 {
		t.Fatalf("projection = %+v", p)
	}
	if active, found, _ := s.ActiveCommand(ctx, "s1"); !found || active.Command.ID != "run" {
		t.Fatalf("active command = %+v", active)
	}
	if _, found, _ := s.SessionForTurn(ctx, "turn-a"); found {
		t.Fatal("an absorbed command's turn id still resolves to a session")
	}

	// Nothing left: a second poll absorbs nothing and writes nothing.
	again, err := s.AbsorbQueuedSteers(ctx, AbsorbRequest{SessionID: "s1", TurnID: "turn-run", Anchor: &claim, Accept: acceptAll})
	if err != nil || len(again) != 0 {
		t.Fatalf("second poll = %v, %v", again, err)
	}
	if after, _ := s.After(ctx, "s1", 0, 100); len(after) != len(events) {
		t.Fatal("an empty poll wrote events")
	}
}

// No message overtakes one queued before it.
func TestAbsorbStopsAtTheFirstCommandItCannotTake(t *testing.T) {
	for _, tc := range []struct {
		name  string
		queue []Command
		want  string
	}{
		{"a turn.start in between", []Command{steerCmd("a", "s1", "1"), {ID: "start", SessionID: "s1", Type: "turn.start", Payload: json.RawMessage(`{"turn_id":"x"}`)}, steerCmd("b", "s1", "2")}, "[a]"},
		{"a refused steer first", []Command{steerCmd("a", "s1", "hayır"), steerCmd("b", "s1", "2")}, "[]"},
		{"a room delivery first", []Command{{ID: "room", SessionID: "s1", Type: "turn.start", ActorKind: ActorServer, Payload: json.RawMessage(`{"turn_id":"r"}`)}, steerCmd("b", "s1", "2")}, "[]"},
		{"a server steer", []Command{func() Command { c := steerCmd("srv", "s1", "1"); c.ActorKind = ActorServer; return c }(), steerCmd("b", "s1", "2")}, "[b]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStore(t)
			claim := runningTurn(t, s, "s1", "run", "turn-run")
			enqueue(t, s, tc.queue...)
			got, err := s.AbsorbQueuedSteers(context.Background(), AbsorbRequest{SessionID: "s1", TurnID: "turn-run", Anchor: &claim,
				Accept: func(c Command) (json.RawMessage, bool) {
					if c.ActorKind != ActorClient {
						return nil, false
					}
					return acceptAll(c)
				}})
			if err != nil {
				t.Fatal(err)
			}
			want := tc.want
			if tc.name == "a server steer" {
				want = "[]" // refused by Accept, so it blocks b
			}
			if ids := fmt.Sprint(absorbedIDs(got)); ids != want {
				t.Fatalf("absorbed = %s, want %s", ids, want)
			}
		})
	}
}

// A finished (or never claimed) anchor takes nothing; without an anchor a
// claimed command in front blocks too.
func TestAbsorbNeedsARunningAnchor(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	claim := runningTurn(t, s, "s1", "run", "turn-run")
	enqueue(t, s, steerCmd("a", "s1", "1"))
	if err := s.Finish(ctx, claim, nil); err != nil {
		t.Fatal(err)
	}
	got, err := s.AbsorbQueuedSteers(ctx, AbsorbRequest{SessionID: "s1", TurnID: "turn-run", Anchor: &claim, Accept: acceptAll})
	if err != nil || len(got) != 0 {
		t.Fatalf("absorbed after finish: %v %v", got, err)
	}
	got, _ = s.AbsorbQueuedSteers(ctx, AbsorbRequest{SessionID: "s1", TurnID: "turn-run", Anchor: &Claim{Item: InboxItem{Command: Command{ID: "missing"}}, OwnerID: "worker", Generation: 1}, Accept: acceptAll})
	if len(got) != 0 || commandStatus(t, s, "a") != "queued" {
		t.Fatal("absorbed into a missing anchor")
	}

	// Directly streamed turn (no anchor): the steer is claimable, and once a
	// worker holds it, it is no longer absorbable.
	if _, err := s.ClaimNext(ctx, "w", time.Now(), time.Minute); err != nil {
		t.Fatal(err)
	}
	got, _ = s.AbsorbQueuedSteers(ctx, AbsorbRequest{SessionID: "s1", TurnID: "turn-stream", Accept: acceptAll})
	if len(got) != 0 || commandStatus(t, s, "a") != "running" {
		t.Fatal("a claimed steer was absorbed")
	}
}

// An absorbed command is terminal: no worker claims it, the cancel paths do
// not touch it, and re-enqueueing its id is a replay, not a new message.
func TestAbsorbedCommandIsTerminal(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	claim := runningTurn(t, s, "s1", "run", "turn-run")
	enqueue(t, s, steerCmd("a", "s1", "1"))
	if _, err := s.AbsorbQueuedSteers(ctx, AbsorbRequest{SessionID: "s1", TurnID: "turn-run", Anchor: &claim, Accept: acceptAll}); err != nil {
		t.Fatal(err)
	}
	if cancelled, _ := s.CancelQueuedTurns(ctx, "s1"); len(cancelled) != 0 {
		t.Fatalf("cancelled = %+v", cancelled)
	}
	if _, ok, _ := s.CancelQueuedCommand(ctx, "s1", "a"); ok {
		t.Fatal("absorbed command was cancelled")
	}
	if _, ok, _ := s.CancelQueuedTurn(ctx, "turn-a"); ok {
		t.Fatal("absorbed command was cancelled by its turn id")
	}
	replay, err := s.Enqueue(ctx, steerCmd("a", "s1", "1"), time.Time{})
	if err != nil || !replay.Replayed || replay.Item.Status != StatusAbsorbed {
		t.Fatalf("replay = %+v, %v", replay, err)
	}
	if err := s.Finish(ctx, claim, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimNext(ctx, "w", time.Now(), time.Minute); !errors.Is(err, ErrInboxEmpty) {
		t.Fatalf("absorbed command claimed: %v", err)
	}
	events, _ := s.After(ctx, "s1", 0, 100)
	n := 0
	for _, e := range events {
		if e.Type == UserMessage {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("user.message events = %d, want 1", n)
	}
	// Absorbed belongs to its turn only.
	if list, _ := s.AbsorbedSteers(ctx, "s1", "turn-run"); fmt.Sprint(absorbedIDs(list)) != "[a]" {
		t.Fatalf("AbsorbedSteers = %v", absorbedIDs(list))
	}
	if list, _ := s.AbsorbedSteers(ctx, "s1", "turn-other"); len(list) != 0 {
		t.Fatalf("AbsorbedSteers(other turn) = %v", absorbedIDs(list))
	}
}

// Race with ClaimNext: every steer ends up absorbed (with exactly one event)
// or claimed, never both and never neither. Once on one Store (the gateway's
// setup: one connection serializes the transactions) and once through two
// connections to one file, where SQLite refuses the loser of a write race with
// SQLITE_BUSY and rolls its transaction back - the loser retries.
func TestAbsorbRacesClaimNextWithOneWinnerPerCommand(t *testing.T) {
	shared := newStore(t)
	t.Run("one store", func(t *testing.T) { raceAbsorbAndClaim(t, shared, shared) })

	path := filepath.Join(t.TempDir(), "events.db")
	absorber, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer absorber.Close()
	claimer, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer claimer.Close()
	t.Run("two connections", func(t *testing.T) { raceAbsorbAndClaim(t, absorber, claimer) })
}

func isBusy(err error) bool {
	// 5 SQLITE_BUSY, 517 SQLITE_BUSY_SNAPSHOT (a read snapshot that is too
	// old to write from).
	return err != nil && (strings.Contains(err.Error(), "SQLITE_BUSY") || strings.Contains(err.Error(), "database is locked"))
}

func raceAbsorbAndClaim(t *testing.T, absorber, claimer *Store) {
	ctx := context.Background()
	for round := 0; round < 30; round++ {
		session := fmt.Sprintf("%s-s%d", t.Name(), round)
		ids := []string{session + "-a", session + "-b", session + "-c"}
		for _, id := range ids {
			if _, err := absorber.Enqueue(ctx, steerCmd(id, session, "mesaj "+id), time.Time{}); err != nil {
				t.Fatal(err)
			}
		}
		var wg sync.WaitGroup
		var absorbed []AbsorbedCommand
		var claims []string
		wg.Add(2)
		go func() {
			defer wg.Done()
			for i := 0; i < 6; i++ {
				got, err := absorber.AbsorbQueuedSteers(ctx, AbsorbRequest{SessionID: session, TurnID: "turn-stream", Accept: acceptAll})
				if isBusy(err) {
					continue
				}
				if err != nil {
					t.Errorf("absorb: %v", err)
					return
				}
				absorbed = append(absorbed, got...)
			}
		}()
		go func() {
			defer wg.Done()
			for i := 0; i < 6; i++ {
				claim, err := claimer.ClaimNext(ctx, "w", time.Now(), time.Minute)
				if errors.Is(err, ErrInboxEmpty) || isBusy(err) {
					continue
				}
				if err != nil {
					t.Errorf("claim: %v", err)
					return
				}
				claims = append(claims, claim.Item.Command.ID)
				for {
					err := claimer.Finish(ctx, claim, nil)
					if isBusy(err) {
						continue
					}
					if err != nil {
						t.Errorf("finish: %v", err)
					}
					break
				}
			}
		}()
		wg.Wait()

		seen := map[string]string{}
		for _, a := range absorbed {
			seen[a.Item.Command.ID] = "absorbed"
		}
		for _, id := range claims {
			if seen[id] != "" {
				t.Fatalf("round %d: %s both absorbed and claimed", round, id)
			}
			seen[id] = "claimed"
		}
		events, _ := absorber.After(ctx, session, 0, 100)
		userEvents := map[string]int{}
		for _, e := range events {
			if e.Type == UserMessage {
				userEvents[e.CommandID]++
			}
		}
		for _, id := range ids {
			st := commandStatus(t, absorber, id)
			switch seen[id] {
			case "absorbed":
				if st != StatusAbsorbed || userEvents[id] != 1 {
					t.Fatalf("round %d: %s absorbed but status %q, %d events", round, id, st, userEvents[id])
				}
			case "claimed":
				if st != "completed" || userEvents[id] != 0 {
					t.Fatalf("round %d: %s claimed but status %q, %d events", round, id, st, userEvents[id])
				}
			default:
				if st != "queued" || userEvents[id] != 0 {
					t.Fatalf("round %d: %s untouched but status %q", round, id, st)
				}
			}
		}
	}
}

// A claim that no longer holds absorbs nothing (found in the H2.8a review):
// once the lease ran out and another attempt took the command over, the old
// attempt must not move a steer into "its" turn - the new attempt read
// AbsorbedSteers when it started, so the message would be recorded and never
// reach the model. The steer stays queued; the claim that holds takes it.
func TestAbsorbRefusesAClaimThatLostItsLease(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	// Claimed an hour ago with a one second lease: long expired, no sleeping.
	t0 := time.Now().Add(-time.Hour)
	if _, err := s.Enqueue(ctx, Command{ID: "run", SessionID: "s1", Type: "turn.start", Payload: json.RawMessage(`{"turn_id":"turn-run"}`)}, t0.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	stale, err := s.ClaimNext(ctx, "A", t0, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	enqueue(t, s, steerCmd("a", "s1", "1"))

	// The lease has run out but nobody took over yet: still nothing.
	got, err := s.AbsorbQueuedSteers(ctx, AbsorbRequest{SessionID: "s1", TurnID: "turn-run", Anchor: &stale, Accept: acceptAll})
	if err != nil || len(got) != 0 || commandStatus(t, s, "a") != "queued" {
		t.Fatalf("absorbed under an expired lease: %v %v", absorbedIDs(got), err)
	}

	live, err := s.ClaimNext(ctx, "B", time.Now(), time.Minute)
	if err != nil || live.Item.Command.ID != "run" {
		t.Fatalf("takeover claim = %+v, %v", live, err)
	}
	got, err = s.AbsorbQueuedSteers(ctx, AbsorbRequest{SessionID: "s1", TurnID: "turn-run", Anchor: &stale, Accept: acceptAll})
	if err != nil || len(got) != 0 || commandStatus(t, s, "a") != "queued" {
		t.Fatalf("absorbed by the attempt that lost the lease: %v %v", absorbedIDs(got), err)
	}
	// Same owner, older generation: also refused.
	older := live
	older.Generation--
	if got, _ := s.AbsorbQueuedSteers(ctx, AbsorbRequest{SessionID: "s1", TurnID: "turn-run", Anchor: &older, Accept: acceptAll}); len(got) != 0 {
		t.Fatalf("absorbed under an older generation: %v", absorbedIDs(got))
	}
	got, err = s.AbsorbQueuedSteers(ctx, AbsorbRequest{SessionID: "s1", TurnID: "turn-run", Anchor: &live, Accept: acceptAll})
	if err != nil || fmt.Sprint(absorbedIDs(got)) != "[a]" {
		t.Fatalf("the holding claim absorbed %v, %v", absorbedIDs(got), err)
	}
}

// The healthy long turn: the worker's heartbeat renews the lease while the
// executor still holds the claim it was started with. That copy keeps
// absorbing - Renew moves the lease's deadline, not its owner or generation -
// until the command is finished.
func TestAbsorbStillWorksAfterTheLeaseIsRenewed(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	claim := runningTurn(t, s, "s1", "run", "turn-run")
	renewed, err := s.Renew(ctx, claim, time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	enqueue(t, s, steerCmd("a", "s1", "1"))
	got, err := s.AbsorbQueuedSteers(ctx, AbsorbRequest{SessionID: "s1", TurnID: "turn-run", Anchor: &claim, Accept: acceptAll})
	if err != nil || fmt.Sprint(absorbedIDs(got)) != "[a]" {
		t.Fatalf("after a renewal the original claim absorbed %v, %v", absorbedIDs(got), err)
	}
	if err := s.Finish(ctx, renewed, nil); err != nil {
		t.Fatal(err)
	}
	enqueue(t, s, steerCmd("b", "s1", "2"))
	if got, _ := s.AbsorbQueuedSteers(ctx, AbsorbRequest{SessionID: "s1", TurnID: "turn-run", Anchor: &claim, Accept: acceptAll}); len(got) != 0 {
		t.Fatalf("absorbed after the command finished: %v", absorbedIDs(got))
	}
}

// RequeueAbsorbedSteers (H2.8b): absorbed steers a turn never acted on go back
// to the queue in their original place, and are claimed after the running
// turn, ahead of what was queued behind them.
func TestRequeueAbsorbedSteersRestoresQueueOrder(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	claim := runningTurn(t, s, "s1", "run", "turn-run")
	enqueue(t, s, steerCmd("a", "s1", "dur"), steerCmd("b", "s1", "lint"))
	if got, err := s.AbsorbQueuedSteers(ctx, AbsorbRequest{SessionID: "s1", TurnID: "turn-run", Anchor: &claim, Accept: acceptAll}); err != nil || len(got) != 2 {
		t.Fatalf("absorb = %v, %v", absorbedIDs(got), err)
	}
	enqueue(t, s, steerCmd("c", "s1", "sonra gelen"))

	// Not under this turn, or not absorbed: untouched.
	if ids, err := s.RequeueAbsorbedSteers(ctx, RequeueRequest{SessionID: "s1", TurnID: "turn-other", Anchor: &claim, CommandIDs: []string{"a"}}); err != nil || len(ids) != 0 {
		t.Fatalf("requeue under another turn = %v, %v", ids, err)
	}
	if ids, err := s.RequeueAbsorbedSteers(ctx, RequeueRequest{SessionID: "s1", TurnID: "turn-run", Anchor: &claim, CommandIDs: []string{"c"}}); err != nil || len(ids) != 0 {
		t.Fatalf("requeue of a queued command = %v, %v", ids, err)
	}
	// A stale anchor changes nothing.
	stale := claim
	stale.Generation++
	if ids, err := s.RequeueAbsorbedSteers(ctx, RequeueRequest{SessionID: "s1", TurnID: "turn-run", Anchor: &stale, CommandIDs: []string{"a", "b"}}); err != nil || len(ids) != 0 {
		t.Fatalf("requeue with a stale anchor = %v, %v", ids, err)
	}

	ids, err := s.RequeueAbsorbedSteers(ctx, RequeueRequest{SessionID: "s1", TurnID: "turn-run", Anchor: &claim, CommandIDs: []string{"b"}})
	if err != nil || fmt.Sprint(ids) != "[b]" {
		t.Fatalf("requeue = %v, %v", ids, err)
	}
	if st := commandStatus(t, s, "b"); st != "queued" {
		t.Fatalf("b = %q", st)
	}
	if st := commandStatus(t, s, "a"); st != StatusAbsorbed {
		t.Fatalf("a = %q", st)
	}
	// AbsorbedSteers no longer lists it; its user.message stays in the log.
	if prior, err := s.AbsorbedSteers(ctx, "s1", "turn-run"); err != nil || fmt.Sprint(absorbedIDs(prior)) != "[a]" {
		t.Fatalf("absorbed after requeue = %v, %v", absorbedIDs(prior), err)
	}
	// Nothing runs beside the running turn; once it is done, b comes before c.
	if _, err := s.ClaimNext(ctx, "worker", time.Now(), time.Minute); !errors.Is(err, ErrInboxEmpty) {
		t.Fatalf("claim beside the running turn = %v", err)
	}
	if err := s.Finish(ctx, claim, nil); err != nil {
		t.Fatal(err)
	}
	next, err := s.ClaimNext(ctx, "worker", time.Now(), time.Minute)
	if err != nil || next.Item.Command.ID != "b" {
		t.Fatalf("next claim = %+v, %v", next.Item.Command.ID, err)
	}
}
