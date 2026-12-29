package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/router"
)

func TestNormalizeChatCLIArgsPreservesModelAndRejectsUnmediatedSources(t *testing.T) {
	args := []string{"--model", "sonnet", "--permission-mode", "acceptEdits", "--allowedTools", "Bash", "Edit", "--dangerously-skip-permissions", "--append-system-prompt", "persona"}
	want := []string{"--model", "sonnet", "--append-system-prompt", "persona"}
	got, err := normalizeChatCLIArgs(args)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("normalized args = %v, err = %v", got, err)
	}
	fast, err := normalizeChatCLIArgs([]string{"--settings", `{"fastMode":true}`})
	if err != nil || len(fast) != 0 {
		t.Fatalf("fast settings normalized args = %v, err = %v", fast, err)
	}
	settings, err := chatBridgeSettings(true)
	if err != nil || settings != `{"disableAllHooks":true,"enabledPlugins":{},"fastMode":true}` {
		t.Fatalf("bridge settings = %q, err = %v", settings, err)
	}
	if got, err := normalizeChatCLIArgs([]string{"--permission-mode", "plan", "--model", "sonnet"}); err != nil ||
		!reflect.DeepEqual(got, []string{"--model", "sonnet"}) {
		t.Fatalf("plan mode normalized args = %v, err = %v", got, err)
	}
	for _, args := range [][]string{
		{"--permission-mode", "dontAsk"},
		{"--disallowedTools", "Write"}, {"--tools", "Bash"},
		{"--settings", "settings.json"}, {"--settings", `{"fastMode":false}`},
		{"--settings", `{"fastMode":true,"enabledPlugins":{"x":true}}`},
		{"--setting-sources", "project"},
	} {
		if _, err := normalizeChatCLIArgs(args); err == nil {
			t.Errorf("unmediated/restricted source accepted: %v", args)
		}
	}
}

func TestNormalizeCodexCLIArgsAllowsRouterOptionsAndRejectsPolicyOverrides(t *testing.T) {
	args := []string{"--model", "gpt-5", "-c", "model_reasoning_effort=ultra", "-c", "service_tier=priority"}
	got, err := router.NormalizeCodexCLIArgs(args)
	if err != nil || !reflect.DeepEqual(got, args) {
		t.Fatalf("normalized Codex args = %v, err = %v", got, err)
	}
	for _, forbidden := range [][]string{
		{"-c", "mcp_servers.other.url=\"http://127.0.0.1:4242\""},
		{"-c", "sandbox_mode=danger-full-access"},
		{"-c", "approval_policy=never"},
		{"--dangerously-bypass-approvals-and-sandbox"},
		{"--profile", "personal"},
		{"--config", "/tmp/config.toml"},
		{"--unknown-option"},
	} {
		if _, err := router.NormalizeCodexCLIArgs(forbidden); !errors.Is(err, router.ErrUnsafeCodexArgs) {
			t.Errorf("forbidden Codex args %v: err = %v, want ErrUnsafeCodexArgs", forbidden, err)
		}
	}
}

func TestRewriteCodexChatBridgeURLPreservesProviderArgs(t *testing.T) {
	args := []string{"--model", "gpt-5", "-c", `mcp_servers.amadeus.url="http://127.0.0.1:4242"`, "-c", "approval_policy=never"}
	want := []string{"--model", "gpt-5", "-c", `mcp_servers.amadeus.url="http://127.0.0.1:9911"`, "-c", "approval_policy=never"}
	got, found, err := rewriteCodexChatBridgeURL(args, "http://127.0.0.1:9911")
	if err != nil || !found || !reflect.DeepEqual(got, want) {
		t.Fatalf("rewritten Codex args = %v, found=%v, err=%v", got, found, err)
	}
	if !reflect.DeepEqual(args[0:3], []string{"--model", "gpt-5", "-c"}) {
		t.Fatalf("provider args mutated: %v", args)
	}
	if _, found, err := rewriteCodexChatBridgeURL([]string{"--model", "gpt-5"}, "http://127.0.0.1:9911"); err != nil || found {
		t.Fatalf("missing Codex URL = found:%v err:%v", found, err)
	}
	if _, _, err := rewriteCodexChatBridgeURL([]string{"-c", "mcp_servers.amadeus.url=invalid"}, "http://127.0.0.1:9911"); err == nil {
		t.Fatal("malformed Codex URL accepted")
	}
}

