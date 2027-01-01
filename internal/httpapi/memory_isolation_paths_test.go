package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/harness"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/memory"
	"amadeus/internal/harness/pending"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
	"amadeus/internal/skills"
)

// H4.1c, kabul 3: every gateway path that builds a session reaches the
// engine with the agent's id alone, and the engine reads memory.isolated
// from the agent record. Each test turns isolation on in the record (never
// in the request) and checks what the model or the CLI is handed.

const (
	pathSharedSecret = "ORTAK-YOL-SIRRI"
	pathUserSecret   = "KULLANICI-YOL-SIRRI"
)

// isolatedMemory gives deps a memory store whose shared layer holds the
// secrets and whose agent layer for id holds "<id>-YOL-NOTU", and marks the
// agent isolated in the table.
func isolatedMemory(t *testing.T, deps *engine.Deps, id string) *memory.Store {
	t.Helper()
	mem, err := memory.Open(filepath.Join(t.TempDir(), "mem"))
	if err != nil {
		t.Fatal(err)
	}
	if err := mem.Write(memory.FileMemory, pathSharedSecret); err != nil {
		t.Fatal(err)
	}
	if err := mem.Write(memory.FileUser, pathUserSecret); err != nil {
		t.Fatal(err)
	}
	sc, _ := memory.AgentScope(id)
	if err := mem.WriteScope(sc, memory.FileMemory, id+"-YOL-NOTU"); err != nil {
		t.Fatal(err)
	}
	deps.Memory = mem
	a, ok := deps.Agents.Resolve(id)
	if !ok {
		t.Fatalf("%s not in the table", id)
	}
	a.Memory.Isolated = true
	if err := deps.Agents.Update(id, a); err != nil {
		t.Fatal(err)
	}
	return mem
}

func assertNoSharedText(t *testing.T, where string, texts []string, agentNote string) {
	t.Helper()
	sawNote := false
	for i, s := range texts {
		if strings.Contains(s, pathSharedSecret) || strings.Contains(s, pathUserSecret) {
			t.Fatalf("%s: message %d has the shared layer:\n%s", where, i, s)
		}
		sawNote = sawNote || strings.Contains(s, agentNote)
	}
	if !sawNote {
		t.Fatalf("%s: the agent layer (%q) is missing: %q", where, agentNote, texts)
	}
}

func ollamaTexts(r fakeOllamaRequest) []string {
	out := make([]string, len(r.Messages))
	for i, m := range r.Messages {
		out[i] = m.Content
	}
	return out
}

