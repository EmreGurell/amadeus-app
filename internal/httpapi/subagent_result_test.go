package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
	"amadeus/internal/mcpserver"
)

// scriptedOllama answers by what it is asked (the call number and the request),
// not by a fixed list: a test that needs a room id the gateway only just made
// cannot be written as a list of canned turns.
type scriptedOllama struct {
	respond func(idx int, req fakeOllamaRequest) string
	mu      sync.Mutex
	calls   int
	reqs    []fakeOllamaRequest
}

func (s *scriptedOllama) start(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/chat" {
			http.NotFound(w, r)
			return
		}
		var req fakeOllamaRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		idx := s.calls
		s.calls++
		s.reqs = append(s.reqs, req)
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/x-ndjson")
		fmt.Fprint(w, s.respond(idx, req))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func (s *scriptedOllama) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

func (s *scriptedOllama) request(i int) fakeOllamaRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reqs[i]
}

func (s *scriptedOllama) waitCalls(t *testing.T, n int) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for s.count() < n {
		if time.Now().After(deadline) {
			t.Fatalf("only %d provider calls, wanted %d", s.count(), n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

var roomIDPattern = regexp.MustCompile(`rm-[0-9a-f]+`)

func lastMessage(req fakeOllamaRequest) (role, content string) {
	if len(req.Messages) == 0 {
		return "", ""
	}
	m := req.Messages[len(req.Messages)-1]
	return m.Role, m.Content
}

func toolNames(req fakeOllamaRequest) []string {
	names := make([]string, 0, len(req.Tools))
	for _, tool := range req.Tools {
		names = append(names, tool.Function.Name)
	}
	return names
}

func hasTool(req fakeOllamaRequest, name string) bool {
	for _, n := range toolNames(req) {
		if n == name {
			return true
		}
	}
	return false
}

func mustJSONText(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const e2eSchema = `{"type":"object","required":["summary"],"properties":{"summary":{"type":"string"},"n":{"type":"integer"}},"additionalProperties":false}`

// parentScript is the inviting agent: InviteAgent for each of invites, then a
// WaitAgent with waitArgs, then a closing reply. The WaitAgent answer is the
// request of the last call.
func parentScript(t *testing.T, invites []map[string]any, waitArgs map[string]any) func(int, fakeOllamaRequest) string {
	return func(idx int, req fakeOllamaRequest) string {
		switch {
		case idx < len(invites):
			return toolTurn("InviteAgent", mustJSONText(t, invites[idx]))
		case idx == len(invites):
			_, content := lastMessage(req)
			args := map[string]any{"room_id": roomIDPattern.FindString(content)}
			for k, v := range waitArgs {
				args[k] = v
			}
			return toolTurn("WaitAgent", mustJSONText(t, args))
		}
		return finalTurn("tamam")
	}
}

// childScript is the invited agent: the i-th call that is not an answer to a
// tool result calls ReturnResult with results[i]; an answer to a tool result
// ends the turn.
func childScript(t *testing.T, results ...string) func(int, fakeOllamaRequest) string {
	var mu sync.Mutex
	next := 0
	return func(idx int, req fakeOllamaRequest) string {
		if role, _ := lastMessage(req); role == "tool" {
			return finalTurn("bitti")
		}
		mu.Lock()
		defer mu.Unlock()
		if next >= len(results) {
			return finalTurn("elimdeki son durum bu")
		}
		args := results[next]
		next++
		return toolTurn("ReturnResult", args)
	}
}

func startResultFixture(t *testing.T, parent, child *scriptedOllama) (*harnessFixture, context.CancelFunc) {
	t.Helper()
	f := newRoomHarnessFixture(t, parent.start(t), child.start(t))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = f.deps.RunWorker(ctx, "result-worker") }()
	// The worker may still be finishing a turn the test no longer looks at; the
	// room store (closed by the fixture's own cleanup, which runs after this one)
	// must outlive it.
	t.Cleanup(func() { cancel(); <-done })
	return f, cancel
}

func startParentTurn(t *testing.T, f *harnessFixture) {
	t.Helper()
	body := `{"prompt":"işi yaptır","session_id":"s-pilot","command_id":"cmd-start","turn_id":"turn-start","agent_id":"pilot","workdir":"` + f.workDir + `"}`
	if w := f.do(t, http.MethodPost, "/v1/harness/turns", body); w.Code != http.StatusAccepted {
		t.Fatalf("queue the parent's turn: %d: %s", w.Code, w.Body.String())
	}
}

// waitAnswer is what WaitAgent told the parent: the content of the tool message
// the parent's last provider call carried.
func waitAnswer(t *testing.T, parent *scriptedOllama, call int) map[string]any {
	t.Helper()
	req := parent.request(call)
	role, content := lastMessage(req)
	if role != "tool" {
		t.Fatalf("call %d ends with a %q message, want the tool result", call, role)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(content), &out); err != nil {
		t.Fatalf("WaitAgent answer is not JSON: %v\n%s", err, content)
	}
	return out
}

func firstResult(t *testing.T, answer map[string]any) map[string]any {
	t.Helper()
	list, _ := answer["results"].([]any)
	if len(list) == 0 {
		t.Fatalf("no results in %v", answer)
	}
	entry, _ := list[0].(map[string]any)
	return entry
}

func invite(agent, task string) map[string]any {
	return map[string]any{"agent_id": agent, "task": task, "result_schema": json.RawMessage(e2eSchema)}
}

func TestSubagentResultReachesTheParentAsAnObject(t *testing.T) {
	parent := &scriptedOllama{}
	child := &scriptedOllama{respond: childScript(t, `{"summary":"hazır","n":2}`)}
	parent.respond = parentScript(t, []map[string]any{invite("coder", "özetle")}, map[string]any{"timeout_s": 30})
	f, _ := startResultFixture(t, parent, child)
	startParentTurn(t, f)
	parent.waitCalls(t, 3)

	entry := firstResult(t, waitAnswer(t, parent, 2))
	if entry["agent_id"] != "coder" || entry["status"] != "ok" {
		t.Fatalf("entry = %v", entry)
	}
	result, _ := entry["result"].(map[string]any)
	if result["summary"] != "hazır" || result["n"] != float64(2) {
		t.Fatalf("result = %v", entry["result"])
	}
	if answer := waitAnswer(t, parent, 2); answer["timed_out"] != false {
		t.Fatalf("answer = %v", answer)
	}

	// The tool lists: the inviter has both new-side tools, the invited agent
	// has ReturnResult and neither of the two that would let it spawn.
	parentReq := parent.request(0)
	for _, name := range []string{"InviteAgent", "WaitAgent"} {
		if !hasTool(parentReq, name) {
			t.Errorf("the parent lacks %s: %v", name, toolNames(parentReq))
		}
	}
	if hasTool(parentReq, "ReturnResult") {
		t.Errorf("the parent must not have ReturnResult: %v", toolNames(parentReq))
	}
	childReq := child.request(0)
	if !hasTool(childReq, "ReturnResult") || hasTool(childReq, "InviteAgent") || hasTool(childReq, "WaitAgent") || !hasTool(childReq, "SendMessage") {
		t.Errorf("the sub-agent's tools = %v", toolNames(childReq))
	}
	// The result is in the room as its own message type. WaitAgent returned it
	// to the parent, so the chat's polling does not carry it a second time.
	roomID, _, _ := f.deps.Engine.Room.RoomForSession(context.Background(), "s-pilot")
	if again, err := f.deps.Engine.Room.ParticipantMessages(context.Background(), roomID, 0, "pilot", 50); err != nil || len(again) != 0 {
		t.Fatalf("a collected result is delivered again: %+v %v", again, err)
	}
	polled, err := f.deps.Engine.Room.Messages(context.Background(), roomID, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	var announced bool
	for _, m := range polled {
		announced = announced || (m.Type == room.MessageTypeResult && strings.Contains(m.Content, `"summary":"hazır"`))
	}
	if !announced {
		t.Fatalf("the room does not show the result: %+v", polled)
	}
}

func TestSubagentResultCorrectionThenAccepted(t *testing.T) {
	parent := &scriptedOllama{}
	child := &scriptedOllama{respond: childScript(t, `{"summary":7}`, `{"summary":"düzeldi"}`)}
	parent.respond = parentScript(t, []map[string]any{invite("coder", "özetle")}, map[string]any{"timeout_s": 30})
	f, _ := startResultFixture(t, parent, child)
	startParentTurn(t, f)
	parent.waitCalls(t, 3)

	entry := firstResult(t, waitAnswer(t, parent, 2))
	if entry["status"] != "ok" {
		t.Fatalf("entry = %v", entry)
	}
	// The child saw the problem as a tool error before it corrected.
	_, content := lastMessage(child.request(1))
	if !strings.Contains(content, "$.summary: expected string, got integer") {
		t.Fatalf("the child's correction prompt = %q", content)
	}
}

func TestSubagentResultFailsAfterTwoInvalidCalls(t *testing.T) {
	parent := &scriptedOllama{}
	child := &scriptedOllama{respond: childScript(t, `{"summary":7}`, `{"summary":8}`)}
	parent.respond = parentScript(t, []map[string]any{invite("coder", "özetle")}, map[string]any{"timeout_s": 30})
	f, _ := startResultFixture(t, parent, child)
	startParentTurn(t, f)
	parent.waitCalls(t, 3)

	entry := firstResult(t, waitAnswer(t, parent, 2))
	if entry["status"] != "failed" || entry["partial"] != `{"summary":8}` || !strings.Contains(fmt.Sprint(entry["error"]), "$.summary") {
		t.Fatalf("entry = %v", entry)
	}
	if entry["result"] != nil {
		t.Fatalf("a failed result carries no object: %v", entry)
	}
}

func TestSubagentTurnEndingWithoutTheToolIsRemindedOnce(t *testing.T) {
	parent := &scriptedOllama{}
	// First turn: plain text only. The reminder turn: now it calls the tool.
	child := &scriptedOllama{respond: childScript(t)}
	var mu sync.Mutex
	turn := 0
	child.respond = func(idx int, req fakeOllamaRequest) string {
		role, content := lastMessage(req)
		if role == "tool" {
			return finalTurn("bitti")
		}
		mu.Lock()
		defer mu.Unlock()
		turn++
		if turn == 1 {
			return finalTurn("işi yaptım ama aracı unuttum")
		}
		if !strings.Contains(content, "Finish by calling ReturnResult with the result.") {
			t.Errorf("the second turn's prompt = %q, want the reminder", content)
		}
		return toolTurn("ReturnResult", `{"summary":"hatırlatma işe yaradı"}`)
	}
	parent.respond = parentScript(t, []map[string]any{invite("coder", "özetle")}, map[string]any{"timeout_s": 30})
	f, _ := startResultFixture(t, parent, child)
	startParentTurn(t, f)
	parent.waitCalls(t, 3)

	entry := firstResult(t, waitAnswer(t, parent, 2))
	result, _ := entry["result"].(map[string]any)
	if entry["status"] != "ok" || result["summary"] != "hatırlatma işe yaradı" {
		t.Fatalf("entry = %v", entry)
	}
}

func TestSubagentThatNeverReturnsFailsAfterOneReminder(t *testing.T) {
	parent := &scriptedOllama{}
	child := &scriptedOllama{respond: func(int, fakeOllamaRequest) string { return finalTurn("elimdeki son durum bu") }}
	parent.respond = parentScript(t, []map[string]any{invite("coder", "özetle")}, map[string]any{"timeout_s": 30})
	f, _ := startResultFixture(t, parent, child)
	startParentTurn(t, f)
	parent.waitCalls(t, 3)

	entry := firstResult(t, waitAnswer(t, parent, 2))
	if entry["status"] != "failed" || entry["error"] != "no result returned" || entry["partial"] != "elimdeki son durum bu" {
		t.Fatalf("entry = %v", entry)
	}
	// One task turn and exactly one reminder turn: never a third.
	time.Sleep(300 * time.Millisecond)
	if n := child.count(); n != 2 {
		t.Fatalf("the child's provider ran %d times, want 2 (task + one reminder)", n)
	}
	row, found, err := f.deps.Engine.Room.ResultForSession(context.Background(), room.SessionIDFor(mustRoomID(t, f), "coder"))
	if err != nil || !found || row.Reminders != room.ReminderSent {
		t.Fatalf("row = %+v (%v, %v), want one reminder on record", row, found, err)
	}
}

func mustRoomID(t *testing.T, f *harnessFixture) string {
	t.Helper()
	id, found, err := f.deps.Engine.Room.RoomForSession(context.Background(), "s-pilot")
	if err != nil || !found {
		t.Fatalf("no room for the parent: %v %v", found, err)
	}
	return id
}

// One parent waiting on two sub-agents with the default four lanes: the parent
// holds one, the two children take two more, nothing locks up.
func TestWaitingParentAndTwoChildrenDoNotLockTheLanes(t *testing.T) {
	parent := &scriptedOllama{}
	child := &scriptedOllama{respond: func(idx int, req fakeOllamaRequest) string {
		if role, _ := lastMessage(req); role == "tool" {
			return finalTurn("bitti")
		}
		time.Sleep(150 * time.Millisecond) // both children are really running at once
		return toolTurn("ReturnResult", `{"summary":"x"}`)
	}}
	parent.respond = parentScript(t, []map[string]any{invite("coder", "a"), invite("coder2", "b")}, map[string]any{"timeout_s": 30})
	f, _ := startResultFixture(t, parent, child)
	if err := f.deps.Engine.Agents.Add(agents.Agent{ID: "coder2", Name: "Coder2", Brand: "ollama", Engine: agents.EngineNative, AccountID: "ollama-coder"}); err != nil {
		t.Fatal(err)
	}
	startParentTurn(t, f)
	parent.waitCalls(t, 4)

	answer := waitAnswer(t, parent, 3)
	list, _ := answer["results"].([]any)
	if len(list) != 2 || answer["timed_out"] != false {
		t.Fatalf("answer = %v", answer)
	}
	for _, item := range list {
		if entry := item.(map[string]any); entry["status"] != "ok" {
			t.Fatalf("entry = %v", entry)
		}
	}
}

// --- bridge (Claude and Codex CLI sessions reach the tools over MCP) ---

func mcpCall(t *testing.T, srv *mcpserver.Server, id int, method string, params any) map[string]any {
	t.Helper()
	body := mustJSONText(t, map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	raw := srv.Handle(context.Background(), []byte(body))
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%s: response is not JSON: %v\n%s", method, err, raw)
	}
	return out
}

func mcpToolNames(t *testing.T, srv *mcpserver.Server) (names []string, schemas map[string]json.RawMessage) {
	t.Helper()
	raw := srv.Handle(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	var resp struct {
		Result struct {
			Tools []struct {
				Name        string          `json:"name"`
				InputSchema json.RawMessage `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	schemas = map[string]json.RawMessage{}
	for _, tool := range resp.Result.Tools {
		names = append(names, tool.Name)
		schemas[tool.Name] = tool.InputSchema
	}
	return names, schemas
}

func mcpToolText(t *testing.T, srv *mcpserver.Server, name string, args any) (text string, isError bool) {
	t.Helper()
	resp := mcpCall(t, srv, 2, "tools/call", map[string]any{"name": name, "arguments": args})
	result, _ := resp["result"].(map[string]any)
	if result == nil {
		t.Fatalf("tools/call %s: %v", name, resp)
	}
	content, _ := result["content"].([]any)
	if len(content) > 0 {
		text, _ = content[0].(map[string]any)["text"].(string)
	}
	isError, _ = result["isError"].(bool)
	return text, isError
}

func TestBridgeSessionsGetTheResultTools(t *testing.T) {
	f := newRoomHarnessFixture(t, "http://unused.test", "http://unused.test")
	eng := f.deps.Engine
	if err := eng.Agents.Add(agents.Agent{ID: "coder2", Name: "Coder2", Brand: "ollama", Engine: agents.EngineNative, AccountID: "ollama-coder"}); err != nil {
		t.Fatal(err)
	}
	serverFor := func(req engine.Request) *mcpserver.Server {
		bridge, err := eng.BuildBridge(req)
		if err != nil {
			t.Fatal(err)
		}
		srv, err := mcpserver.New(bridge.Registry)
		if err != nil {
			t.Fatal(err)
		}
		return srv
	}
	parentReq := engine.Request{SessionID: "chat-bridge", AgentID: "pilot", WorkDir: f.workDir, MainChat: true}
	parent := serverFor(parentReq)
	names, _ := mcpToolNames(t, parent)
	if !slices.Contains(names, "InviteAgent") || !slices.Contains(names, "WaitAgent") || slices.Contains(names, "ReturnResult") {
		t.Fatalf("the CLI parent's tools = %v", names)
	}

	text, isError := mcpToolText(t, parent, "InviteAgent", map[string]any{"agent_id": "coder", "task": "özetle", "result_schema": json.RawMessage(e2eSchema)})
	if isError || !strings.Contains(text, "WaitAgent") {
		t.Fatalf("InviteAgent over MCP = %q (error %v)", text, isError)
	}
	if text, isError := mcpToolText(t, parent, "InviteAgent", map[string]any{"agent_id": "coder2", "task": "bak"}); isError {
		t.Fatalf("schemaless invite = %q", text)
	}
	roomID := roomIDPattern.FindString(text)
	if roomID == "" {
		roomID = mustRoomIDFor(t, f, "chat-bridge")
	}

	// The invited session owing a result: ReturnResult, no way to spawn.
	childReq := engine.Request{SessionID: room.SessionIDFor(roomID, "coder"), AgentID: "coder", WorkDir: f.workDir}
	child := serverFor(childReq)
	childNames, schemas := mcpToolNames(t, child)
	if !slices.Contains(childNames, "ReturnResult") || slices.Contains(childNames, "InviteAgent") || slices.Contains(childNames, "WaitAgent") {
		t.Fatalf("the CLI sub-agent's tools = %v", childNames)
	}
	var got, want any
	if err := json.Unmarshal(schemas["ReturnResult"], &got); err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal([]byte(e2eSchema), &want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ReturnResult's inputSchema = %s, want the invite's schema", schemas["ReturnResult"])
	}
	// A sub-agent invited WITHOUT a schema has no ReturnResult, and no spawn tools either.
	plainNames, _ := mcpToolNames(t, serverFor(engine.Request{SessionID: room.SessionIDFor(roomID, "coder2"), AgentID: "coder2", WorkDir: f.workDir}))
	if slices.Contains(plainNames, "ReturnResult") || slices.Contains(plainNames, "InviteAgent") || slices.Contains(plainNames, "WaitAgent") {
		t.Fatalf("a sub-agent without a schema = %v", plainNames)
	}

	if text, isError := mcpToolText(t, child, "ReturnResult", map[string]any{"summary": 1}); !isError || !strings.Contains(text, "$.summary") {
		t.Fatalf("invalid ReturnResult over MCP = %q (error %v)", text, isError)
	}
	if text, isError := mcpToolText(t, child, "ReturnResult", map[string]any{"summary": "bridge ok"}); isError || text != "accepted" {
		t.Fatalf("valid ReturnResult over MCP = %q (error %v)", text, isError)
	}
	text, isError = mcpToolText(t, parent, "WaitAgent", map[string]any{"room_id": roomID, "agent_id": "coder", "timeout_s": 5})
	if isError || !strings.Contains(text, `"result":{"summary":"bridge ok"}`) {
		t.Fatalf("WaitAgent over MCP = %q (error %v)", text, isError)
	}
}

func mustRoomIDFor(t *testing.T, f *harnessFixture, session string) string {
	t.Helper()
	id, found, err := f.deps.Engine.Room.RoomForSession(context.Background(), session)
	if err != nil || !found {
		t.Fatalf("no room for %s: %v %v", session, found, err)
	}
	return id
}

// The CLI is started with exactly the tools its session may use: the allow-list
// on its argv follows the same registry.
func TestBridgeAllowListFollowsTheSessionsResultTools(t *testing.T) {
	f := newRoomHarnessFixture(t, "http://unused.test", "http://unused.test")
	ctx := context.Background()
	parentArgs, _, stopParent, err := startHarnessBridge(ctx, f.deps.Engine, engine.Request{SessionID: "chat-argv", AgentID: "pilot", WorkDir: f.workDir, MainChat: true}, "claude")
	if err != nil {
		t.Fatal(err)
	}
	defer stopParent()
	allowed := func(args []string) []string { return args[slices.Index(args, "--allowedTools")+1:] }
	if got := allowed(parentArgs); !slices.Contains(got, "mcp__amadeus__WaitAgent") || slices.Contains(got, "mcp__amadeus__ReturnResult") {
		t.Fatalf("the parent's allow-list = %v", got)
	}

	tool := inviteForTest(t, f, "chat-argv", "pilot")
	res := tool.Execute(ctx, json.RawMessage(mustJSONText(t, map[string]any{"agent_id": "coder", "task": "x", "result_schema": json.RawMessage(e2eSchema)})))
	if res.IsError {
		t.Fatal(res.Output)
	}
	childArgs, _, stopChild, err := startHarnessBridge(ctx, f.deps.Engine, engine.Request{SessionID: room.SessionIDFor(mustRoomIDFor(t, f, "chat-argv"), "coder"), AgentID: "coder", WorkDir: f.workDir}, "claude")
	if err != nil {
		t.Fatal(err)
	}
	defer stopChild()
	got := allowed(childArgs)
	if !slices.Contains(got, "mcp__amadeus__ReturnResult") || slices.Contains(got, "mcp__amadeus__InviteAgent") || slices.Contains(got, "mcp__amadeus__WaitAgent") {
		t.Fatalf("the sub-agent's allow-list = %v", got)
	}
}

func inviteForTest(t *testing.T, f *harnessFixture, session, agent string) tools.Tool {
	t.Helper()
	return tools.NewInviteAgent(f.deps.Engine.Room, f.deps.Engine.RoomDispatcher, f.deps.Engine.Agents, agent, session, f.workDir, 0, 0, nil)
}

// --- reminder recovery (H6.1a review 1) ---

// owedResultFixture is a sub-agent that owes a result, with its first task turn
// already over and nothing queued: where a crash leaves things.
func owedResultFixture(t *testing.T) (*harnessFixture, string, string) {
	t.Helper()
	f := newRoomHarnessFixture(t, "http://unused.test", "http://unused.test")
	tool := inviteForTest(t, f, "s-owner", "pilot")
	res := tool.Execute(context.Background(), json.RawMessage(mustJSONText(t, map[string]any{"agent_id": "coder", "task": "x", "result_schema": json.RawMessage(e2eSchema)})))
	if res.IsError {
		t.Fatal(res.Output)
	}
	roomID := mustRoomIDFor(t, f, "s-owner")
	finishNextCommand(t, f)
	return f, roomID, room.SessionIDFor(roomID, "coder")
}

// finishNextCommand runs the next queued command to its end without a worker.
func finishNextCommand(t *testing.T, f *harnessFixture) sessionlogCommand {
	t.Helper()
	claim, err := f.deps.Events.ClaimNext(context.Background(), "test", time.Now(), time.Minute)
	if err != nil {
		t.Fatalf("no command to finish: %v", err)
	}
	if err := f.deps.Events.Finish(context.Background(), claim, nil); err != nil {
		t.Fatal(err)
	}
	return claim.Item.Command
}

type sessionlogCommand = sessionlog.Command

func queuedPrompts(t *testing.T, f *harnessFixture, session string) []string {
	t.Helper()
	items, err := f.deps.Events.QueuedTurnCommands(context.Background(), session)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, item := range items {
		var body struct {
			Prompt string `json:"prompt"`
		}
		_ = json.Unmarshal(item.Command.Payload, &body)
		out = append(out, body.Prompt)
	}
	return out
}

// The crash between "the counter was spent" and "the reminder was queued" must
// not lose the reminder; settling again queues it, once.
func TestSettleOwedResultRecoversAClaimedButUnsentReminder(t *testing.T) {
	f, roomID, session := owedResultFixture(t)
	ctx := context.Background()
	if ok, err := f.deps.Engine.Room.ClaimReminder(ctx, roomID, "coder"); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	f.deps.settleOwedResult(ctx, session, "")
	prompts := queuedPrompts(t, f, session)
	if len(prompts) != 1 || !strings.Contains(prompts[0], tools.ReturnResultReminder) {
		t.Fatalf("queued = %q, want exactly the reminder", prompts)
	}
	row, _, _ := f.deps.Engine.Room.ResultFor(ctx, roomID, "coder")
	if row.Status != room.ResultPending || row.Reminders != room.ReminderSent {
		t.Fatalf("row = %+v", row)
	}
	// Settling again while the reminder waits changes nothing.
	f.deps.settleOwedResult(ctx, session, "")
	f.deps.settleOwedResult(ctx, session, "")
	if got := queuedPrompts(t, f, session); len(got) != 1 {
		t.Fatalf("a repeated settle queued more: %q", got)
	}
	// The reminder turn ended without the result: now it is failed, not pending.
	finishNextCommand(t, f)
	f.deps.settleOwedResult(ctx, session, "")
	row, _, _ = f.deps.Engine.Room.ResultFor(ctx, roomID, "coder")
	if row.Status != room.ResultFailed || row.Error != noResultReturned {
		t.Fatalf("row after the reminder = %+v", row)
	}
}

// A reminder that was queued and already ran, with the counter still on
// "claimed" (the crash was after the queue write), is not sent a second time.
func TestSettleOwedResultDoesNotResendAReminderThatAlreadyRan(t *testing.T) {
	f, roomID, session := owedResultFixture(t)
	ctx := context.Background()
	// The process dies right after the reminder reached the queue.
	f.deps.afterReminderQueued = func() error { return errors.New("simulated crash") }
	f.deps.settleOwedResult(ctx, session, "")
	f.deps.afterReminderQueued = nil
	if row, _, _ := f.deps.Engine.Room.ResultFor(ctx, roomID, "coder"); row.Reminders != room.ReminderClaimed {
		t.Fatalf("the crash must leave the reminder claimed: %+v", row)
	}
	if len(queuedPrompts(t, f, session)) != 1 {
		t.Fatal("the reminder was not queued")
	}
	finishNextCommand(t, f)
	f.deps.settleOwedResult(ctx, session, "")
	if got := queuedPrompts(t, f, session); len(got) != 0 {
		t.Fatalf("the reminder was sent again: %q", got)
	}
	if row, _, _ := f.deps.Engine.Room.ResultFor(ctx, roomID, "coder"); row.Status != room.ResultFailed {
		t.Fatalf("row = %+v, want failed", row)
	}
}

// A restart settles results whose turn ended while the gateway was down.
func TestReconcileOwedResultsAfterARestart(t *testing.T) {
	f, roomID, session := owedResultFixture(t)
	ctx := context.Background()
	f.deps.ReconcileOwedResults(ctx)
	if got := queuedPrompts(t, f, session); len(got) != 1 || !strings.Contains(got[0], tools.ReturnResultReminder) {
		t.Fatalf("queued after the scan = %q", got)
	}
	f.deps.ReconcileOwedResults(ctx)
	if got := queuedPrompts(t, f, session); len(got) != 1 {
		t.Fatalf("a second scan queued more: %q", got)
	}
	_ = roomID
}

// Only a normally completed turn is settled on replay; a failed one is left to
// say what happened.
func TestSettleOwedResultOnReplayOfACompletedTurn(t *testing.T) {
	f, roomID, session := owedResultFixture(t)
	ctx := context.Background()
	f.deps.settleCompletedReplay(ctx, session, "turn-never-ran")
	if got := queuedPrompts(t, f, session); len(got) != 0 {
		t.Fatalf("a turn without a completion event settled: %q", got)
	}
	if _, err := f.deps.Events.Append(ctx, sessionlog.Event{SessionID: session, TurnID: "turn-done", Type: sessionlog.TurnCompleted, Payload: json.RawMessage(`{}`)}); err != nil {
		t.Fatalf("append: %v", err)
	}
	f.deps.settleCompletedReplay(ctx, session, "turn-done")
	if got := queuedPrompts(t, f, session); len(got) != 1 {
		t.Fatalf("a replay of a completed turn did not settle: %q", got)
	}
	_ = roomID
}