func TestCodexChatTurnKeepsProviderArgsAndAddsMCPBridgeArgs(t *testing.T) {
	providerArgs := []string{"--model", "gpt-5", "-c", "approval_policy=never"}
	bridgeArgs := []string{"-c", `mcp_servers.amadeus.url="http://127.0.0.1:9911"`}
	want := []string{"--model", "gpt-5", "-c", "approval_policy=never", "-c", `mcp_servers.amadeus.url="http://127.0.0.1:9911"`}
	if got := appendChatBridgeArgs(providerArgs, bridgeArgs); !reflect.DeepEqual(got, want) {
		t.Fatalf("Codex chat args = %v, want provider args plus Amadeus MCP bridge", got)
	}
	if !reflect.DeepEqual(providerArgs, []string{"--model", "gpt-5", "-c", "approval_policy=never"}) {
		t.Fatalf("provider args mutated: %v", providerArgs)
	}
}

func TestChatStream_MissingApprovalDependenciesDoesNotSpawn(t *testing.T) {
	exec := &fakeStreamExecutor{}
	h := NewHandler(testRouter(t, exec), testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)
	rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream", `{"brand":"claude","prompt":"hi"}`, nil)
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "bridge and session storage must be configured") || exec.gotWorkDir != "" {
		t.Fatalf("missing dependencies did not fail closed: %d %s, workdir=%q", rec.Code, rec.Body.String(), exec.gotWorkDir)
	}
}

func startApprovalChat(t *testing.T, url, workdir, provider string) (*json.Decoder, context.CancelFunc) {
	t.Helper()
	decoder, cancel, _ := startApprovalChatWithTurnID(t, url, workdir, provider)
	return decoder, cancel
}

func startApprovalChatWithTurnID(t *testing.T, url, workdir, provider string) (*json.Decoder, context.CancelFunc, string) {
	t.Helper()
	body, err := json.Marshal(chatStreamRequest{Brand: "claude", Prompt: "write the file", WorkDir: workdir, CLISessionID: provider})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url+"/v1/chat/stream", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	if res.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(res.Body)
		t.Fatalf("chat status %d: %s", res.StatusCode, data)
	}
	id := res.Header.Get("X-Amadeus-Turn-Id")
	if id == "" {
		t.Fatal("missing turn identity")
	}
	return json.NewDecoder(res.Body), cancel, id
}

func nextChatEvent(t *testing.T, decoder *json.Decoder) router.StreamEvent {
	t.Helper()
	var event router.StreamEvent
	if err := decoder.Decode(&event); err != nil {
		t.Fatal(err)
	}
	return event
}

func pendingChatApproval(t *testing.T, decoder *json.Decoder) router.StreamEvent {
	t.Helper()
	if event := nextChatEvent(t, decoder); event.Type != "tool_use" {
		t.Fatalf("expected tool_use, got %+v", event)
	}
	event := nextChatEvent(t, decoder)
	if event.Type != "approval_request" || event.ApprovalID == "" || event.Tool != "Write" {
		t.Fatalf("expected addressable write approval, got %+v", event)
	}
	return event
}

func TestChatStream_RealMCPApprovalAndSessionResume(t *testing.T) {
	for _, decision := range []string{"once", "deny", "session"} {
		t.Run(decision, func(t *testing.T) {
			exec := &fakeHarnessMCPExecutor{}
			h := testChatStreamHandler(t, testRouter(t, exec))
			server := httptest.NewServer(h)
			defer server.Close()
			workdir := t.TempDir()
			path := filepath.Join(workdir, "cli-approved.txt")
			decoder, cancel := startApprovalChat(t, server.URL, workdir, "")
			defer cancel()
			event := pendingChatApproval(t, decoder)
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("file changed before approval: %v", err)
			}
			res := doRequest(t, h, http.MethodPost, "/v1/harness/approvals/"+event.ApprovalID, `{"decision":"`+decision+`"}`, nil)
			if res.Code != http.StatusOK {
				t.Fatalf("decision: %d %s", res.Code, res.Body.String())
			}
			resolved := nextChatEvent(t, decoder)
			if resolved.Type != "approval.decided" || resolved.Decision != decision || resolved.ApprovalID != event.ApprovalID {
				t.Fatalf("missing decision: %+v", resolved)
			}
			result := nextChatEvent(t, decoder)
			if result.Type != "tool_result" || strings.Contains(result.Output, `"isError":true`) != (decision == "deny") {
				t.Fatalf("MCP outcome: %+v", result)
			}
			if nextChatEvent(t, decoder).Type != "text" || nextChatEvent(t, decoder).CLISessionID != "provider-session" {
				t.Fatal("provider completion lost")
			}
			if err := decoder.Decode(&event); err != io.EOF {
				t.Fatalf("stream did not end cleanly: %v", err)
			}
			if decision == "deny" {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("denied write ran: %v", err)
				}
			} else if data, err := os.ReadFile(path); err != nil || string(data) != "approved" {
				t.Fatalf("approved content = %q, err=%v", data, err)
			}
			if exec.count() != 1 {
				t.Fatalf("CLI executed %d times", exec.count())
			}
			if decision == "session" {
				decoder, cancel = startApprovalChat(t, server.URL, "", "provider-session")
				defer cancel()
				for _, want := range []string{"tool_use", "tool_result", "text", "done"} {
					if got := nextChatEvent(t, decoder); got.Type != want {
						t.Fatalf("resume unexpectedly asked again: %+v, want %s", got, want)
					}
				}
			}
		})
	}
}

