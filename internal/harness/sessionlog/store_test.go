package sessionlog

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestAppendAndReplayArePerSessionAndOrdered(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	for _, e := range []Event{
		{SessionID: "s1", Type: SessionCreated},
		{SessionID: "s2", Type: SessionCreated},
		{SessionID: "s1", Type: TurnStarted, TurnID: "t1"},
		{SessionID: "s1", Type: UserMessage, TurnID: "t1", Payload: json.RawMessage(`{"text":"merhaba"}`)},
	} {
		if _, err := s.Append(ctx, e); err != nil {
			t.Fatalf("Append(%s): %v", e.Type, err)
		}
	}

	events, err := s.After(ctx, "s1", 1, 10)
	if err != nil {
		t.Fatalf("After: %v", err)
	}
	if len(events) != 2 || events[0].Seq != 2 || events[1].Seq != 3 {
		t.Fatalf("replay = %+v, want s1 seq 2,3", events)
	}
	if string(events[1].Payload) != `{"text":"merhaba"}` {
		t.Fatalf("payload = %s", events[1].Payload)
	}
	if events[0].GlobalSeq == 0 || events[0].EventID == "" || events[0].ActorKind != ActorServer {
		t.Fatalf("canonical metadata missing: %+v", events[0])
	}

	global, err := s.AfterGlobal(ctx, 0, 10)
	if err != nil {
		t.Fatalf("AfterGlobal: %v", err)
	}
	if len(global) != 4 {
		t.Fatalf("global replay has %d events, want 4", len(global))
	}
	for i, e := range global {
		if e.GlobalSeq != int64(i+1) {
			t.Fatalf("global[%d].GlobalSeq = %d, want %d", i, e.GlobalSeq, i+1)
		}
	}
}

func TestEventsForTurnsBatchesLargeReferenceListsAndKeepsGlobalOrder(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	const count = 1005
	refs := make([]TurnRef, 0, count)
	for index := 0; index < count; index++ {
		turnID := "turn-" + strconv.Itoa(index)
		if _, err := s.Append(ctx, Event{SessionID: "s", TurnID: turnID, ItemID: "tool-" + turnID, Type: ToolCalled}); err != nil {
			t.Fatalf("Append turn %s: %v", turnID, err)
		}
		refs = append(refs, TurnRef{SessionID: "s", TurnID: turnID})
	}
	for left, right := 0, len(refs)-1; left < right; left, right = left+1, right-1 {
		refs[left], refs[right] = refs[right], refs[left]
	}

	events, err := s.EventsForTurns(ctx, refs)
	if err != nil {
		t.Fatalf("EventsForTurns: %v", err)
	}
	if len(events) != count {
		t.Fatalf("EventsForTurns returned %d events, want %d", len(events), count)
	}
	for index, event := range events {
		if event.GlobalSeq != int64(index+1) {
			t.Fatalf("events[%d].GlobalSeq = %d, want %d", index, event.GlobalSeq, index+1)
		}
	}
}

func TestAppendAllocatesUniqueSequencesConcurrently(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	const count = 20
	seqs := make(chan int64, count)
	errCh := make(chan error, count)
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e, err := s.Append(ctx, Event{SessionID: "shared", Type: ToolCalled})
			if err != nil {
				errCh <- err
				return
			}
			seqs <- e.Seq
		}()
	}
	wg.Wait()
	close(errCh)
	close(seqs)
	for err := range errCh {
		t.Fatalf("concurrent Append: %v", err)
	}
	seen := make(map[int64]bool)
	for seq := range seqs {
		seen[seq] = true
	}
	for want := int64(1); want <= count; want++ {
		if !seen[want] {
			t.Fatalf("missing seq %d; got %v", want, seen)
		}
	}
}

