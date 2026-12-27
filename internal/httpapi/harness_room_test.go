package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/conversation"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/pending"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
)

// newRoomHarnessFixture is newHarnessFixture's Amadeus#21 R3 sibling: two
// native agents, each pinned (via Agent.AccountID) to its OWN fake Ollama
// server, plus a real room.Store and the real httpapi RoomDispatcher wired
// into engine.Deps - everything downstream of that (the sessionlog inbox,
// sessionworker.Worker, engine.Build, harness.Loop) is the genuine
// production code, not a test double. Only the outermost model HTTP call is
// faked, the same boundary every other H2/H3 test in this file already
// accepts.
func newRoomHarnessFixture(t *testing.T, pilotURL, coderURL string) *harnessFixture {
	t.Helper()

	workDir := t.TempDir()
	stateDir := t.TempDir()
	pendingStore, err := pending.NewStore(filepath.Join(stateDir, "pending"))
	if err != nil {
		t.Fatalf("pending.NewStore: %v", err)
	}
	conversationStore, err := conversation.NewStore(filepath.Join(stateDir, "conversations"))
	if err != nil {
		t.Fatalf("conversation.NewStore: %v", err)
	}

	accountTable := accounts.New()
	if err := accountTable.Add(accounts.Account{
		ID: "ollama-pilot", Brand: "ollama", Command: "ollama",
		Model: "qwen3:8b", BaseURL: pilotURL, Local: true, Active: true,
	}); err != nil {
		t.Fatalf("account Add: %v", err)
	}
	if err := accountTable.Add(accounts.Account{
		ID: "ollama-coder", Brand: "ollama", Command: "ollama",
		Model: "qwen3:8b", BaseURL: coderURL, Local: true, Active: true,
	}); err != nil {
		t.Fatalf("account Add: %v", err)
	}

	agentTable := agents.New()
	if err := agentTable.Add(agents.Agent{
		ID: "pilot", Name: "Pilot", Brand: "ollama", Engine: agents.EngineNative, AccountID: "ollama-pilot",
	}); err != nil {
		t.Fatalf("agent Add: %v", err)
	}
	if err := agentTable.Add(agents.Agent{
		ID: "coder", Name: "Coder", Brand: "ollama", Engine: agents.EngineNative, AccountID: "ollama-coder",
	}); err != nil {
		t.Fatalf("agent Add: %v", err)
	}

	roomStore, err := room.OpenMemory()
	if err != nil {
		t.Fatalf("room.OpenMemory: %v", err)
	}
	t.Cleanup(func() { roomStore.Close() })

	eventStore, err := sessionlog.OpenMemory()
	if err != nil {
		t.Fatalf("sessionlog.OpenMemory: %v", err)
	}

	// Amadeus#21's own design decision (spec Q3) is that room tools go
	// through the approval gate like any other write - this test simulates
	// the human having already granted "always" for them (exactly what a
	// real user does once, via the dashboard), rather than weakening that
	// gate. Nothing about dispatch itself is what this allowlist bypasses.
	allowlist, err := approval.LoadAllowlist("")
	if err != nil {
		t.Fatalf("LoadAllowlist: %v", err)
	}
	// Granted globally (empty agentID - the pre-OA-06 shape), not scoped to
	// one agent: both pilot and coder call these tools in this fixture's
	// tests, and this fixture is standing in for "the human already granted
	// always for these," not exercising OA-06's own per-agent scoping (see
	// TestAllowlistGrantIsScopedToItsAgent for that).
	for _, sig := range []string{"InviteAgent:*", "SendMessage:*", "InterruptAgent:*", "CloseAgent:*", "ResumeAgent:*"} {
		if err := allowlist.Grant("", sig, "test fixture"); err != nil {
			t.Fatalf("Grant(%s): %v", sig, err)
		}
	}

	broker := approval.NewBroker()
	engineDeps := &engine.Deps{
		Accounts: accountTable, Agents: agentTable, Pending: pendingStore, Asker: broker,
		Allowlist: allowlist,
		AuditPath: filepath.Join(t.TempDir(), "approvals.jsonl"),
		Room:      roomStore, RoomDispatcher: NewRoomDispatcher(eventStore), RoomEvents: eventStore,
	}
	deps := NewHarnessDeps(engineDeps, broker, pendingStore, conversationStore)
	deps.Events = eventStore
	engineDeps.AgentControl = deps

	rooms := &RoomsDeps{
		Store: roomStore, Dispatcher: NewRoomDispatcher(eventStore), Agents: agentTable,
		WorktreeBaseDir: t.TempDir(), MaxTurns: room.DefaultMaxTurns, MaxCostUSD: room.DefaultMaxCostUSD,
	}

	return &harnessFixture{
		deps: deps,
		handler: NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t),
			agentTable, rooms, testSkillsDeps(t), accountTable, testAccountAuthDeps(t), deps),
		workDir:       workDir,
		pending:       pendingStore,
		conversations: conversationStore,
		broker:        broker,
		events:        eventStore,
	}
}

