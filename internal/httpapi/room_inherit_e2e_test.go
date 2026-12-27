package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/sessionworker"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

// inheritedRoomTurn wires a coder participant into a chat-owned room and
// returns the queued room command that would run its turn.
func inheritedRoomTurn(t *testing.T, coder *fakeOllama, roomID string) (*harnessFixture, string, sessionlog.Command) {
	t.Helper()
	f := newRoomHarnessFixture(t, "http://provider.test", coder.start(t))
	ctx := context.Background()
	store := f.deps.Engine.Room
	if _, err := store.CreateRoom(ctx, roomID, "pilot", inheritOwnerSession, f.workDir, 0, 0); err != nil {
		t.Fatal(err)
	}
	child := room.SessionIDFor(roomID, "coder")
	if _, err := store.Invite(ctx, roomID, "coder", child, "task"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSessionApprovalMode(ctx, inheritOwnerSession, "full_auto"); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(harnessStreamRequest{
		AgentID: "coder", SessionID: child, CommandID: "cmd-" + roomID, TurnID: "turn-" + roomID, Prompt: "a.txt yaz",
		WorkDir: f.workDir, InheritedApprovalMode: agents.ApprovalModeFullAuto,
	})
	if err != nil {
		t.Fatal(err)
	}
	cmd := sessionlog.Command{
		ID: "cmd-" + roomID, SessionID: child, Type: "turn.start", Payload: payload,
		Origin: mustJSON(map[string]any{"transport": "room"}),
	}
	return f, child, cmd
}

func runQueuedTurn(f *harnessFixture, ctx context.Context, cmd sessionlog.Command) <-chan error {
	done := make(chan error, 1)
	go func() { done <- f.deps.executeQueuedTurn(ctx, cmd, sessionworker.Attempt{Number: 1, Max: 1}) }()
	return done
}

func readAudit(t *testing.T, f *harnessFixture) string {
	t.Helper()
	data, err := os.ReadFile(f.deps.Engine.AuditPath)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(data)
}

// waitParked waits for sessionID's turn to ask, then denies it so the turn ends.
func waitParked(t *testing.T, f *harnessFixture, ctx context.Context, done <-chan error, sessionID string) {
	t.Helper()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			t.Fatalf("turn ran to the end without asking: %v", err)
		case <-ctx.Done():
			t.Fatal("turn neither asked nor finished")
		case <-tick.C:
			for _, p := range f.broker.Pending() {
				if p.SessionID == sessionID {
					if w := f.do(t, http.MethodPost, "/v1/harness/approvals/"+p.ID, `{"decision":"deny"}`); w.Code != http.StatusOK {
						t.Fatalf("deny: %d %s", w.Code, w.Body.String())
					}
					return
				}
			}
		}
	}
}

func TestQueuedRoomTurnRunsInheritedFullAutoAndAuditsIt(t *testing.T) {
	coder := &fakeOllama{turns: []string{
		toolTurn("Write", `{"path":"a.txt","content":"x"}`), finalTurn("yazdım"),
	}}
	f, _, cmd := inheritedRoomTurn(t, coder, "rm-e1")
	attached := 0
	afterInheritedGateAttach = func(string) { attached++ }
	t.Cleanup(func() { afterInheritedGateAttach = nil })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := <-runQueuedTurn(f, ctx, cmd); err != nil {
		t.Fatal(err)
	}
	if attached != 1 {
		t.Fatalf("inherited gate was attached %d times", attached)
	}
	if _, err := os.Stat(filepath.Join(f.workDir, "a.txt")); err != nil {
		t.Fatalf("inherited full_auto did not write: %v", err)
	}
	if audit := readAudit(t, f); !strings.Contains(audit, `"reason":"mode:full_auto:inherited"`) {
		t.Fatalf("audit does not record the inheritance: %s", audit)
	}
}

func TestQueuedRoomTurnRechecksTheOwnerAfterAttachingItsGate(t *testing.T) {
	coder := &fakeOllama{turns: []string{
		toolTurn("Write", `{"path":"a.txt","content":"x"}`), finalTurn("tamam"),
	}}
	f, child, cmd := inheritedRoomTurn(t, coder, "rm-e2")
	// The withdrawal lands after the first check and the attach: only the
	// re-check can still reach this gate.
	afterInheritedGateAttach = func(string) {
		if err := f.deps.Engine.Room.SetSessionApprovalMode(context.Background(), inheritOwnerSession, "ask"); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { afterInheritedGateAttach = nil })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := runQueuedTurn(f, ctx, cmd)
	waitParked(t, f, ctx, done, child)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.workDir, "a.txt")); err == nil {
		t.Fatal("withdrawn full_auto still wrote the file")
	}
	if audit := readAudit(t, f); strings.Contains(audit, "inherited") {
		t.Fatalf("a withdrawn inheritance was audited: %s", audit)
	}
}

