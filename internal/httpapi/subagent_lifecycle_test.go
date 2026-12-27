package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
	"amadeus/internal/mcpserver"
)

// H6.1b+c: stopping, closing and resuming a sub-agent through the gateway.

func (f *deliveryFixture) lifecycleTools() (list, interrupt, closeAgent, resume tools.Tool) {
	roster := f.deps.Engine.Agents
	dispatcher := NewRoomDispatcher(f.events, f.deps.Engine.Accounts)
	return tools.NewListAgents(f.rooms, f.events, "pilot", f.chat),
		tools.NewInterruptAgent(f.rooms, f.events, f.deps, "pilot", f.chat),
		tools.NewCloseAgent(f.rooms, f.events, f.deps, "pilot", f.chat),
		tools.NewResumeAgent(f.rooms, f.events, dispatcher, roster, "pilot", f.chat, f.workDir)
}

func lifecycleCall(t *testing.T, tool tools.Tool, input map[string]any) tools.Result {
	t.Helper()
	return tool.Execute(context.Background(), json.RawMessage(mustJSONText(t, input)))
}

// queueTurn puts a turn into agent's inbox the way a room dispatch does.
func (f *deliveryFixture) queueTurn(t *testing.T, agent, prompt string) string {
	t.Helper()
	if err := NewRoomDispatcher(f.events, f.deps.Engine.Accounts).Dispatch(context.Background(), agent, f.session(agent), f.workDir, prompt, nil); err != nil {
		t.Fatal(err)
	}
	items, err := f.events.QueuedTurnCommands(context.Background(), f.session(agent))
	if err != nil || len(items) == 0 {
		t.Fatalf("nothing queued: %v", err)
	}
	var body harnessStreamRequest
	if err := json.Unmarshal(items[len(items)-1].Command.Payload, &body); err != nil {
		t.Fatal(err)
	}
	return body.TurnID
}