func TestAppendRejectsInvalidEventsWithoutConsumingSequence(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	bad := []Event{
		{Type: SessionCreated},
		{SessionID: "s", Type: "provider.delta"},
		{SessionID: "s", Type: UserMessage, Payload: json.RawMessage(`{broken`)},
	}
	for _, e := range bad {
		if _, err := s.Append(ctx, e); err == nil {
			t.Fatalf("Append(%+v) = nil error", e)
		}
	}
	got, err := s.Append(ctx, Event{SessionID: "s", Type: SessionCreated})
	if err != nil {
		t.Fatal(err)
	}
	if got.Seq != 1 {
		t.Fatalf("first valid seq = %d, want 1", got.Seq)
	}
}

func TestProjectBuildsReadableSessionState(t *testing.T) {
	now := time.Now().UTC()
	events := []Event{
		{SessionID: "s", Seq: 1, Type: SessionCreated, CreatedAt: now},
		{SessionID: "s", Seq: 2, Type: TurnStarted, TurnID: "t1", CreatedAt: now},
		{SessionID: "s", Seq: 3, Type: ToolCalled, TurnID: "t1", ItemID: "tool-1", CreatedAt: now},
		{SessionID: "s", Seq: 4, Type: ApprovalAsked, TurnID: "t1", ItemID: "approval-1", CreatedAt: now},
	}
	p, err := Project(events)
	if err != nil {
		t.Fatalf("Project: %v", err)
	}
	if p.Status != "waiting_approval" || p.ActiveTurnID != "t1" || p.Turns != 1 || p.ToolCalls != 1 || p.PendingApprovals != 1 {
		t.Fatalf("projection = %+v", p)
	}

	events = append(events,
		Event{SessionID: "s", Seq: 5, Type: ApprovalDecided, TurnID: "t1", ItemID: "approval-1", CreatedAt: now},
		Event{SessionID: "s", Seq: 6, Type: TurnCompleted, TurnID: "t1", CreatedAt: now},
	)
	p, err = Project(events)
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != "completed" || p.ActiveTurnID != "" || p.PendingApprovals != 0 || p.LastSeq != 6 {
		t.Fatalf("completed projection = %+v", p)
	}
}

