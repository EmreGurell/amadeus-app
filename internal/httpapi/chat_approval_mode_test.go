package httpapi

import (
	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/sessionworker"
	"amadeus/internal/harness/tools"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestChatApprovalModeRejectsInvalidRequest(t *testing.T) {
	for _, value := range []string{`"invalid"`, `42`, `true`} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/stream", strings.NewReader(`{"approval_mode":`+value+`}`))
		handleChatStream(w, req, nil, chatStreamDeps{})
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "Geçersiz onay modu") {
			t.Fatal("invalid approval mode accepted")
		}
	}
}
func TestChatBridgeRequestCarriesPerTurnApprovalMode(t *testing.T) {
	turn := &chatTurn{body: chatStreamRequest{ApprovalMode: agents.ApprovalModeFullAuto}}
	req := turn.chatBridgeEngineRequest(&chatSession{chatMetadata: chatMetadata{ID: "chat", WorkDir: t.TempDir()}}, "brand:claude", "account", nil, nil, 0)
	if req.ApprovalMode != agents.ApprovalModeFullAuto {
		t.Fatal("mode not carried")
	}
	turn.body.ApprovalMode = agents.ApprovalModeAsk
	next := turn.chatBridgeEngineRequest(&chatSession{chatMetadata: chatMetadata{ID: "chat", WorkDir: t.TempDir()}}, "brand:claude", "account", nil, nil, 0)
	if next.ApprovalMode != agents.ApprovalModeAsk || req.ApprovalMode != agents.ApprovalModeFullAuto {
		t.Fatal("turn mode is mutable")
	}
}
func TestRoomChildDoesNotInheritDirectChatApprovalMode(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	turn := &chatTurn{body: chatStreamRequest{ApprovalMode: agents.ApprovalModeFullAuto}}
	parentReq := turn.chatBridgeEngineRequest(&chatSession{chatMetadata: chatMetadata{ID: "parent", WorkDir: f.workDir}}, "hera", "ollama-1", nil, nil, 0)
	parent, err := f.deps.Engine.BuildBridge(parentReq)
	if err != nil {
		t.Fatal(err)
	}
	call := tools.Call{Name: "Write", Input: json.RawMessage(`{"path":"note"}`)}
	_, asks := parent.Gate.WouldAsk(call)
	if asks {
		t.Fatal("parent did not use full_auto")
	}
	// Queued room turns decode their own harness request; unknown chat fields cannot carry policy.
	var body harnessStreamRequest
	if err := json.Unmarshal([]byte(`{"agent_id":"hera","approval_mode":"full_auto"}`), &body); err != nil {
		t.Fatal(err)
	}
	child, err := f.deps.Engine.BuildBridge(engine.Request{AgentID: body.AgentID, WorkDir: f.workDir})
	if err != nil {
		t.Fatal(err)
	}
	_, asks = child.Gate.WouldAsk(call)
	if !asks {
		t.Fatal("chat mode leaked into room child")
	}
}

func TestExecuteQueuedTurnIgnoresMainChatApprovalMode(t *testing.T) {
	f, _, agentID, accountID := newCLIAcceptanceFixture(t, "claude", agents.EngineBridge)
	parent, err := f.deps.Engine.BuildBridge(engine.Request{AgentID: agentID, WorkDir: f.workDir, ApprovalMode: agents.ApprovalModeFullAuto})
	if err != nil {
		t.Fatal(err)
	}
	_, asks := parent.Gate.WouldAsk(tools.Call{Name: "Write", Input: json.RawMessage(`{"path":"note"}`)})
	if asks {
		t.Fatal("main chat is not full_auto")
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(cliAcceptanceBody(t, f, agentID, accountID, "approve")), &payload); err != nil {
		t.Fatal(err)
	}
	payload["approval_mode"] = "full_auto"
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- f.deps.executeQueuedTurn(ctx, sessionlog.Command{ID: "child", SessionID: "cli-approve", Type: "turn.start", Payload: encoded}, sessionworker.Attempt{Number: 1, Max: 1})
	}()
	var parked approval.PendingRequest
	wait := time.NewTicker(10 * time.Millisecond)
	defer wait.Stop()
	for parked.ID == "" {
		select {
		case err := <-done:
			t.Fatalf("queued turn ended before approval: %v", err)
		case <-ctx.Done():
			t.Fatal("child did not ask")
		case <-wait.C:
			if pending := f.broker.Pending(); len(pending) > 0 {
				parked = pending[0]
			}
		}
	}
	w := f.do(t, http.MethodPost, "/v1/harness/approvals/"+parked.ID, `{"decision":"once"}`)
	if w.Code != http.StatusOK {
		t.Fatal("child approval failed")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("child turn did not complete")
	}
}
