package httpapi

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/router"
)

func TestPlanTextTrackerTakesTheTextAfterTheLastToolResult(t *testing.T) {
	tr := newPlanTextTracker()
	for _, e := range []router.StreamEvent{
		{Type: "text", Delta: "Önce bakıyorum."},
		{Type: "tool_use", Tool: "mcp__amadeus__Read", CallID: "r1"},
		{Type: "tool_result", Tool: "mcp__amadeus__Read", CallID: "r1"},
		{Type: "text", Delta: "  "},
		{Type: "text", Delta: "1. Birinci adım"},
		{Type: "thinking", Delta: "gizli"},
		{Type: "text", Delta: "2. İkinci adım"},
		{Type: "tool_use", Tool: "ExitPlanMode", CallID: "exit1"},
		{Type: "text", Delta: "sonradan"},
	} {
		tr.observe(e)
	}
	if got := tr.textBefore(context.Background(), "exit1"); got != "1. Birinci adım\n\n2. İkinci adım" {
		t.Fatalf("text = %q", got)
	}
	// No ExitPlanMode event for this call arrives: nothing, after the wait.
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if got := tr.textBefore(ctx, "unknown"); got != "" || time.Since(start) > time.Second {
		t.Fatalf("unknown call = %q after %v", got, time.Since(start))
	}
	var none *planTextTracker
	none.observe(router.StreamEvent{Type: "text", Delta: "x"})
	if none.textBefore(context.Background(), "x") != "" {
		t.Fatal("a nil tracker returned text")
	}
}

func TestPlanTextTrackerWaitsForTheEventOfTheCall(t *testing.T) {
	tr := newPlanTextTracker()
	tr.observe(router.StreamEvent{Type: "text", Delta: "PLAN"})
	go func() {
		time.Sleep(50 * time.Millisecond)
		tr.observe(router.StreamEvent{Type: "tool_use", Tool: "ExitPlanMode", CallID: "late"})
	}()
	if got := tr.textBefore(context.Background(), "late"); got != "PLAN" {
		t.Fatalf("text = %q", got)
	}
}

// planTextCLIExecutor plays a CLI that writes its plan as plain text and then
// calls ExitPlanMode with an empty input and no plan file (measured live).
type planTextCLIExecutor struct{ planCLIExecutor }

func (f *planTextCLIExecutor) RunStream(ctx context.Context, _ accounts.Account, _ string, args []string, _ string, _ string, _ *agents.Agent, onEvent func(router.StreamEvent)) (router.Result, error) {
	url, err := harnessMCPURL(args)
	if err != nil {
		return router.Result{}, err
	}
	onEvent(router.StreamEvent{Type: "text", Delta: "Önce dosyalara baktım."})
	onEvent(router.StreamEvent{Type: "tool_use", Tool: "mcp__amadeus__Read", CallID: "toolu_r"})
	onEvent(router.StreamEvent{Type: "tool_result", Tool: "mcp__amadeus__Read", CallID: "toolu_r", Output: "x"})
	onEvent(router.StreamEvent{Type: "text", Delta: "## Plan\n1. README'ye satır ekle"})
	onEvent(router.StreamEvent{Type: "tool_use", Tool: "ExitPlanMode", CallID: "toolu_plan", Input: []byte(`{}`)})
	reply, err := f.mcp(ctx, url, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"plan_approval","arguments":{"tool_name":"ExitPlanMode","input":{},"tool_use_id":"toolu_plan"},"_meta":{"claudecode/toolUseId":"toolu_plan"}}}`)
	if err != nil {
		return router.Result{}, err
	}
	f.mu.Lock()
	f.reply = reply
	f.mu.Unlock()
	onEvent(router.StreamEvent{Type: "done", CLISessionID: "provider-session"})
	return router.Result{}, nil
}

func TestChatStream_PlanWrittenAsTextFillsTheApprovalCard(t *testing.T) {
	exec := &planTextCLIExecutor{}
	h := testChatStreamHandler(t, testRouter(t, exec))
	server := httptest.NewServer(h)
	defer server.Close()

	decoder := startPlanChat(t, server.URL, t.TempDir())
	event := pendingPlanApproval(t, decoder)
	if event.Tool != "ExitPlanMode" || !strings.Contains(string(event.Input), "README'ye satır ekle") ||
		strings.Contains(string(event.Input), "Önce dosyalara") {
		t.Fatalf("plan approval event = %+v, want only the text after the last tool result", event)
	}
	doRequest(t, h, "POST", "/v1/harness/approvals/"+event.ApprovalID, `{"decision":"once"}`, nil)
	for nextChatEvent(t, decoder).Type != "done" {
	}
	exec.mu.Lock()
	defer exec.mu.Unlock()
	if !strings.Contains(exec.reply, `"allow"`) {
		t.Fatalf("reply = %s", exec.reply)
	}
}
