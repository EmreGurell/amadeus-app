package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
)

// stopFake is the gateway side of InterruptAgent / CloseAgent: it records the
// call and, like the gateway, closes the result as interrupted and leaves a
// terminal event behind.
type stopFake struct {
	mu      sync.Mutex
	stopped []string
	// running makes the call report that a turn was running.
	running map[string]bool
	err     error
	store   *room.Store
	events  *sessionlog.Store
}

func (f *stopFake) StopSession(ctx context.Context, sessionID string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped = append(f.stopped, sessionID)
	if f.err != nil {
		return false, f.err
	}
	if !f.running[sessionID] {
		return false, nil
	}
	if f.events != nil {
		turnID := "t-" + sessionID
		if projection, err := f.events.ReadProjection(ctx, sessionID); err == nil && projection.ActiveTurnID != "" {
			turnID = projection.ActiveTurnID
		}
		if _, err := f.events.Append(ctx, sessionlog.Event{SessionID: sessionID, TurnID: turnID, Type: sessionlog.TurnInterrupted}); err != nil {
			return false, err
		}
	}
	if f.store != nil {
		if row, found, _ := f.store.ResultForSession(ctx, sessionID); found {
			if _, err := f.store.CloseResult(ctx, row.RoomID, row.AgentID, room.ResultInterrupted, "the agent's turn was stopped", ""); err != nil {
				return false, err
			}
		}
	}
	return true, nil
}

func (f *stopFake) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.stopped...)
}

type lifecycleFixture struct {
	t          *testing.T
	store      *room.Store
	events     *sessionlog.Store
	control    *stopFake
	dispatcher *fakeDispatcher
	roomID     string
	list       Tool
	interrupt  Tool
	closeAgent Tool
	resume     Tool
}

// newLifecycleFixture is a main chat ("boss", session chat-boss) that has
// invited the given workers (each with result schema summarySchema).
func newLifecycleFixture(t *testing.T, workers ...string) *lifecycleFixture {
	t.Helper()
	ctx := context.Background()
	store := newRoomStore(t)
	events, err := sessionlog.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = events.Close() })
	dispatcher := &fakeDispatcher{}
	roster := fixtureAgents(t, append([]string{"boss"}, workers...)...)
	invite := NewInviteAgent(store, dispatcher, roster, "boss", "chat-boss", "wd", 0, 0, nil)
	f := &lifecycleFixture{t: t, store: store, events: events, dispatcher: dispatcher}
	for _, w := range workers {
		res := call(t, invite, map[string]any{"agent_id": w, "task": "job of " + w, "result_schema": json.RawMessage(summarySchema)})
		if res.IsError {
			t.Fatalf("invite %s: %s", w, res.Output)
		}
	}
	id, found, err := store.RoomForSession(ctx, "chat-boss")
	if err != nil || (len(workers) > 0 && !found) {
		t.Fatalf("room: %v %v", found, err)
	}
	f.roomID = id
	f.control = &stopFake{store: store, events: events, running: map[string]bool{}}
	f.build("boss", "chat-boss")
	f.dispatcher.calls = nil
	return f
}

func (f *lifecycleFixture) build(agentID, sessionID string) {
	roster := fixtureAgents(f.t, "boss", "w1", "w2", "w3", "w4", "w5")
	f.list = NewListAgents(f.store, f.events, agentID, sessionID)
	f.interrupt = NewInterruptAgent(f.store, f.events, f.control, agentID, sessionID)
	f.closeAgent = NewCloseAgent(f.store, f.events, f.control, agentID, sessionID)
	f.resume = NewResumeAgent(f.store, f.events, f.dispatcher, roster, agentID, sessionID, "wd")
}

func (f *lifecycleFixture) session(agent string) string { return room.SessionIDFor(f.roomID, agent) }

func (f *lifecycleFixture) event(agent string, typ sessionlog.Type, turn string) {
	f.t.Helper()
	if _, err := f.events.Append(context.Background(), sessionlog.Event{SessionID: f.session(agent), TurnID: turn, Type: typ}); err != nil {
		f.t.Fatal(err)
	}
}

type gotAgent struct {
	RoomID       string  `json:"room_id"`
	AgentID      string  `json:"agent_id"`
	Status       string  `json:"status"`
	ResultStatus *string `json:"result_status"`
	Turns        int     `json:"turns"`
	LastActivity int     `json:"last_activity_s"`
	LastMessage  string  `json:"last_message"`
}

type gotList struct {
	Agents    []gotAgent `json:"agents"`
	Truncated bool       `json:"truncated"`
}

func decodeListed(t *testing.T, res Result) gotList {
	t.Helper()
	if res.IsError {
		t.Fatalf("ListAgents failed: %s", res.Output)
	}
	var out gotList
	if err := json.Unmarshal([]byte(res.Output), &out); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, res.Output)
	}
	return out
}

func (l gotList) find(agent string) (gotAgent, bool) {
	for _, a := range l.Agents {
		if a.AgentID == agent {
			return a, true
		}
	}
	return gotAgent{}, false
}

// --- ListAgents ---