func (f *deliveryFixture) markInterrupted(t *testing.T, agent, turn string) {
	t.Helper()
	ctx := context.Background()
	for _, typ := range []sessionlog.Type{sessionlog.TurnStarted, sessionlog.TurnInterrupted} {
		if _, err := f.events.Append(ctx, sessionlog.Event{SessionID: f.session(agent), TurnID: turn, Type: typ, Payload: json.RawMessage(`{}`)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.rooms.CloseResult(ctx, f.roomID, agent, room.ResultInterrupted, "the agent's turn was stopped", ""); err != nil {
		t.Fatal(err)
	}
}

func TestStopSessionStopsARunningTurnAndClosesItsResult(t *testing.T) {
	f := newDeliveryFixture(t)
	f.model.blockFirst, f.model.started, f.model.release = true, make(chan struct{}), make(chan struct{})
	t.Cleanup(f.model.unblock)
	f.declareFor(t, "coder", "call-1")
	done := f.attempt(t, f.command(t, "coder", f.session("coder"), "t1"), 1, 3)
	select {
	case <-f.model.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the turn never reached the provider")
	}
	// A second turn waits behind it.
	queuedTurn := f.queueTurn(t, "coder", "next job")

	stopped, err := f.deps.StopSession(context.Background(), f.session("coder"))
	if err != nil || !stopped {
		t.Fatalf("StopSession = %v, %v", stopped, err)
	}
	f.model.unblock()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the stopped turn never ended")
	}
	if row := f.resultOf(t, "coder"); row.Status != room.ResultInterrupted {
		t.Fatalf("row = %+v, want interrupted", row)
	}
	if items, _ := f.events.QueuedTurnCommands(context.Background(), f.session("coder")); len(items) != 0 {
		t.Fatalf("the queue was not cleared: %d left (turn %s)", len(items), queuedTurn)
	}
	// Nothing runs now: the call is a no-op that says so.
	if again, err := f.deps.StopSession(context.Background(), f.session("coder")); err != nil || again {
		t.Fatalf("second StopSession = %v, %v", again, err)
	}
}

func TestStopSessionCancelsAQueuedTurnAndRecordsItAsInterrupted(t *testing.T) {
	f := newDeliveryFixture(t)
	f.declareFor(t, "coder", "call-1")
	f.queueTurn(t, "coder", "first job")
	stopped, err := f.deps.StopSession(context.Background(), f.session("coder"))
	if err != nil || !stopped {
		t.Fatalf("StopSession = %v, %v", stopped, err)
	}
	if row := f.resultOf(t, "coder"); row.Status != room.ResultInterrupted {
		t.Fatalf("row = %+v, want interrupted", row)
	}
	if items, _ := f.events.QueuedTurnCommands(context.Background(), f.session("coder")); len(items) != 0 {
		t.Fatalf("the queue was not cleared: %d", len(items))
	}
}

func TestStopSessionWithNothingToStopTouchesNothing(t *testing.T) {
	f := newDeliveryFixture(t)
	f.declareFor(t, "coder", "call-1")
	stopped, err := f.deps.StopSession(context.Background(), f.session("coder"))
	if err != nil || stopped {
		t.Fatalf("StopSession = %v, %v", stopped, err)
	}
	if row := f.resultOf(t, "coder"); row.Status != room.ResultPending {
		t.Fatalf("row = %+v, want pending", row)
	}
}

func TestStopSessionStopsATurnWaitingOnAPermissionCard(t *testing.T) {
	f := newDeliveryFixture(t)
	f.declareFor(t, "coder", "call-1")
	session := f.session("coder")
	savePausedWriteSession(t, f.harnessFixture, session, "ap-room", "yazılmamalı")
	seedPendingApprovalEvents(t, f.harnessFixture, session, "turn-parked")
	stopped, err := f.deps.StopSession(context.Background(), session)
	if err != nil || !stopped {
		t.Fatalf("StopSession = %v, %v", stopped, err)
	}
	projection, err := f.events.ReadProjection(context.Background(), session)
	if err != nil || projection.Status != "interrupted" || projection.ActiveTurnID != "" || projection.PendingApprovals != 0 {
		t.Fatalf("projection = %+v (%v)", projection, err)
	}
	if row := f.resultOf(t, "coder"); row.Status != room.ResultInterrupted {
		t.Fatalf("row = %+v, want interrupted", row)
	}
}

// The HTTP endpoint answers exactly what it did; a queued invite turn that is
// cancelled through it now closes its result as interrupted too.
func TestInterruptEndpointOnAQueuedInviteTurnClosesItsResult(t *testing.T) {
	f := newDeliveryFixture(t)
	f.declareFor(t, "coder", "call-1")
	turn := f.queueTurn(t, "coder", "first job")
	w := f.do(t, http.MethodPost, "/v1/harness/turns/"+turn+"/interrupt?cancel_queued=1", "")
	if w.Code != http.StatusAccepted {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	if want := `{"cancelled_queued":1,"status":"interrupt_requested","turn_id":"` + turn + `"}` + "\n"; w.Body.String() != want {
		t.Fatalf("body = %q, want %q", w.Body.String(), want)
	}
	if row := f.resultOf(t, "coder"); row.Status != room.ResultInterrupted {
		t.Fatalf("row = %+v, want interrupted", row)
	}
}

func TestResultReminderKeyKeepsEachAttemptApart(t *testing.T) {
	row := room.Result{RoomID: "rm-1", AgentID: "a", CreatedAt: time.Unix(100, 5)}
	first := resultReminderKey(row)
	if first != "result-reminder:rm-1:a:100000000005" {
		t.Fatalf("an unresumed invite's key changed: %s", first)
	}
	row.Attempt = 1
	second := resultReminderKey(row)
	row.Attempt = 2
	if second == first || resultReminderKey(row) == second {
		t.Fatalf("keys of different attempts are equal: %s %s %s", first, second, resultReminderKey(row))
	}
}

// After a stop and a restart's scan the agent is still resumable, and the
// resumed turn is queued in its own session.
func TestAnInterruptedAgentCanBeResumedAfterARestart(t *testing.T) {
	f := newDeliveryFixture(t)
	f.declareFor(t, "coder", "call-1")
	f.markInterrupted(t, "coder", "t1")
	// What the gateway does when it starts.
	f.deps.ReconcileOwedResults(context.Background())
	if row := f.resultOf(t, "coder"); row.Status != room.ResultInterrupted {
		t.Fatalf("the restart scan touched a stopped result: %+v", row)
	}
	list, _, _, resume := f.lifecycleTools()
	listed := lifecycleCall(t, list, map[string]any{"room_id": f.roomID})
	if !strings.Contains(listed.Output, `"agent_id":"coder","status":"interrupted","result_status":"interrupted"`) {
		t.Fatalf("ListAgents = %s", listed.Output)
	}
	res := lifecycleCall(t, resume, map[string]any{"room_id": f.roomID, "agent_id": "coder"})
	if res.IsError {
		t.Fatal(res.Output)
	}
	prompts := queuedPrompts(t, f.harnessFixture, f.session("coder"))
	if len(prompts) != 1 || !strings.Contains(prompts[0], tools.ResumeDefaultMessage) {
		t.Fatalf("queued = %q", prompts)
	}
	if row := f.resultOf(t, "coder"); row.Status != room.ResultPending || row.Attempt != 1 || row.InviteRef != "call-1" {
		t.Fatalf("row = %+v", row)
	}
	// Queued now: a second resume is refused.
	if again := lifecycleCall(t, resume, map[string]any{"room_id": f.roomID, "agent_id": "coder"}); !again.IsError || !strings.Contains(again.Output, "already running") {
		t.Fatalf("a second resume = %+v", again)
	}
}

// A bridge participant is resumed in the same CLI session: the turn goes through
// the same dispatcher, with the brand's account picked the way an invite does.
func TestResumingABrandParticipantQueuesATurnOnItsCLIAccount(t *testing.T) {
	f := newDeliveryFixture(t)
	f.declareFor(t, "brand:claude", "call-1")
	f.markInterrupted(t, "brand:claude", "t1")
	_, _, _, resume := f.lifecycleTools()
	res := lifecycleCall(t, resume, map[string]any{"room_id": f.roomID, "agent_id": "brand:claude", "message": "Carry on."})
	if res.IsError {
		t.Fatal(res.Output)
	}
	items, err := f.events.QueuedTurnCommands(context.Background(), f.session("brand:claude"))
	if err != nil || len(items) != 1 {
		t.Fatalf("queued = %d (%v)", len(items), err)
	}
	var body harnessStreamRequest
	if err := json.Unmarshal(items[0].Command.Payload, &body); err != nil {
		t.Fatal(err)
	}
	if body.AccountID != "claude-1" || body.AgentID != "brand:claude" || !strings.Contains(body.Prompt, "Carry on.") {
		t.Fatalf("queued turn = %+v", body)
	}
}

// CloseAgent over the real gateway: result closed, agent out, nothing queued.
func TestCloseAgentThroughTheGateway(t *testing.T) {
	f := newDeliveryFixture(t)
	f.declareFor(t, "coder", "call-1")
	f.queueTurn(t, "coder", "first job")
	_, _, closeAgent, resume := f.lifecycleTools()
	res := lifecycleCall(t, closeAgent, map[string]any{"room_id": f.roomID, "agent_id": "coder"})
	if res.IsError || res.Output != `{"closed":true,"interrupted":true}` {
		t.Fatalf("res = %+v", res)
	}
	if row := f.resultOf(t, "coder"); row.Status != room.ResultClosed {
		t.Fatalf("row = %+v, want closed", row)
	}
	if items, _ := f.events.QueuedTurnCommands(context.Background(), f.session("coder")); len(items) != 0 {
		t.Fatalf("queue = %d", len(items))
	}
	if again := lifecycleCall(t, resume, map[string]any{"room_id": f.roomID, "agent_id": "coder"}); !again.IsError || !strings.Contains(again.Output, "closed") {
		t.Fatalf("resume after close = %+v", again)
	}
}

// --- end to end: stop, resume, ReturnResult, WaitAgent (native) ---

func TestAStoppedSubagentIsResumedAndReturnsItsResult(t *testing.T) {
	childStarted := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	child := &scriptedOllama{respond: func(idx int, req fakeOllamaRequest) string {
		if idx == 0 {
			once.Do(func() { close(childStarted) })
			<-release
			return finalTurn("never seen")
		}
		if role, _ := lastMessage(req); role == "tool" {
			return finalTurn("bitti")
		}
		return toolTurn("ReturnResult", `{"summary":"devam etti","n":3}`)
	}}
	var roomID string
	parent := &scriptedOllama{}
	parent.respond = func(idx int, req fakeOllamaRequest) string {
		_, content := lastMessage(req)
		if roomID == "" {
			roomID = roomIDPattern.FindString(content)
		}
		args := map[string]any{"room_id": roomID, "agent_id": "coder"}
		switch idx {
		case 0:
			return toolTurn("InviteAgent", mustJSONText(t, invite("coder", "özetle")))
		case 1:
			select {
			case <-childStarted:
			case <-time.After(15 * time.Second):
			}
			return toolTurn("InterruptAgent", mustJSONText(t, args))
		case 2:
			args["message"] = "Pick it up again."
			return toolTurn("ResumeAgent", mustJSONText(t, args))
		case 3:
			args["timeout_s"] = 30
			return toolTurn("WaitAgent", mustJSONText(t, args))
		}
		return finalTurn("tamam")
	}
	f, _ := startResultFixture(t, parent, child)
	t.Cleanup(func() { close(release) })
	startParentTurn(t, f)
	parent.waitCalls(t, 5)

	_, interruptAnswer := lastMessage(parent.request(2))
	if interruptAnswer != `{"interrupted":true,"status":"interrupted"}` {
		t.Fatalf("InterruptAgent answered %q", interruptAnswer)
	}
	if _, resumeAnswer := lastMessage(parent.request(3)); !strings.Contains(resumeAnswer, "resumed") {
		t.Fatalf("ResumeAgent answered %q", resumeAnswer)
	}
	entry := firstResult(t, waitAnswer(t, parent, 4))
	result, _ := entry["result"].(map[string]any)
	if entry["status"] != "ok" || result["summary"] != "devam etti" {
		t.Fatalf("entry = %v", entry)
	}
	// The stopped turn left nothing in the saved conversation, so the resume
	// message itself carries the task again.
	var sawTask, sawResume bool
	for _, m := range child.request(1).Messages {
		sawTask = sawTask || strings.Contains(m.Content, "özetle")
		sawResume = sawResume || strings.Contains(m.Content, "Pick it up again.")
	}
	if !sawTask || !sawResume {
		t.Fatalf("the resumed turn's conversation = %+v", child.request(1).Messages)
	}
	row, _, _ := f.deps.Engine.Room.ResultFor(context.Background(), mustRoomID(t, f), "coder")
	if row.Attempt != 1 || row.Status != room.ResultOK {
		t.Fatalf("row = %+v", row)
	}
	// The inviter has the four lifecycle tools, the sub-agent none of them.
	for _, name := range []string{"ListAgents", "InterruptAgent", "CloseAgent", "ResumeAgent"} {
		if !hasTool(parent.request(0), name) {
			t.Errorf("the parent lacks %s", name)
		}
		if hasTool(child.request(0), name) {
			t.Errorf("the sub-agent has %s", name)
		}
	}
}

// A CLI (bridge) sub-agent end to end: its turn is stopped, resumed, and the
// continuing turn returns the result over the MCP bridge; WaitAgent says ok.
func TestAStoppedBridgeSubagentIsResumedAndReturnsItsResultOverMCP(t *testing.T) {
	f := newDeliveryFixture(t)
	agent := "brand:claude"
	f.declareFor(t, agent, "call-1")
	waiting := make(chan struct{})
	f.cli.queue(goalBridgeTurn{end: "hang", waiting: waiting})
	first := f.attempt(t, f.command(t, agent, f.session(agent), "t1"), 1, 3)
	select {
	case <-waiting:
	case <-time.After(10 * time.Second):
		t.Fatal("the CLI turn never started")
	}
	_, interrupt, _, resume := f.lifecycleTools()
	if res := lifecycleCall(t, interrupt, map[string]any{"room_id": f.roomID, "agent_id": agent}); res.IsError || !strings.Contains(res.Output, `"interrupted":true`) {
		t.Fatalf("InterruptAgent = %+v", res)
	}
	select {
	case <-first:
	case <-time.After(10 * time.Second):
		t.Fatal("the stopped CLI turn never ended")
	}
	if row := f.resultOf(t, agent); row.Status != room.ResultInterrupted {
		t.Fatalf("row = %+v, want interrupted", row)
	}

	// The continuing turn: the CLI calls ReturnResult through the MCP bridge.
	f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{{tools.ToolReturnResult, `{"summary":"devam etti","n":3}`}}})
	if res := lifecycleCall(t, resume, map[string]any{"room_id": f.roomID, "agent_id": agent, "message": "Pick it up again."}); res.IsError {
		t.Fatalf("ResumeAgent = %+v", res)
	}
	items, err := f.events.QueuedTurnCommands(context.Background(), f.session(agent))
	if err != nil || len(items) != 1 {
		t.Fatalf("queued = %d (%v)", len(items), err)
	}
	if err := <-f.attempt(t, items[0].Command, 1, 3); err != nil {
		t.Fatalf("the resumed CLI turn: %v", err)
	}
	row := f.resultOf(t, agent)
	if row.Status != room.ResultOK || row.Attempt != 1 {
		t.Fatalf("row = %+v, want ok on attempt 1", row)
	}
	wait := tools.NewWaitAgent(f.rooms, nil, "pilot", f.chat)
	out := lifecycleCall(t, wait, map[string]any{"room_id": f.roomID, "agent_id": agent, "timeout_s": 0})
	if out.IsError || !strings.Contains(out.Output, `"status":"ok"`) || !strings.Contains(out.Output, "devam etti") {
		t.Fatalf("WaitAgent = %+v", out)
	}
}

// --- bridge (CLI sessions over MCP) ---

func TestBridgeSessionsGetTheLifecycleTools(t *testing.T) {
	f := newRoomHarnessFixture(t, "http://unused.test", "http://unused.test")
	eng := f.deps.Engine
	ctx := context.Background()
	names := []string{"ListAgents", "InterruptAgent", "CloseAgent", "ResumeAgent"}
	serverFor := func(req engine.Request) (names []string, call func(string, any) (string, bool)) {
		bridge, err := eng.BuildBridge(req)
		if err != nil {
			t.Fatal(err)
		}
		srv, err := mcpserver.New(bridge.Registry)
		if err != nil {
			t.Fatal(err)
		}
		list, _ := mcpToolNames(t, srv)
		return list, func(name string, args any) (string, bool) { return mcpToolText(t, srv, name, args) }
	}
	parentNames, parent := serverFor(engine.Request{SessionID: "chat-lifecycle", AgentID: "pilot", WorkDir: f.workDir, MainChat: true})
	for _, n := range names {
		if !slices.Contains(parentNames, n) {
			t.Fatalf("the CLI parent lacks %s: %v", n, parentNames)
		}
	}
	if text, isError := parent("InviteAgent", map[string]any{"agent_id": "coder", "task": "özetle", "result_schema": json.RawMessage(e2eSchema)}); isError {
		t.Fatalf("invite = %q", text)
	}
	roomID := mustRoomIDFor(t, f, "chat-lifecycle")

	text, isError := parent("ListAgents", map[string]any{})
	if isError || !strings.Contains(text, `"agent_id":"coder","status":"queued","result_status":"pending"`) {
		t.Fatalf("ListAgents over MCP = %q (error %v)", text, isError)
	}
	// Nothing runs in this fixture (no worker): the queued invite turn is stopped.
	text, isError = parent("InterruptAgent", map[string]any{"room_id": roomID, "agent_id": "coder"})
	if isError || !strings.Contains(text, `"interrupted":true`) {
		t.Fatalf("InterruptAgent over MCP = %q (error %v)", text, isError)
	}
	row, _, _ := eng.Room.ResultFor(ctx, roomID, "coder")
	if row.Status != room.ResultInterrupted {
		t.Fatalf("row = %+v", row)
	}
	// The sub-agent session gets none of them, and a direct call is refused.
	childNames, _ := serverFor(engine.Request{SessionID: room.SessionIDFor(roomID, "coder"), AgentID: "coder", WorkDir: f.workDir})
	for _, n := range names {
		if slices.Contains(childNames, n) {
			t.Fatalf("the CLI sub-agent has %s: %v", n, childNames)
		}
	}
}

// ListAgents is also a Claude Code built-in. On the bridge the built-in stays
// denied by its bare name and Amadeus's tool is allowed by its prefixed one.
func TestBridgeKeepsClaudeListAgentsDeniedAndAllowsOurs(t *testing.T) {
	f := newRoomHarnessFixture(t, "http://unused.test", "http://unused.test")
	args, _, stop, err := startHarnessBridge(context.Background(), f.deps.Engine, engine.Request{SessionID: "chat-listagents", AgentID: "pilot", WorkDir: f.workDir, MainChat: true}, "claude")
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	denied, allowed := slices.Index(args, "--disallowedTools"), slices.Index(args, "--allowedTools")
	if denied < 0 || allowed < denied {
		t.Fatalf("argv = %v", args)
	}
	if !slices.Contains(args[denied+1:allowed], "ListAgents") {
		t.Fatal("the built-in ListAgents is no longer denied")
	}
	if got := args[allowed+1:]; !slices.Contains(got, "mcp__amadeus__ListAgents") || slices.Contains(got, "ListAgents") {
		t.Fatalf("allow-list = %v", got)
	}
	if slices.Contains(args[allowed+1:], "mcp__amadeus__ResumeAgent") == false {
		t.Fatal("ResumeAgent is not allowed for the parent")
	}
}