func TestChatStream_CancelPendingApprovalRejectsLateDecision(t *testing.T) {
	h := testChatStreamHandler(t, testRouter(t, &fakeHarnessMCPExecutor{}))
	finished := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(finished)
		h.ServeHTTP(w, r)
	}))
	defer server.Close()
	workdir := t.TempDir()
	decoder, disconnect, turnID := startApprovalChatWithTurnID(t, server.URL, workdir, "existing-provider")
	defer disconnect()
	event := pendingChatApproval(t, decoder)
	defer doRequest(t, h, http.MethodPost, "/v1/chat/turns/"+turnID+"/cancel", "", nil)
	conflict := doRequest(t, h, http.MethodPost, "/v1/chat/stream", `{"brand":"claude","prompt":"second","cli_session_id":"existing-provider"}`, nil)
	if conflict.Code != http.StatusConflict {
		t.Fatalf("concurrent turn = %d: %s", conflict.Code, conflict.Body.String())
	}
	res := doRequest(t, h, http.MethodPost, "/v1/chat/turns/"+turnID+"/cancel", "", nil)
	if res.Code != http.StatusNoContent {
		t.Fatalf("cancel turn = %d: %s", res.Code, res.Body.String())
	}
	// EOF on the still-attached stream proves execution (including the MCP
	// call and approval cleanup) has ended, rather than just the subscription.
	for {
		var trailing router.StreamEvent
		if err := decoder.Decode(&trailing); err == io.EOF {
			break
		} else if err != nil {
			t.Fatalf("cancelled stream did not end cleanly: %v", err)
		}
	}
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled chat did not release its MCP call")
	}
	res = doRequest(t, h, http.MethodPost, "/v1/harness/approvals/"+event.ApprovalID, `{"decision":"once"}`, nil)
	if res.Code != http.StatusNotFound {
		t.Fatalf("late approval = %d: %s", res.Code, res.Body.String())
	}
	if _, err := os.Stat(filepath.Join(workdir, "cli-approved.txt")); !os.IsNotExist(err) {
		t.Fatalf("cancelled write ran: %v", err)
	}
}

func TestChatStream_DisconnectPendingApprovalRemainsResolvable(t *testing.T) {
	h := testChatStreamHandler(t, testRouter(t, &fakeHarnessMCPExecutor{}))
	detached := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(detached)
		h.ServeHTTP(w, r)
	}))
	defer server.Close()
	workdir := t.TempDir()
	decoder, disconnect, turnID := startApprovalChatWithTurnID(t, server.URL, workdir, "")
	event := pendingChatApproval(t, decoder)
	// Always release a parked executor if an assertion below fails.
	defer doRequest(t, h, http.MethodPost, "/v1/chat/turns/"+turnID+"/cancel", "", nil)
	disconnect()
	select {
	case <-detached:
	case <-time.After(5 * time.Second):
		t.Fatal("disconnected subscription did not detach")
	}
	path := filepath.Join(workdir, "cli-approved.txt")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("write ran before approval: %v", err)
	}
	res := doRequest(t, h, http.MethodPost, "/v1/harness/approvals/"+event.ApprovalID, `{"decision":"once"}`, nil)
	if res.Code != http.StatusOK {
		t.Fatalf("approval after disconnect = %d: %s", res.Code, res.Body.String())
	}
	// A separate subscription sees the decision and the successful tool
	// result, proving the original disconnect did not cancel the MCP call.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/chat/turns/"+turnID+"/events?after=2", nil).WithContext(ctx)
	h.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("reattach = %d: %s", res.Code, res.Body.String())
	}
	events := decodeNDJSON(t, res.Body.Bytes())
	if len(events) != 4 || events[0].Type != "approval.decided" || events[0].ApprovalID != event.ApprovalID || events[0].Decision != "once" ||
		events[1].Type != "tool_result" || strings.Contains(events[1].Output, `"isError":true`) ||
		events[2].Type != "text" || events[3].Type != "done" {
		t.Fatalf("pending approval did not complete after disconnect: %+v", events)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "approved" {
		t.Fatalf("approved write after disconnect = %q, err=%v", data, err)
	}
}

func TestClaudeArgsWantPlan(t *testing.T) {
	for args, want := range map[string]bool{
		"":                              false,
		"--permission-mode plan":        true,
		"--permission-mode=plan":        true,
		"--permission-mode acceptEdits": false,
		"--permission-mode plan --permission-mode acceptEdits": false,
		"--permission-mode acceptEdits --permission-mode plan": true,
		"--model plan":      false,
		"--permission-mode": false,
	} {
		if got := claudeArgsWantPlan(strings.Fields(args)); got != want {
			t.Errorf("claudeArgsWantPlan(%q) = %v, want %v", args, got, want)
		}
	}
}

