package httpapi

import (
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
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

// setBridgeEventHook installs fn as the hook that runs between the
// abandoned-approval withdrawal and the publication of a bridge event.
func setBridgeEventHook(t *testing.T, fn func(router.StreamEvent)) {
	t.Helper()
	testHookBridgeEventPublish.Store(&fn)
	t.Cleanup(func() { testHookBridgeEventPublish.Store(nil) })
}

// approveDuringToolResult returns a hook that, the moment the abandoned
// call's tool_result is about to be published, approves the call's request
// (as a client racing the result would) and reports the status it got.
func approveDuringToolResult(handler http.Handler, approvalID string) (func(router.StreamEvent), <-chan int) {
	codes := make(chan int, 1)
	var once sync.Once
	return func(ev router.StreamEvent) {
		if ev.Type != "tool_result" || ev.CallID != abandonedToolUseID {
			return
		}
		once.Do(func() {
			r := httptest.NewRequest(http.MethodPost, "/v1/harness/approvals/"+approvalID, strings.NewReader(`{"decision":"once"}`))
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			codes <- w.Code
		})
	}, codes
}

func waitRacedApproval(t *testing.T, codes <-chan int) {
	t.Helper()
	select {
	case code := <-codes:
		if code != http.StatusNotFound {
			t.Fatalf("approval racing the tool_result = %d, want 404 (nothing waiting)", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the tool_result never reached the publish hook")
	}
}

func assertNotWritten(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, "cli-approved.txt")); !os.IsNotExist(err) {
		t.Fatalf("abandoned write ran: %v", err)
	}
}

// An approval that arrives while the CLI's tool_result is being handled must
// find the request already withdrawn: the client is shown the result only
// after nothing can run the call any more, and the card closes before the
// result reaches it (H2.9b-0).
func TestChatStream_ApprovalRacingToolResultRunsNothing(t *testing.T) {
	exec := newAbandoningMCPExecutor(true)
	defer exec.release()
	h := testChatStreamHandler(t, testRouter(t, exec))
	server := httptest.NewServer(h)
	defer server.Close()
	workdir := t.TempDir()
	decoder, disconnect, turnID := startApprovalChatWithTurnID(t, server.URL, workdir, "")
	defer disconnect()
	defer doRequest(t, h, http.MethodPost, "/v1/chat/turns/"+turnID+"/cancel", "", nil)
	asked := pendingChatApproval(t, decoder)
	hook, codes := approveDuringToolResult(h, asked.ApprovalID)
	setBridgeEventHook(t, hook)

	close(exec.drop)
	closed := false
	for {
		event := nextChatEvent(t, decoder)
		if event.Type == "done" || event.Type == "error" {
			t.Fatalf("turn ended before the tool_result: %+v", event)
		}
		if event.Type == string(sessionlog.ApprovalDecided) && event.ApprovalID == asked.ApprovalID {
			if event.Decision != approvalCanceledDecision {
				t.Fatalf("approval decided %q, want %s", event.Decision, approvalCanceledDecision)
			}
			closed = true
		}
		if event.Type == "tool_result" {
			if !closed {
				t.Fatal("tool_result reached the client before its approval card was closed")
			}
			break
		}
	}
	waitRacedApproval(t, codes)
	exec.release()
	for {
		if event := nextChatEvent(t, decoder); event.Type == "done" {
			break
		}
	}
	assertNotWritten(t, workdir)
}

type queuedAbandon struct {
	f      *harnessFixture
	exec   *abandoningMCPExecutor
	parked approval.PendingRequest
}

const queuedAbandonSession = "cli-abandon"

// startQueuedAbandon runs a queued bridge turn whose CLI asks for a write and
// then, on exec.drop, reports the call finished while keeping its request
// open (Claude Code's MCP tool timeout).
func startQueuedAbandon(t *testing.T) *queuedAbandon {
	t.Helper()
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	const accountID, agentID = "claude-abandon-account", "claude-abandon-agent"
	if err := f.deps.Engine.Accounts.Add(accounts.Account{ID: accountID, Brand: "claude", Command: "claude", Active: true}); err != nil {
		t.Fatal(err)
	}
	if err := f.deps.Engine.Agents.Add(agents.Agent{ID: agentID, Name: "abandon", Brand: "claude", AccountID: accountID, Engine: agents.EngineBridge}); err != nil {
		t.Fatal(err)
	}
	exec := newAbandoningMCPExecutor(true)
	f.deps.Router = router.New(f.deps.Engine.Accounts, exec, receipt.NewWriter(t.TempDir()), router.WithAgents(f.deps.Engine.Agents))
	_, cancel, workerDone := queueCLIAcceptance(t, f, agentID, accountID, "abandon")
	t.Cleanup(func() {
		exec.release()
		cancel()
		<-workerDone
	})
	return &queuedAbandon{f: f, exec: exec, parked: waitForBrokerPending(t, f)}
}

// finish lets the turn end and returns its log.
func (q *queuedAbandon) finish(t *testing.T) []sessionlog.Event {
	t.Helper()
	q.exec.release()
	waitForHarnessStatus(t, q.f, queuedAbandonSession, "completed")
	return replayHarnessEvents(t, q.f, queuedAbandonSession)
}

// waitToolCompleted waits until the abandoned call's tool_result is in the
// log; the withdrawal, if any, has happened by then.
func (q *queuedAbandon) waitToolCompleted(t *testing.T) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if countHarnessEvents(replayHarnessEvents(t, q.f, queuedAbandonSession), sessionlog.ToolCompleted) > 0 {
			return
		}
	}
	t.Fatal("the abandoned call's tool_result was never recorded")
}