// /v1/harness/stream.
func TestIsolationReachesTheHarnessStream(t *testing.T) {
	fake := &fakeOllama{}
	f := newHarnessFixture(t, fake.start(t))
	isolatedMemory(t, f.deps.Engine, "hera")

	w := f.do(t, http.MethodPost, "/v1/harness/stream",
		`{"prompt":"selam","session_id":"iso-stream","agent_id":"hera","workdir":"`+f.workDir+`"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	if fake.count() == 0 {
		t.Fatal("provider never called")
	}
	assertNoSharedText(t, "/v1/harness/stream", ollamaTexts(fake.request(0)), "hera-YOL-NOTU")
}

// The parked session resumed after an approval (resumeFromDisk) rebuilds its
// session from the pending record's agent id.
func TestIsolationReachesAResumedParkedSession(t *testing.T) {
	fake := &fakeOllama{turns: []string{finalTurn("devam ettim")}}
	f := newHarnessFixture(t, fake.start(t))
	isolatedMemory(t, f.deps.Engine, "hera")

	call := tools.Call{ID: "c1", Name: "Write", Input: json.RawMessage(`{"path":"a.txt","content":"x"}`)}
	messages, err := harness.MarshalMessages([]harness.Message{
		{Role: harness.RoleUser, Content: "a.txt yaz"},
		{Role: harness.RoleAssistant, ToolCalls: []harness.ToolCall{{ID: "c1", Name: "Write", Input: call.Input}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := approval.Classify(call)
	req.ID, req.SessionID = "ap-iso", "iso-park"
	if _, err := f.events.Dispatch(context.Background(), sessionlog.Command{
		ID: "cmd-iso", SessionID: "iso-park", Type: "turn.start", ActorKind: sessionlog.ActorClient,
	}, []sessionlog.Event{
		{SessionID: "iso-park", Type: sessionlog.SessionCreated},
		{SessionID: "iso-park", TurnID: "turn-iso", Type: sessionlog.TurnStarted},
		{SessionID: "iso-park", TurnID: "turn-iso", Type: sessionlog.UserMessage},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.events.Append(context.Background(), sessionlog.Event{
		SessionID: "iso-park", TurnID: "turn-iso", ItemID: "tool-iso", Type: sessionlog.ToolCalled,
		Payload: mustJSON(router.StreamEvent{Type: "tool_use", Tool: call.Name, Input: call.Input, CallID: call.ID}),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.events.Append(context.Background(), sessionlog.Event{
		SessionID: "iso-park", TurnID: "turn-iso", ItemID: "ap-iso", Type: sessionlog.ApprovalAsked,
		Payload: mustJSON(approvalEvent(req)),
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.pending.Save(pending.Session{
		SessionID: "iso-park", ApprovalID: "ap-iso", AgentID: "hera", AccountID: "ollama-1",
		Brand: "ollama", Model: "qwen3:8b", WorkDir: f.workDir,
		Messages: messages, PendingCall: call, Request: req,
	}); err != nil {
		t.Fatal(err)
	}

	w := f.do(t, http.MethodPost, "/v1/harness/approvals/ap-iso", `{"decision":"once"}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	deadline := time.Now().Add(5 * time.Second)
	for fake.count() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("resumed run never reached the provider")
		}
		time.Sleep(5 * time.Millisecond)
	}
	assertNoSharedText(t, "resume", ollamaTexts(fake.request(0)), "hera-YOL-NOTU")
	waitForHarnessStatus(t, f, "iso-park", "completed")
}