// argsRecordingExecutor runs the fake CLI (which tries to write a file through
// the approval bridge) and remembers the options the turn was started with.
type argsRecordingExecutor struct {
	fakeHarnessMCPExecutor
	args []string
}

func (f *argsRecordingExecutor) RunStream(ctx context.Context, a accounts.Account, prompt string, args []string, workDir, cliSession string, agent *agents.Agent, onEvent func(router.StreamEvent)) (router.Result, error) {
	f.mu.Lock()
	f.args = append([]string(nil), args...)
	f.mu.Unlock()
	return f.fakeHarnessMCPExecutor.RunStream(ctx, a, prompt, args, workDir, cliSession, agent, onEvent)
}

func chatArgValue(args []string, flag string) (string, bool) {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1], true
		}
	}
	return "", false
}

func TestChatStream_PlanModeRunsClaudeInPlanModeWithApprovalPromptTool(t *testing.T) {
	for _, plan := range []bool{false, true} {
		exec := &argsRecordingExecutor{}
		h := testChatStreamHandler(t, testRouter(t, exec))
		server := httptest.NewServer(h)
		defer server.Close()
		workdir := t.TempDir()
		body, _ := json.Marshal(chatStreamRequest{Brand: "claude", Prompt: "write the file", WorkDir: workdir, PlanMode: plan})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		request, _ := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/chat/stream", strings.NewReader(string(body)))
		res, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		decoder := json.NewDecoder(res.Body)
		// The fake CLI calls Write whatever it was offered; the first
		// event is all that is needed to know the turn started and its options
		// were recorded.
		var first router.StreamEvent
		if err := decoder.Decode(&first); err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		exec.mu.Lock()
		mode, _ := chatArgValue(exec.args, "--permission-mode")
		tools, hasTools := chatArgValue(exec.args, "--tools")
		exec.mu.Unlock()
		wantMode, wantTools := "default", ""
		if plan {
			wantMode, wantTools = "plan", "ExitPlanMode"
		}
		if mode != wantMode || !hasTools || tools != wantTools {
			t.Errorf("plan=%v: --permission-mode %q --tools %q, want %q %q (args %v)", plan, mode, tools, wantMode, wantTools, exec.args)
		}
		// What the CLI is allowed to call: both turns get the full registry (an
		// approved plan goes on in the same turn; the plan lock holds the
		// writes back until then), and ExitPlanMode is never pre-approved: an
		// allowed tool would skip the permission prompt tool, which is where
		// the plan is put to the human.
		offered := strings.Join(exec.args, " ")
		for i, a := range exec.args {
			if a == "--allowedTools" {
				for _, name := range exec.args[i+1:] {
					if strings.HasPrefix(name, "--") {
						break
					}
					if name == "ExitPlanMode" {
						t.Errorf("plan=%v: ExitPlanMode is pre-approved (args %v)", plan, exec.args)
					}
				}
			}
		}
		if strings.Contains(offered, "mcp__amadeus__ExitPlanMode") {
			t.Errorf("plan=%v: ExitPlanMode offered as a bridge tool (args %v)", plan, exec.args)
		}
		promptTool, hasPrompt := chatArgValue(exec.args, "--permission-prompt-tool")
		if hasPrompt != plan || (plan && promptTool != "mcp__amadeus__plan_approval") {
			t.Errorf("plan=%v: --permission-prompt-tool %q (present %v), args %v", plan, promptTool, hasPrompt, exec.args)
		}
		for _, tool := range []string{"Write", "Edit", "Bash"} {
			if !strings.Contains(offered, tool) {
				t.Errorf("plan=%v: %s not offered in %v", plan, tool, exec.args)
			}
		}
		if _, err := os.Stat(filepath.Join(workdir, "cli-approved.txt")); !os.IsNotExist(err) {
			t.Errorf("plan=%v: a file was written without approval: %v", plan, err)
		}
	}
}

func TestChatStream_PlanModeIsClaudeOnly(t *testing.T) {
	h := testChatStreamHandler(t, testRouter(t, &fakeHarnessMCPExecutor{}))
	res := doRequest(t, h, http.MethodPost, "/v1/chat/stream", `{"brand":"codex","prompt":"x","plan_mode":true}`, nil)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("status %d: %s", res.Code, res.Body.String())
	}
}

func TestWithoutMCPConfig(t *testing.T) {
	got := withoutMCPConfig([]string{"--model", "sonnet", "--mcp-config", "/tmp/a.json", "--mcp-config=/tmp/b.json", "--plugin-dir", "/p"})
	if want := []string{"--model", "sonnet", "--plugin-dir", "/p"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