func TestPersistedProjectionMatchesReplay(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	for _, e := range []Event{
		{SessionID: "s", Type: SessionCreated},
		{SessionID: "s", Type: TurnStarted, TurnID: "t1"},
		{SessionID: "s", Type: ToolCalled, TurnID: "t1", ItemID: "tool-1"},
		{SessionID: "s", Type: ApprovalAsked, TurnID: "t1", ItemID: "approval-1"},
		{SessionID: "s", Type: ApprovalDecided, TurnID: "t1", ItemID: "approval-1"},
		{SessionID: "s", Type: TurnCompleted, TurnID: "t1"},
	} {
		if _, err := s.Append(ctx, e); err != nil {
			t.Fatalf("Append(%s): %v", e.Type, err)
		}
	}
	events, err := s.After(ctx, "s", 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	rebuilt, err := Project(events)
	if err != nil {
		t.Fatal(err)
	}
	persisted, err := s.ReadProjection(ctx, "s")
	if err != nil {
		t.Fatal(err)
	}
	if persisted != rebuilt {
		t.Fatalf("persisted = %+v, rebuilt = %+v", persisted, rebuilt)
	}
}

func TestLatestProviderSessionIDSurvivesCompletedTurns(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	for _, event := range []Event{
		{SessionID: "s-cli", Type: SessionCreated},
		{SessionID: "s-cli", TurnID: "t1", Type: TurnCompleted, Payload: json.RawMessage(`{"cli_session_id":"provider-1"}`)},
		{SessionID: "s-cli", TurnID: "t2", Type: TurnFailed},
		{SessionID: "s-cli", TurnID: "t3", Type: TurnCompleted, Payload: json.RawMessage(`{"cli_session_id":"provider-3"}`)},
	} {
		if _, err := s.Append(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.LatestProviderSessionID(ctx, "s-cli")
	if err != nil {
		t.Fatal(err)
	}
	if got != "provider-3" {
		t.Fatalf("provider session = %q", got)
	}
}

func TestLatestProviderSessionReturnsAccountForItsTurn(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	for _, event := range []Event{
		{SessionID: "s-cli", Type: SessionCreated},
		{SessionID: "s-cli", TurnID: "t1", Type: AssistantMessage, ActorKind: ActorProvider, ActorID: "account-1"},
		{SessionID: "s-cli", TurnID: "t1", Type: TurnCompleted, Payload: json.RawMessage(`{"cli_session_id":"provider-1"}`)},
		{SessionID: "s-cli", TurnID: "t2", Type: AssistantMessage, ActorKind: ActorProvider, ActorID: "account-failed"},
		{SessionID: "s-cli", TurnID: "t2", Type: TurnFailed},
		{SessionID: "s-cli", TurnID: "t3", Type: AssistantMessage, ActorKind: ActorProvider, ActorID: "account-3"},
		{SessionID: "s-cli", TurnID: "t3", Type: TurnCompleted, Payload: json.RawMessage(`{"cli_session_id":"provider-3"}`)},
	} {
		if _, err := s.Append(ctx, event); err != nil {
			t.Fatal(err)
		}
	}

	providerSessionID, accountID, err := s.LatestProviderSession(ctx, "s-cli")
	if err != nil {
		t.Fatal(err)
	}
	if providerSessionID != "provider-3" || accountID != "account-3" {
		t.Fatalf("latest provider session = %q from %q, want provider-3 from account-3", providerSessionID, accountID)
	}
}

func TestInterruptedTurnIsTerminal(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	for _, event := range []Event{
		{SessionID: "s-interrupt", Type: SessionCreated},
		{SessionID: "s-interrupt", TurnID: "t-interrupt", Type: TurnStarted},
		{SessionID: "s-interrupt", TurnID: "t-interrupt", Type: TurnInterrupted},
	} {
		if _, err := s.Append(ctx, event); err != nil {
			t.Fatalf("Append(%s): %v", event.Type, err)
		}
	}
	projection, err := s.ReadProjection(ctx, "s-interrupt")
	if err != nil {
		t.Fatal(err)
	}
	if projection.Status != "interrupted" || projection.ActiveTurnID != "" {
		t.Fatalf("projection = %+v, want interrupted terminal", projection)
	}
}

func TestTerminalEventsOnlyEndMatchingActiveTurn(t *testing.T) {
	for _, tc := range []struct {
		typ    Type
		status string
	}{
		{typ: TurnCompleted, status: "completed"},
		{typ: TurnInterrupted, status: "interrupted"},
		{typ: TurnFailed, status: "failed"},
	} {
		t.Run(string(tc.typ), func(t *testing.T) {
			s := newStore(t)
			ctx := context.Background()
			for _, event := range []Event{
				{SessionID: "s", Type: SessionCreated},
				{SessionID: "s", TurnID: "turn-a", Type: TurnStarted},
				{SessionID: "s", TurnID: "turn-b", Type: tc.typ},
			} {
				if _, err := s.Append(ctx, event); err != nil {
					t.Fatalf("Append(%s): %v", event.Type, err)
				}
			}

			projection, err := s.ReadProjection(ctx, "s")
			if err != nil {
				t.Fatal(err)
			}
			if projection.Status != "running" || projection.ActiveTurnID != "turn-a" {
				t.Fatalf("mismatched terminal projection = %+v, want running turn-a", projection)
			}
			events, err := s.After(ctx, "s", 0, 20)
			if err != nil {
				t.Fatal(err)
			}
			replayed, err := Project(events)
			if err != nil || replayed != projection {
				t.Fatalf("persisted=%+v replayed=%+v err=%v", projection, replayed, err)
			}

			if _, err := s.Append(ctx, Event{SessionID: "s", TurnID: "turn-a", Type: tc.typ}); err != nil {
				t.Fatalf("Append matching terminal: %v", err)
			}
			projection, err = s.ReadProjection(ctx, "s")
			if err != nil {
				t.Fatal(err)
			}
			if projection.Status != tc.status || projection.ActiveTurnID != "" {
				t.Fatalf("matching terminal projection = %+v, want %s terminal", projection, tc.status)
			}
		})
	}
}

func TestDispatchIsIdempotentAndRejectsConflictingReuse(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	cmd := Command{
		ID:        "command-1",
		SessionID: "s",
		Type:      "turn.start",
		ActorKind: ActorClient,
		ActorID:   "desktop",
		Origin:    json.RawMessage(`{"device_id":"mac"}`),
		Payload:   json.RawMessage(`{"prompt":"merhaba"}`),
	}
	planned := []Event{
		{Type: TurnStarted, TurnID: "t1"},
		{Type: UserMessage, TurnID: "t1", ItemID: "m1", Payload: cmd.Payload},
	}

	first, err := s.Dispatch(ctx, cmd, planned)
	if err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	if first.Replayed || len(first.Events) != 2 {
		t.Fatalf("first dispatch = %+v", first)
	}
	if first.Events[0].CommandID != cmd.ID || first.Events[0].ActorID != "desktop" || string(first.Events[0].Origin) != `{"device_id":"mac"}` {
		t.Fatalf("command attribution missing: %+v", first.Events[0])
	}

	retry, err := s.Dispatch(ctx, cmd, planned)
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if !retry.Replayed || len(retry.Events) != 2 || retry.Events[0].EventID != first.Events[0].EventID {
		t.Fatalf("retry did not return original receipt events: %+v", retry)
	}
	events, err := s.After(ctx, "s", 0, 100)
	if err != nil || len(events) != 2 {
		t.Fatalf("retry appended duplicates: events=%d err=%v", len(events), err)
	}

	cmd.Payload = json.RawMessage(`{"prompt":"farklı"}`)
	if _, err := s.Dispatch(ctx, cmd, planned); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("conflicting command reuse error = %v", err)
	}
}

func TestDispatchRollsBackEventsProjectionAndSequenceTogether(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	cmd := Command{ID: "bad", SessionID: "s", Type: "turn.start"}
	_, err := s.Dispatch(ctx, cmd, []Event{
		{EventID: "duplicate", Type: SessionCreated},
		{EventID: "duplicate", Type: TurnStarted, TurnID: "t1"},
	})
	if err == nil {
		t.Fatal("Dispatch with duplicate event id = nil error")
	}
	if events, readErr := s.After(ctx, "s", 0, 10); readErr != nil || len(events) != 0 {
		t.Fatalf("rolled-back events = %+v, err = %v", events, readErr)
	}
	if _, projectionErr := s.ReadProjection(ctx, "s"); !errors.Is(projectionErr, ErrNotFound) {
		t.Fatalf("rolled-back projection error = %v, want ErrNotFound", projectionErr)
	}
	good, err := s.Append(ctx, Event{SessionID: "s", Type: SessionCreated})
	if err != nil {
		t.Fatal(err)
	}
	if good.Seq != 1 {
		t.Fatalf("sequence after rollback = %d, want 1", good.Seq)
	}
}

func TestProjectRejectsMixedOrOutOfOrderEvents(t *testing.T) {
	for _, events := range [][]Event{
		{{SessionID: "s", Seq: 2, Type: SessionCreated}, {SessionID: "s", Seq: 1, Type: TurnStarted}},
		{{SessionID: "s1", Seq: 1, Type: SessionCreated}, {SessionID: "s2", Seq: 2, Type: TurnStarted}},
	} {
		if _, err := Project(events); err == nil {
			t.Fatalf("Project(%+v) = nil error", events)
		}
	}
}