// A queued native turn (room participant / sub-agent shape) run by the
// worker.
func TestIsolationReachesAQueuedNativeTurn(t *testing.T) {
	fake := &fakeOllama{}
	f := newHarnessFixture(t, fake.start(t))
	isolatedMemory(t, f.deps.Engine, "hera")

	body, err := json.Marshal(harnessStreamRequest{
		AgentID: "hera", SessionID: "iso-queued", CommandID: "cmd-iso-q", TurnID: "turn-iso-q",
		Prompt: "selam", WorkDir: f.workDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if queued := f.do(t, http.MethodPost, "/v1/harness/turns", string(body)); queued.Code != http.StatusAccepted {
		t.Fatalf("queue status = %d: %s", queued.Code, queued.Body.String())
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.deps.RunWorker(ctx, "iso-worker") }()
	waitForHarnessStatus(t, f, "iso-queued", "completed")
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	assertNoSharedText(t, "queued native turn", ollamaTexts(fake.request(0)), "hera-YOL-NOTU")
}

// The gateway's native main chat.
func TestIsolationReachesTheNativeMainChat(t *testing.T) {
	f := newNativeChatFixture(t)
	isolatedMemory(t, f.deps.Engine, "kirke")
	f.llm.queue(sseText("tamam"))

	s := f.start(t, nil)
	s.expect(t, "session", "text", "done")
	s.rest(t)
	req := f.llm.request(t, 0)
	texts := make([]string, len(req.Messages))
	for i, m := range req.Messages {
		texts[i] = m.text()
	}
	assertNoSharedText(t, "native main chat", texts, "kirke-YOL-NOTU")
}

// startHarnessBridge is the one bridge set-up the desktop Claude/Codex chat
// (startHarnessBridgeWithPlan) and the queued CLI/bridge turn share. The CLI
// lists the tools over the loopback MCP server it is handed.
func TestIsolationReachesTheBridgeTools(t *testing.T) {
	agentTable := agents.New()
	for _, a := range []agents.Agent{
		{ID: "gizli", Name: "Gizli", Brand: "claude", Memory: agents.Memory{Isolated: true}},
		{ID: "salt", Name: "Salt", Brand: "claude", Memory: agents.Memory{WritePolicy: agents.MemoryWritePolicyNone}},
	} {
		if err := agentTable.Add(a); err != nil {
			t.Fatal(err)
		}
	}
	deps := &engine.Deps{Agents: agentTable, Skills: skills.New()}
	mem, err := memory.Open(filepath.Join(t.TempDir(), "mem"))
	if err != nil {
		t.Fatal(err)
	}
	if err := mem.Write(memory.FileMemory, pathSharedSecret); err != nil {
		t.Fatal(err)
	}
	deps.Memory = mem

	memorySchema := func(agentID string) (props map[string]struct {
		Enum []string `json:"enum"`
	}, url string) {
		args, _, cleanup, err := startHarnessBridge(context.Background(), deps,
			engine.Request{SessionID: "s-" + agentID, AgentID: agentID, WorkDir: t.TempDir()}, "claude")
		if err != nil {
			t.Fatalf("startHarnessBridge: %v", err)
		}
		t.Cleanup(cleanup)
		url, err = harnessMCPURL(args)
		if err != nil {
			t.Fatal(err)
		}
		tool := toolNamed(mcpToolList(t, url), "Memory")
		if tool == nil {
			t.Fatalf("%s: no Memory tool", agentID)
		}
		raw, _ := json.Marshal(tool["inputSchema"])
		var schema struct {
			Properties map[string]struct {
				Enum []string `json:"enum"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatal(err)
		}
		return schema.Properties, url
	}

	props, url := memorySchema("gizli")
	if got := props["scope"].Enum; !reflect.DeepEqual(got, []string{"agent"}) {
		t.Fatalf("isolated bridge scope enum = %v, want [agent]", got)
	}
	// A CLI session opened before isolation still has the old schema; its
	// call naming shared is refused and shows nothing of the layer.
	raw, err := mcpPost(context.Background(), url,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"Memory","arguments":{"action":"read","scope":"shared"}}}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(raw, `"isError":true`) || strings.Contains(raw, pathSharedSecret) {
		t.Fatalf("read scope shared over the bridge: %s", raw)
	}

	props, url = memorySchema("salt")
	if got := props["action"].Enum; !reflect.DeepEqual(got, []string{"read", "search"}) {
		t.Fatalf("write_policy none bridge action enum = %v, want [read search]", got)
	}
	// The bridge gate has no asker here: had it asked, the call would come
	// back as an approval refusal, not the tool's own.
	raw, err = mcpPost(context.Background(), url,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"Memory","arguments":{"action":"add","scope":"shared","content":"yeni"}}}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(raw, `"isError":true`) || !strings.Contains(raw, "write_policy") {
		t.Fatalf("write over the bridge with write_policy none: %s", raw)
	}
	if got, _ := mem.Read(memory.FileMemory); got != pathSharedSecret {
		t.Fatalf("shared MEMORY = %q", got)
	}
}

// /v1/mcp: the shared layer alone, and nothing at all for an agent it claims
// to be that is isolated.
func TestIsolationReachesTheRawMCPEndpoint(t *testing.T) {
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))
	isolatedMemory(t, f.deps.Engine, "hera")
	query := "session=s1&workdir=" + f.workDir + "&agent_id=hera"
	list := f.do(t, http.MethodPost, "/v1/mcp?"+query, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if list.Code != http.StatusOK {
		t.Fatalf("tools/list = %d: %s", list.Code, list.Body.String())
	}
	if strings.Contains(list.Body.String(), `"name":"Memory"`) {
		t.Fatalf("isolated agent got a Memory tool over /v1/mcp: %s", list.Body.String())
	}
}