func TestQueuedRoomTurnGateIsReachableByALaterWithdrawal(t *testing.T) {
	coder := &fakeOllama{
		turns:      []string{toolTurn("Write", `{"path":"a.txt","content":"x"}`), finalTurn("tamam")},
		blockFirst: true, started: make(chan struct{}), release: make(chan struct{}),
	}
	f, child, cmd := inheritedRoomTurn(t, coder, "rm-e3")
	t.Cleanup(coder.unblock)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := runQueuedTurn(f, ctx, cmd)
	select {
	case <-coder.started:
	case <-ctx.Done():
		t.Fatal("room turn never reached its model")
	}
	// The turn is running with inherited full_auto; the owner withdraws it.
	liveModeRequest(t, f, inheritOwnerSession, "ask", false)
	coder.unblock()
	waitParked(t, f, ctx, done, child)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.workDir, "a.txt")); err == nil {
		t.Fatal("running sub-agent kept full_auto after withdrawal")
	}
}

// A chat turn carrying the picker's "ask" withdraws full_auto from the
// sub-agents already running in that chat's room.
func TestChatTurnWithAskRevokesTheRoomsInheritedGates(t *testing.T) {
	f := newRoomHarnessFixture(t, "http://provider.test", "http://provider.test")
	ctx := context.Background()
	store := f.deps.Engine.Room
	if _, err := store.CreateRoom(ctx, "rm-ct", "pilot", inheritOwnerSession, f.workDir, 0, 0); err != nil {
		t.Fatal(err)
	}
	child := room.SessionIDFor("rm-ct", "coder")
	if _, err := store.Invite(ctx, "rm-ct", "coder", child, "task"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSessionApprovalMode(ctx, inheritOwnerSession, "full_auto"); err != nil {
		t.Fatal(err)
	}
	gate := approval.NewGate(approval.DenyAll, approval.WithInheritedFullAuto(agents.ApprovalModeAsk))
	defer f.broker.AttachInheritedGate(child, gate)()
	bash := tools.Call{Name: "Bash", Input: json.RawMessage(`{"command":"go build"}`)}
	if _, asks := gate.WouldAsk(bash); asks {
		t.Fatal("inherited gate asks before the chat turn")
	}
	// The same preparation a real chat turn runs before its CLI starts.
	_, _, closeBridge, err := prepareChatBridge(ctx, f.deps, engine.Request{
		SessionID: inheritOwnerSession, WorkDir: f.workDir, ApprovalMode: agents.ApprovalModeAsk,
	}, "claude", false, false, "", nil, func(router.StreamEvent) {})
	if err != nil {
		t.Fatal(err)
	}
	closeBridge()
	if _, asks := gate.WouldAsk(bash); !asks {
		t.Fatal("chat turn's ask left the room sub-agent in full_auto")
	}
	if mode, _ := store.SessionApprovalMode(ctx, inheritOwnerSession); mode != "ask" {
		t.Fatalf("recorded mode = %q after the chat turn", mode)
	}
}

type failingModeStore struct {
	failWrite, failDelete bool
	failList              bool
	writes                []string
	participants          []string
}

func (s *failingModeStore) SetSessionApprovalMode(_ context.Context, _ string, mode string) error {
	s.writes = append(s.writes, mode)
	if (mode == "" && s.failDelete) || (mode != "" && s.failWrite) {
		return errors.New("disk I/O error")
	}
	return nil
}

func (s *failingModeStore) OwnedParticipantSessions(context.Context, string) ([]string, error) {
	if s.failList {
		return nil, errors.New("disk I/O error")
	}
	return s.participants, nil
}

func TestSessionModeSyncFailuresNeverLeaveFullAutoSilently(t *testing.T) {
	ctx := context.Background()
	bash := tools.Call{Name: "Bash", Input: json.RawMessage(`{"command":"go build"}`)}
	newGate := func(broker *approval.Broker) *approval.Gate {
		gate := approval.NewGate(approval.DenyAll, approval.WithInheritedFullAuto(agents.ApprovalModeAsk))
		broker.AttachInheritedGate("room.child", gate)
		return gate
	}

	t.Run("withdrawal falls back to deleting the record", func(t *testing.T) {
		broker := approval.NewBroker()
		gate := newGate(broker)
		store := &failingModeStore{failWrite: true, participants: []string{"room.child"}}
		err := syncSessionModeWith(ctx, store, broker, "chat-a", agents.ApprovalModeAsk)
		if err == nil || !withdrawalTookEffect(err) {
			t.Fatalf("err = %v, want a cleared withdrawal", err)
		}
		if strings.Join(store.writes, ",") != "ask," {
			t.Fatalf("writes = %q", store.writes)
		}
		if _, asks := gate.WouldAsk(bash); !asks {
			t.Fatal("running sub-agent kept full_auto")
		}
	})
	t.Run("withdrawal that cannot delete either is an error", func(t *testing.T) {
		broker := approval.NewBroker()
		gate := newGate(broker)
		store := &failingModeStore{failWrite: true, failDelete: true, participants: []string{"room.child"}}
		err := syncSessionModeWith(ctx, store, broker, "chat-a", agents.ApprovalModeAutoRisky)
		if err == nil || withdrawalTookEffect(err) {
			t.Fatalf("err = %v, want an uncleared failure", err)
		}
		if _, asks := gate.WouldAsk(bash); !asks {
			t.Fatal("running gates must be revoked even when the record is stuck")
		}
	})
	t.Run("a cleared record does not excuse unreached running gates", func(t *testing.T) {
		store := &failingModeStore{failWrite: true, failList: true}
		err := syncSessionModeWith(ctx, store, approval.NewBroker(), "chat-a", agents.ApprovalModeAsk)
		if err == nil || withdrawalTookEffect(err) {
			t.Fatalf("err = %v, want a failure", err)
		}
	})
	t.Run("a failed raise keeps the old record and reports it", func(t *testing.T) {
		store := &failingModeStore{failWrite: true}
		err := syncSessionModeWith(ctx, store, approval.NewBroker(), "chat-a", agents.ApprovalModeFullAuto)
		if err == nil || withdrawalTookEffect(err) {
			t.Fatalf("err = %v", err)
		}
		if strings.Join(store.writes, ",") != "full_auto" {
			t.Fatalf("a failed raise touched the record again: %q", store.writes)
		}
	})
}

func TestChatApprovalModePostReportsAnUnrecordedMode(t *testing.T) {
	f := newRoomHarnessFixture(t, "http://provider.test", "http://provider.test")
	gate := approval.NewGate(approval.DenyAll, approval.WithApprovalMode(agents.ApprovalModeAsk))
	defer f.broker.AttachChatGate(inheritOwnerSession, gate)()
	if err := f.deps.Engine.Room.Close(); err != nil {
		t.Fatal(err)
	}
	bash := tools.Call{Name: "Bash", Input: json.RawMessage(`{"command":"go build"}`)}
	for _, mode := range []string{"full_auto", "ask"} {
		w := f.do(t, http.MethodPost, "/v1/chat/approval-mode", `{"session_id":"`+inheritOwnerSession+`","mode":"`+mode+`"}`)
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), `"applied":false`) {
			t.Fatalf("%s: %d %s", mode, w.Code, w.Body.String())
		}
		if mode == "full_auto" {
			if _, asks := gate.WouldAsk(bash); !asks {
				t.Fatal("an unrecorded raise widened the live chat gate")
			}
		}
	}
}