// decisions returns the decisions recorded for the parked approval, in log
// order, and the position of the first one relative to tool.completed.
func (q *queuedAbandon) decisions(t *testing.T, events []sessionlog.Event) (decided []string, beforeResult bool) {
	t.Helper()
	result := -1
	first := -1
	for i, event := range events {
		if event.Type == sessionlog.ToolCompleted && result < 0 {
			result = i
		}
		if event.Type == sessionlog.ApprovalDecided && event.ItemID == q.parked.ID {
			var payload map[string]string
			if err := json.Unmarshal(event.Payload, &payload); err != nil {
				t.Fatal(err)
			}
			decided = append(decided, payload["decision"])
			if first < 0 {
				first = i
			}
		}
	}
	return decided, first >= 0 && result >= 0 && first < result
}

func TestQueuedBridgeApprovalRacingToolResultRunsNothing(t *testing.T) {
	q := startQueuedAbandon(t)
	hook, codes := approveDuringToolResult(q.f.handler, q.parked.ID)
	setBridgeEventHook(t, hook)

	close(q.exec.drop)
	waitRacedApproval(t, codes)
	decided, beforeResult := q.decisions(t, q.finish(t))
	if len(decided) != 1 || decided[0] != approvalCanceledDecision {
		t.Fatalf("recorded decisions = %v, want exactly one %s", decided, approvalCanceledDecision)
	}
	if !beforeResult {
		t.Fatal("the cancel record is not before the tool_result in the log")
	}
	assertNotWritten(t, q.f.workDir)
}

// The decision handler and a withdrawal race for the same request; whichever
// the broker lets win, the log holds exactly that one outcome for the card.
func TestQueuedBridgeDecisionRacingWithdrawalLogsTheWinner(t *testing.T) {
	t.Run("withdrawal first", func(t *testing.T) {
		q := startQueuedAbandon(t)
		testHookBeforeApprovalDecide = func() {
			close(q.exec.drop)
			q.waitToolCompleted(t)
		}
		defer func() { testHookBeforeApprovalDecide = nil }()

		res := q.f.do(t, http.MethodPost, "/v1/harness/approvals/"+q.parked.ID, `{"decision":"once"}`)
		if res.Code != http.StatusNotFound {
			t.Fatalf("decision after the withdrawal = %d: %s", res.Code, res.Body.String())
		}
		decided, _ := q.decisions(t, q.finish(t))
		if len(decided) != 1 || decided[0] != approvalCanceledDecision {
			t.Fatalf("recorded decisions = %v, want only the withdrawal (%s)", decided, approvalCanceledDecision)
		}
		assertNotWritten(t, q.f.workDir)
	})

	t.Run("decision first", func(t *testing.T) {
		q := startQueuedAbandon(t)
		dropped := false
		testHookApprovalDecisionRecord = func() {
			// The decision holds the request; the tool_result arriving now
			// finds nothing to withdraw.
			dropped = true
			close(q.exec.drop)
			q.waitToolCompleted(t)
		}
		defer func() { testHookApprovalDecisionRecord = nil }()

		res := q.f.do(t, http.MethodPost, "/v1/harness/approvals/"+q.parked.ID, `{"decision":"once"}`)
		if res.Code != http.StatusOK {
			t.Fatalf("decision that won = %d: %s", res.Code, res.Body.String())
		}
		if !dropped {
			close(q.exec.drop)
		}
		target := filepath.Join(q.f.workDir, "cli-approved.txt")
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			if _, err := os.Stat(target); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the approved write did not run")
			}
		}
		decided, _ := q.decisions(t, q.finish(t))
		if len(decided) != 1 || decided[0] != "once" {
			t.Fatalf("recorded decisions = %v, want only the decision (once)", decided)
		}
	})
}

// The withdrawal notice and the tool_result reach the client in one fixed
// order, card closed first, with nothing in between to give a woken waiter
// time: the notice is sent by the withdrawal itself, not by the Ask it wakes.
func TestBridgeWithdrawalNoticePrecedesToolResult(t *testing.T) {
	t.Run("chat", func(t *testing.T) {
		for i := 0; i < 20; i++ {
			exec := newAbandoningMCPExecutor(true)
			h := testChatStreamHandler(t, testRouter(t, exec))
			server := httptest.NewServer(h)
			decoder, disconnect, turnID := startApprovalChatWithTurnID(t, server.URL, t.TempDir(), "")
			asked := pendingChatApproval(t, decoder)
			close(exec.drop)
			closed := false
			for {
				event := nextChatEvent(t, decoder)
				if event.Type == string(sessionlog.ApprovalDecided) && event.ApprovalID == asked.ApprovalID {
					closed = true
				}
				if event.Type == "tool_result" || event.Type == "done" || event.Type == "error" {
					break
				}
			}
			doRequest(t, h, http.MethodPost, "/v1/chat/turns/"+turnID+"/cancel", "", nil)
			exec.release()
			disconnect()
			server.Close()
			if !closed {
				t.Fatalf("run %d: tool_result reached the client before its approval card was closed", i)
			}
		}
	})
	t.Run("queued", func(t *testing.T) {
		for i := 0; i < 5; i++ {
			q := startQueuedAbandon(t)
			close(q.exec.drop)
			decided, beforeResult := q.decisions(t, q.finish(t))
			if len(decided) != 1 || decided[0] != approvalCanceledDecision || !beforeResult {
				t.Fatalf("run %d: decisions = %v, cancel before tool_result = %v", i, decided, beforeResult)
			}
		}
	})
}
