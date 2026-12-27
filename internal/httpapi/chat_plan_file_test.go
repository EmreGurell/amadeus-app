package httpapi

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/router"
)

// planFileCLIExecutor plays the Claude CLI that writes its plan to
// <config dir>/plans/<slug>.md and then presents it with an empty
// ExitPlanMode input (measured against claude 2.1.310).
type planFileCLIExecutor struct {
	planCLIExecutor
	planPath                                         string
	elsewhere                                        string
	askedWrite, deniedWrite, wrote, refusedElsewhere string
}

func (f *planFileCLIExecutor) RunStream(ctx context.Context, _ accounts.Account, _ string, args []string, _ string, _ string, _ *agents.Agent, onEvent func(router.StreamEvent)) (router.Result, error) {
	url, err := harnessMCPURL(args)
	if err != nil {
		return router.Result{}, err
	}
	ask := func(path string) string {
		out, _ := f.mcp(ctx, url, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"plan_approval","arguments":{"tool_name":"mcp__amadeus__Write","input":{"path":"`+path+`","content":"x"},"tool_use_id":"toolu_w"}}}`)
		return out
	}
	f.askedWrite = ask(f.planPath)
	f.deniedWrite = ask(f.elsewhere)
	f.wrote, _ = f.mcp(ctx, url, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"Write","arguments":{"path":"`+f.planPath+`","content":"1. README'ye satır ekle"}}}`)
	f.refusedElsewhere, _ = f.mcp(ctx, url, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"Write","arguments":{"path":"`+f.elsewhere+`","content":"x"}}}`)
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

func TestChatStream_PlanFileWrittenInPlanModeFillsTheApprovalCard(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("plan dosyaları Windows'ta desteklenmiyor")
	}
	auth := testAccountAuthDeps(t)
	configDir := filepath.Join(auth.ConfigBaseDir, "claude-1")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	workdir := t.TempDir()
	exec := &planFileCLIExecutor{planPath: filepath.Join(configDir, "plans", "my-plan.md"), elsewhere: filepath.Join(workdir, "other.md")}
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	t.Cleanup(func() { _ = f.events.Close() })
	sessions, err := NewChatStreamSessions(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := NewHandler(testRouter(t, exec), testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), auth, f.deps,
		WithChatStreamSessions(sessions), WithAttachmentStore(nil))
	server := httptest.NewServer(h)
	defer server.Close()

	decoder := startPlanChat(t, server.URL, workdir)
	event := pendingPlanApproval(t, decoder)
	if event.Tool != "ExitPlanMode" || !strings.Contains(string(event.Input), "README'ye satır ekle") {
		t.Fatalf("plan approval event = %+v, want the plan from the file", event)
	}
	doRequest(t, h, "POST", "/v1/harness/approvals/"+event.ApprovalID, `{"decision":"once"}`, nil)
	for nextChatEvent(t, decoder).Type != "done" {
	}

	exec.mu.Lock()
	defer exec.mu.Unlock()
	if !strings.Contains(exec.askedWrite, `"allow"`) || !strings.Contains(exec.deniedWrite, `"deny"`) {
		t.Errorf("write permission asks: plan file %q, other file %q", exec.askedWrite, exec.deniedWrite)
	}
	if strings.Contains(exec.wrote, "plan modunda") || !strings.Contains(exec.refusedElsewhere, "plan modunda") {
		t.Errorf("writes: plan file %q, other file %q", exec.wrote, exec.refusedElsewhere)
	}
	if data, _ := os.ReadFile(exec.planPath); string(data) != "1. README'ye satır ekle" {
		t.Errorf("plan file = %q", data)
	}
	if _, err := os.Stat(exec.elsewhere); err == nil {
		t.Error("a file outside the plans directory was written")
	}
}
