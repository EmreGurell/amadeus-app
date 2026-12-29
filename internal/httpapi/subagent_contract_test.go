package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amadeus/internal/harness/pending"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/sessionworker"
	"amadeus/internal/harness/tools"
	"amadeus/internal/mcpserver"
	"amadeus/internal/router"
)

type contractTransport func(*http.Request) (*http.Response, error)

func (f contractTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func contractProvider(t *testing.T) *atomic.Int32 {
	t.Helper()
	calls := new(atomic.Int32)
	old := http.DefaultTransport
	http.DefaultTransport = contractTransport(func(r *http.Request) (*http.Response, error) {
		// Only this test's provider is faked and counted: a turn an earlier test
		// left retrying against another host is not a call of this one.
		if r.URL.Host != "provider.test" {
			return old.RoundTrip(r)
		}
		if r.URL.Path == "/api/show" {
			// The Ollama adapter's context length lookup (K1): not a call.
			return &http.Response{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		calls.Add(1)
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(finalTurn("done")))}, nil
	})
	t.Cleanup(func() { http.DefaultTransport = old })
	return calls
}
func contractCommand(body harnessStreamRequest) sessionlog.Command {
	payload, _ := json.Marshal(body)
	return sessionlog.Command{ID: body.CommandID, SessionID: body.SessionID, Type: "turn.start", Payload: payload}
}
func TestM10105RetryIgnoresAnotherTurnsApproval(t *testing.T) {
	calls := contractProvider(t)
	f := newHarnessFixture(t, "http://provider.test")
	ctx := context.Background()
	body := harnessStreamRequest{SessionID: "s", TurnID: "target", CommandID: "c", AgentID: "hera", WorkDir: f.workDir, Prompt: "work"}
	if _, err := f.events.Append(ctx, sessionlog.Event{SessionID: "s", TurnID: "old", Type: sessionlog.TurnStarted}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.events.Append(ctx, sessionlog.Event{SessionID: "s", TurnID: "old", ItemID: "old-card", Type: sessionlog.ApprovalAsked}); err != nil {
		t.Fatal(err)
	}
	if _, err := dispatchHarnessTurn(ctx, f.events, "turn.start", body); err != nil {
		t.Fatal(err)
	}
	// A target approval has been answered, leaving only the older card.
	for _, typ := range []sessionlog.Type{sessionlog.ApprovalAsked, sessionlog.ApprovalDecided} {
		if _, err := f.events.Append(ctx, sessionlog.Event{SessionID: "s", TurnID: "target", ItemID: "target-card", Type: typ}); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.deps.executeQueuedTurn(ctx, contractCommand(body), sessionworker.Attempt{Number: 2, Max: 2}); err != nil {
		t.Fatal(err)
	}
	assertBudgetTerminals(t, f.events, "s", "target", 1)
	if calls.Load() != 1 {
		t.Fatalf("provider calls=%d", calls.Load())
	}
}
func TestM10105TerminalSafetyNetIgnoresAnotherTurnsApproval(t *testing.T) {
	f := newHarnessFixture(t, "http://provider.test")
	ctx := context.Background()
	for _, e := range []sessionlog.Event{{SessionID: "s", TurnID: "old", Type: sessionlog.TurnStarted}, {SessionID: "s", TurnID: "old", ItemID: "a", Type: sessionlog.ApprovalAsked}, {SessionID: "s", TurnID: "target", Type: sessionlog.TurnStarted}} {
		if _, err := f.events.Append(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.deps.ensureQueuedTurnTerminal(harnessStreamRequest{SessionID: "s", TurnID: "target"}, newHarnessEventRecorder(f.events, "s", "target", "")); err != nil {
		t.Fatal(err)
	}
	assertBudgetTerminals(t, f.events, "s", "target", 1)
}
func TestM10105RecoverOldOrphanWithoutChangingNewTurn(t *testing.T) {
	f := newHarnessFixture(t, "http://provider.test")
	ctx := context.Background()
	for _, e := range []sessionlog.Event{{SessionID: "s", TurnID: "old", Type: sessionlog.TurnStarted}, {SessionID: "s", TurnID: "new", Type: sessionlog.TurnStarted}, {SessionID: "s", TurnID: "new", Type: sessionlog.TurnCompleted}} {
		if _, err := f.events.Append(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	n, err := f.deps.RecoverOrphanTurns(ctx)
	if err != nil || n != 1 {
		t.Fatalf("recovered=%d err=%v", n, err)
	}
	assertBudgetTerminals(t, f.events, "s", "old", 1)
	p, err := f.events.ReadProjection(ctx, "s")
	if err != nil || p.Status != "completed" {
		t.Fatalf("new projection=%+v err=%v", p, err)
	}
}
func TestM10105QueuedClosedRoomNeverCallsProvider(t *testing.T) {
	for _, kind := range []string{"manual", "budget", "deleted"} {
		t.Run(kind, func(t *testing.T) {
			calls := contractProvider(t)
			f := newRoomHarnessFixture(t, "http://provider.test", "http://provider.test")
			ctx := context.Background()
			s := f.deps.Engine.Room
			if _, err := s.CreateRoom(ctx, "r", "pilot", "root", f.workDir, 1, 0); err != nil {
				t.Fatal(err)
			}
			p, err := s.Invite(ctx, "r", "coder", "child", "work")
			if err != nil {
				t.Fatal(err)
			}
			body := harnessStreamRequest{SessionID: p.SessionID, TurnID: "turn", CommandID: "cmd", AgentID: "coder", WorkDir: f.workDir, Prompt: "work"}
			cmd := contractCommand(body)
			cmd.Origin = mustJSON(map[string]any{"transport": "room"})
			if _, err := f.events.Enqueue(ctx, cmd, time.Time{}); err != nil {
				t.Fatal(err)
			}
			if kind == "budget" {
				_, err = s.RecordTurnUsage(ctx, "r", nil)
			} else {
				err = s.CloseRoom(ctx, "r", "pilot", "")
			}
			if err != nil {
				t.Fatal(err)
			}
			if kind == "deleted" {
				if err := s.DeleteRoom(ctx, "r"); err != nil {
					t.Fatal(err)
				}
			}
			claim, err := f.events.ClaimNext(ctx, "worker", time.Now(), time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			err = f.deps.executeQueuedTurn(ctx, claim.Item.Command, sessionworker.Attempt{Number: 1, Max: 3})
			if !sessionworker.IsPermanent(err) {
				t.Fatalf("closed room must terminate permanently: %v", err)
			}
			if calls.Load() != 0 {
				t.Fatalf("provider called %d times", calls.Load())
			}
			assertBudgetTerminals(t, f.events, "child", "turn", 1)
		})
	}
}
func TestM10105DeliveryAckDoesNotRaceActiveRequest(t *testing.T) {
	s, err := NewChatStreamSessions(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rec, err := s.acquire(chatStreamRequest{Brand: "claude", AgentID: "root", SessionID: "heartbeat"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.bind(rec, "provider", "account"); err != nil {
		t.Fatal(err)
	}
	turn := &chatTurn{session: rec, deps: chatStreamDeps{sessions: s}}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			req := turn.request()
			if req.AccountID != "account" || req.WorkDir == "" {
				t.Error("metadata lost")
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 1; i <= 200; i++ {
			if _, ok, err := s.acknowledgeRoomDelivery("provider", "heartbeat", i, 200); err != nil || !ok {
				t.Errorf("ack ok=%v err=%v", ok, err)
			}
		}
	}()
	wg.Wait()
	if rec.RoomDeliveredSeq != 200 {
		t.Fatal("delivery not recorded")
	}
}

func TestM10105RoomCloseCancelsQueueAndEnqueueRace(t *testing.T) {
	for _, kind := range []string{"manual", "budget", "delete", "race"} {
		t.Run(kind, func(t *testing.T) {
			f := newRoomHarnessFixture(t, "http://provider.test", "http://provider.test")
			ctx := context.Background()
			s := f.deps.Engine.Room
			d := NewRoomDispatcher(f.events)
			if binder, ok := d.(interface{ BindRooms(*room.Store) }); ok {
				binder.BindRooms(s)
			}
			for i := 0; i < 10; i++ {
				id := fmt.Sprintf("r%d", i)
				sid := fmt.Sprintf("s%d", i)
				if _, err := s.CreateRoom(ctx, id, "pilot", sid, f.workDir, 1, 0); err != nil {
					t.Fatal(err)
				}
				closeRoom := func() {
					var err error
					if kind == "budget" {
						_, err = s.RecordTurnUsage(ctx, id, nil)
					} else {
						err = s.CloseRoom(ctx, id, "pilot", "")
					}
					if err != nil {
						t.Error(err)
					}
					if kind == "delete" {
						if err := s.DeleteRoom(ctx, id); err != nil {
							t.Error(err)
						}
					}
				}
				if kind == "race" {
					var wg sync.WaitGroup
					wg.Add(2)
					go func() { defer wg.Done(); _ = d.Dispatch(ctx, "pilot", sid, f.workDir, "work", nil) }()
					go func() { defer wg.Done(); closeRoom() }()
					wg.Wait()
				} else {
					if err := d.Dispatch(ctx, "pilot", sid, f.workDir, "work", nil); err != nil {
						t.Fatal(err)
					}
					closeRoom()
				}
				queued, err := f.events.QueuedTurnCommands(ctx, sid)
				if err != nil || len(queued) != 0 {
					t.Fatalf("queue=%d err=%v after %s", len(queued), err, kind)
				}
			}
		})
	}
}
func TestM10105InviteCommandKeyDeduplicatesRetries(t *testing.T) {
	f := newHarnessFixture(t, "http://provider.test")
	ctx := context.Background()
	d := NewRoomDispatcher(f.events)
	for i := 0; i < 2; i++ {
		var err error
		if keyed, ok := d.(interface {
			DispatchOnce(context.Context, string, string, string, string, string, []string) (bool, error)
		}); ok {
			_, err = keyed.DispatchOnce(ctx, "invite-generation", "hera", "s", f.workDir, "work", nil)
		} else {
			err = d.Dispatch(ctx, "hera", "s", f.workDir, "work", nil)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	queued, err := f.events.QueuedTurnCommands(ctx, "s")
	if err != nil || len(queued) != 1 {
		t.Fatalf("queued=%d err=%v", len(queued), err)
	}
}

func TestM10105StaleStopDoesNotCancelNewTurn(t *testing.T) {
	f := newHarnessFixture(t, "http://provider.test")
	ctx := context.Background()
	for _, e := range []sessionlog.Event{{SessionID: "s", TurnID: "old", Type: sessionlog.TurnStarted}, {SessionID: "s", TurnID: "old", Type: sessionlog.TurnCompleted}, {SessionID: "s", TurnID: "new", Type: sessionlog.TurnStarted}} {
		if _, err := f.events.Append(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	newer, cancel := context.WithCancel(ctx)
	defer cancel()
	f.deps.registerTurn("new", cancel)
	defer f.deps.unregisterTurn("new")
	response := f.do(t, http.MethodPost, "/v1/harness/turns/old/interrupt?cancel_queued=1", "")
	if response.Code != http.StatusConflict {
		t.Fatalf("stale stop=%d", response.Code)
	}
	if newer.Err() != nil {
		t.Fatal("stale stop cancelled newer turn")
	}
}

func TestM10105DelegationPolicyWireBlocksActualInvite(t *testing.T) {
	f := newRoomHarnessFixture(t, "http://provider.test", "http://provider.test")
	response := f.do(t, http.MethodPost, "/v1/agents", `{"id":"off","name":"Off","brand":"ollama","delegation_configured":true,"delegation_enabled":false,"delegation_allowed_agents":[]}`)
	if response.Code != http.StatusCreated {
		t.Fatalf("create=%d %s", response.Code, response.Body.String())
	}
	tool := tools.NewInviteAgent(f.deps.Engine.Room, f.deps.Engine.RoomDispatcher, f.deps.Engine.Agents, "off", "off-session", f.workDir, 0, 0, nil)
	result := tool.Execute(context.Background(), json.RawMessage(`{"agent_id":"coder","task":"work"}`))
	if !result.IsError || !strings.Contains(result.Output, "delegasyon") {
		t.Fatalf("invite=%+v", result)
	}
	if _, found, err := f.deps.Engine.Room.RoomForSession(context.Background(), "off-session"); err != nil || found {
		t.Fatal("blocked invite created membership")
	}
}
func TestM10105LateReplayDoesNotAcceptAnotherIdenticalPrompt(t *testing.T) {
	f := newHarnessFixture(t, "http://provider.test")
	ctx := context.Background()
	a := harnessStreamRequest{SessionID: "s", TurnID: "a", CommandID: "command-a", AgentID: "hera", Prompt: "same text"}
	b := a
	b.TurnID = "b"
	b.CommandID = "command-b"
	for _, body := range []harnessStreamRequest{a, b} {
		if _, err := dispatchHarnessTurn(ctx, f.events, "turn.start", body); err != nil {
			t.Fatal(err)
		}
	}
	replay, err := dispatchHarnessTurn(ctx, f.events, "turn.start", a)
	if err != nil || !replay.Replayed {
		t.Fatalf("replay=%+v err=%v", replay, err)
	}
	p, err := f.events.ReadProjection(ctx, "s")
	if err != nil || p.ActiveTurnID != "b" || p.Turns != 2 {
		t.Fatalf("late replay changed newer operation: %+v err=%v", p, err)
	}
}
func TestM10105StopAcknowledgementPreservesNaturalCompletion(t *testing.T) {
	f := newHarnessFixture(t, "http://provider.test")
	ctx := context.Background()
	if _, err := f.events.Append(ctx, sessionlog.Event{SessionID: "s", TurnID: "turn", Type: sessionlog.TurnStarted}); err != nil {
		t.Fatal(err)
	}
	// Simulate a provider already past its cancellation point. Stop acknowledges
	// delivery of cancellation; the provider's durable result still decides the outcome.
	f.deps.registerTurn("turn", func() {})
	defer f.deps.unregisterTurn("turn")
	response := f.do(t, http.MethodPost, "/v1/harness/turns/turn/interrupt", "")
	if response.Code != http.StatusAccepted {
		t.Fatalf("stop=%d", response.Code)
	}
	if terminal, err := f.events.HasTerminalTurnEvent(ctx, "s", "turn"); err != nil || terminal {
		t.Fatal("stop ACK fabricated a terminal outcome")
	}
	recorder := newHarnessEventRecorder(f.events, "s", "turn", "")
	if err := recorder.Record(ctx, router.StreamEvent{Type: "text", Delta: "finished result"}); err != nil {
		t.Fatal(err)
	}
	if err := recorder.Record(ctx, router.StreamEvent{Type: "done"}); err != nil {
		t.Fatal(err)
	}

	if err := recorder.Complete(ctx); err != nil {
		t.Fatal(err)
	}
	p, err := f.events.ReadProjection(ctx, "s")
	if err != nil || p.Status != "completed" {
		t.Fatalf("natural completion=%+v err=%v", p, err)
	}
	events, err := f.events.After(ctx, "s", 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range events {
		if e.Type == sessionlog.AssistantMessage && strings.Contains(string(e.Payload), "finished result") {
			found = true
		}
	}
	if !found {
		t.Fatal("natural completion summary lost")
	}
}

func TestM10105JournalFailureCancelsQueuedApproval(t *testing.T) {
	f := newHarnessFixture(t, "http://provider.test")
	old := http.DefaultTransport
	http.DefaultTransport = contractTransport(func(*http.Request) (*http.Response, error) {
		if err := f.events.Close(); err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(toolTurn("Write", `{"path":"never-written","content":"fixture"}`)))}, nil
	})
	defer func() { http.DefaultTransport = old }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	body := harnessStreamRequest{SessionID: "s", TurnID: "turn", CommandID: "command", AgentID: "hera", WorkDir: f.workDir, Prompt: "work"}
	done := make(chan error, 1)
	go func() {
		done <- f.deps.executeQueuedTurn(ctx, contractCommand(body), sessionworker.Attempt{Number: 1, Max: 1})
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("journal failure reported success")
		}
	case <-time.After(500 * time.Millisecond):
		cancel()
		<-done
		t.Fatal("journal failure left worker waiting on an unrecorded card")
	}
	if _, err := os.Stat(filepath.Join(f.workDir, "never-written")); !os.IsNotExist(err) {
		t.Fatal("failed journal allowed tool execution")
	}
	if len(f.broker.Pending()) != 0 {
		t.Fatal("unrecorded approval remained pending")
	}
}

func TestM10105CloseOldOrphanAfterProjectionMovesOn(t *testing.T) {
	f := newHarnessFixture(t, "http://provider.test")
	ctx := context.Background()
	for _, e := range []sessionlog.Event{{SessionID: "s", TurnID: "old", Type: sessionlog.TurnStarted}, {SessionID: "s", TurnID: "new", Type: sessionlog.TurnStarted}} {
		if _, err := f.events.Append(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	closed, err := f.deps.closeOrphanTurn(ctx, "s", "old")
	if err != nil || !closed {
		t.Fatalf("close old=%v err=%v", closed, err)
	}
	p, err := f.events.ReadProjection(ctx, "s")
	if err != nil || p.ActiveTurnID != "new" || p.Status != "running" {
		t.Fatalf("new turn changed=%+v err=%v", p, err)
	}
}

func TestM10105LegacyPendingFileCannotPreserveLaterTurn(t *testing.T) {
	f := newHarnessFixture(t, "http://provider.test")
	ctx := context.Background()
	if _, err := f.events.Append(ctx, sessionlog.Event{SessionID: "s", TurnID: "old", Type: sessionlog.TurnStarted}); err != nil {
		t.Fatal(err)
	}
	if err := f.pending.Save(pending.Session{SessionID: "s", ApprovalID: "old-file-card"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.events.Append(ctx, sessionlog.Event{SessionID: "s", TurnID: "new", Type: sessionlog.TurnStarted}); err != nil {
		t.Fatal(err)
	}
	if err := f.deps.ensureQueuedTurnTerminal(harnessStreamRequest{SessionID: "s", TurnID: "new"}, newHarnessEventRecorder(f.events, "s", "new", "")); err != nil {
		t.Fatal(err)
	}
	assertBudgetTerminals(t, f.events, "s", "new", 1)
}

func TestM10105Fix1ClosedRoomAllowsMainChatUserTurn(t *testing.T) {
	calls := contractProvider(t)
	f := newRoomHarnessFixture(t, "http://provider.test", "http://provider.test")
	ctx := context.Background()
	s := f.deps.Engine.Room
	if _, err := s.CreateRoom(ctx, "r", "pilot", "root", f.workDir, 0, 0); err != nil {
		t.Fatal(err)
	}
	// Use the real dispatcher so the durable command carries its room origin.
	d := NewRoomDispatcher(f.events)
	if err := d.Dispatch(ctx, "pilot", "root", f.workDir, "room work", nil); err != nil {
		t.Fatal(err)
	}
	claim, err := f.events.ClaimNext(ctx, "worker", time.Now(), time.Minute)
	if err != nil || claim.Item.Command.ID == "" {
		t.Fatalf("claim=%+v err=%v", claim, err)
	}
	if err := s.CloseRoom(ctx, "r", "pilot", ""); err != nil {
		t.Fatal(err)
	}
	runErr := f.deps.executeQueuedTurn(ctx, claim.Item.Command, sessionworker.Attempt{Number: 1, Max: 3})
	if !sessionworker.IsPermanent(runErr) {
		t.Fatalf("room command must terminate permanently: %v", runErr)
	}
	if calls.Load() != 0 {
		t.Fatalf("closed room called provider %d times", calls.Load())
	}
	if err := f.events.Finish(ctx, claim, runErr); err != nil {
		t.Fatal(err)
	}
	body := harnessStreamRequest{SessionID: "root", TurnID: "user-turn", CommandID: "user-command", AgentID: "pilot", WorkDir: f.workDir, Prompt: "new user message"}
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	if response := f.do(t, http.MethodPost, "/v1/harness/turns", string(payload)); response.Code != http.StatusAccepted {
		t.Fatalf("user turn status=%d", response.Code)
	}
	claim, err = f.events.ClaimNext(ctx, "worker", time.Now(), time.Minute)
	if err != nil || claim.Item.Command.ID == "" {
		t.Fatalf("user claim=%+v err=%v", claim, err)
	}
	if err := f.deps.executeQueuedTurn(ctx, claim.Item.Command, sessionworker.Attempt{Number: 1, Max: 3}); err != nil {
		t.Fatalf("closed room rejected main chat user turn: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("user provider calls=%d, want 1", calls.Load())
	}
	assertBudgetTerminals(t, f.events, "root", "user-turn", 1)
}

func TestM10105Fix1RoomClosePreservesQueuedUserTurn(t *testing.T) {
	f := newRoomHarnessFixture(t, "http://provider.test", "http://provider.test")
	ctx := context.Background()
	s := f.deps.Engine.Room
	if _, err := s.CreateRoom(ctx, "r", "pilot", "root", f.workDir, 0, 0); err != nil {
		t.Fatal(err)
	}
	d := NewRoomDispatcherWithRooms(f.events, s)
	if err := d.Dispatch(ctx, "pilot", "root", f.workDir, "room work", nil); err != nil {
		t.Fatal(err)
	}
	body := harnessStreamRequest{SessionID: "root", TurnID: "user-turn", CommandID: "user-command", AgentID: "pilot", WorkDir: f.workDir, Prompt: "user work"}
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	if response := f.do(t, http.MethodPost, "/v1/harness/turns", string(payload)); response.Code != http.StatusAccepted {
		t.Fatalf("user turn status=%d", response.Code)
	}
	if err := s.CloseRoom(ctx, "r", "pilot", ""); err != nil {
		t.Fatal(err)
	}
	queued, err := f.events.QueuedTurnCommands(ctx, "root")
	if err != nil || len(queued) != 1 || queued[0].Command.ID != body.CommandID {
		t.Fatalf("close must preserve only user command: queued=%+v err=%v", queued, err)
	}
}

func TestM10105Fix2DelayedCloseCleanupPreservesReopenedInvite(t *testing.T) {
	f := newRoomHarnessFixture(t, "http://provider.test", "http://provider.test")
	ctx := context.Background()
	s := f.deps.Engine.Room
	if _, err := s.CreateRoom(ctx, "r", "pilot", "root", f.workDir, 0, 0); err != nil {
		t.Fatal(err)
	}
	d := NewRoomDispatcherWithRooms(f.events, s).(*roomDispatcher)
	if err := d.Dispatch(ctx, "pilot", "root", f.workDir, "old work", nil); err != nil {
		t.Fatal(err)
	}
	old, err := f.events.QueuedTurnCommands(ctx, "root")
	if err != nil || len(old) != 1 {
		t.Fatalf("old queue=%+v err=%v", old, err)
	}
	hookCalled := false
	s.SetCloseHook(func(ctx context.Context, id string, closedAt time.Time) error {
		hookCalled = true
		closed, err := s.Get(ctx, id)
		if err != nil || closed.ClosedAt == nil || !closed.ClosedAt.Equal(closedAt) {
			t.Fatalf("hook must receive committed close timestamp: closed=%+v at=%v err=%v", closed, closedAt, err)
		}
		// Deterministically reopen and enqueue between commit and cleanup.
		if reopened, err := s.ReopenRoom(ctx, id, "pilot"); err != nil || !reopened {
			t.Fatalf("reopened=%v err=%v", reopened, err)
		}
		if _, err := d.DispatchOnce(ctx, "new-generation", "pilot", "root", f.workDir, "new work", nil); err != nil {
			t.Fatal(err)
		}
		return d.cancelClosedRoomCommands(ctx, id, closedAt)
	})
	if err := s.CloseRoom(ctx, "r", "pilot", ""); err != nil {
		t.Fatal(err)
	}
	if !hookCalled {
		t.Fatal("close cleanup hook did not run")
	}
	queued, err := f.events.QueuedTurnCommands(ctx, "root")
	if err != nil || len(queued) != 1 || queued[0].Command.ID == old[0].Command.ID {
		t.Fatalf("cleanup must cancel old command and keep new invite: queued=%+v err=%v", queued, err)
	}
}

func TestM10105Hotfix1InviteKeyReusableAfterFinish(t *testing.T) {
	f := newHarnessFixture(t, "http://provider.test")
	ctx := context.Background()
	d := NewRoomDispatcher(f.events).(*roomDispatcher)
	if _, err := d.DispatchOnce(ctx, "generation", "hera", "s", f.workDir, "original task", nil); err != nil {
		t.Fatal(err)
	}
	// Changing retry-time context cannot replace a generation's queued work.
	if _, err := d.DispatchOnce(ctx, "generation", "hera", "s", f.workDir, "changed context", nil); err != nil {
		t.Fatal(err)
	}
	claim, err := f.events.ClaimNext(ctx, "worker", time.Now(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	var body harnessStreamRequest
	if err := json.Unmarshal(claim.Item.Command.Payload, &body); err != nil || body.Prompt != "original task" || claim.Item.Attempts != 1 {
		t.Fatalf("original command changed: body=%+v attempts=%d err=%v", body, claim.Item.Attempts, err)
	}
	if err := f.events.Finish(ctx, claim, nil); err != nil {
		t.Fatal(err)
	}
	// Recreate the dispatcher: dedupe must come from durable inbox state.
	d = NewRoomDispatcher(f.events).(*roomDispatcher)
	if _, err := d.DispatchOnce(ctx, "generation", "hera", "s", f.workDir, "changed again", nil); err != nil {
		t.Fatal(err)
	}
	if claim, err := f.events.ClaimNext(ctx, "worker", time.Now(), time.Minute); err != nil || claim.Item.Command.ID == body.CommandID {
		t.Fatalf("finished task must get a fresh command: claim=%+v err=%v", claim, err)
	}
}

// These regressions use the real invite tool, room store, dispatcher and inbox;
// no provider or loopback server is needed to verify durable task delivery.
func hotfixInviteFixture(t *testing.T) (*harnessFixture, tools.Tool) {
	t.Helper()
	f := newRoomHarnessFixture(t, "http://provider.test", "http://provider.test")
	if _, err := f.deps.Engine.Room.CreateRoom(context.Background(), "r", "pilot", "root", f.workDir, 0, 0); err != nil {
		t.Fatal(err)
	}
	d := NewRoomDispatcherWithRooms(f.events, f.deps.Engine.Room)
	return f, tools.NewInviteAgent(f.deps.Engine.Room, d, f.deps.Engine.Agents, "pilot", "root", f.workDir, 0, 0, nil)
}

func hotfixInvite(t *testing.T, tool tools.Tool, task string) tools.Result {
	t.Helper()
	input, err := json.Marshal(map[string]string{"agent_id": "coder", "task": task})
	if err != nil {
		t.Fatal(err)
	}
	res := tool.Execute(context.Background(), input)
	if res.IsError {
		t.Fatal(res.Output)
	}
	return res
}

func TestM10105Hotfix1DifferentTasksDispatchForActiveMember(t *testing.T) {
	for _, running := range []bool{false, true} {
		t.Run(fmt.Sprintf("running=%v", running), func(t *testing.T) {
			f, tool := hotfixInviteFixture(t)
			ctx := context.Background()
			hotfixInvite(t, tool, "first task")
			wantQueued := 2
			if running {
				if _, err := f.events.ClaimNext(ctx, "worker", time.Now(), time.Minute); err != nil {
					t.Fatal(err)
				}
				wantQueued = 1
			}
			res := hotfixInvite(t, tool, "second task")
			queued, err := f.events.QueuedTurnCommands(ctx, room.SessionIDFor("r", "coder"))
			if err != nil || len(queued) != wantQueued {
				t.Fatalf("different task lost: queued=%d want=%d err=%v", len(queued), wantQueued, err)
			}
			var body harnessStreamRequest
			if err := json.Unmarshal(queued[len(queued)-1].Command.Payload, &body); err != nil || !strings.Contains(body.Prompt, "second task") {
				t.Fatalf("new task missing: prompt=%q err=%v", body.Prompt, err)
			}
			if !strings.Contains(res.Output, "yeni görev iletildi") {
				t.Fatalf("dispatch message=%q", res.Output)
			}
		})
	}
}

func TestM10105Hotfix1DuplicateActiveTaskReportsDedupe(t *testing.T) {
	for _, running := range []bool{false, true} {
		t.Run(fmt.Sprintf("running=%v", running), func(t *testing.T) {
			f, tool := hotfixInviteFixture(t)
			ctx := context.Background()
			hotfixInvite(t, tool, "list files")
			wantQueued := 1
			if running {
				if _, err := f.events.ClaimNext(ctx, "worker", time.Now(), time.Minute); err != nil {
					t.Fatal(err)
				}
				wantQueued = 0
			}
			res := hotfixInvite(t, tool, " \tlist\n files  ")
			queued, err := f.events.QueuedTurnCommands(ctx, room.SessionIDFor("r", "coder"))
			if err != nil || len(queued) != wantQueued {
				t.Fatalf("duplicate dispatched: queued=%d want=%d err=%v", len(queued), wantQueued, err)
			}
			if !strings.Contains(res.Output, "aynı görev zaten kuyrukta/çalışıyor, tekrar eklenmedi") || strings.Contains(res.Output, "yeni görev iletildi") {
				t.Fatalf("dedupe message=%q", res.Output)
			}
		})
	}
}

func TestM10105Hotfix1FinishedTaskDispatchesAgain(t *testing.T) {
	for _, status := range []string{"completed", "failed", "cancelled"} {
		t.Run(status, func(t *testing.T) {
			f, tool := hotfixInviteFixture(t)
			ctx := context.Background()
			hotfixInvite(t, tool, "list files")
			sid := room.SessionIDFor("r", "coder")
			queued, err := f.events.QueuedTurnCommands(ctx, sid)
			if err != nil || len(queued) != 1 {
				t.Fatalf("first queue=%d err=%v", len(queued), err)
			}
			first := queued[0].Command
			var original harnessStreamRequest
			if err := json.Unmarshal(first.Payload, &original); err != nil {
				t.Fatal(err)
			}
			if status == "cancelled" {
				if _, cancelled, err := f.events.CancelQueuedCommand(ctx, sid, first.ID); err != nil || !cancelled {
					t.Fatalf("cancelled=%v err=%v", cancelled, err)
				}
			} else {
				claim, err := f.events.ClaimNext(ctx, "worker", time.Now(), time.Minute)
				if err != nil {
					t.Fatal(err)
				}
				// Exercise real command receipts too: the next invocation must
				// receive a fresh command AND turn ID, rather than replay this.
				if _, err := dispatchHarnessTurn(ctx, f.events, "turn.start", original); err != nil {
					t.Fatal(err)
				}
				var runErr error
				if status == "failed" {
					runErr = fmt.Errorf("test failure")
				}
				if err := f.events.Finish(ctx, claim, runErr); err != nil {
					t.Fatal(err)
				}
			}
			// A new dispatcher must see durable terminal state, not a cache.
			tool = tools.NewInviteAgent(f.deps.Engine.Room, NewRoomDispatcherWithRooms(f.events, f.deps.Engine.Room), f.deps.Engine.Agents, "pilot", "root", f.workDir, 0, 0, nil)
			res := hotfixInvite(t, tool, "list files")
			queued, err = f.events.QueuedTurnCommands(ctx, sid)
			if err != nil || len(queued) != 1 || queued[0].Command.ID == first.ID {
				t.Fatalf("finished task not dispatched anew: queued=%+v err=%v", queued, err)
			}
			var next harnessStreamRequest
			if err := json.Unmarshal(queued[0].Command.Payload, &next); err != nil || next.TurnID == original.TurnID {
				t.Fatalf("turn ID reused: err=%v", err)
			}
			if result, err := dispatchHarnessTurn(ctx, f.events, "turn.start", next); err != nil || result.Replayed {
				t.Fatalf("new command replayed old receipt: replayed=%v err=%v", result.Replayed, err)
			}
			if !strings.Contains(res.Output, "yeni görev iletildi") {
				t.Fatalf("dispatch message=%q", res.Output)
			}
			hotfixInvite(t, tool, "list files")
			queued, err = f.events.QueuedTurnCommands(ctx, sid)
			if err != nil || len(queued) != 1 {
				t.Fatalf("new invocation retry duplicated: queued=%d err=%v", len(queued), err)
			}
		})
	}
}

func TestM10105Hotfix1InviteRetriesMissingRealDispatch(t *testing.T) {
	f, _ := hotfixInviteFixture(t)
	ctx := context.Background()
	d := NewRoomDispatcherWithRooms(f.events, f.deps.Engine.Room).(*roomDispatcher)
	tool := tools.NewInviteAgent(f.deps.Engine.Room, d, f.deps.Engine.Agents, "pilot", "root", f.workDir, 0, 0, nil)
	// Fail only the enqueue side, after Invite has committed membership.
	d.events = nil
	res := tool.Execute(ctx, json.RawMessage(`{"agent_id":"coder","task":"retry work"}`))
	if !res.IsError {
		t.Fatal("missing dispatcher store must fail the tool")
	}
	ps, err := f.deps.Engine.Room.Participants(ctx, "r")
	if err != nil || len(ps) != 2 {
		t.Fatalf("membership must survive dispatch failure: count=%d err=%v", len(ps), err)
	}
	d.events = f.events
	res = hotfixInvite(t, tool, "retry work")
	if !strings.Contains(res.Output, "yeni görev iletildi") {
		t.Fatalf("retry did not dispatch: %q", res.Output)
	}
	res = hotfixInvite(t, tool, "retry work")
	queued, err := f.events.QueuedTurnCommands(ctx, room.SessionIDFor("r", "coder"))
	if err != nil || len(queued) != 1 || !strings.Contains(res.Output, "tekrar eklenmedi") {
		t.Fatalf("retry must complete missing dispatch exactly once: count=%d message=%q err=%v", len(queued), res.Output, err)
	}
}

func TestM10105Hotfix1ConcurrentRetryAfterFinishDispatchesOnce(t *testing.T) {
	f, _ := hotfixInviteFixture(t)
	ctx := context.Background()
	sid := room.SessionIDFor("r", "coder")
	d := NewRoomDispatcherWithRooms(f.events, f.deps.Engine.Room).(*roomDispatcher)
	if dispatched, err := d.DispatchOnce(ctx, "task-key", "coder", sid, f.workDir, "work", nil); err != nil || !dispatched {
		t.Fatalf("first dispatch=%v err=%v", dispatched, err)
	}
	claim, err := f.events.ClaimNext(ctx, "worker", time.Now(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.events.Finish(ctx, claim, nil); err != nil {
		t.Fatal(err)
	}
	const callers = 16
	var wg sync.WaitGroup
	var inserted atomic.Int32
	errs := make(chan error, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Separate dispatchers exclude an instance-local mutex/cache from
			// accidentally satisfying the durability guarantee.
			d := NewRoomDispatcherWithRooms(f.events, nil).(*roomDispatcher)
			dispatched, err := d.DispatchOnce(ctx, "task-key", "coder", sid, f.workDir, "work", nil)
			if dispatched {
				inserted.Add(1)
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	queued, err := f.events.QueuedTurnCommands(ctx, sid)
	if err != nil || len(queued) != 1 || inserted.Load() != 1 {
		t.Fatalf("concurrent retries: queued=%d inserted=%d err=%v", len(queued), inserted.Load(), err)
	}
}

func hotfix2TaskMessages(t *testing.T, f *harnessFixture, task string) []room.Message {
	t.Helper()
	messages, err := f.deps.Engine.Room.Messages(context.Background(), "r", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var tasks []room.Message
	for _, message := range messages {
		if message.Type == room.MessageTypeInvite && message.Content == task {
			tasks = append(tasks, message)
		}
	}
	return tasks
}

func TestM10105Hotfix2DistinctTaskVisibleOnce(t *testing.T) {
	for _, running := range []bool{false, true} {
		t.Run(fmt.Sprintf("running=%v", running), func(t *testing.T) {
			f, tool := hotfixInviteFixture(t)
			hotfixInvite(t, tool, "first task")
			if running {
				if _, err := f.events.ClaimNext(context.Background(), "worker", time.Now(), time.Minute); err != nil {
					t.Fatal(err)
				}
			}
			hotfixInvite(t, tool, "second task")
			first := hotfix2TaskMessages(t, f, "first task")
			second := hotfix2TaskMessages(t, f, "second task")
			if len(first) != 1 || len(second) != 1 {
				t.Fatalf("task history: first=%d second=%d want=1 each", len(first), len(second))
			}
			if second[0].AgentID != first[0].AgentID || second[0].AgentID != "coder" || second[0].Seq <= first[0].Seq {
				t.Fatalf("task must use original invite author and chronological format: first=%+v second=%+v", first, second)
			}
		})
	}
}

func TestM10105Hotfix2RetryDoesNotDuplicateTaskMessage(t *testing.T) {
	f, tool := hotfixInviteFixture(t)
	hotfixInvite(t, tool, "first task")
	hotfixInvite(t, tool, "second task")
	// A fresh tool and dispatcher must use durable state for the retry.
	tool = tools.NewInviteAgent(f.deps.Engine.Room, NewRoomDispatcherWithRooms(f.events, f.deps.Engine.Room), f.deps.Engine.Agents, "pilot", "root", f.workDir, 0, 0, nil)
	hotfixInvite(t, tool, "second task")
	messages := hotfix2TaskMessages(t, f, "second task")
	queued, err := f.events.QueuedTurnCommands(context.Background(), room.SessionIDFor("r", "coder"))
	if err != nil || len(messages) != 1 || len(queued) != 2 {
		t.Fatalf("retry history=%d queued=%d want=1 message, 2 commands err=%v", len(messages), len(queued), err)
	}
}

func TestM10105Hotfix2DedupedDuplicateAddsNoMessage(t *testing.T) {
	f, tool := hotfixInviteFixture(t)
	hotfixInvite(t, tool, "first task")
	hotfixInvite(t, tool, "second task")
	before, err := f.deps.Engine.Room.Messages(context.Background(), "r", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	res := hotfixInvite(t, tool, " \tsecond\n task  ")
	after, err := f.deps.Engine.Room.Messages(context.Background(), "r", 0, 0)
	if err != nil || len(after) != len(before) || len(hotfix2TaskMessages(t, f, "second task")) != 1 || !strings.Contains(res.Output, "tekrar eklenmedi") {
		t.Fatalf("dedupe history: before=%d after=%d want=unchanged with one second task err=%v", len(before), len(after), err)
	}
}

func TestM10105Hotfix2FinishedTaskVisibleAgain(t *testing.T) {
	f, tool := hotfixInviteFixture(t)
	ctx := context.Background()
	hotfixInvite(t, tool, "repeat task")
	claim, err := f.events.ClaimNext(ctx, "worker", time.Now(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.events.Finish(ctx, claim, nil); err != nil {
		t.Fatal(err)
	}
	hotfixInvite(t, tool, "repeat task")
	hotfixInvite(t, tool, "repeat task")
	messages := hotfix2TaskMessages(t, f, "repeat task")
	if len(messages) != 2 || messages[0].TurnID == "" || messages[0].TurnID == messages[1].TurnID {
		t.Fatalf("new dispatch needs its own visible message and durable key: messages=%+v", messages)
	}
}

type hotfix2MessageFailure struct{ *roomDispatcher }

func (d hotfix2MessageFailure) DispatchOnceWithMessage(ctx context.Context, key, agentID, sessionID, workDir, prompt string, preApproved []string, record func(string) error) (bool, error) {
	return d.roomDispatcher.DispatchOnceWithMessage(ctx, key, agentID, sessionID, workDir, prompt, preApproved, func(string) error {
		return fmt.Errorf("simulated interruption before message write")
	})
}

func TestM10105Hotfix2RetryRepairsMissingMessage(t *testing.T) {
	f, tool := hotfixInviteFixture(t)
	hotfixInvite(t, tool, "first task")
	d := NewRoomDispatcherWithRooms(f.events, f.deps.Engine.Room).(*roomDispatcher)
	failing := tools.NewInviteAgent(f.deps.Engine.Room, hotfix2MessageFailure{d}, f.deps.Engine.Agents, "pilot", "root", f.workDir, 0, 0, nil)
	res := failing.Execute(context.Background(), json.RawMessage(`{"agent_id":"coder","task":"second task"}`))
	if !res.IsError || len(hotfix2TaskMessages(t, f, "second task")) != 0 {
		t.Fatal("interruption must leave an enqueued command without a message")
	}
	tool = tools.NewInviteAgent(f.deps.Engine.Room, NewRoomDispatcherWithRooms(f.events, f.deps.Engine.Room), f.deps.Engine.Agents, "pilot", "root", f.workDir, 0, 0, nil)
	hotfixInvite(t, tool, "second task")
	hotfixInvite(t, tool, "second task")
	queued, err := f.events.QueuedTurnCommands(context.Background(), room.SessionIDFor("r", "coder"))
	if err != nil || len(queued) != 2 || len(hotfix2TaskMessages(t, f, "second task")) != 1 {
		t.Fatalf("retry must repair only the message: queued=%d err=%v", len(queued), err)
	}
}

func TestM10105Hotfix2GroupTaskUsesInviteAuthorAndContext(t *testing.T) {
	f := newRoomHarnessFixture(t, "http://provider.test", "http://provider.test")
	ctx := context.Background()
	s := f.deps.Engine.Room
	if _, err := s.CreateRoomWithKind(ctx, "r", "pilot", "root", f.workDir, 0, 0, room.KindGroup); err != nil {
		t.Fatal(err)
	}
	tool := tools.NewInviteAgent(s, NewRoomDispatcherWithRooms(f.events, s), f.deps.Engine.Agents, "pilot", "root", f.workDir, 0, 0, nil)
	hotfixInvite(t, tool, "first task")
	hotfixInvite(t, tool, "second task")
	hotfixInvite(t, tool, " \tsecond\n task  ")
	messages := hotfix2TaskMessages(t, f, "second task")
	if len(messages) != 1 || messages[0].AgentID != "pilot" || len(messages[0].Mentions) != 1 || messages[0].Mentions[0] != "coder" {
		t.Fatalf("group task must preserve first invite format: messages=%+v", messages)
	}
	history, err := s.RecentMessages(ctx, "r", 20)
	if err != nil || !strings.Contains(room.FormatGroupHistory(history, 0), "second task") {
		t.Fatalf("task must be available to other participants' group context: err=%v", err)
	}
	if err := s.CloseRoom(ctx, "r", "pilot", "done"); err != nil {
		t.Fatal(err)
	}
	res := tool.Execute(ctx, json.RawMessage(`{"agent_id":"coder","task":"closed task"}`))
	if !res.IsError || len(hotfix2TaskMessages(t, f, "closed task")) != 0 {
		t.Fatal("closed group must reject without recording a task")
	}
}

func TestM10105Hotfix2ConcurrentMessageRetriesAppendOnce(t *testing.T) {
	f, tool := hotfixInviteFixture(t)
	hotfixInvite(t, tool, "first task")
	d := NewRoomDispatcherWithRooms(f.events, f.deps.Engine.Room).(*roomDispatcher)
	failing := tools.NewInviteAgent(f.deps.Engine.Room, hotfix2MessageFailure{d}, f.deps.Engine.Agents, "pilot", "root", f.workDir, 0, 0, nil)
	res := failing.Execute(context.Background(), json.RawMessage(`{"agent_id":"coder","task":"second task"}`))
	if !res.IsError {
		t.Fatal("message write must be interrupted")
	}
	queued, err := f.events.QueuedTurnCommands(context.Background(), room.SessionIDFor("r", "coder"))
	if err != nil || len(queued) != 2 {
		t.Fatalf("queued=%d want=2 err=%v", len(queued), err)
	}
	var body harnessStreamRequest
	if err := json.Unmarshal(queued[1].Command.Payload, &body); err != nil {
		t.Fatal(err)
	}
	participants, err := f.deps.Engine.Room.Participants(context.Background(), "r")
	if err != nil {
		t.Fatal(err)
	}
	var joinedAt time.Time
	for _, p := range participants {
		if p.AgentID == "coder" {
			joinedAt = p.JoinedAt
		}
	}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- f.deps.Engine.Room.RecordInviteTask(context.Background(), "r", "pilot", "coder", joinedAt, "second task", body.TurnID)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := len(hotfix2TaskMessages(t, f, "second task")); got != 1 {
		t.Fatalf("concurrent retries appended %d messages want=1", got)
	}
}

// Exercise Registry.Dispatch so these tests cover the provider's real call ID,
// rather than an identity invented by a dispatcher test double.
func hotfix3Call(tool tools.Tool, id, task string) tools.Result {
	registry := tools.NewRegistry()
	registry.Register(tool)
	input, _ := json.Marshal(map[string]string{"agent_id": "coder", "task": task})
	return registry.Dispatch(context.Background(), tools.Call{ID: id, Name: "InviteAgent", Input: input})
}

func hotfix3Tool(f *harnessFixture, dispatcher tools.RoomDispatcher) tools.Tool {
	return tools.NewInviteAgent(f.deps.Engine.Room, dispatcher, f.deps.Engine.Agents, "pilot", "root", f.workDir, 0, 0, nil)
}

func TestM10105Hotfix3FinishedRetryRepairsOnlyMessage(t *testing.T) {
	for _, status := range []string{"completed", "failed", "cancelled"} {
		t.Run(status, func(t *testing.T) {
			f, tool := hotfixInviteFixture(t)
			ctx := context.Background()
			// A file-backed inbox excludes process-local retry bookkeeping.
			path := filepath.Join(t.TempDir(), "events.db")
			events, err := sessionlog.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { events.Close() }()
			f.events = events
			tool = hotfix3Tool(f, NewRoomDispatcherWithRooms(events, f.deps.Engine.Room))
			if res := hotfix3Call(tool, "first", "first task"); res.IsError {
				t.Fatal(res.Output)
			}
			first, err := events.ClaimNext(ctx, "worker", time.Now(), time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			if err := events.Finish(ctx, first, nil); err != nil {
				t.Fatal(err)
			}

			d := NewRoomDispatcherWithRooms(events, f.deps.Engine.Room).(*roomDispatcher)
			res := hotfix3Call(hotfix3Tool(f, hotfix2MessageFailure{d}), "repair-call", "second task")
			if !res.IsError || len(hotfix2TaskMessages(t, f, "second task")) != 0 {
				t.Fatal("message failure was not injected")
			}
			queued, err := events.QueuedTurnCommands(ctx, room.SessionIDFor("r", "coder"))
			if err != nil || len(queued) != 1 {
				t.Fatalf("queued=%d err=%v", len(queued), err)
			}
			var original harnessStreamRequest
			if err := json.Unmarshal(queued[0].Command.Payload, &original); err != nil {
				t.Fatal(err)
			}
			if status == "cancelled" {
				if _, ok, err := events.CancelQueuedCommand(ctx, original.SessionID, original.CommandID); err != nil || !ok {
					t.Fatalf("cancel=%v err=%v", ok, err)
				}
			} else {
				claim, err := events.ClaimNext(ctx, "worker", time.Now(), time.Minute)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := dispatchHarnessTurn(ctx, events, "turn.start", original); err != nil {
					t.Fatal(err)
				}
				var runErr error
				if status == "failed" {
					runErr = fmt.Errorf("test failure")
				}
				if err := events.Finish(ctx, claim, runErr); err != nil {
					t.Fatal(err)
				}
			}
			if err := events.Close(); err != nil {
				t.Fatal(err)
			}
			events, err = sessionlog.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			f.events = events
			tool = hotfix3Tool(f, NewRoomDispatcherWithRooms(events, f.deps.Engine.Room))
			for i := 0; i < 2; i++ {
				if res := hotfix3Call(tool, "repair-call", "second task"); res.IsError || strings.Contains(res.Output, "yeni görev iletildi") {
					t.Fatalf("retry=%+v", res)
				}
			}
			queued, err = events.QueuedTurnCommands(ctx, original.SessionID)
			messages := hotfix2TaskMessages(t, f, "second task")
			if err != nil || len(queued) != 0 || len(messages) != 1 || messages[0].TurnID != original.TurnID {
				t.Fatalf("retry must repair original message only: queued=%d messages=%+v want turn=%s err=%v", len(queued), messages, original.TurnID, err)
			}
		})
	}
}

func TestM10105Hotfix3NewCallRepeatsFinishedTask(t *testing.T) {
	f, tool := hotfixInviteFixture(t)
	ctx := context.Background()
	if res := hotfix3Call(tool, "call-1", "repeat task"); res.IsError {
		t.Fatal(res.Output)
	}
	// A distinct call while active is also a durable duplicate. Retrying that
	// call after completion must not reinterpret it as a fresh request.
	if res := hotfix3Call(tool, "active-duplicate", "repeat task"); res.IsError {
		t.Fatal(res.Output)
	}
	claim, err := f.events.ClaimNext(ctx, "worker", time.Now(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.events.Finish(ctx, claim, nil); err != nil {
		t.Fatal(err)
	}
	tool = hotfix3Tool(f, NewRoomDispatcherWithRooms(f.events, f.deps.Engine.Room))
	for _, id := range []string{"call-1", "active-duplicate"} {
		if res := hotfix3Call(tool, id, "repeat task"); res.IsError || strings.Contains(res.Output, "yeni görev iletildi") {
			t.Fatalf("finished replay=%+v", res)
		}
	}
	if res := hotfix3Call(tool, "call-2", "repeat task"); res.IsError || !strings.Contains(res.Output, "yeni görev iletildi") {
		t.Fatalf("new call=%+v", res)
	}
	queued, err := f.events.QueuedTurnCommands(ctx, room.SessionIDFor("r", "coder"))
	messages := hotfix2TaskMessages(t, f, "repeat task")
	if err != nil || len(queued) != 1 || queued[0].Command.ID == claim.Item.Command.ID || len(messages) != 2 || messages[0].TurnID == messages[1].TurnID {
		t.Fatalf("new call must dispatch once: queued=%d messages=%+v err=%v", len(queued), messages, err)
	}
}

func hotfix3MCPCall(t *testing.T, tool tools.Tool, rpcID int, callID string) {
	t.Helper()
	registry := tools.NewRegistry()
	registry.Register(tool)
	server, err := mcpserver.New(registry)
	if err != nil {
		t.Fatal(err)
	}
	request, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": rpcID, "method": "tools/call", "params": map[string]any{
		"name": "InviteAgent", "arguments": map[string]string{"agent_id": "coder", "task": "repeat task"}, "_meta": map[string]string{"claudecode/toolUseId": callID},
	}})
	response := server.Handle(context.Background(), request)
	if strings.Contains(string(response), `"isError":true`) || strings.Contains(string(response), `"error":`) {
		t.Fatalf("MCP call failed: %s", response)
	}
}

func TestM10105Hotfix3MCPCallIdentitySurvivesFinish(t *testing.T) {
	f, tool := hotfixInviteFixture(t)
	hotfix3MCPCall(t, tool, 7, "provider-call-1")
	claim, err := f.events.ClaimNext(context.Background(), "worker", time.Now(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.events.Finish(context.Background(), claim, nil); err != nil {
		t.Fatal(err)
	}
	// Retried provider call may use a new transport request ID.
	hotfix3MCPCall(t, tool, 8, "provider-call-1")
	queued, err := f.events.QueuedTurnCommands(context.Background(), room.SessionIDFor("r", "coder"))
	if err != nil || len(queued) != 0 {
		t.Fatalf("MCP retry reran completed task: queued=%d err=%v", len(queued), err)
	}
	// A new provider call may reuse an earlier transport request ID.
	hotfix3MCPCall(t, tool, 7, "provider-call-2")
	queued, err = f.events.QueuedTurnCommands(context.Background(), room.SessionIDFor("r", "coder"))
	if err != nil || len(queued) != 1 || len(hotfix2TaskMessages(t, f, "repeat task")) != 2 {
		t.Fatalf("new MCP call lost: queued=%d err=%v", len(queued), err)
	}
}

func TestM10105Hotfix3TransportIDsAreScopedToParentTurn(t *testing.T) {
	f, _ := hotfixInviteFixture(t)
	wd, err := tools.NewWorkdir(f.workDir)
	if err != nil {
		t.Fatal(err)
	}
	inviteForTurn := func(turnID string) tools.Tool {
		registry := tools.NewNoFilesystemRegistry(wd, nil, nil, &tools.RoomConfig{
			Store: f.deps.Engine.Room, Dispatcher: NewRoomDispatcherWithRooms(f.events, f.deps.Engine.Room),
			Agents: f.deps.Engine.Agents, AgentID: "pilot", SessionID: "root", TurnID: turnID,
		})
		tool, ok := registry.Get("InviteAgent")
		if !ok {
			t.Fatal("invite tool missing")
		}
		return tool
	}
	hotfix3MCPCall(t, inviteForTurn("parent-1"), 1, "")
	claim, err := f.events.ClaimNext(context.Background(), "worker", time.Now(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.events.Finish(context.Background(), claim, nil); err != nil {
		t.Fatal(err)
	}
	hotfix3MCPCall(t, inviteForTurn("parent-1"), 1, "")
	queued, err := f.events.QueuedTurnCommands(context.Background(), room.SessionIDFor("r", "coder"))
	if err != nil || len(queued) != 0 {
		t.Fatalf("same turn retry queued=%d err=%v", len(queued), err)
	}
	hotfix3MCPCall(t, inviteForTurn("parent-2"), 1, "")
	queued, err = f.events.QueuedTurnCommands(context.Background(), room.SessionIDFor("r", "coder"))
	if err != nil || len(queued) != 1 || len(hotfix2TaskMessages(t, f, "repeat task")) != 2 {
		t.Fatalf("new parent turn lost: queued=%d err=%v", len(queued), err)
	}
}