func TestListAgentsReportsEveryStatus(t *testing.T) {
	ctx := context.Background()
	f := newLifecycleFixture(t, "w1", "w2", "w3", "w4", "w5")
	// w1 running, w2 queued, w3 awaiting approval, w4 interrupted, w5 failed.
	f.event("w1", sessionlog.TurnStarted, "t1")
	if _, err := f.events.Enqueue(ctx, sessionlog.Command{ID: "c2", SessionID: f.session("w2"), Type: "turn.start", Payload: json.RawMessage(`{"prompt":"go","turn_id":"t2"}`)}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	f.event("w3", sessionlog.TurnStarted, "t3")
	payload, _ := json.Marshal(map[string]string{"tool": "Bash", "summary": "ls"})
	if _, err := f.events.Append(ctx, sessionlog.Event{SessionID: f.session("w3"), TurnID: "t3", ItemID: "card", Type: sessionlog.ApprovalAsked, Payload: payload}); err != nil {
		t.Fatal(err)
	}
	f.event("w4", sessionlog.TurnStarted, "t4")
	f.event("w4", sessionlog.TurnInterrupted, "t4")
	f.event("w5", sessionlog.TurnStarted, "t5")
	f.event("w5", sessionlog.TurnFailed, "t5")
	if _, err := f.store.CloseResult(ctx, f.roomID, "w4", room.ResultInterrupted, "stopped", ""); err != nil {
		t.Fatal(err)
	}
	// A sixth agent that left, and a seventh that is idle without a result.
	if _, err := f.store.Invite(ctx, f.roomID, "w6", f.session("w6"), "plain job"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Invite(ctx, f.roomID, "w7", f.session("w7"), "gone job"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Leave(ctx, f.roomID, "w7", "bye"); err != nil {
		t.Fatal(err)
	}

	got := decodeListed(t, call(t, f.list, map[string]any{}))
	want := map[string]struct{ status, result string }{
		"w1": {"running", "pending"}, "w2": {"queued", "pending"}, "w3": {"awaiting_approval", "pending"},
		"w4": {"interrupted", "interrupted"}, "w5": {"failed", "pending"}, "w6": {"idle", ""}, "w7": {"closed", ""},
	}
	if len(got.Agents) != len(want) || got.Truncated {
		t.Fatalf("agents = %+v", got)
	}
	for agent, w := range want {
		a, ok := got.find(agent)
		if !ok {
			t.Fatalf("%s missing in %+v", agent, got.Agents)
		}
		if a.Status != w.status {
			t.Errorf("%s status = %q, want %q", agent, a.Status, w.status)
		}
		switch {
		case w.result == "" && a.ResultStatus != nil:
			t.Errorf("%s result_status = %q, want null", agent, *a.ResultStatus)
		case w.result != "" && (a.ResultStatus == nil || *a.ResultStatus != w.result):
			t.Errorf("%s result_status = %v, want %q", agent, a.ResultStatus, w.result)
		}
		if a.RoomID != f.roomID {
			t.Errorf("%s room_id = %q", agent, a.RoomID)
		}
	}
	if _, ok := got.find("boss"); ok {
		t.Fatal("the caller is not one of its own sub-agents")
	}
}

func TestListAgentsFieldOrderTurnsAndLastMessage(t *testing.T) {
	ctx := context.Background()
	f := newLifecycleFixture(t, "w1")
	f.event("w1", sessionlog.TurnStarted, "t1")
	f.event("w1", sessionlog.TurnCompleted, "t1")
	f.event("w1", sessionlog.TurnStarted, "t2")
	f.event("w1", sessionlog.TurnCompleted, "t2")
	long := strings.Repeat("ğ", 400)
	if _, err := f.store.Post(ctx, f.roomID, "w1", long, nil); err != nil {
		t.Fatal(err)
	}
	res := call(t, f.list, map[string]any{"room_id": f.roomID})
	want := fmt.Sprintf(`{"agents":[{"room_id":%q,"agent_id":"w1","status":"idle","result_status":"pending","turns":2,`, f.roomID)
	if !strings.HasPrefix(res.Output, want) {
		t.Fatalf("output = %s\nwant prefix %s", res.Output, want)
	}
	if !strings.Contains(res.Output, `"last_activity_s":`) || !strings.HasSuffix(res.Output, `"truncated":false}`) {
		t.Fatalf("field order broken: %s", res.Output)
	}
	got := decodeListed(t, res)
	if n := len([]rune(got.Agents[0].LastMessage)); n == 0 || n > 300 {
		t.Fatalf("last_message has %d runes", n)
	}
}

func TestListAgentsCapsAtFiftyNewestFirst(t *testing.T) {
	ctx := context.Background()
	f := newLifecycleFixture(t)
	if _, err := f.store.CreateRoom(ctx, "rm-many", "boss", "chat-boss", "wd", 0, 0); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 55; i++ {
		id := fmt.Sprintf("a%02d", i)
		if _, err := f.store.Invite(ctx, "rm-many", id, room.SessionIDFor("rm-many", id), "job"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	got := decodeListed(t, call(t, f.list, map[string]any{}))
	if len(got.Agents) != 50 || !got.Truncated {
		t.Fatalf("got %d agents, truncated %v", len(got.Agents), got.Truncated)
	}
	if got.Agents[0].AgentID != "a54" || got.Agents[49].AgentID != "a05" {
		t.Fatalf("order = %s ... %s, want newest first", got.Agents[0].AgentID, got.Agents[49].AgentID)
	}
}

func TestListAgentsDoesNotShowAnotherChatsRoom(t *testing.T) {
	f := newLifecycleFixture(t, "w1")
	// Another chat of the same agent id, and another agent: neither sees this room.
	for _, who := range []struct{ agent, session string }{{"boss", "chat-other"}, {"w2", "chat-w2"}} {
		other := NewListAgents(f.store, f.events, who.agent, who.session)
		res := call(t, other, map[string]any{"room_id": f.roomID})
		if !res.IsError || !strings.Contains(res.Output, "no such room") {
			t.Fatalf("%s/%s asking for the room: %+v", who.agent, who.session, res)
		}
		if got := decodeListed(t, call(t, other, map[string]any{})); len(got.Agents) != 0 || got.Truncated {
			t.Fatalf("%s/%s sees %+v", who.agent, who.session, got)
		}
	}
	// A room id that does not exist reads the same as one that is not yours.
	if res := call(t, f.list, map[string]any{"room_id": "rm-ghost"}); !res.IsError || !strings.Contains(res.Output, "no such room") {
		t.Fatalf("missing room: %+v", res)
	}
}

func TestListAgentsInAGroupRoomIsOpenToMembers(t *testing.T) {
	ctx := context.Background()
	f := newLifecycleFixture(t)
	if _, err := f.store.CreateRoomWithKind(ctx, "rm-group", "boss", "chat-boss", "wd", 0, 0, room.KindGroup); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"w1", "w2"} {
		if _, err := f.store.InviteWithActor(ctx, "rm-group", "boss", id, room.SessionIDFor("rm-group", id), "talk"); err != nil {
			t.Fatal(err)
		}
	}
	member := NewListAgents(f.store, f.events, "w1", room.SessionIDFor("rm-group", "w1"))
	got := decodeListed(t, call(t, member, map[string]any{"room_id": "rm-group"}))
	if len(got.Agents) != 2 && len(got.Agents) != 1 {
		t.Fatalf("group list = %+v", got)
	}
	if _, ok := got.find("w2"); !ok {
		t.Fatalf("w2 missing: %+v", got)
	}
	if a, _ := got.find("w2"); a.ResultStatus != nil {
		t.Fatalf("a group member has no result: %+v", a)
	}
}

func TestListAgentsIsReadOnlyAndRefusedToSubAgents(t *testing.T) {
	f := newLifecycleFixture(t, "w1")
	if !IsReadOnly(f.list) || TierOf(f.list) != TierRead {
		t.Fatal("ListAgents must be read-only")
	}
	if ps, ok := f.list.(ParallelSafeTool); !ok || !ps.ParallelSafe() {
		t.Fatal("ListAgents must be parallel safe")
	}
	guest := NewListAgents(f.store, f.events, "w1", f.session("w1"))
	if res := call(t, guest, map[string]any{}); !res.IsError || !strings.Contains(res.Output, "sub-agents cannot") {
		t.Fatalf("a sub-agent listing agents: %+v", res)
	}
}

// --- InterruptAgent ---

func TestInterruptAgentStopsARunningTurn(t *testing.T) {
	f := newLifecycleFixture(t, "w1")
	f.event("w1", sessionlog.TurnStarted, "t1")
	f.control.running[f.session("w1")] = true
	res := call(t, f.interrupt, map[string]any{"room_id": f.roomID, "agent_id": "w1"})
	if res.IsError || res.Output != `{"interrupted":true,"status":"interrupted"}` {
		t.Fatalf("res = %+v", res)
	}
	if calls := f.control.calls(); len(calls) != 1 || calls[0] != f.session("w1") {
		t.Fatalf("stopped = %v", calls)
	}
	row, _, _ := f.store.ResultFor(context.Background(), f.roomID, "w1")
	if row.Status != room.ResultInterrupted {
		t.Fatalf("result = %+v", row)
	}
}

func TestInterruptAgentWithNothingRunningIsNotAnError(t *testing.T) {
	f := newLifecycleFixture(t, "w1")
	f.event("w1", sessionlog.TurnStarted, "t1")
	f.event("w1", sessionlog.TurnCompleted, "t1")
	res := call(t, f.interrupt, map[string]any{"room_id": f.roomID, "agent_id": "w1"})
	if res.IsError || res.Output != `{"interrupted":false,"status":"idle"}` {
		t.Fatalf("res = %+v", res)
	}
}

func TestInterruptAgentAuthorizationAndTargets(t *testing.T) {
	f := newLifecycleFixture(t, "w1")
	cases := []struct {
		name  string
		input map[string]any
		tool  Tool
		want  string
	}{
		{"another chat's room", map[string]any{"room_id": f.roomID, "agent_id": "w1"}, NewInterruptAgent(f.store, f.events, f.control, "boss", "chat-other"), "no such room"},
		{"another agent", map[string]any{"room_id": f.roomID, "agent_id": "w1"}, NewInterruptAgent(f.store, f.events, f.control, "w2", "chat-w2"), "no such room"},
		{"unknown room", map[string]any{"room_id": "rm-ghost", "agent_id": "w1"}, f.interrupt, "no such room"},
		{"not in the room", map[string]any{"room_id": f.roomID, "agent_id": "w2"}, f.interrupt, "no such agent"},
		{"yourself", map[string]any{"room_id": f.roomID, "agent_id": "boss"}, f.interrupt, "yourself"},
		{"missing agent_id", map[string]any{"room_id": f.roomID}, f.interrupt, "agent_id"},
		{"a sub-agent", map[string]any{"room_id": f.roomID, "agent_id": "w1"}, NewInterruptAgent(f.store, f.events, f.control, "w1", f.session("w1")), "sub-agents cannot"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res := call(t, c.tool, c.input)
			if !res.IsError || !strings.Contains(res.Output, c.want) {
				t.Fatalf("res = %+v, want error containing %q", res, c.want)
			}
		})
	}
	if calls := f.control.calls(); len(calls) != 0 {
		t.Fatalf("a refused call stopped %v", calls)
	}
}

func TestInterruptAgentInAGroupRoomIsOwnerOnly(t *testing.T) {
	ctx := context.Background()
	f := newLifecycleFixture(t)
	if _, err := f.store.CreateRoomWithKind(ctx, "rm-group", "boss", "chat-boss", "wd", 0, 0, room.KindGroup); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"w1", "w2"} {
		if _, err := f.store.InviteWithActor(ctx, "rm-group", "boss", id, room.SessionIDFor("rm-group", id), "talk"); err != nil {
			t.Fatal(err)
		}
	}
	peer := NewInterruptAgent(f.store, f.events, f.control, "w1", room.SessionIDFor("rm-group", "w1"))
	if res := call(t, peer, map[string]any{"room_id": "rm-group", "agent_id": "w2"}); !res.IsError {
		t.Fatalf("a group peer interrupted another member: %+v", res)
	}
	owner := NewInterruptAgent(f.store, f.events, f.control, "boss", "chat-boss")
	if res := call(t, owner, map[string]any{"room_id": "rm-group", "agent_id": "w2"}); res.IsError {
		t.Fatalf("the group's owner could not interrupt: %+v", res)
	}
}

func TestInterruptAgentReportsAStopFailure(t *testing.T) {
	f := newLifecycleFixture(t, "w1")
	f.control.err = fmt.Errorf("inbox is busy")
	res := call(t, f.interrupt, map[string]any{"room_id": f.roomID, "agent_id": "w1"})
	if !res.IsError || !strings.Contains(res.Output, "inbox is busy") {
		t.Fatalf("res = %+v", res)
	}
}

// --- CloseAgent ---

func TestCloseAgentStopsLeavesAndClosesThePendingResult(t *testing.T) {
	ctx := context.Background()
	f := newLifecycleFixture(t, "w1", "w2")
	f.event("w1", sessionlog.TurnStarted, "t1")
	f.control.running[f.session("w1")] = true
	res := call(t, f.closeAgent, map[string]any{"room_id": f.roomID, "agent_id": "w1"})
	if res.IsError || res.Output != `{"closed":true,"interrupted":true}` {
		t.Fatalf("res = %+v", res)
	}
	row, _, _ := f.store.ResultFor(ctx, f.roomID, "w1")
	if row.Status != room.ResultClosed {
		t.Fatalf("result = %+v, want closed (not relabelled by the stop)", row)
	}
	participants, _ := f.store.Participants(ctx, f.roomID)
	for _, p := range participants {
		if p.AgentID == "w1" && p.LeftAt == nil {
			t.Fatal("w1 is still in the room")
		}
		if p.AgentID == "w2" && p.LeftAt != nil {
			t.Fatal("w2 must stay")
		}
	}
	if rm, _ := f.store.Get(ctx, f.roomID); rm.Status != room.StatusOpen {
		t.Fatalf("the room closed while its owner and w2 are still in it: %s", rm.Status)
	}
	// WaitAgent now says closed.
	wait := NewWaitAgent(f.store, nil, "boss", "chat-boss")
	out := call(t, wait, map[string]any{"room_id": f.roomID, "agent_id": "w1", "timeout_s": 0})
	if out.IsError || !strings.Contains(out.Output, `"status":"closed"`) {
		t.Fatalf("WaitAgent = %+v", out)
	}
}

func TestCloseAgentTwiceIsANoOp(t *testing.T) {
	ctx := context.Background()
	f := newLifecycleFixture(t, "w1")
	if res := call(t, f.closeAgent, map[string]any{"room_id": f.roomID, "agent_id": "w1"}); res.IsError {
		t.Fatal(res.Output)
	}
	before, _ := f.store.Messages(ctx, f.roomID, 0, 0)
	res := call(t, f.closeAgent, map[string]any{"room_id": f.roomID, "agent_id": "w1"})
	if res.IsError || res.Output != `{"closed":true,"interrupted":false}` {
		t.Fatalf("second close = %+v", res)
	}
	after, _ := f.store.Messages(ctx, f.roomID, 0, 0)
	if len(after) != len(before) {
		t.Fatalf("a repeated close wrote %d more room messages", len(after)-len(before))
	}
}

func TestCloseAgentClosesTheRoomWhenTheLastMemberLeaves(t *testing.T) {
	ctx := context.Background()
	f := newLifecycleFixture(t, "w1")
	// The owner already left (an owner that is a task-runner agent might).
	if _, err := f.store.Leave(ctx, f.roomID, "boss", "done"); err != nil {
		t.Fatal(err)
	}
	if res := call(t, f.closeAgent, map[string]any{"room_id": f.roomID, "agent_id": "w1"}); res.IsError {
		t.Fatalf("res = %+v", res)
	}
	rm, _ := f.store.Get(ctx, f.roomID)
	if rm.Status != room.StatusHardClosed || rm.CloseReason != room.CloseReasonAllLeft {
		t.Fatalf("room = %s/%s, want the all_left close", rm.Status, rm.CloseReason)
	}
}

func TestCloseAgentAuthorization(t *testing.T) {
	f := newLifecycleFixture(t, "w1")
	other := NewCloseAgent(f.store, f.events, f.control, "boss", "chat-other")
	if res := call(t, other, map[string]any{"room_id": f.roomID, "agent_id": "w1"}); !res.IsError || !strings.Contains(res.Output, "no such room") {
		t.Fatalf("another chat closing: %+v", res)
	}
	guest := NewCloseAgent(f.store, f.events, f.control, "w1", f.session("w1"))
	if res := call(t, guest, map[string]any{"room_id": f.roomID, "agent_id": "w1"}); !res.IsError || !strings.Contains(res.Output, "sub-agents cannot") {
		t.Fatalf("a sub-agent closing: %+v", res)
	}
	if res := call(t, f.closeAgent, map[string]any{"room_id": f.roomID, "agent_id": "boss"}); !res.IsError {
		t.Fatalf("closing yourself: %+v", res)
	}
	if calls := f.control.calls(); len(calls) != 0 {
		t.Fatalf("a refused call stopped %v", calls)
	}
}

// --- ResumeAgent ---

func TestResumeAgentRestartsAnInterruptedAgentUnderTheSameInvite(t *testing.T) {
	ctx := context.Background()
	f := newLifecycleFixture(t, "w1")
	before, _, _ := f.store.ResultFor(ctx, f.roomID, "w1")
	f.event("w1", sessionlog.TurnStarted, "t1")
	f.event("w1", sessionlog.TurnInterrupted, "t1")
	if _, err := f.store.CloseResult(ctx, f.roomID, "w1", room.ResultInterrupted, "stopped", "half"); err != nil {
		t.Fatal(err)
	}
	res := call(t, f.resume, map[string]any{"room_id": f.roomID, "agent_id": "w1"})
	if res.IsError {
		t.Fatalf("res = %+v", res)
	}
	if len(f.dispatcher.calls) != 1 {
		t.Fatalf("dispatches = %d, want one", len(f.dispatcher.calls))
	}
	d := f.dispatcher.calls[0]
	if d.agentID != "w1" || d.sessionID != f.session("w1") || !strings.Contains(d.prompt, "Continue from where you stopped.") {
		t.Fatalf("dispatch = %+v", d)
	}
	row, _, _ := f.store.ResultFor(ctx, f.roomID, "w1")
	if row.Status != room.ResultPending || row.InviteRef != before.InviteRef || row.Schema != before.Schema || row.Attempt != 1 || row.Reminders != room.ReminderNone {
		t.Fatalf("row = %+v, before %+v", row, before)
	}
	// The resumed turn can finish: ReturnResult works again.
	if out := NewReturnResult(f.store, f.session("w1"), row.Schema).Execute(ctx, json.RawMessage(`{"summary":"done"}`)); out.IsError {
		t.Fatalf("ReturnResult after resume: %+v", out)
	}
	wait := NewWaitAgent(f.store, nil, "boss", "chat-boss")
	if out := call(t, wait, map[string]any{"room_id": f.roomID, "agent_id": "w1", "timeout_s": 0}); !strings.Contains(out.Output, `"status":"ok"`) {
		t.Fatalf("WaitAgent = %+v", out)
	}
}

func TestResumeAgentUsesTheGivenMessage(t *testing.T) {
	f := newLifecycleFixture(t, "w1")
	f.event("w1", sessionlog.TurnStarted, "t1")
	f.event("w1", sessionlog.TurnFailed, "t1")
	if _, err := f.store.FailResult(context.Background(), f.roomID, "w1", "turn failed", ""); err != nil {
		t.Fatal(err)
	}
	res := call(t, f.resume, map[string]any{"room_id": f.roomID, "agent_id": "w1", "message": "Use the other file."})
	if res.IsError {
		t.Fatal(res.Output)
	}
	if len(f.dispatcher.calls) != 1 || !strings.Contains(f.dispatcher.calls[0].prompt, "Use the other file.") || strings.Contains(f.dispatcher.calls[0].prompt, "Continue from where you stopped.") {
		t.Fatalf("dispatch = %+v", f.dispatcher.calls)
	}
	long := strings.Repeat("a", 4001)
	if out := call(t, f.resume, map[string]any{"room_id": f.roomID, "agent_id": "w1", "message": long}); !out.IsError || !strings.Contains(out.Output, "4000") {
		t.Fatalf("a 4001 character message: %+v", out)
	}
}

func TestResumeAgentAfterAFailedResult(t *testing.T) {
	ctx := context.Background()
	f := newLifecycleFixture(t, "w1")
	f.event("w1", sessionlog.TurnStarted, "t1")
	f.event("w1", sessionlog.TurnCompleted, "t1")
	if _, err := f.store.FailResult(ctx, f.roomID, "w1", "no result returned", "text"); err != nil {
		t.Fatal(err)
	}
	// Idle with a failed result counts as failed.
	if res := call(t, f.resume, map[string]any{"room_id": f.roomID, "agent_id": "w1"}); res.IsError {
		t.Fatalf("res = %+v", res)
	}
	if row, _, _ := f.store.ResultFor(ctx, f.roomID, "w1"); row.Status != room.ResultPending || row.Attempt != 1 {
		t.Fatalf("row = %+v", row)
	}
}

func TestResumeAgentRefusals(t *testing.T) {
	ctx := context.Background()
	t.Run("running", func(t *testing.T) {
		f := newLifecycleFixture(t, "w1")
		f.event("w1", sessionlog.TurnStarted, "t1")
		res := call(t, f.resume, map[string]any{"room_id": f.roomID, "agent_id": "w1"})
		if !res.IsError || !strings.Contains(res.Output, "already running") {
			t.Fatalf("res = %+v", res)
		}
	})
	t.Run("queued", func(t *testing.T) {
		f := newLifecycleFixture(t, "w1")
		f.event("w1", sessionlog.TurnInterrupted, "t0")
		if _, err := f.events.Enqueue(ctx, sessionlog.Command{ID: "c", SessionID: f.session("w1"), Type: "turn.start", Payload: json.RawMessage(`{"prompt":"x","turn_id":"t9"}`)}, time.Time{}); err != nil {
			t.Fatal(err)
		}
		res := call(t, f.resume, map[string]any{"room_id": f.roomID, "agent_id": "w1"})
		if !res.IsError || !strings.Contains(res.Output, "already running") {
			t.Fatalf("res = %+v", res)
		}
	})
	t.Run("awaiting approval", func(t *testing.T) {
		f := newLifecycleFixture(t, "w1")
		f.event("w1", sessionlog.TurnStarted, "t1")
		payload, _ := json.Marshal(map[string]string{"tool": "Bash", "summary": "ls"})
		if _, err := f.events.Append(ctx, sessionlog.Event{SessionID: f.session("w1"), TurnID: "t1", ItemID: "card", Type: sessionlog.ApprovalAsked, Payload: payload}); err != nil {
			t.Fatal(err)
		}
		if res := call(t, f.resume, map[string]any{"room_id": f.roomID, "agent_id": "w1"}); !res.IsError || !strings.Contains(res.Output, "already running") {
			t.Fatalf("res = %+v", res)
		}
	})
	t.Run("returned a result", func(t *testing.T) {
		f := newLifecycleFixture(t, "w1")
		f.event("w1", sessionlog.TurnStarted, "t1")
		f.event("w1", sessionlog.TurnCompleted, "t1")
		if _, err := f.store.CompleteResult(ctx, f.roomID, "w1", json.RawMessage(`{"summary":"ok"}`)); err != nil {
			t.Fatal(err)
		}
		res := call(t, f.resume, map[string]any{"room_id": f.roomID, "agent_id": "w1"})
		if !res.IsError || !strings.Contains(res.Output, "already returned; invite again for new work") {
			t.Fatalf("res = %+v", res)
		}
	})
	t.Run("closed", func(t *testing.T) {
		f := newLifecycleFixture(t, "w1")
		f.event("w1", sessionlog.TurnInterrupted, "t1")
		if res := call(t, f.closeAgent, map[string]any{"room_id": f.roomID, "agent_id": "w1"}); res.IsError {
			t.Fatal(res.Output)
		}
		res := call(t, f.resume, map[string]any{"room_id": f.roomID, "agent_id": "w1"})
		if !res.IsError || !strings.Contains(res.Output, "closed") {
			t.Fatalf("res = %+v", res)
		}
	})
	t.Run("nothing to resume", func(t *testing.T) {
		f := newLifecycleFixture(t)
		if _, err := f.store.CreateRoom(ctx, "rm-plain", "boss", "chat-boss", "wd", 0, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.Invite(ctx, "rm-plain", "w1", room.SessionIDFor("rm-plain", "w1"), "job"); err != nil {
			t.Fatal(err)
		}
		if _, err := f.events.Append(ctx, sessionlog.Event{SessionID: room.SessionIDFor("rm-plain", "w1"), TurnID: "t1", Type: sessionlog.TurnCompleted}); err != nil {
			t.Fatal(err)
		}
		res := call(t, f.resume, map[string]any{"room_id": "rm-plain", "agent_id": "w1"})
		if !res.IsError || !strings.Contains(res.Output, "nothing to resume") {
			t.Fatalf("res = %+v", res)
		}
	})
	t.Run("another chat's agent", func(t *testing.T) {
		f := newLifecycleFixture(t, "w1")
		f.event("w1", sessionlog.TurnInterrupted, "t1")
		other := NewResumeAgent(f.store, f.events, f.dispatcher, nil, "boss", "chat-other", "wd")
		if res := call(t, other, map[string]any{"room_id": f.roomID, "agent_id": "w1"}); !res.IsError || !strings.Contains(res.Output, "no such room") {
			t.Fatalf("res = %+v", res)
		}
		if len(f.dispatcher.calls) != 0 {
			t.Fatal("a refused resume dispatched")
		}
	})
	t.Run("a group room", func(t *testing.T) {
		f := newLifecycleFixture(t)
		if _, err := f.store.CreateRoomWithKind(ctx, "rm-group", "boss", "chat-boss", "wd", 0, 0, room.KindGroup); err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.InviteWithActor(ctx, "rm-group", "boss", "w1", room.SessionIDFor("rm-group", "w1"), "talk"); err != nil {
			t.Fatal(err)
		}
		if _, err := f.events.Append(ctx, sessionlog.Event{SessionID: room.SessionIDFor("rm-group", "w1"), TurnID: "t1", Type: sessionlog.TurnInterrupted}); err != nil {
			t.Fatal(err)
		}
		res := call(t, f.resume, map[string]any{"room_id": "rm-group", "agent_id": "w1"})
		if !res.IsError || !strings.Contains(res.Output, "group") {
			t.Fatalf("res = %+v", res)
		}
	})
}

func TestResumeAgentPutsTheResultBackWhenTheTurnCannotBeQueued(t *testing.T) {
	ctx := context.Background()
	f := newLifecycleFixture(t, "w1")
	f.event("w1", sessionlog.TurnInterrupted, "t1")
	if _, err := f.store.CloseResult(ctx, f.roomID, "w1", room.ResultInterrupted, "stopped", ""); err != nil {
		t.Fatal(err)
	}
	f.dispatcher.err = fmt.Errorf("inbox is busy")
	res := call(t, f.resume, map[string]any{"room_id": f.roomID, "agent_id": "w1"})
	if !res.IsError {
		t.Fatalf("res = %+v", res)
	}
	if row, _, _ := f.store.ResultFor(ctx, f.roomID, "w1"); row.Status != room.ResultInterrupted {
		t.Fatalf("row = %+v, want interrupted again so the agent can be resumed later", row)
	}
}

// --- registration and the one-level rule ---

func TestLifecycleToolsAreRegisteredLikeInviteAgent(t *testing.T) {
	wd, err := NewWorkdir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store := newRoomStore(t)
	names := []string{ToolListAgents, ToolInterruptAgent, ToolCloseAgent, ToolResumeAgent}
	cfg := &RoomConfig{Store: store, AgentID: "boss", SessionID: "chat-boss"}
	for label, reg := range map[string]*Registry{
		"full": NewFullRegistry(wd, nil, nil, cfg), "read-only": NewReadOnlyRegistry(wd, nil, nil, cfg), "no-filesystem": NewNoFilesystemRegistry(wd, nil, nil, cfg),
	} {
		for _, n := range names {
			if _, ok := reg.Get(n); !ok {
				t.Errorf("%s registry lacks %s", label, n)
			}
		}
	}
	// A sub-agent session (NoSpawn) gets none of them.
	sub := &RoomConfig{Store: store, AgentID: "w1", SessionID: "rm-x.w1", NoSpawn: true}
	for label, reg := range map[string]*Registry{
		"full": NewFullRegistry(wd, nil, nil, sub), "read-only": NewReadOnlyRegistry(wd, nil, nil, sub), "no-filesystem": NewNoFilesystemRegistry(wd, nil, nil, sub),
	} {
		for _, n := range names {
			if _, ok := reg.Get(n); ok {
				t.Errorf("%s registry of a sub-agent has %s", label, n)
			}
		}
	}
	// No room, no tools.
	if _, ok := NewFullRegistry(wd, nil, nil, nil).Get(ToolListAgents); ok {
		t.Fatal("a session without rooms offers ListAgents")
	}
}

func TestLifecycleToolDescriptionsAreShortEnglish(t *testing.T) {
	for _, tool := range []Tool{
		NewListAgents(nil, nil, "", ""), NewInterruptAgent(nil, nil, nil, "", ""), NewCloseAgent(nil, nil, nil, "", ""), NewResumeAgent(nil, nil, nil, nil, "", "", ""),
	} {
		d := tool.Schema().Description
		if d == "" || len(d) > 700 || strings.Contains(d, "—") {
			t.Errorf("%s description = %q", tool.Name(), d)
		}
	}
	wait := NewWaitAgent(nil, nil, "", "").Schema().Description
	if !strings.Contains(wait, "ResumeAgent") {
		t.Fatalf("WaitAgent's description does not point to ResumeAgent: %s", wait)
	}
	var _ = agents.Agent{}
}

// --- ResumeAgent: one resume, one turn ---

// startingDispatcher is a dispatcher that, like the real one, makes the turn
// visible at once: the session shows a running turn after Dispatch.
type startingDispatcher struct {
	fakeDispatcher
	events *sessionlog.Store
	turns  int
}

func (d *startingDispatcher) Dispatch(ctx context.Context, agentID, sessionID, workDir, prompt string, preApproved []string) error {
	if err := d.fakeDispatcher.Dispatch(ctx, agentID, sessionID, workDir, prompt, preApproved); err != nil {
		return err
	}
	d.mu.Lock()
	d.turns++
	turn := fmt.Sprintf("resume-%d", d.turns)
	d.mu.Unlock()
	_, err := d.events.Append(ctx, sessionlog.Event{SessionID: sessionID, TurnID: turn, Type: sessionlog.TurnStarted})
	return err
}

func (f *lifecycleFixture) interruptedW1() {
	f.t.Helper()
	f.event("w1", sessionlog.TurnStarted, "t1")
	f.event("w1", sessionlog.TurnInterrupted, "t1")
	if _, err := f.store.CloseResult(context.Background(), f.roomID, "w1", room.ResultInterrupted, "stopped", ""); err != nil {
		f.t.Fatal(err)
	}
}

func TestResumeAgentReplayOfTheSameCallQueuesNoSecondTurn(t *testing.T) {
	ctx := context.WithValue(context.Background(), toolCallIDKey{}, "call-resume-1")
	f := newLifecycleFixture(t, "w1")
	f.resume.(*resumeAgentTool).turnID = "turn-1"
	f.interruptedW1()
	raw := json.RawMessage(fmt.Sprintf(`{"room_id":%q,"agent_id":"w1"}`, f.roomID))
	first := f.resume.Execute(ctx, raw)
	if first.IsError {
		t.Fatalf("first = %+v", first)
	}
	second := f.resume.Execute(ctx, raw)
	if second.IsError || second.Output != first.Output {
		t.Fatalf("replay = %+v, want the first answer %+v", second, first)
	}
	if len(f.dispatcher.calls) != 1 {
		t.Fatalf("dispatches = %d, want one", len(f.dispatcher.calls))
	}
	if row, _, _ := f.store.ResultFor(context.Background(), f.roomID, "w1"); row.Attempt != 1 {
		t.Fatalf("attempt = %d, want 1", row.Attempt)
	}
}

func TestResumeAgentConcurrentCallsOnlyOneWins(t *testing.T) {
	for _, withResult := range []bool{true, false} {
		name := map[bool]string{true: "with a result", false: "without a result"}[withResult]
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			var f *lifecycleFixture
			if withResult {
				f = newLifecycleFixture(t, "w1")
			} else {
				f = newLifecycleFixture(t)
				if _, err := f.store.CreateRoom(ctx, "rm-plain", "boss", "chat-boss", "wd", 0, 0); err != nil {
					t.Fatal(err)
				}
				if _, err := f.store.Invite(ctx, "rm-plain", "w1", room.SessionIDFor("rm-plain", "w1"), "job"); err != nil {
					t.Fatal(err)
				}
				f.roomID = "rm-plain"
			}
			dispatcher := &startingDispatcher{events: f.events}
			f.dispatcher = &dispatcher.fakeDispatcher
			roster := fixtureAgents(t, "boss", "w1")
			f.resume = NewResumeAgent(f.store, f.events, dispatcher, roster, "boss", "chat-boss", "wd")
			f.event("w1", sessionlog.TurnStarted, "t1")
			f.event("w1", sessionlog.TurnInterrupted, "t1")
			if withResult {
				if _, err := f.store.CloseResult(ctx, f.roomID, "w1", room.ResultInterrupted, "stopped", ""); err != nil {
					t.Fatal(err)
				}
			}
			const callers = 8
			outs := make([]Result, callers)
			var wg sync.WaitGroup
			start := make(chan struct{})
			for i := range callers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					cctx := context.WithValue(ctx, toolCallIDKey{}, fmt.Sprintf("call-%d", i))
					outs[i] = f.resume.Execute(cctx, json.RawMessage(fmt.Sprintf(`{"room_id":%q,"agent_id":"w1"}`, f.roomID)))
				}()
			}
			close(start)
			wg.Wait()
			wins := 0
			for _, out := range outs {
				switch {
				case !out.IsError:
					wins++
				case !strings.Contains(out.Output, "already running"):
					t.Fatalf("a losing call got %q, want already running (all: %+v)", out.Output, outs)
				}
			}
			if wins != 1 {
				t.Fatalf("wins = %d, want exactly one", wins)
			}
			if got := len(dispatcher.calls); got != 1 {
				t.Fatalf("dispatches = %d, want one", got)
			}
			if withResult {
				if row, _, _ := f.store.ResultFor(ctx, f.roomID, "w1"); row.Attempt != 1 {
					t.Fatalf("attempt = %d, want 1", row.Attempt)
				}
			}
		})
	}
}