func TestChatApprovalModeRecordsOnlyChatSessions(t *testing.T) {
	f := newRoomHarnessFixture(t, "http://provider.test", "http://provider.test")
	ctx := context.Background()
	store := f.deps.Engine.Room
	// A /v1/rooms or task room is owned by an agent's own session.
	if _, err := store.CreateRoom(ctx, "rm-t", "pilot", "pilot-session", f.workDir, 0, 0); err != nil {
		t.Fatal(err)
	}
	child := room.SessionIDFor("rm-t", "coder")
	if _, err := store.Invite(ctx, "rm-t", "coder", child, "task"); err != nil {
		t.Fatal(err)
	}
	liveModeRequest(t, f, "pilot-session", "full_auto", false)
	if mode, _ := store.SessionApprovalMode(ctx, "pilot-session"); mode != "" {
		t.Fatalf("a non-chat session was recorded as %q", mode)
	}
	if got := inheritedRoomApprovalMode(ctx, store, child); got != "" {
		t.Fatalf("task room invitee inherited %q", got)
	}
}

func TestChatTurnEndsWhenItsModeCannotBeRecorded(t *testing.T) {
	f := newRoomHarnessFixture(t, "http://provider.test", "http://provider.test")
	if err := f.deps.Engine.Room.Close(); err != nil {
		t.Fatal(err)
	}
	_, _, _, err := prepareChatBridge(context.Background(), f.deps, engine.Request{
		SessionID: inheritOwnerSession, WorkDir: f.workDir, ApprovalMode: agents.ApprovalModeAsk,
	}, "claude", false, false, "", nil, func(router.StreamEvent) {})
	if err == nil || !strings.Contains(err.Error(), "onay modu kaydedilemedi") {
		t.Fatalf("a withdrawal that reached neither the record nor its deletion let the turn run: %v", err)
	}
	if pending := f.broker.Pending(); len(pending) != 0 {
		t.Fatalf("failed turn left broker state: %v", pending)
	}
}
