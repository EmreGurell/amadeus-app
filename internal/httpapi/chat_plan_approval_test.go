package httpapi

import (
	"context"
	"encoding/json"
	"io"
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
	"amadeus/internal/router"
)

// planCLIExecutor plays the Claude CLI in plan mode: it tries to write before
// the plan is approved, presents the plan, asks the bridge's permission prompt
// tool about it as the CLI does (measured against claude 2.1.310), and writes
// once the answer allows it.
type planCLIExecutor struct {
	mu      sync.Mutex
	args    []string
	premat  string // the bridge's answer to a write attempted before approval
	reply   string // the permission prompt tool's text answer
	written string // the bridge's answer to the write after an allow
}

func (f *planCLIExecutor) Run(context.Context, accounts.Account, string, []string, string, *agents.Agent) (router.Result, error) {
	return router.Result{}, nil
}

func (f *planCLIExecutor) mcp(ctx context.Context, url, body string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		return "", err
	}
	authorizeFakeCLI(req)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		return "", err
	}
	var decoded struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil || len(decoded.Result.Content) == 0 {
		return string(data), err
	}
	return decoded.Result.Content[0].Text, nil
}

func (f *planCLIExecutor) RunStream(ctx context.Context, _ accounts.Account, _ string, args []string, _ string, _ string, _ *agents.Agent, onEvent func(router.StreamEvent)) (router.Result, error) {
	f.mu.Lock()
	f.args = append([]string(nil), args...)
	f.mu.Unlock()
	url, err := harnessMCPURL(args)
	if err != nil {
		return router.Result{}, err
	}
	write := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"Write","arguments":{"path":"plan-written.txt","content":"done"}}}`
	premat, err := f.mcp(ctx, url, write)
	if err != nil {
		return router.Result{}, err
	}
	plan := json.RawMessage(`{"plan":"1. README'ye satır ekle"}`)
	onEvent(router.StreamEvent{Type: "tool_use", Tool: "ExitPlanMode", CallID: "toolu_plan", Input: plan})
	ask := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"plan_approval","arguments":{"tool_name":"ExitPlanMode","input":{"plan":"1. README'ye satır ekle"},"tool_use_id":"toolu_plan"},"_meta":{"claudecode/toolUseId":"toolu_plan"}}}`
	reply, err := f.mcp(ctx, url, ask)
	if err != nil {
		return router.Result{}, err
	}
	written := ""
	if strings.Contains(reply, `"allow"`) {
		if written, err = f.mcp(ctx, url, strings.Replace(write, `"id":1`, `"id":3`, 1)); err != nil {
			return router.Result{}, err
		}
	}
	f.mu.Lock()
	f.premat, f.reply, f.written = premat, reply, written
	f.mu.Unlock()
	onEvent(router.StreamEvent{Type: "text", Delta: "tamam"})
	onEvent(router.StreamEvent{Type: "done", CLISessionID: "provider-session"})
	return router.Result{}, nil
}

func startPlanChat(t *testing.T, url, workdir string) *json.Decoder {
	t.Helper()
	body, _ := json.Marshal(chatStreamRequest{Brand: "claude", Prompt: "plan it", WorkDir: workdir, PlanMode: true})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, url+"/v1/chat/stream", strings.NewReader(string(body)))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	if res.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(res.Body)
		t.Fatalf("chat status %d: %s", res.StatusCode, data)
	}
	return json.NewDecoder(res.Body)
}

func pendingPlanApproval(t *testing.T, decoder *json.Decoder) router.StreamEvent {
	t.Helper()
	for i := 0; i < 8; i++ {
		event := nextChatEvent(t, decoder)
		if event.Type == "approval_request" {
			return event
		}
	}
	t.Fatal("no approval_request for the plan")
	return router.StreamEvent{}
}

