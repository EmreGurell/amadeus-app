package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
)

const inheritOwnerSession = "chat-owner"

type inheritFixture struct {
	rooms      *room.Store
	events     *sessionlog.Store
	dispatcher *roomDispatcher
	workDir    string
}

func newInheritFixture(t *testing.T) *inheritFixture {
	t.Helper()
	events, err := sessionlog.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = events.Close() })
	rooms, err := room.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rooms.Close() })
	pool := accounts.New()
	if err := pool.Add(accounts.Account{ID: "codex-cli", Brand: "codex", Command: "codex", Model: "gpt-5", Active: true}); err != nil {
		t.Fatal(err)
	}
	f := &inheritFixture{rooms: rooms, events: events, workDir: t.TempDir()}
	f.dispatcher = NewRoomDispatcherWithRooms(events, rooms, pool).(*roomDispatcher)
	// The owner is the conversation that created the room, as InviteAgent does.
	if _, err := rooms.CreateRoom(context.Background(), "rm-i", "pilot", inheritOwnerSession, f.workDir, 0, 0); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *inheritFixture) invite(t *testing.T, agentID string) string {
	t.Helper()
	session := room.SessionIDFor("rm-i", agentID)
	if _, err := f.rooms.Invite(context.Background(), "rm-i", agentID, session, "task"); err != nil {
		t.Fatal(err)
	}
	return session
}

// dispatchedRequest enqueues one more room turn and reads back what the
// worker would later run.
func (f *inheritFixture) dispatchedRequest(t *testing.T, agentID, session string) harnessStreamRequest {
	t.Helper()
	if err := f.dispatcher.Dispatch(context.Background(), agentID, session, f.workDir, "work", nil); err != nil {
		t.Fatal(err)
	}
	command, found, err := f.events.ActiveCommand(context.Background(), session)
	if err != nil || !found {
		t.Fatalf("no queued command: %v found=%v", err, found)
	}
	var request harnessStreamRequest
	if err := json.Unmarshal(command.Command.Payload, &request); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.events.CancelQueuedCommand(context.Background(), session, command.Command.ID); err != nil {
		t.Fatal(err)
	}
	return request
}

func TestRoomDispatchInheritsOnlyFullAutoFromTheOwner(t *testing.T) {
	cases := []struct {
		name  string
		set   string // "" = never recorded
		wants agents.ApprovalMode
	}{
		{"owner full_auto", "full_auto", agents.ApprovalModeFullAuto},
		{"owner ask", "ask", ""},
		{"owner auto_risky", "auto_risky", ""},
		{"owner mode unknown", "", ""},
	}
	for _, agentID := range []string{"coder", "brand:codex"} {
		for _, tc := range cases {
			t.Run(agentID+"/"+tc.name, func(t *testing.T) {
				f := newInheritFixture(t)
				session := f.invite(t, agentID)
				if tc.set != "" {
					if err := f.rooms.SetSessionApprovalMode(context.Background(), inheritOwnerSession, tc.set); err != nil {
						t.Fatal(err)
					}
				}
				request := f.dispatchedRequest(t, agentID, session)
				if request.InheritedApprovalMode != tc.wants {
					t.Fatalf("inherited = %q, want %q", request.InheritedApprovalMode, tc.wants)
				}
			})
		}
	}
}

func TestRoomDispatchResolvesTheOwnerModeAtDispatchTime(t *testing.T) {
	f := newInheritFixture(t)
	ctx := context.Background()
	session := f.invite(t, "coder")
	// No owner turn is running anywhere: the mode lives outside any gate.
	if err := f.rooms.SetSessionApprovalMode(ctx, inheritOwnerSession, "full_auto"); err != nil {
		t.Fatal(err)
	}
	if got := f.dispatchedRequest(t, "coder", session).InheritedApprovalMode; got != agents.ApprovalModeFullAuto {
		t.Fatalf("late dispatch inherited %q", got)
	}
	if err := f.rooms.SetSessionApprovalMode(ctx, inheritOwnerSession, "ask"); err != nil {
		t.Fatal(err)
	}
	if got := f.dispatchedRequest(t, "coder", session).InheritedApprovalMode; got != "" {
		t.Fatalf("dispatch after withdrawal inherited %q", got)
	}
}

func TestRoomOwnerNeverInheritsFromItsOwnRecord(t *testing.T) {
	f := newInheritFixture(t)
	if err := f.rooms.SetSessionApprovalMode(context.Background(), inheritOwnerSession, "full_auto"); err != nil {
		t.Fatal(err)
	}
	if got := f.dispatcher.inheritedApprovalMode(context.Background(), inheritOwnerSession); got != "" {
		t.Fatalf("owner session inherited %q from itself", got)
	}
	if got := f.dispatcher.inheritedApprovalMode(context.Background(), "not-in-any-room"); got != "" {
		t.Fatalf("roomless session inherited %q", got)
	}
}

