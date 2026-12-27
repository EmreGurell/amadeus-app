package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

// abandoningMCPExecutor is a CLI that asks for a write over the bridge and
// then gives up on the tool call while its turn goes on (H2.9b-0). drop makes
// it let go of the call; finish lets the turn end.
//
// keepOpen is how Claude Code 2.1.325 gives up when its MCP tool timeout
// fires (measured 2026-11-23): the model gets the error as the call's
// tool_result, but the HTTP request stays open and no notifications/cancelled
// is sent. Without keepOpen the request is cancelled, which closes it.
type abandoningMCPExecutor struct {
	drop, finish chan struct{}
	once         sync.Once
	keepOpen     bool
	// codexIDs makes the call look like Codex's: no claudecode/toolUseId in
	// the request and a tool_result under the CLI's own item id, so nothing
	// can match the result to the waiting approval - only the request's
	// context ending can withdraw it.
	codexIDs bool
}

const abandonedToolUseID = "toolu_abandoned"

func newAbandoningMCPExecutor(keepOpen bool) *abandoningMCPExecutor {
	return &abandoningMCPExecutor{drop: make(chan struct{}), finish: make(chan struct{}), keepOpen: keepOpen}
}

func (f *abandoningMCPExecutor) release() {
	f.once.Do(func() {
		select {
		case <-f.drop:
		default:
			close(f.drop)
		}
		close(f.finish)
	})
}

func (f *abandoningMCPExecutor) Run(context.Context, accounts.Account, string, []string, string, *agents.Agent) (router.Result, error) {
	return router.Result{}, nil
}