func TestChatStream_PlanApprovalApprovesInTheSameTurn(t *testing.T) {
	for _, mode := range []string{"default", "acceptEdits"} {
		t.Run(mode, func(t *testing.T) {
			exec := &planCLIExecutor{}
			h := testChatStreamHandler(t, testRouter(t, exec))
			server := httptest.NewServer(h)
			defer server.Close()
			workdir := t.TempDir()
			decoder := startPlanChat(t, server.URL, workdir)
			event := pendingPlanApproval(t, decoder)
			if event.Tool != "ExitPlanMode" || event.CallID != "toolu_plan" || !strings.Contains(string(event.Input), "README'ye satır ekle") ||
				event.OnceOnly == nil || !*event.OnceOnly {
				t.Fatalf("plan approval event = %+v", event)
			}
			res := doRequest(t, h, http.MethodPost, "/v1/harness/approvals/"+event.ApprovalID, `{"decision":"once","mode":"`+mode+`"}`, nil)
			if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"mode":"`+mode+`"`) {
				t.Fatalf("decision: %d %s", res.Code, res.Body.String())
			}
			decided := nextChatEvent(t, decoder)
			if decided.Type != "approval.decided" || decided.ApprovalID != event.ApprovalID || decided.Decision != "once" || decided.Mode != mode {
				t.Fatalf("decided event = %+v", decided)
			}
			asked := false
			for {
				e := nextChatEvent(t, decoder)
				if e.Type == "approval_request" {
					// The tools go on asking as they always do, except the edits
					// that acceptEdits waves through.
					asked = true
					if e.Tool != "Write" {
						t.Fatalf("unexpected approval after the plan: %+v", e)
					}
					if res := doRequest(t, h, http.MethodPost, "/v1/harness/approvals/"+e.ApprovalID, `{"decision":"once"}`, nil); res.Code != http.StatusOK {
						t.Fatalf("tool decision: %d %s", res.Code, res.Body.String())
					}
				}
				if e.Type == "done" {
					break
				}
			}
			if asked != (mode == "default") {
				t.Errorf("mode %s: write asked for approval = %v", mode, asked)
			}
			exec.mu.Lock()
			defer exec.mu.Unlock()
			if !strings.Contains(exec.premat, "plan modunda") {
				t.Errorf("a write before the plan was approved was not refused: %q", exec.premat)
			}
			if !strings.Contains(exec.reply, `"behavior":"allow"`) || !strings.Contains(exec.reply, `"mode":"`+mode+`"`) || !strings.Contains(exec.reply, `"type":"setMode"`) {
				t.Errorf("permission reply = %s", exec.reply)
			}
			if strings.Contains(exec.written, "plan modunda") || strings.Contains(exec.written, "isError\":true") {
				t.Errorf("the write after approval failed: %s", exec.written)
			}
			if data, err := os.ReadFile(filepath.Join(workdir, "plan-written.txt")); err != nil || string(data) != "done" {
				t.Errorf("approved plan did not write: %q, %v", data, err)
			}
		})
	}
}

func TestChatStream_PlanApprovalRejectionCarriesTheNoteAndStaysLocked(t *testing.T) {
	exec := &planCLIExecutor{}
	h := testChatStreamHandler(t, testRouter(t, exec))
	server := httptest.NewServer(h)
	defer server.Close()
	workdir := t.TempDir()
	decoder := startPlanChat(t, server.URL, workdir)
	event := pendingPlanApproval(t, decoder)
	res := doRequest(t, h, http.MethodPost, "/v1/harness/approvals/"+event.ApprovalID, `{"decision":"deny","message":"  testleri de ekle "}`, nil)
	if res.Code != http.StatusOK {
		t.Fatalf("decision: %d %s", res.Code, res.Body.String())
	}
	decided := nextChatEvent(t, decoder)
	if decided.Type != "approval.decided" || decided.Decision != "deny" || decided.Mode != "" {
		t.Fatalf("decided event = %+v", decided)
	}
	for nextChatEvent(t, decoder).Type != "done" {
	}
	exec.mu.Lock()
	defer exec.mu.Unlock()
	if !strings.Contains(exec.reply, `"behavior":"deny"`) || !strings.Contains(exec.reply, "testleri de ekle") {
		t.Errorf("permission reply = %s", exec.reply)
	}
	if exec.written != "" {
		t.Errorf("a rejected plan wrote: %s", exec.written)
	}
	if _, err := os.Stat(filepath.Join(workdir, "plan-written.txt")); !os.IsNotExist(err) {
		t.Errorf("a rejected plan left a file: %v", err)
	}
}

func TestHarnessApproval_PlanFieldsAreValidated(t *testing.T) {
	exec := &planCLIExecutor{}
	h := testChatStreamHandler(t, testRouter(t, exec))
	server := httptest.NewServer(h)
	defer server.Close()
	decoder := startPlanChat(t, server.URL, t.TempDir())
	event := pendingPlanApproval(t, decoder)
	url := "/v1/harness/approvals/" + event.ApprovalID
	for name, body := range map[string]string{
		"session":         `{"decision":"session"}`,
		"always":          `{"decision":"always"}`,
		"unknown mode":    `{"decision":"once","mode":"auto"}`,
		"mode on deny":    `{"decision":"deny","mode":"default"}`,
		"note on approve": `{"decision":"once","message":"x"}`,
		"long note":       `{"decision":"deny","message":"` + strings.Repeat("ş", maxPlanNoteRunes+1) + `"}`,
	} {
		if res := doRequest(t, h, http.MethodPost, url, body, nil); res.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d (%s), want 400", name, res.Code, res.Body.String())
		}
	}
	// Still pending after every refusal; the plan note at the limit is fine.
	if res := doRequest(t, h, http.MethodPost, url, `{"decision":"deny","message":"`+strings.Repeat("ş", maxPlanNoteRunes)+`"}`, nil); res.Code != http.StatusOK {
		t.Fatalf("valid decision after refusals: %d %s", res.Code, res.Body.String())
	}
	for nextChatEvent(t, decoder).Type != "done" {
	}
}

func TestHarnessApproval_ModeIsRefusedOnAToolApproval(t *testing.T) {
	h := testChatStreamHandler(t, testRouter(t, &fakeHarnessMCPExecutor{}))
	server := httptest.NewServer(h)
	defer server.Close()
	decoder, cancel := startApprovalChat(t, server.URL, t.TempDir(), "")
	defer cancel()
	event := pendingChatApproval(t, decoder)
	for _, body := range []string{`{"decision":"once","mode":"acceptEdits"}`, `{"decision":"deny","message":"x"}`} {
		if res := doRequest(t, h, http.MethodPost, "/v1/harness/approvals/"+event.ApprovalID, body, nil); res.Code != http.StatusBadRequest {
			t.Errorf("%s on a tool approval: %d, want 400", body, res.Code)
		}
	}
	if res := doRequest(t, h, http.MethodPost, "/v1/harness/approvals/"+event.ApprovalID, `{"decision":"deny"}`, nil); res.Code != http.StatusOK {
		t.Fatalf("plain decision: %d %s", res.Code, res.Body.String())
	}
	// Disconnecting only detaches this subscriber; the registry-owned turn
	// still writes its session metadata. Wait for EOF (not just the provider's
	// done event) before TempDir cleanup removes the session store.
	for {
		var event json.RawMessage
		if err := decoder.Decode(&event); err == io.EOF {
			break
		} else if err != nil {
			t.Fatalf("drain completed turn: %v", err)
		}
	}
}