func TestChatApprovalModeCascadesWithdrawalToRoomParticipants(t *testing.T) {
	f := newRoomHarnessFixture(t, "http://provider.test", "http://provider.test")
	ctx := context.Background()
	store := f.deps.Engine.Room
	if _, err := store.CreateRoom(ctx, "rm-c", "pilot", inheritOwnerSession, f.workDir, 0, 0); err != nil {
		t.Fatal(err)
	}
	child := room.SessionIDFor("rm-c", "coder")
	if _, err := store.Invite(ctx, "rm-c", "coder", child, "task"); err != nil {
		t.Fatal(err)
	}
	gate := approval.NewGate(approval.DenyAll, approval.WithInheritedFullAuto(agents.ApprovalModeAsk))
	defer f.broker.AttachInheritedGate(child, gate)()
	bash := tools.Call{Name: "Bash", Input: json.RawMessage(`{"command":"go build"}`)}

	liveModeRequest(t, f, inheritOwnerSession, "full_auto", false)
	if _, asks := gate.WouldAsk(bash); asks {
		t.Fatal("full_auto must leave the inherited gate automatic")
	}
	if mode, _ := store.SessionApprovalMode(ctx, inheritOwnerSession); mode != "full_auto" {
		t.Fatalf("recorded mode = %q even though no turn is live", mode)
	}
	liveModeRequest(t, f, inheritOwnerSession, "auto_risky", false)
	if _, asks := gate.WouldAsk(bash); !asks {
		t.Fatal("running sub-agent kept full_auto after the owner withdrew it")
	}
	if mode, _ := store.SessionApprovalMode(ctx, inheritOwnerSession); mode != "auto_risky" {
		t.Fatalf("recorded mode = %q after withdrawal", mode)
	}
}

func TestChatApprovalModeCannotReachAnotherOwnersParticipants(t *testing.T) {
	f := newRoomHarnessFixture(t, "http://provider.test", "http://provider.test")
	ctx := context.Background()
	store := f.deps.Engine.Room
	if _, err := store.CreateRoom(ctx, "rm-o", "pilot", "chat-someone-else", f.workDir, 0, 0); err != nil {
		t.Fatal(err)
	}
	child := room.SessionIDFor("rm-o", "coder")
	if _, err := store.Invite(ctx, "rm-o", "coder", child, "task"); err != nil {
		t.Fatal(err)
	}
	gate := approval.NewGate(approval.DenyAll, approval.WithInheritedFullAuto(agents.ApprovalModeAsk))
	defer f.broker.AttachInheritedGate(child, gate)()
	liveModeRequest(t, f, inheritOwnerSession, "ask", false)
	if _, asks := gate.WouldAsk(tools.Call{Name: "Bash", Input: json.RawMessage(`{"command":"go build"}`)}); asks {
		t.Fatal("another conversation's mode change revoked this room's gate")
	}
}

func TestQueuedTurnReverifiesInheritedModeAtRunTime(t *testing.T) {
	f := newRoomHarnessFixture(t, "http://provider.test", "http://provider.test")
	ctx := context.Background()
	store := f.deps.Engine.Room
	if _, err := store.CreateRoom(ctx, "rm-q", "pilot", inheritOwnerSession, f.workDir, 0, 0); err != nil {
		t.Fatal(err)
	}
	child := room.SessionIDFor("rm-q", "coder")
	if _, err := store.Invite(ctx, "rm-q", "coder", child, "task"); err != nil {
		t.Fatal(err)
	}
	roomCmd := sessionlog.Command{Origin: mustJSON(map[string]any{"transport": "room"})}
	httpCmd := sessionlog.Command{Origin: mustJSON(map[string]any{"transport": "http"})}
	body := harnessStreamRequest{SessionID: child, InheritedApprovalMode: agents.ApprovalModeFullAuto}
	if err := store.SetSessionApprovalMode(ctx, inheritOwnerSession, "full_auto"); err != nil {
		t.Fatal(err)
	}
	if got := f.deps.liveInheritedMode(ctx, roomCmd, body); got != agents.ApprovalModeFullAuto {
		t.Fatalf("live full_auto room turn = %q", got)
	}
	if got := f.deps.liveInheritedMode(ctx, httpCmd, body); got != "" {
		t.Fatalf("a non-room command honoured the field: %q", got)
	}
	if got := f.deps.liveInheritedMode(ctx, roomCmd, harnessStreamRequest{SessionID: child}); got != "" {
		t.Fatalf("a turn without the dispatch snapshot inherited %q", got)
	}
	if err := store.SetSessionApprovalMode(ctx, inheritOwnerSession, "ask"); err != nil {
		t.Fatal(err)
	}
	if got := f.deps.liveInheritedMode(ctx, roomCmd, body); got != "" {
		t.Fatalf("a queued turn kept full_auto after withdrawal: %q", got)
	}
}

func TestChatApprovalModeRejectsNothingNewAndStillValidates(t *testing.T) {
	f := newRoomHarnessFixture(t, "http://provider.test", "http://provider.test")
	if w := f.do(t, http.MethodPost, "/v1/chat/approval-mode", `{"session_id":"chat-x","mode":"bogus"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("bogus mode status %d", w.Code)
	}
}