// TestRoomDispatchRunsAGenuineCrossAgentTurnThroughTheRealWorker is
// Amadeus#21 R3's integration proof: Pilot invites Coder via a real
// InviteAgent tool call; the dispatch this produces is a real H2 inbox
// entry the already-running sessionworker.Worker claims and executes with
// NO test code driving Coder's turn directly. Coder's own turn then calls
// SendMessage, proving the loop closes both ways.
func TestRoomDispatchRunsAGenuineCrossAgentTurnThroughTheRealWorker(t *testing.T) {
	pilotFake := &fakeOllama{turns: []string{
		toolTurn("InviteAgent", `{"agent_id":"coder","task":"backend'i yaz"}`),
		finalTurn("coder'a devrettim"),
	}}
	coderFake := &fakeOllama{turns: []string{
		toolTurn("SendMessage", `{"message":"@pilot backend hazır"}`),
		finalTurn("bitti"),
	}}
	f := newRoomHarnessFixture(t, pilotFake.start(t), coderFake.start(t))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	workerDone := make(chan error, 1)
	go func() { workerDone <- f.deps.RunWorker(ctx, "room-test-worker") }()

	body := `{"prompt":"görevi başlat","session_id":"s-pilot","command_id":"cmd-start",` +
		`"turn_id":"turn-start","agent_id":"pilot","workdir":"` + f.workDir + `"}`
	if w := f.do(t, http.MethodPost, "/v1/harness/turns", body); w.Code != http.StatusAccepted {
		t.Fatalf("queue pilot turn: %d: %s", w.Code, w.Body.String())
	}

	// Pilot's own turn (InviteAgent, then a closing text reply) has to
	// finish first - that is what actually calls the room tool.
	deadline := time.Now().Add(5 * time.Second)
	for pilotFake.count() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("pilot turu bitmedi (calls=%d)", pilotFake.count())
		}
		time.Sleep(time.Millisecond)
	}

	roomID, found, err := f.deps.Engine.Room.RoomForSession(context.Background(), "s-pilot")
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("pilot'un oturumu InviteAgent sonrası bir odaya ait olmalı")
	}

	// This is the actual point of the test: Coder's turn was never enqueued
	// by this test - only InviteAgent's own dispatch could have caused it,
	// and the already-running worker claims and executes it with no client
	// connected to that turn at all.
	deadline = time.Now().Add(5 * time.Second)
	for coderFake.count() < 2 {
		select {
		case werr := <-workerDone:
			t.Fatalf("worker durdu: %v", werr)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("coder turu hiç çalışmadı (dispatch başarısız) - calls=%d", coderFake.count())
		}
		time.Sleep(time.Millisecond)
	}

	// Coder's first (real, provider-driven) turn read the actual invite
	// task in its prompt - proof the dispatched turn carried real content,
	// not a placeholder.
	firstReq := coderFake.request(0)
	if len(firstReq.Messages) == 0 || !strings.Contains(firstReq.Messages[len(firstReq.Messages)-1].Content, "backend'i yaz") {
		t.Fatalf("coder'a giden ilk mesaj = %+v, görev metnini içermiyor", firstReq)
	}

	msgs, err := f.deps.Engine.Room.Messages(context.Background(), roomID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var sawInvite, sawCoderReply bool
	for _, m := range msgs {
		if m.Type == room.MessageTypeInvite && m.AgentID == "coder" {
			sawInvite = true
		}
		if m.AgentID == "coder" && strings.Contains(m.Content, "backend hazır") {
			sawCoderReply = true
		}
	}
	if !sawInvite || !sawCoderReply {
		t.Fatalf("room messages = %+v, want an invite for coder and coder's real SendMessage reply", msgs)
	}

	participants, err := f.deps.Engine.Room.Participants(context.Background(), roomID)
	if err != nil {
		t.Fatal(err)
	}
	if len(participants) != 2 {
		t.Fatalf("participants = %+v, want pilot + coder", participants)
	}

	cancel()
	if err := <-workerDone; err != nil {
		t.Fatal(err)
	}
}