func (f *abandoningMCPExecutor) RunStream(ctx context.Context, _ accounts.Account, _ string, args []string, _ string, _ string, _ *agents.Agent, onEvent func(router.StreamEvent)) (router.Result, error) {
	url, err := harnessMCPURL(args)
	if err != nil {
		return router.Result{}, err
	}
	input := json.RawMessage(`{"path":"cli-approved.txt","content":"approved"}`)
	onEvent(router.StreamEvent{Type: "tool_use", Tool: "Write", Input: input, CallID: abandonedToolUseID})
	callCtx, dropCall := context.WithCancel(ctx)
	defer dropCall()
	meta, resultID := `,"_meta":{"claudecode/toolUseId":"`+abandonedToolUseID+`"}`, abandonedToolUseID
	if f.codexIDs {
		meta, resultID = "", "item_7"
	}
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"Write","arguments":` + string(input) + meta + `}}`
	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		return router.Result{}, err
	}
	authorizeFakeCLI(req)
	called := make(chan struct{})
	go func() {
		defer close(called)
		if response, err := http.DefaultClient.Do(req); err == nil {
			response.Body.Close()
		}
	}()
	select {
	case <-f.drop:
	case <-ctx.Done():
		return router.Result{}, ctx.Err()
	}
	if !f.keepOpen {
		dropCall()
		<-called
	}
	onEvent(router.StreamEvent{Type: "tool_result", Tool: "Write", Output: "MCP tool timed out", IsError: true, CallID: resultID})
	select {
	case <-f.finish:
	case <-ctx.Done():
		return router.Result{}, ctx.Err()
	}
	onEvent(router.StreamEvent{Type: "text", Delta: "the tool timed out"})
	onEvent(router.StreamEvent{Type: "done", CLISessionID: "provider-session"})
	return router.Result{}, nil
}

func TestChatStream_AbandonedBridgeCallClosesItsApprovalCard(t *testing.T) {
	for name, keepOpen := range map[string]bool{"connection closed": false, "connection kept open": true} {
		t.Run(name, func(t *testing.T) { runChatAbandonedBridgeCall(t, keepOpen) })
	}
}

// Codex: its tool_result cannot be matched to the approval, so the card's
// fate rests on the connection. Once the CLI has closed the call's request
// (its own tool timeout, or the process exiting), the approval is withdrawn
// and a late approve runs nothing.
func TestChatStream_ClosedCodexBridgeCallWithdrawsItsApproval(t *testing.T) {
	runChatAbandonedBridgeCallWith(t, &abandoningMCPExecutor{drop: make(chan struct{}), finish: make(chan struct{}), codexIDs: true})
}

func runChatAbandonedBridgeCall(t *testing.T, keepOpen bool) {
	runChatAbandonedBridgeCallWith(t, newAbandoningMCPExecutor(keepOpen))
}

func runChatAbandonedBridgeCallWith(t *testing.T, exec *abandoningMCPExecutor) {
	defer exec.release()
	h := testChatStreamHandler(t, testRouter(t, exec))
	server := httptest.NewServer(h)
	defer server.Close()
	workdir := t.TempDir()
	decoder, disconnect, turnID := startApprovalChatWithTurnID(t, server.URL, workdir, "")
	defer disconnect()
	defer doRequest(t, h, http.MethodPost, "/v1/chat/turns/"+turnID+"/cancel", "", nil)
	asked := pendingChatApproval(t, decoder)

	close(exec.drop)
	// The turn is still running (finish is not closed): the card must close
	// now, not when the turn ends.
	for {
		event := nextChatEvent(t, decoder)
		if event.Type == "done" || event.Type == "error" {
			t.Fatalf("turn ended before the abandoned approval was closed: %+v", event)
		}
		if event.Type == string(sessionlog.ApprovalDecided) {
			if event.ApprovalID != asked.ApprovalID || event.Decision != approvalCanceledDecision {
				t.Fatalf("approval closure = %+v, want %s canceled", event, asked.ApprovalID)
			}
			break
		}
	}
	res := doRequest(t, h, http.MethodPost, "/v1/harness/approvals/"+asked.ApprovalID, `{"decision":"once"}`, nil)
	if res.Code != http.StatusNotFound {
		t.Fatalf("late approval = %d: %s", res.Code, res.Body.String())
	}
	exec.release()
	for {
		if event := nextChatEvent(t, decoder); event.Type == "done" {
			break
		}
	}
	if _, err := os.Stat(filepath.Join(workdir, "cli-approved.txt")); !os.IsNotExist(err) {
		t.Fatalf("abandoned write ran: %v", err)
	}
}

func TestQueuedBridgeTurnClosesAbandonedApprovalWhileRunning(t *testing.T) {
	for name, keepOpen := range map[string]bool{"connection closed": false, "connection kept open": true} {
		t.Run(name, func(t *testing.T) { runQueuedAbandonedBridgeCall(t, keepOpen) })
	}
}

func runQueuedAbandonedBridgeCall(t *testing.T, keepOpen bool) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	const accountID, agentID = "claude-abandon-account", "claude-abandon-agent"
	if err := f.deps.Engine.Accounts.Add(accounts.Account{ID: accountID, Brand: "claude", Command: "claude", Active: true}); err != nil {
		t.Fatal(err)
	}
	if err := f.deps.Engine.Agents.Add(agents.Agent{ID: agentID, Name: "abandon", Brand: "claude", AccountID: accountID, Engine: agents.EngineBridge}); err != nil {
		t.Fatal(err)
	}
	exec := newAbandoningMCPExecutor(keepOpen)
	defer exec.release()
	f.deps.Router = router.New(f.deps.Engine.Accounts, exec, receipt.NewWriter(t.TempDir()), router.WithAgents(f.deps.Engine.Agents))
	_, cancel, workerDone := queueCLIAcceptance(t, f, agentID, accountID, "abandon")
	defer func() {
		exec.release()
		cancel()
		<-workerDone
	}()
	parked := waitForBrokerPending(t, f)

	close(exec.drop)
	closed := false
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && !closed; time.Sleep(5 * time.Millisecond) {
		for _, event := range replayHarnessEvents(t, f, "cli-abandon") {
			if event.Type == sessionlog.ApprovalDecided && event.ItemID == parked.ID {
				var payload map[string]string
				if err := json.Unmarshal(event.Payload, &payload); err != nil {
					t.Fatal(err)
				}
				if payload["decision"] != approvalCanceledDecision || payload["reason"] != approvalWithdrawnReason {
					t.Fatalf("closure payload = %v", payload)
				}
				closed = true
			}
		}
	}
	if !closed {
		t.Fatal("abandoned approval was not closed while the turn was still running")
	}
	if projection, err := f.events.ReadProjection(context.Background(), "cli-abandon"); err != nil || projection.Status == "completed" {
		t.Fatalf("turn should still be running: status=%q err=%v", projection.Status, err)
	}
	late := f.do(t, http.MethodPost, "/v1/harness/approvals/"+parked.ID, `{"decision":"once"}`)
	if late.Code != http.StatusNotFound {
		t.Fatalf("late approval = %d: %s", late.Code, late.Body.String())
	}

	exec.release()
	waitForHarnessStatus(t, f, "cli-abandon", "completed")
	events := replayHarnessEvents(t, f, "cli-abandon")
	decided := 0
	for _, event := range events {
		if event.Type == sessionlog.ApprovalDecided && event.ItemID == parked.ID {
			decided++
		}
	}
	if decided != 1 {
		t.Fatalf("approval closed %d times, want once: %+v", decided, events)
	}
	if _, err := os.Stat(filepath.Join(f.workDir, "cli-approved.txt")); !os.IsNotExist(err) {
		t.Fatalf("abandoned write ran: %v", err)
	}
}