func TestResumeAgentRefusesAPendingResult(t *testing.T) {
	f := newLifecycleFixture(t, "w1")
	// The turn failed but the result is still pending: not a stopped result.
	f.event("w1", sessionlog.TurnStarted, "t1")
	f.event("w1", sessionlog.TurnFailed, "t1")
	res := call(t, f.resume, map[string]any{"room_id": f.roomID, "agent_id": "w1"})
	if !res.IsError {
		t.Fatalf("res = %+v, want a refusal", res)
	}
	if len(f.dispatcher.calls) != 0 {
		t.Fatal("a pending result was resumed")
	}
	if row, _, _ := f.store.ResultFor(context.Background(), f.roomID, "w1"); row.Status != room.ResultPending || row.Attempt != 0 {
		t.Fatalf("row = %+v", row)
	}
}

// CLI transports restart call numbering in each turn of a session: the same
// call id in another turn is a new call, not a replay.
func TestResumeAgentSameCallIDInAnotherTurnIsANewCall(t *testing.T) {
	ctx := context.WithValue(context.Background(), toolCallIDKey{}, "call_1")
	f := newLifecycleFixture(t, "w1")
	raw := json.RawMessage(fmt.Sprintf(`{"room_id":%q,"agent_id":"w1"}`, f.roomID))
	f.interruptedW1()
	f.resume.(*resumeAgentTool).turnID = "turn-1"
	if res := f.resume.Execute(ctx, raw); res.IsError {
		t.Fatalf("first = %+v", res)
	}
	// Stopped again, later, in a new turn that numbers its calls from the start.
	f.event("w1", sessionlog.TurnStarted, "t2")
	f.event("w1", sessionlog.TurnInterrupted, "t2")
	if _, err := f.store.CloseResult(context.Background(), f.roomID, "w1", room.ResultInterrupted, "stopped", ""); err != nil {
		t.Fatal(err)
	}
	f.resume.(*resumeAgentTool).turnID = "turn-2"
	if res := f.resume.Execute(ctx, raw); res.IsError {
		t.Fatalf("second = %+v", res)
	}
	if len(f.dispatcher.calls) != 2 {
		t.Fatalf("dispatches = %d, want two", len(f.dispatcher.calls))
	}
}