// TestRoomCreateStartsARoomAndDispatchesTheFirstTurn is POST /v1/rooms' happy
// path - Amadeus#21 R5's replacement for the deleted
// TestOrchestrateStartReturnsRunningImmediatelyThenFinishesApproved. Unlike
// that test there is no background job to poll: room creation and the first
// turn's dispatch are both synchronous, so a 200 here already means both
// happened (the dispatched turn's actual execution is H2's concern, proven
// separately by TestRoomDispatchRunsAGenuineCrossAgentTurnThroughTheRealWorker).
func TestRoomCreateStartsARoomAndDispatchesTheFirstTurn(t *testing.T) {
	f := newRoomHarnessFixture(t, (&fakeOllama{turns: []string{finalTurn("tamam")}}).start(t),
		(&fakeOllama{turns: []string{finalTurn("tamam")}}).start(t))

	w := f.do(t, http.MethodPost, "/v1/rooms",
		`{"target_agent_id":"pilot","task":"backend'i yaz","work_dir":"`+f.workDir+`"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", w.Code, w.Body.String())
	}

	var resp roomResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v: %s", err, w.Body.String())
	}
	if resp.ID == "" {
		t.Fatal("room id boş dönmüş")
	}
	if resp.Status != room.StatusOpen {
		t.Fatalf("status = %q, want %q", resp.Status, room.StatusOpen)
	}
	if len(resp.Participants) != 1 || resp.Participants[0].AgentID != "pilot" {
		t.Fatalf("participants = %+v, want just pilot", resp.Participants)
	}
}

// TestRoomTurnCompletionRecordsUsage is OA-10's own regression test
// (2026-09-13 audit, live evidence: a real room, two real billed turns,
// dashboard still showing "0 tur / $0" - room.Store.RecordTurnUsage was
// correct but nothing in production ever called it). Real worker, real
// dispatch, no test code driving the target agent's turn directly - the
// same shape as TestRoomDispatchRunsAGenuineCrossAgentTurnThroughTheReal
// Worker. Two turns on purpose: the first proves recording happens at all,
// the second proves it ACCUMULATES rather than only firing once.
func TestRoomTurnCompletionRecordsUsage(t *testing.T) {
	targetFake := &fakeOllama{turns: []string{finalTurn("ilk"), finalTurn("ikinci")}}
	f := newRoomHarnessFixture(t, targetFake.start(t), (&fakeOllama{}).start(t))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	workerDone := make(chan error, 1)
	go func() { workerDone <- f.deps.RunWorker(ctx, "room-usage-worker") }()

	body := `{"target_agent_id":"pilot","task":"ilk görev","work_dir":"` + f.workDir + `"}`
	createResp := f.do(t, http.MethodPost, "/v1/rooms", body)
	if createResp.Code != http.StatusOK {
		t.Fatalf("room create: %d: %s", createResp.Code, createResp.Body.String())
	}
	var resp roomResponse
	if err := json.Unmarshal(createResp.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	roomID := resp.ID

	waitForTurns := func(want int) room.Room {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			rm, err := f.deps.Engine.Room.Get(context.Background(), roomID)
			if err != nil {
				t.Fatal(err)
			}
			if rm.TotalTurns == want {
				return rm
			}
			select {
			case werr := <-workerDone:
				t.Fatalf("worker durdu: %v", werr)
			default:
			}
			if time.Now().After(deadline) {
				t.Fatalf("total_turns = %d, want %d (room=%+v)", rm.TotalTurns, want, rm)
			}
			time.Sleep(time.Millisecond)
		}
	}

	waitForTurns(1)

	// A second, independent turn on the same room (SendMessage re-dispatch
	// shape, driven directly here for a minimal, targeted second call)
	// proves RecordTurnUsage accumulates rather than being a one-shot fluke.
	targetSession := room.SessionIDFor(roomID, "pilot")
	if err := f.deps.Engine.RoomDispatcher.Dispatch(context.Background(), "pilot", targetSession, f.workDir, "ikinci görev", nil); err != nil {
		t.Fatalf("second dispatch: %v", err)
	}
	waitForTurns(2)
}

// TestRoomCreatePreApprovedGrantsSkipTheApprovalPause is OA-07's own
// end-to-end proof (2026-09-13 audit, kabul #3: "night task → room →
// write/bash → completion" must be tested): a night/unattended task
// submitted via POST /v1/rooms with pre_approved used to have that list
// silently vanish before the room's first turn ever started - roomCreate
// Request had no field for it. Real worker, real gate, no test code driving
// the target agent's turn directly (same shape as
// TestRoomDispatchRunsAGenuineCrossAgentTurnThroughTheRealWorker).
func TestRoomCreatePreApprovedGrantsSkipTheApprovalPause(t *testing.T) {
	targetFake := &fakeOllama{turns: []string{
		toolTurn("Write", `{"path":"gece.txt","content":"tamamlandı"}`),
		finalTurn("yazdım"),
	}}
	f := newRoomHarnessFixture(t, targetFake.start(t), (&fakeOllama{}).start(t))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	workerDone := make(chan error, 1)
	go func() { workerDone <- f.deps.RunWorker(ctx, "room-preapproved-worker") }()

	body := `{"target_agent_id":"pilot","task":"gece.txt yaz","work_dir":"` + f.workDir + `",` +
		`"pre_approved":["Write:*"]}`
	if w := f.do(t, http.MethodPost, "/v1/rooms", body); w.Code != http.StatusOK {
		t.Fatalf("room create: %d: %s", w.Code, w.Body.String())
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(f.workDir, "gece.txt")); err == nil {
			break
		}
		select {
		case werr := <-workerDone:
			t.Fatalf("worker durdu: %v", werr)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("ön-onaylı yazma gerçekleşmedi - pre_approved oda oluşturmadan ilk tura hiç ulaşmamış olabilir")
		}
		time.Sleep(time.Millisecond)
	}

	// The point of the test, made explicit: no approval was ever parked for
	// this write - it ran straight through on the grant POST /v1/rooms
	// carried in.
	if pending := f.broker.Pending(); len(pending) != 0 {
		t.Fatalf("pending approvals = %+v, want none - Write:* was pre-approved", pending)
	}
}

// TestRoomCreateHonorsACallerSuppliedRoomID is R5b's QA-1 fix: task-poller.js
// can no longer choose its own identifier for the job it dispatches (a room's
// id is normally minted server-side), so a POST /v1/rooms whose response is
// lost to a network error leaves it with nothing to address if it wants to
// cancel a room that might have been created anyway. Supplying room_id
// restores that - the room this test creates is addressable by the id the
// CALLER chose, not one read back from the response.
func TestRoomCreateHonorsACallerSuppliedRoomID(t *testing.T) {
	f := newRoomHarnessFixture(t, (&fakeOllama{turns: []string{finalTurn("tamam")}}).start(t),
		(&fakeOllama{turns: []string{finalTurn("tamam")}}).start(t))

	w := f.do(t, http.MethodPost, "/v1/rooms",
		`{"target_agent_id":"pilot","task":"backend'i yaz","work_dir":"`+f.workDir+`","room_id":"rm-caller-chosen"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", w.Code, w.Body.String())
	}
	var resp roomResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v: %s", err, w.Body.String())
	}
	if resp.ID != "rm-caller-chosen" {
		t.Fatalf("room id = %q, want the caller-supplied \"rm-caller-chosen\"", resp.ID)
	}

	// Addressable exactly as if the id had come back from the response.
	getResp := f.do(t, http.MethodGet, "/v1/rooms/rm-caller-chosen", "")
	if getResp.Code != http.StatusOK {
		t.Fatalf("get status = %d: %s", getResp.Code, getResp.Body.String())
	}
}

// TestRoomListReturnsMostRecentFirst is GET /v1/rooms' happy path (Amadeus#21
// R6a): before this, a room's id was only discoverable by already knowing
// it - the dashboard sidebar needs to find rooms it was never told about
// directly.
func TestRoomListReturnsMostRecentFirst(t *testing.T) {
	f := newRoomHarnessFixture(t, (&fakeOllama{turns: []string{finalTurn("tamam")}}).start(t),
		(&fakeOllama{turns: []string{finalTurn("tamam")}}).start(t))

	create := func(roomID string) roomResponse {
		w := f.do(t, http.MethodPost, "/v1/rooms",
			`{"target_agent_id":"pilot","task":"iş","work_dir":"`+f.workDir+`","room_id":"`+roomID+`"}`)
		if w.Code != http.StatusOK {
			t.Fatalf("create %s status = %d: %s", roomID, w.Code, w.Body.String())
		}
		var resp roomResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return resp
	}
	create("rm-first")
	time.Sleep(2 * time.Millisecond)
	create("rm-second")

	w := f.do(t, http.MethodGet, "/v1/rooms", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list status = %d: %s", w.Code, w.Body.String())
	}
	var list []roomResponse
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode: %v: %s", err, w.Body.String())
	}
	if len(list) != 2 || list[0].ID != "rm-second" || list[1].ID != "rm-first" {
		t.Fatalf("list = %+v, want rm-second then rm-first", list)
	}
}

// TestRoomListOnAFreshGatewayIsEmpty proves the endpoint answers an empty
// array rather than erroring when no room has ever been created - the same
// "not configured yet" convention GET /v1/agents already uses.
func TestRoomListOnAFreshGatewayIsEmpty(t *testing.T) {
	f := newRoomHarnessFixture(t, (&fakeOllama{}).start(t), (&fakeOllama{}).start(t))

	w := f.do(t, http.MethodGet, "/v1/rooms", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	var list []roomResponse
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode: %v: %s", err, w.Body.String())
	}
	if len(list) != 0 {
		t.Fatalf("list = %+v, want empty", list)
	}
}

// TestRoomStatusReportsTheMostRecentMessage is R5b's own proof for
// task-poller.js's migration: a closed orchestrate job used to report
// LastOutput, a room has no single output, so GET /v1/rooms/{id} reports
// whatever was posted most recently instead - here, the target agent's own
// SendMessage reply. A brand new room (before its first turn even executed,
// covered by TestRoomCreateStartsARoomAndDispatchesTheFirstTurn) has none.
func TestRoomStatusReportsTheMostRecentMessage(t *testing.T) {
	f := newRoomHarnessFixture(t, (&fakeOllama{turns: []string{
		toolTurn("SendMessage", `{"message":"backend hazir"}`),
		finalTurn("tamam"),
	}}).start(t), (&fakeOllama{}).start(t))

	createResp := f.do(t, http.MethodPost, "/v1/rooms",
		`{"target_agent_id":"pilot","task":"backend'i yaz","work_dir":"`+f.workDir+`"}`)
	if createResp.Code != http.StatusOK {
		t.Fatalf("room create status = %d: %s", createResp.Code, createResp.Body.String())
	}
	var created roomResponse
	if err := json.Unmarshal(createResp.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if created.LastMessage != "" {
		t.Fatalf("last_message = %q on a brand new room, want empty", created.LastMessage)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	workerDone := make(chan error, 1)
	go func() { workerDone <- f.deps.RunWorker(ctx, "room-status-test-worker") }()

	deadline := time.Now().Add(5 * time.Second)
	var status roomResponse
	for {
		w := f.do(t, http.MethodGet, "/v1/rooms/"+created.ID, "")
		if w.Code != http.StatusOK {
			t.Fatalf("get status = %d: %s", w.Code, w.Body.String())
		}
		if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if status.LastMessage != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("SendMessage hiç işlenmedi, last_message hâlâ boş")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-workerDone

	if status.LastMessageBy != "pilot" || status.LastMessage != "backend hazir" {
		t.Fatalf("last message = %+v, want pilot'un \"backend hazir\" mesajı", status)
	}
	if status.LastMessageAt == nil {
		t.Fatal("last_message_at boş dönmüş")
	}
}

// TestRoomCreateMissingFieldsReturn400 replaces the deleted
// TestOrchestrateMissingFieldsReturn400 - same shape, room's own required
// fields (no more ceo/coder/qa_agent_id).
func TestRoomCreateMissingFieldsReturn400(t *testing.T) {
	f := newRoomHarnessFixture(t, (&fakeOllama{}).start(t), (&fakeOllama{}).start(t))

	cases := []struct {
		name string
		body string
	}{
		{"target_agent_id eksik", `{"task":"x","work_dir":"` + f.workDir + `"}`},
		{"task eksik", `{"target_agent_id":"pilot","work_dir":"` + f.workDir + `"}`},
		{"work_dir ve repo_dir eksik", `{"target_agent_id":"pilot","task":"x"}`},
		{"bilinmeyen target_agent_id", `{"target_agent_id":"yok-boyle-biri","task":"x","work_dir":"` + f.workDir + `"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := f.do(t, http.MethodPost, "/v1/rooms", tc.body)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", w.Code, w.Body.String())
			}
		})
	}
}

// TestRoomStatusUnknownRoomReturns404 replaces the deleted
// TestOrchestrateStatusUnknownSessionReturns404.
func TestRoomStatusUnknownRoomReturns404(t *testing.T) {
	f := newRoomHarnessFixture(t, (&fakeOllama{}).start(t), (&fakeOllama{}).start(t))

	w := f.do(t, http.MethodGet, "/v1/rooms/rm-yok-boyle-bir-oda", "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404: %s", w.Code, w.Body.String())
	}
}

// TestRoomCloseHardClosesAnOpenRoom is DELETE /v1/rooms/{room_id}'s happy
// path, replacing the cancel coverage the deleted orchestrate cancel tests
// provided.
func TestRoomCloseHardClosesAnOpenRoom(t *testing.T) {
	f := newRoomHarnessFixture(t, (&fakeOllama{turns: []string{finalTurn("tamam")}}).start(t),
		(&fakeOllama{turns: []string{finalTurn("tamam")}}).start(t))

	createResp := f.do(t, http.MethodPost, "/v1/rooms",
		`{"target_agent_id":"pilot","task":"backend'i yaz","work_dir":"`+f.workDir+`"}`)
	if createResp.Code != http.StatusOK {
		t.Fatalf("room create status = %d: %s", createResp.Code, createResp.Body.String())
	}
	var created roomResponse
	if err := json.Unmarshal(createResp.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode: %v", err)
	}

	closeResp := f.do(t, http.MethodPost, "/v1/rooms/"+created.ID+"/close", "")
	if closeResp.Code != http.StatusOK {
		t.Fatalf("close status = %d, want 200: %s", closeResp.Code, closeResp.Body.String())
	}
	var closed roomResponse
	if err := json.Unmarshal(closeResp.Body.Bytes(), &closed); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if closed.Status != room.StatusHardClosed {
		t.Fatalf("status = %q, want %q", closed.Status, room.StatusHardClosed)
	}

	getResp := f.do(t, http.MethodGet, "/v1/rooms/"+created.ID, "")
	if getResp.Code != http.StatusOK {
		t.Fatalf("get status = %d: %s", getResp.Code, getResp.Body.String())
	}
}

// TestRoomCloseUnknownRoomReturns404 replaces the deleted
// TestOrchestrateCancelOnUnknownSessionIs404.
func TestRoomCloseUnknownRoomReturns404(t *testing.T) {
	f := newRoomHarnessFixture(t, (&fakeOllama{}).start(t), (&fakeOllama{}).start(t))

	w := f.do(t, http.MethodPost, "/v1/rooms/rm-yok-boyle-bir-oda/close", "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404: %s", w.Code, w.Body.String())
	}
}

func TestRoomCloseDeletedRoomReturns404(t *testing.T) {
	f := newRoomHarnessFixture(t, (&fakeOllama{}).start(t), (&fakeOllama{}).start(t))
	create := f.do(t, http.MethodPost, "/v1/rooms",
		`{"target_agent_id":"pilot","task":"sil","work_dir":"`+f.workDir+`","room_id":"rm-close-deleted"}`)
	if create.Code != http.StatusOK {
		t.Fatalf("create status = %d: %s", create.Code, create.Body.String())
	}
	if err := f.deps.Engine.Room.CloseRoom(context.Background(), "rm-close-deleted", room.CallerUser, "tamamlandı"); err != nil {
		t.Fatalf("CloseRoom: %v", err)
	}
	if err := f.deps.Engine.Room.DeleteRoom(context.Background(), "rm-close-deleted"); err != nil {
		t.Fatalf("DeleteRoom: %v", err)
	}

	w := f.do(t, http.MethodPost, "/v1/rooms/rm-close-deleted/close", "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404: %s", w.Code, w.Body.String())
	}
}

func TestRoomDeleteOpenRoomReturnsConflictAndKeepsIt(t *testing.T) {
	f := newRoomHarnessFixture(t, (&fakeOllama{}).start(t), (&fakeOllama{}).start(t))
	create := f.do(t, http.MethodPost, "/v1/rooms",
		`{"target_agent_id":"pilot","task":"sil","work_dir":"`+f.workDir+`","room_id":"rm-delete"}`)
	if create.Code != http.StatusOK {
		t.Fatalf("create status = %d: %s", create.Code, create.Body.String())
	}

	deleted := f.do(t, http.MethodDelete, "/v1/rooms/rm-delete", "")
	if deleted.Code != http.StatusConflict {
		t.Fatalf("delete status = %d, want 409: %s", deleted.Code, deleted.Body.String())
	}
	var body struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(deleted.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode delete: %v", err)
	}
	if body.Error != "açık bir grup sohbeti silinemez, önce kapatın" {
		t.Fatalf("delete response error = %q, want actionable message", body.Error)
	}

	get := f.do(t, http.MethodGet, "/v1/rooms/rm-delete", "")
	if get.Code != http.StatusOK {
		t.Fatalf("get after rejected delete = %d, want 200: %s", get.Code, get.Body.String())
	}
	var current roomResponse
	if err := json.Unmarshal(get.Body.Bytes(), &current); err != nil {
		t.Fatalf("decode get: %v", err)
	}
	if current.Status != room.StatusOpen {
		t.Fatalf("room status after rejected delete = %q, want %q", current.Status, room.StatusOpen)
	}
}

func TestRoomDeletePermanentlyRemovesHardClosedRoom(t *testing.T) {
	f := newRoomHarnessFixture(t, (&fakeOllama{}).start(t), (&fakeOllama{}).start(t))
	create := f.do(t, http.MethodPost, "/v1/rooms",
		`{"target_agent_id":"pilot","task":"sil","work_dir":"`+f.workDir+`","room_id":"rm-delete"}`)
	if create.Code != http.StatusOK {
		t.Fatalf("create status = %d: %s", create.Code, create.Body.String())
	}
	closed := f.do(t, http.MethodPost, "/v1/rooms/rm-delete/close", "")
	if closed.Code != http.StatusOK {
		t.Fatalf("close status = %d, want 200: %s", closed.Code, closed.Body.String())
	}

	deleted := f.do(t, http.MethodDelete, "/v1/rooms/rm-delete", "")
	if deleted.Code != http.StatusOK {
		t.Fatalf("delete status = %d, want 200: %s", deleted.Code, deleted.Body.String())
	}
	var body struct {
		Deleted bool `json:"deleted"`
	}
	if err := json.Unmarshal(deleted.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode delete: %v", err)
	}
	if !body.Deleted {
		t.Fatalf("delete response = %s, want deleted=true", deleted.Body.String())
	}

	get := f.do(t, http.MethodGet, "/v1/rooms/rm-delete", "")
	if get.Code != http.StatusNotFound {
		t.Fatalf("get after delete = %d, want 404: %s", get.Code, get.Body.String())
	}
	list := f.do(t, http.MethodGet, "/v1/rooms", "")
	if list.Code != http.StatusOK {
		t.Fatalf("list status = %d: %s", list.Code, list.Body.String())
	}
	var rooms []roomResponse
	if err := json.Unmarshal(list.Body.Bytes(), &rooms); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(rooms) != 0 {
		t.Fatalf("list after delete = %+v, want empty", rooms)
	}
}

type roomMessagesResponse struct {
	Messages []roomMessageView `json:"messages"`
}

// TestRoomMessagesReturnsTheFullTranscriptInOrder is GET
// /v1/rooms/{room_id}/messages' happy path (Amadeus#21 R6a) - the room
// equivalent of GET /v1/harness/events, proven against room.Store directly
// (no dispatch needed here; TestRoomDispatchRunsAGenuineCrossAgentTurnThroughTheRealWorker
// already proves messages get written by a real tool call).
func TestRoomMessagesReturnsTheFullTranscriptInOrder(t *testing.T) {
	f := newRoomHarnessFixture(t, (&fakeOllama{}).start(t), (&fakeOllama{}).start(t))

	w := f.do(t, http.MethodPost, "/v1/rooms",
		`{"target_agent_id":"pilot","task":"backend'i yaz","work_dir":"`+f.workDir+`","room_id":"rm-transcript"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("create status = %d: %s", w.Code, w.Body.String())
	}
	ctx := context.Background()
	if _, err := f.deps.Engine.Room.Post(ctx, "rm-transcript", "pilot", "@coder devral", []string{"coder"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.deps.Engine.Room.Post(ctx, "rm-transcript", "coder", "aldım", nil); err != nil {
		t.Fatal(err)
	}

	got := f.do(t, http.MethodGet, "/v1/rooms/rm-transcript/messages", "")
	if got.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", got.Code, got.Body.String())
	}
	var resp roomMessagesResponse
	if err := json.Unmarshal(got.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v: %s", err, got.Body.String())
	}
	// The room's own initial "target_agent_id joined" bookkeeping is CreateRoom's
	// concern, not a message - so the first message here is pilot's own post.
	if len(resp.Messages) != 2 {
		t.Fatalf("messages = %+v, want exactly the 2 posts", resp.Messages)
	}
	if resp.Messages[0].AgentID != "pilot" || resp.Messages[0].Content != "@coder devral" {
		t.Fatalf("messages[0] = %+v, want pilot's post", resp.Messages[0])
	}
	if len(resp.Messages[0].Mentions) != 1 || resp.Messages[0].Mentions[0] != "coder" {
		t.Fatalf("messages[0].mentions = %+v, want [coder]", resp.Messages[0].Mentions)
	}
	if resp.Messages[1].AgentID != "coder" || resp.Messages[1].Content != "aldım" {
		t.Fatalf("messages[1] = %+v, want coder's reply", resp.Messages[1])
	}
	if resp.Messages[0].Seq >= resp.Messages[1].Seq {
		t.Fatalf("messages not in increasing seq order: %+v", resp.Messages)
	}
}

// TestRoomMessagesAfterSeqOnlyReturnsNewOnes proves the cursor works exactly
// like GET /v1/harness/events' after_seq - a poller tracking its own
// last-seen seq gets only what's new, not the whole transcript again.
func TestRoomMessagesAfterSeqOnlyReturnsNewOnes(t *testing.T) {
	f := newRoomHarnessFixture(t, (&fakeOllama{}).start(t), (&fakeOllama{}).start(t))
	w := f.do(t, http.MethodPost, "/v1/rooms",
		`{"target_agent_id":"pilot","task":"iş","work_dir":"`+f.workDir+`","room_id":"rm-cursor"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("create status = %d: %s", w.Code, w.Body.String())
	}
	ctx := context.Background()
	for _, content := range []string{"birinci", "ikinci", "üçüncü"} {
		if _, err := f.deps.Engine.Room.Post(ctx, "rm-cursor", "pilot", content, nil); err != nil {
			t.Fatal(err)
		}
	}

	got := f.do(t, http.MethodGet, "/v1/rooms/rm-cursor/messages?after_seq=1", "")
	if got.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", got.Code, got.Body.String())
	}
	var resp roomMessagesResponse
	if err := json.Unmarshal(got.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Messages) != 2 || resp.Messages[0].Content != "ikinci" || resp.Messages[1].Content != "üçüncü" {
		t.Fatalf("messages after seq=1 = %+v, want [ikinci, üçüncü]", resp.Messages)
	}
}

// TestRoomMessagesOnUnknownRoomIsEmpty matches room.Store.Messages' own
// behavior (a plain WHERE room_id = ? query, no existence check) - an
// unknown room_id is an empty transcript, not a 404, the same way GET
// /v1/harness/events answers an empty array for a session with no events yet.
func TestRoomMessagesOnUnknownRoomIsEmpty(t *testing.T) {
	f := newRoomHarnessFixture(t, (&fakeOllama{}).start(t), (&fakeOllama{}).start(t))

	got := f.do(t, http.MethodGet, "/v1/rooms/rm-yok-boyle-bir-oda/messages", "")
	if got.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", got.Code, got.Body.String())
	}
	var resp roomMessagesResponse
	if err := json.Unmarshal(got.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Messages) != 0 {
		t.Fatalf("messages = %+v, want empty", resp.Messages)
	}
}

// TestOrchestrateRoutesAnswer410Gone proves the old contract is gone but
// discoverable, not a silent 404 - Amadeus#21's own migration note for any
// caller (task-poller.js pre-migration) still pointed at it.
// TestRoomPostMessageAsUserDispatchesAnInvitedAgent is Amadeus#21 R6b's own
// integration proof: the dashboard's user (not an agent) posts a message
// mentioning an already-invited participant over HTTP, and that participant's
// next turn runs for real through the same worker/dispatch path
// TestRoomDispatchRunsAGenuineCrossAgentTurnThroughTheRealWorker proves for
// an agent-authored SendMessage call - a user's @mention must behave
// identically, not through a second, subtly different code path.
func TestRoomPostMessageAsUserDispatchesAnInvitedAgent(t *testing.T) {
	coderFake := &fakeOllama{turns: []string{finalTurn("aldım, hallediyorum")}}
	f := newRoomHarnessFixture(t, (&fakeOllama{turns: []string{finalTurn("tamam")}}).start(t), coderFake.start(t))

	create := f.do(t, http.MethodPost, "/v1/rooms",
		`{"target_agent_id":"pilot","task":"backend'i yaz","work_dir":"`+f.workDir+`","room_id":"rm-user-post"}`)
	if create.Code != http.StatusOK {
		t.Fatalf("create status = %d: %s", create.Code, create.Body.String())
	}
	ctx := context.Background()
	if _, err := f.deps.Engine.Room.Invite(ctx, "rm-user-post", "coder", room.SessionIDFor("rm-user-post", "coder"), "ilk görev"); err != nil {
		t.Fatal(err)
	}

	w := f.do(t, http.MethodPost, "/v1/rooms/rm-user-post/messages", `{"message":"@coder devral"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("post status = %d: %s", w.Code, w.Body.String())
	}
	var resp roomPostMessageResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Seq == 0 || len(resp.UnknownMentions) != 0 || len(resp.DispatchFailed) != 0 {
		t.Fatalf("response = %+v, want a real seq and no failures", resp)
	}
	participantSession := room.SessionIDFor("rm-user-post", "coder")
	if _, found, err := f.deps.Events.ActiveCommand(ctx, participantSession); err != nil || !found {
		t.Fatalf("dashboard mention command for %q: found=%t err=%v", participantSession, found, err)
	}

	workerCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	workerDone := make(chan error, 1)
	go func() { workerDone <- f.deps.RunWorker(workerCtx, "room-post-message-worker") }()

	deadline := time.Now().Add(5 * time.Second)
	for coderFake.count() < 1 {
		select {
		case werr := <-workerDone:
			t.Fatalf("worker durdu: %v", werr)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("coder turu hiç çalışmadı (dispatch başarısız)")
		}
		time.Sleep(time.Millisecond)
	}
	firstReq := coderFake.request(0)
	if len(firstReq.Messages) == 0 || !strings.Contains(firstReq.Messages[len(firstReq.Messages)-1].Content, "devral") {
		t.Fatalf("coder'a giden mesaj = %+v, kullanıcının mesajını içermiyor", firstReq)
	}

	msgs, err := f.deps.Engine.Room.Messages(ctx, "rm-user-post", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var sawUserMessage bool
	for _, m := range msgs {
		if m.AgentID == room.CallerUser && m.Content == "@coder devral" {
			sawUserMessage = true
		}
	}
	if !sawUserMessage {
		t.Fatalf("room messages = %+v, want the user's own message attributed to %q", msgs, room.CallerUser)
	}

	cancel()
	if err := <-workerDone; err != nil {
		t.Fatal(err)
	}
}

// TestRoomPostMessageFlagsAnUnknownMention proves a user's message to an
// agent that was never invited is still posted (visible to whoever reads the
// room later) but reported back as unresolved - the same partial-failure
// contract SendMessage's own tool result already gives an agent.
func TestRoomPostMessageFlagsAnUnknownMention(t *testing.T) {
	f := newRoomHarnessFixture(t, (&fakeOllama{turns: []string{finalTurn("tamam")}}).start(t), (&fakeOllama{}).start(t))
	create := f.do(t, http.MethodPost, "/v1/rooms",
		`{"target_agent_id":"pilot","task":"iş","work_dir":"`+f.workDir+`","room_id":"rm-unknown-mention"}`)
	if create.Code != http.StatusOK {
		t.Fatalf("create status = %d: %s", create.Code, create.Body.String())
	}

	w := f.do(t, http.MethodPost, "/v1/rooms/rm-unknown-mention/messages", `{"message":"@yok-boyle-biri bak"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	var resp roomPostMessageResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.UnknownMentions) != 1 || resp.UnknownMentions[0] != "yok-boyle-biri" {
		t.Fatalf("unknown_mentions = %+v, want [yok-boyle-biri]", resp.UnknownMentions)
	}

	msgs, err := f.deps.Engine.Room.Messages(context.Background(), "rm-unknown-mention", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].Content != "@yok-boyle-biri bak" {
		t.Fatalf("messages = %+v, want the message posted despite the unresolved mention", msgs)
	}
}

// TestRoomPostMessageFlagsNoMentions is OA-11's own regression test
// (2026-09-13 audit, live incident): a user posted a question into a room
// with no @mention at all, got a bare 200, and waited on a reply nobody was
// ever dispatched to write. The API must now say so instead of returning a
// response indistinguishable from a message that actually reached someone.
func TestRoomPostMessageFlagsNoMentions(t *testing.T) {
	f := newRoomHarnessFixture(t, (&fakeOllama{turns: []string{finalTurn("tamam")}}).start(t), (&fakeOllama{}).start(t))
	create := f.do(t, http.MethodPost, "/v1/rooms",
		`{"target_agent_id":"pilot","task":"iş","work_dir":"`+f.workDir+`","room_id":"rm-no-mention"}`)
	if create.Code != http.StatusOK {
		t.Fatalf("create status = %d: %s", create.Code, create.Body.String())
	}

	w := f.do(t, http.MethodPost, "/v1/rooms/rm-no-mention/messages", `{"message":"onayı nasıl verebilirim"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	var resp roomPostMessageResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !resp.NoMentions {
		t.Fatalf("resp = %+v, want no_mentions=true", resp)
	}

	msgs, err := f.deps.Engine.Room.Messages(context.Background(), "rm-no-mention", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].Content != "onayı nasıl verebilirim" {
		t.Fatalf("messages = %+v, want the message posted despite the warning", msgs)
	}
}

// TestRoomPostMessageRequiresNonEmptyMessage and
// TestRoomPostMessageOnUnknownRoomReturns404 cover handleRoomPostMessage's
// own validation, matching the same conventions its sibling room handlers
// already use.
func TestRoomPostMessageRequiresNonEmptyMessage(t *testing.T) {
	f := newRoomHarnessFixture(t, (&fakeOllama{}).start(t), (&fakeOllama{}).start(t))
	w := f.do(t, http.MethodPost, "/v1/rooms/rm-whatever/messages", `{"message":"   "}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", w.Code, w.Body.String())
	}
}

func TestRoomPostMessageOnUnknownRoomReturns404(t *testing.T) {
	f := newRoomHarnessFixture(t, (&fakeOllama{}).start(t), (&fakeOllama{}).start(t))
	w := f.do(t, http.MethodPost, "/v1/rooms/rm-yok-boyle-bir-oda/messages", `{"message":"merhaba"}`)
	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404: %s", w.Code, w.Body.String())
	}
}

// TestRoomPostMessageOnAClosedRoomFails matches room.Store.Post's own
// "not open" rule - a user cannot post into a room that has already
// hard_closed or hit its budget, same as an agent's SendMessage call.
func TestRoomPostMessageOnAClosedRoomFails(t *testing.T) {
	f := newRoomHarnessFixture(t, (&fakeOllama{turns: []string{finalTurn("tamam")}}).start(t), (&fakeOllama{}).start(t))
	create := f.do(t, http.MethodPost, "/v1/rooms",
		`{"target_agent_id":"pilot","task":"iş","work_dir":"`+f.workDir+`","room_id":"rm-closed"}`)
	if create.Code != http.StatusOK {
		t.Fatalf("create status = %d: %s", create.Code, create.Body.String())
	}
	closeResp := f.do(t, http.MethodPost, "/v1/rooms/rm-closed/close", "")
	if closeResp.Code != http.StatusOK {
		t.Fatalf("close status = %d: %s", closeResp.Code, closeResp.Body.String())
	}

	w := f.do(t, http.MethodPost, "/v1/rooms/rm-closed/messages", `{"message":"hâlâ okuyor musun"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", w.Code, w.Body.String())
	}
}

func TestOrchestrateRoutesAnswer410Gone(t *testing.T) {
	f := newRoomHarnessFixture(t, (&fakeOllama{}).start(t), (&fakeOllama{}).start(t))

	for _, path := range []string{"/v1/orchestrate", "/v1/orchestrate/some-session"} {
		w := f.do(t, http.MethodPost, path, `{}`)
		if w.Code != http.StatusGone {
			t.Fatalf("%s status = %d, want 410: %s", path, w.Code, w.Body.String())
		}
	}
}

func TestRoomProviderSessionIsNotResumedAfterAccountSwitch(t *testing.T) {
	if got := roomProviderSessionForAccount("provider-session", "codex-old", "codex-new"); got != "" {
		t.Fatalf("provider session after account switch = %q, want a fresh session", got)
	}
	if got := roomProviderSessionForAccount("provider-session", "codex-current", "codex-current"); got != "provider-session" {
		t.Fatalf("provider session for the same account = %q, want resume", got)
	}
	if got := roomProviderSessionForAccount("provider-session", "", "codex-current"); got != "provider-session" {
		t.Fatalf("provider session without recorded account = %q, want legacy resume", got)
	}
}

func TestTaskRunnerRoomCloseInterruptsItsRealActiveWorker(t *testing.T) {
	blocked := &fakeOllama{started: make(chan struct{}), release: make(chan struct{}), blockFirst: true}
	f := newRoomHarnessFixture(t, blocked.start(t), (&fakeOllama{}).start(t))
	defer blocked.unblock()
	ctx := context.Background()
	const roomID = "room-task-budget"
	sessionID := room.SessionIDFor(roomID, "pilot")
	if _, err := f.deps.Engine.Room.CreateRoom(ctx, roomID, "pilot", sessionID, f.workDir, 0, 0); err != nil {
		t.Fatal(err)
	}
	dispatcher := NewRoomDispatcherWithRooms(f.events, f.deps.Engine.Room)
	if err := dispatcher.Dispatch(ctx, "pilot", sessionID, f.workDir, "work", nil); err != nil {
		t.Fatal(err)
	}
	workerCtx, cancelWorker := context.WithCancel(ctx)
	defer cancelWorker()
	workerDone := make(chan error, 1)
	go func() { workerDone <- f.deps.RunWorker(workerCtx, "task-budget-worker") }()
	select {
	case <-blocked.started:
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not start")
	}
	independentCtx, independentCancel := context.WithCancel(ctx)
	defer independentCancel()
	f.deps.registerTurn("independent-turn", independentCancel)
	defer f.deps.unregisterTurn("independent-turn")
	client := NewTaskRunnerRoomClient(&RoomsDeps{Store: f.deps.Engine.Room, Dispatcher: dispatcher}, nil, f.deps)
	if err := client.Close(ctx, roomID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		projection, err := f.events.ReadProjection(ctx, sessionID)
		if err == nil && projection.Status == "interrupted" {
			break
		}
		time.Sleep(time.Millisecond)
	}
	projection, err := f.events.ReadProjection(ctx, sessionID)
	if err != nil || projection.Status != "interrupted" {
		t.Fatalf("active worker not interrupted: %v, %v", projection.Status, err)
	}
	select {
	case <-independentCtx.Done():
		t.Fatal("independent turn canceled")
	default:
	}
	cancelWorker()
	select {
	case <-workerDone:
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not stop")
	}
}

func TestTaskRunnerRoomCloseInterruptsResumedAndPendingTurns(t *testing.T) {
	for _, running := range []bool{false, true} {
		name := "pending"
		if running {
			name = "running"
		}
		t.Run(name, func(t *testing.T) {
			f := newRoomHarnessFixture(t, (&fakeOllama{}).start(t), (&fakeOllama{}).start(t))
			ctx := context.Background()
			const roomID = "room-task-resume"
			sessionID := room.SessionIDFor(roomID, "pilot")
			if _, err := f.deps.Engine.Room.CreateRoom(ctx, roomID, "pilot", sessionID, f.workDir, 0, 0); err != nil {
				t.Fatal(err)
			}
			dispatcher := NewRoomDispatcherWithRooms(f.events, f.deps.Engine.Room)
			if err := dispatcher.Dispatch(ctx, "pilot", sessionID, f.workDir, "work", nil); err != nil {
				t.Fatal(err)
			}
			claim, err := f.events.ClaimNext(ctx, "resume-test", time.Now(), time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			var turn harnessStreamRequest
			if err := json.Unmarshal(claim.Item.Command.Payload, &turn); err != nil {
				t.Fatal(err)
			}
			if _, err := f.events.Append(ctx, sessionlog.Event{SessionID: sessionID, TurnID: turn.TurnID, Type: sessionlog.TurnStarted, Payload: json.RawMessage(`{}`)}); err != nil {
				t.Fatal(err)
			}
			if err := f.events.Finish(ctx, claim, nil); err != nil {
				t.Fatal(err)
			}
			savePausedWriteSession(t, f, sessionID, "approval", "synthetic")
			var resumed context.Context
			if running {
				var cancel context.CancelFunc
				resumed, cancel = context.WithCancel(ctx)
				defer cancel()
				f.deps.registerTurn(turn.TurnID, cancel)
				defer f.deps.unregisterTurn(turn.TurnID)
			}
			client := NewTaskRunnerRoomClient(&RoomsDeps{Store: f.deps.Engine.Room, Dispatcher: dispatcher}, nil, f.deps)
			if err := client.Close(ctx, roomID); err != nil {
				t.Fatal(err)
			}
			if running {
				select {
				case <-resumed.Done():
				case <-time.After(time.Second):
					t.Fatal("resumed turn not canceled")
				}
			} else if pending, err := f.pending.List(); err != nil || len(pending) != 0 {
				t.Fatalf("pending approval not removed: count=%d err=%v", len(pending), err)
			}
		})
	}
}
