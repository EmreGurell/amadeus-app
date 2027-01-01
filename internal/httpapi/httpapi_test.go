package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/accountauth"
	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/memory/approval"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
	"amadeus/internal/skills"
	"amadeus/internal/taskrunner"
	"amadeus/internal/vaultconfig"
)

type fakeExecutor struct {
	result router.Result
	err    error
}

func (f *fakeExecutor) Run(context.Context, accounts.Account, string, []string, string, *agents.Agent) (router.Result, error) {
	return f.result, f.err
}

func testRouter(t *testing.T, exec router.Executor, opts ...router.Option) *router.Router {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.yaml")
	content := `
accounts:
  - id: claude-1
    brand: claude
    config_env: CLAUDE_CONFIG_DIR
    config_path: /tmp/claude-1
    command: claude
    active: true
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write accounts.yaml: %v", err)
	}
	pool, err := accounts.Load(path)
	if err != nil {
		t.Fatalf("accounts.Load: %v", err)
	}
	return router.New(pool, exec, receipt.NewWriter(t.TempDir()), opts...)
}

func testAgentsTable(t *testing.T) *agents.Table {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "agents.yaml")
	content := `
agents:
  - id: hera
    name: Hera
    persona: "Eğlenceli, meraklı"
    task: "Test yazma ve QA"
    brand: claude
    extra_args: ["--model", "sonnet"]
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write agents.yaml: %v", err)
	}
	table, err := agents.Load(path)
	if err != nil {
		t.Fatalf("agents.Load: %v", err)
	}
	return table
}

func testVaultStore(t *testing.T) *vaultconfig.Store {
	t.Helper()
	return vaultconfig.NewStore(filepath.Join(t.TempDir(), "vault-config.json"))
}

func testMemDeps(t *testing.T) *MemoryDeps {
	t.Helper()
	return &MemoryDeps{
		Queue:          approval.NewQueue(filepath.Join(t.TempDir(), "approvals.jsonl")),
		VaultClonePath: t.TempDir(),
	}
}

func allowVaultRepoValidation(context.Context, string, string) error { return nil }

func testRoomsDeps(t *testing.T) *RoomsDeps {
	t.Helper()
	return &RoomsDeps{}
}

func testSkillsDeps(t *testing.T) *SkillsDeps {
	t.Helper()
	return &SkillsDeps{Table: skills.New(), BaseDir: filepath.Join(t.TempDir(), "skills")}
}

func testAccountsTable(t *testing.T) *accounts.Table {
	t.Helper()
	return accounts.New()
}

func testAccountAuthDeps(t *testing.T) *AccountAuthDeps {
	t.Helper()
	build := func(ctx context.Context, brand, configDir string) (*exec.Cmd, error) {
		return exec.CommandContext(ctx, "sh", "-c", "exit 0"), nil
	}
	return &AccountAuthDeps{Jobs: accountauth.NewJobTable(build, 5*time.Second), ConfigBaseDir: filepath.Join(t.TempDir(), "accounts")}
}

// testGitRepo makes a real (one-commit) git repo - POST /v1/orchestrate's
// repo_dir needs somewhere real for `git worktree add` to run against.
func testGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
	}
	run("init", "-q")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatalf("write hello.txt: %v", err)
	}
	run("add", "hello.txt")
	run("commit", "-q", "-m", "initial")
	return dir
}

func doRequest(t *testing.T, h http.Handler, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestRouteSuccess(t *testing.T) {
	r := testRouter(t, &fakeExecutor{result: router.Result{Stdout: "hello", ExitCode: 0}})
	h := NewHandler(r, testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodPost, "/v1/route", `{"brand":"claude","prompt":"hi"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	var got routeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.AccountID != "claude-1" || got.Output != "hello" {
		t.Fatalf("got %+v", got)
	}
}

func TestRouteNoAvailableAccountReturns503(t *testing.T) {
	r := testRouter(t, &fakeExecutor{result: router.Result{Stderr: "rate limit", ExitCode: 1}})
	h := NewHandler(r, testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodPost, "/v1/route", `{"brand":"claude","prompt":"hi"}`, nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body=%s", rec.Code, rec.Body.String())
	}
}

func TestRouteMissingPromptReturns400(t *testing.T) {
	r := testRouter(t, &fakeExecutor{})
	h := NewHandler(r, testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodPost, "/v1/route", `{"brand":"claude"}`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
}

// TestRouteAgentTurnRejectsBodyArgs: codex review (gpt-5.6-sol, 2026-09-16)
// - a body could re-widen or extend an agent's resources through args, and
// a deny-list of loader flags goes stale with every CLI release; for agent
// turns the body may carry no args at all (3a, Amadeus#24).
func TestRouteAgentTurnRejectsBodyArgs(t *testing.T) {
	r := testRouter(t, &fakeExecutor{result: router.Result{Stdout: "hello", ExitCode: 0}})
	h := NewHandler(r, testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	for _, args := range []string{
		`["--setting-sources","user"]`,
		`["--mcp-config","/tmp/x.json"]`,
		`["--plugin-dir=/tmp/p"]`,
		`["--chrome"]`,
	} {
		rec := doRequest(t, h, http.MethodPost, "/v1/route", `{"brand":"claude","prompt":"hi","args":`+args+`}`, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("brand-only turn with args %s: status = %d, want 200 (no agent, nothing to protect); body=%s", args, rec.Code, rec.Body.String())
		}
	}
	// No agent table is configured in testRouter, so an agent_id would 400
	// for that reason too - assert on the message to be sure it is the
	// args guard that fired, which runs before Route.
	rec := doRequest(t, h, http.MethodPost, "/v1/route", `{"agent_id":"hera","prompt":"hi","args":["--verbose"]}`, nil)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "not accepted for an agent turn") {
		t.Fatalf("agent turn with args: status = %d, body=%s; want 400 from the args guard", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, h, http.MethodPost, "/v1/route", `{"agent_id":"hera","prompt":"hi","args":[]}`, nil)
	if strings.Contains(rec.Body.String(), "not accepted for an agent turn") {
		t.Fatalf("empty args must not trip the guard: %s", rec.Body.String())
	}
}

func TestRouteInvalidJSONReturns400(t *testing.T) {
	r := testRouter(t, &fakeExecutor{})
	h := NewHandler(r, testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodPost, "/v1/route", `not json`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
}

func TestRouteGetNotAllowed(t *testing.T) {
	r := testRouter(t, &fakeExecutor{})
	h := NewHandler(r, testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodGet, "/v1/route", "", nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405; body=%s", rec.Code, rec.Body.String())
	}
}

func TestVaultConfigSaves(t *testing.T) {
	store := testVaultStore(t)
	r := testRouter(t, &fakeExecutor{})
	h := NewHandler(r, store, "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil,
		WithVaultRepoValidator(allowVaultRepoValidation))

	rec := doRequest(t, h, http.MethodPost, "/v1/config/vault",
		`{"repo_url":"https://github.com/example-owner/pilot-vault.git","oauth_token":"ghu_test"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	cfg, err := store.Load()
	if err != nil {
		t.Fatalf("store.Load: %v", err)
	}
	if cfg == nil || cfg.RepoURL != "https://github.com/example-owner/pilot-vault.git" {
		t.Fatalf("saved config = %+v", cfg)
	}
}

func TestVaultConfigMissingFieldsReturns400(t *testing.T) {
	r := testRouter(t, &fakeExecutor{})
	h := NewHandler(r, testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodPost, "/v1/config/vault", `{"repo_url":"https://github.com/a/b.git"}`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
}

func TestVaultConfigStatusReportsConfiguredState(t *testing.T) {
	store := testVaultStore(t)
	r := testRouter(t, &fakeExecutor{})
	h := NewHandler(r, store, "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil,
		WithVaultRepoValidator(allowVaultRepoValidation))

	before := doRequest(t, h, http.MethodGet, "/v1/config/vault", "", nil)
	if before.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", before.Code, before.Body.String())
	}
	var beforeBody vaultConfigStatusResponse
	if err := json.Unmarshal(before.Body.Bytes(), &beforeBody); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if beforeBody.Configured || beforeBody.RepoURL != "" {
		t.Fatalf("before save: %+v, want {false \"\"}", beforeBody)
	}

	doRequest(t, h, http.MethodPost, "/v1/config/vault",
		`{"repo_url":"https://github.com/example-owner/pilot-vault.git","oauth_token":"ghu_test"}`, nil)

	after := doRequest(t, h, http.MethodGet, "/v1/config/vault", "", nil)
	if strings.Contains(after.Body.String(), "oauth_token") || strings.Contains(after.Body.String(), "ghu_test") {
		t.Fatalf("response leaks oauth token: %s", after.Body.String())
	}
	var afterBody vaultConfigStatusResponse
	if err := json.Unmarshal(after.Body.Bytes(), &afterBody); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !afterBody.Configured || afterBody.RepoURL != "https://github.com/example-owner/pilot-vault.git" {
		t.Fatalf("after save: %+v", afterBody)
	}
}

func TestVaultConfigMethodNotAllowed(t *testing.T) {
	r := testRouter(t, &fakeExecutor{})
	h := NewHandler(r, testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodDelete, "/v1/config/vault", "", nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

func TestAccountsListReportsPoolStatus(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.yaml")
	content := `
accounts:
  - id: claude-1
    brand: claude
    config_env: CLAUDE_CONFIG_DIR
    config_path: /tmp/claude-1
    command: claude
    active: true
  - id: claude-2
    brand: claude
    config_env: CLAUDE_CONFIG_DIR
    config_path: /tmp/claude-2
    command: claude
    active: false
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write accounts.yaml: %v", err)
	}
	pool, err := accounts.Load(path)
	if err != nil {
		t.Fatalf("accounts.Load: %v", err)
	}
	r := router.New(pool, &fakeExecutor{}, receipt.NewWriter(t.TempDir()))
	h := NewHandler(r, testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodGet, "/v1/accounts", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var got []accountStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("len(got) = %d, want 2; body=%s", len(got), rec.Body.String())
	}
	if got[0].ID != "claude-1" || got[0].Brand != "claude" || !got[0].Active || got[0].InCooldown || got[0].CooldownUntil != nil {
		t.Fatalf("got[0] = %+v", got[0])
	}
	if got[1].ID != "claude-2" || got[1].Active {
		t.Fatalf("got[1] = %+v, want inactive claude-2", got[1])
	}
}

func TestAccountsListReflectsCooldownAfterRateLimit(t *testing.T) {
	r := testRouter(t, &fakeExecutor{result: router.Result{Stderr: "rate limit", ExitCode: 1}})
	h := NewHandler(r, testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	doRequest(t, h, http.MethodPost, "/v1/route", `{"brand":"claude","prompt":"hi"}`, nil)

	rec := doRequest(t, h, http.MethodGet, "/v1/accounts", "", nil)
	var got []accountStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got) != 1 || !got[0].InCooldown || got[0].CooldownUntil == nil {
		t.Fatalf("got = %+v, want claude-1 in cooldown with a non-nil CooldownUntil", got)
	}
}

// TestAccountsListMethodNotAllowed covers /v1/accounts's remaining
// disallowed verb - POST became a real operation (account create,
// Amadeus#16), so PATCH (never supported) is what's left to prove 405
// still applies to something.
func TestAccountsListMethodNotAllowed(t *testing.T) {
	r := testRouter(t, &fakeExecutor{})
	h := NewHandler(r, testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodPatch, "/v1/accounts", "", nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

func TestAccountCreatePostWithMissingFieldsReturns400(t *testing.T) {
	r := testRouter(t, &fakeExecutor{})
	h := NewHandler(r, testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodPost, "/v1/accounts", "", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
}

func TestReceiptsTodaySumsRealRoutedRequests(t *testing.T) {
	cost := 0.05
	r := testRouter(t, &fakeExecutor{result: router.Result{Stdout: "hi", ExitCode: 0, CostUSD: &cost}})
	h := NewHandler(r, testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	doRequest(t, h, http.MethodPost, "/v1/route", `{"brand":"claude","prompt":"hi"}`, nil)

	rec := doRequest(t, h, http.MethodGet, "/v1/receipts/today", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var got receipt.Summary
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.AttemptCount != 1 || got.TotalCostUSD != 0.05 {
		t.Fatalf("got = %+v, want AttemptCount=1 TotalCostUSD=0.05", got)
	}
}

func TestReceiptsTodayZeroBeforeAnyRequest(t *testing.T) {
	r := testRouter(t, &fakeExecutor{})
	h := NewHandler(r, testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodGet, "/v1/receipts/today", "", nil)
	var got receipt.Summary
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.AttemptCount != 0 || got.TotalCostUSD != 0 {
		t.Fatalf("got = %+v, want zero-value (no requests yet)", got)
	}
}

func TestReceiptsTodayMethodNotAllowed(t *testing.T) {
	r := testRouter(t, &fakeExecutor{})
	h := NewHandler(r, testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodPost, "/v1/receipts/today", "", nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

func TestReceiptsTodayAttemptsExposeOnlyOrderedAttemptFields(t *testing.T) {
	r := testRouter(t, &fakeExecutor{result: router.Result{ExitCode: 0}})
	legacyJSON, err := json.Marshal(receipt.Receipt{AccountID: "legacy-account"})
	if err != nil {
		t.Fatalf("marshal legacy receipt: %v", err)
	}
	if bytes.Contains(legacyJSON, []byte(`"model"`)) {
		t.Fatalf("legacy receipt unexpectedly writes an empty model: %s", legacyJSON)
	}
	// Just after midnight "three minutes ago" is yesterday, which is rightly
	// left out: the rows are spread over what today has so far.
	now := time.Now()
	earliest := now.Add(-3 * time.Minute)
	if midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()); earliest.Before(midnight) {
		earliest = midnight
	}
	step := now.Sub(earliest) / 3
	if err := r.Receipts().Write(receipt.Receipt{
		Timestamp:    earliest,
		AccountID:    "legacy-account",
		Brand:        "claude",
		Result:       receipt.ResultSuccess,
		ErrorMessage: "must not be returned",
		ToolName:     "Bash",
		ToolInput:    "must not be returned",
		SessionID:    "must-not-be-returned",
	}); err != nil {
		t.Fatalf("write legacy receipt: %v", err)
	}
	if err := r.Receipts().Write(receipt.Receipt{
		Timestamp: earliest.Add(step),
		AccountID: "tool-account",
		Brand:     "claude",
		Result:    receipt.ResultToolCall,
		ToolName:  "Bash",
		ToolInput: "secret tool input",
		SessionID: "tool-session",
	}); err != nil {
		t.Fatalf("write tool receipt: %v", err)
	}
	cost := 0.05
	if err := r.Receipts().Write(receipt.Receipt{
		Timestamp:    earliest.Add(2 * step),
		AccountID:    "codex-account",
		Brand:        "codex",
		Model:        "gpt-5-codex",
		Result:       receipt.ResultRateLimited,
		InputTokens:  10,
		OutputTokens: 4,
		CostUSD:      &cost,
	}); err != nil {
		t.Fatalf("write model receipt: %v", err)
	}
	if _, err := r.Route(context.Background(), router.Request{
		Brand: "claude", Prompt: "hi", Args: []string{"--model", "opus"},
	}); err != nil {
		t.Fatalf("Route: %v", err)
	}

	h := NewHandler(r, testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)
	rec := doRequest(t, h, http.MethodGet, "/v1/receipts/today/attempts", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var got struct {
		Attempts  []map[string]json.RawMessage `json:"attempts"`
		Truncated bool                         `json:"truncated"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Truncated || len(got.Attempts) != 3 {
		t.Fatalf("response has %d attempts, truncated=%v; want 3 and false", len(got.Attempts), got.Truncated)
	}
	decodeString := func(row map[string]json.RawMessage, key string) string {
		t.Helper()
		var value string
		if err := json.Unmarshal(row[key], &value); err != nil {
			t.Fatalf("decode %s: %v", key, err)
		}
		return value
	}
	if got.Attempts[0]["model"] == nil || decodeString(got.Attempts[0], "model") != "" {
		t.Fatalf("legacy model = %s, want empty string", got.Attempts[0]["model"])
	}
	if decodeString(got.Attempts[1], "model") != "gpt-5-codex" || decodeString(got.Attempts[2], "model") != "opus" {
		t.Fatalf("models = %q, %q; want gpt-5-codex then opus", decodeString(got.Attempts[1], "model"), decodeString(got.Attempts[2], "model"))
	}
	if got.Attempts[0]["cost_usd"] == nil || string(got.Attempts[0]["cost_usd"]) != "null" {
		t.Fatalf("legacy cost_usd = %s, want null", got.Attempts[0]["cost_usd"])
	}
	for _, key := range []string{"timestamp", "account_id", "brand", "model", "result", "input_tokens", "output_tokens", "cost_usd"} {
		if _, ok := got.Attempts[0][key]; !ok {
			t.Errorf("attempt is missing required field %q", key)
		}
	}
	for _, row := range got.Attempts {
		if len(row) != 8 {
			t.Errorf("attempt has %d fields, want exactly 8: %v", len(row), row)
		}
		for _, key := range []string{"error_message", "tool_name", "tool_input", "tool_decision", "tool_is_error", "session_id", "agent_id"} {
			if _, ok := row[key]; ok {
				t.Errorf("attempt unexpectedly includes private field %q", key)
			}
		}
	}
	decodeTime := func(row map[string]json.RawMessage) time.Time {
		t.Helper()
		var value time.Time
		if err := json.Unmarshal(row["timestamp"], &value); err != nil {
			t.Fatalf("decode timestamp: %v", err)
		}
		return value
	}
	first := decodeTime(got.Attempts[0])
	second := decodeTime(got.Attempts[1])
	third := decodeTime(got.Attempts[2])
	if first.After(second) || second.After(third) {
		t.Fatalf("timestamps are not ascending: %v, %v, %v", first, second, third)
	}
}

func TestReceiptsTodayAttemptsBoundsRowsAndRequiresGet(t *testing.T) {
	r := testRouter(t, &fakeExecutor{})
	// Anchor rows at local midnight, not time.Now()-N seconds: Write files a
	// receipt under its own timestamp's date, so a run within N seconds after
	// midnight would put rows in yesterday's file and TodayAttempts would see
	// fewer than the limit.
	n := time.Now()
	dayStart := time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, n.Location())
	for i := 0; i <= receipt.TodayAttemptsLimit; i++ {
		if err := r.Receipts().Write(receipt.Receipt{
			Timestamp: dayStart.Add(time.Duration(i) * time.Second),
			AccountID: "claude-1",
			Brand:     "claude",
			Result:    receipt.ResultSuccess,
		}); err != nil {
			t.Fatalf("write receipt %d: %v", i, err)
		}
	}
	h := NewHandler(r, testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)
	rec := doRequest(t, h, http.MethodGet, "/v1/receipts/today/attempts", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var got struct {
		Attempts  []receipt.Attempt `json:"attempts"`
		Truncated bool              `json:"truncated"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got.Attempts) != receipt.TodayAttemptsLimit || !got.Truncated {
		t.Fatalf("attempts=%d truncated=%v, want %d and true", len(got.Attempts), got.Truncated, receipt.TodayAttemptsLimit)
	}
	if got.Attempts[0].Timestamp.Before(dayStart.Add(time.Second)) {
		t.Fatalf("first timestamp = %v, want latest bounded window", got.Attempts[0].Timestamp)
	}
	method := doRequest(t, h, http.MethodPost, "/v1/receipts/today/attempts", "", nil)
	if method.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status = %d, want 405", method.Code)
	}
}

func TestRouteStreamReceiptStoresSelectedModel(t *testing.T) {
	r := testRouter(t, &fakeStreamExecutor{fakeExecutor: fakeExecutor{result: router.Result{ExitCode: 0}}})
	if err := r.RouteStream(context.Background(), router.StreamRequest{
		Brand: "claude", Prompt: "hi", Model: "opus",
	}, func(router.StreamEvent) {}); err != nil {
		t.Fatalf("RouteStream: %v", err)
	}
	attempts, truncated, err := r.Receipts().TodayAttempts()
	if err != nil {
		t.Fatalf("TodayAttempts: %v", err)
	}
	if truncated || len(attempts) != 1 || attempts[0].Model != "opus" {
		t.Fatalf("attempts=%+v truncated=%v, want one opus attempt", attempts, truncated)
	}
}

func TestAccountsUsageJoinsPoolWithReceiptsWithoutInventingQuota(t *testing.T) {
	cost := 0.05
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.yaml")
	content := `
accounts:
  - id: claude-1
    brand: claude
    command: claude
    active: true
  - id: claude-2
    brand: claude
    command: claude
    active: true
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write accounts.yaml: %v", err)
	}
	pool, err := accounts.Load(path)
	if err != nil {
		t.Fatalf("accounts.Load: %v", err)
	}
	r := router.New(pool, &fakeExecutor{result: router.Result{Stdout: "hi", ExitCode: 0, CostUSD: &cost, InputTokens: 3, OutputTokens: 1}}, receipt.NewWriter(t.TempDir()))
	h := NewHandler(r, testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	doRequest(t, h, http.MethodPost, "/v1/route", `{"brand":"claude","prompt":"hi"}`, nil)

	rec := doRequest(t, h, http.MethodGet, "/v1/accounts/usage", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var got accountsUsageResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got.Accounts) < 2 {
		t.Fatalf("accounts = %+v, want the test pool (claude-1, claude-2, …)", got.Accounts)
	}
	var claude1 *accountUsageResponse
	for i := range got.Accounts {
		if got.Accounts[i].ID == "claude-1" {
			claude1 = &got.Accounts[i]
			break
		}
	}
	if claude1 == nil {
		t.Fatalf("claude-1 missing: %+v", got.Accounts)
	}
	if claude1.ProviderQuotaKnown {
		t.Fatal("provider_quota_known = true, want false (no provider quota is exposed)")
	}
	if claude1.AttemptCount != 1 || claude1.CostUSD == nil || *claude1.CostUSD != 0.05 {
		t.Fatalf("claude-1 observed = %+v", claude1)
	}
	if claude1.CooldownKind != "" {
		t.Fatalf("cooldown_kind = %q, want empty when not cooling down", claude1.CooldownKind)
	}

	var claude2 *accountUsageResponse
	for i := range got.Accounts {
		if got.Accounts[i].ID == "claude-2" {
			claude2 = &got.Accounts[i]
			break
		}
	}
	if claude2 == nil || claude2.AttemptCount != 0 || claude2.CostUSD != nil {
		t.Fatalf("claude-2 (no calls today) = %+v, want zero attempts and omitted cost (not $0)", claude2)
	}
}

func TestAccountsUsageOrphanReceiptAndMethodNotAllowed(t *testing.T) {
	r := testRouter(t, &fakeExecutor{})
	if err := r.Receipts().Write(receipt.Receipt{AccountID: "gone-1", Brand: "claude", Result: receipt.ResultSuccess}); err != nil {
		t.Fatalf("Write: %v", err)
	}
	h := NewHandler(r, testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodGet, "/v1/accounts/usage", "", nil)
	var got accountsUsageResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	var orphan *accountUsageResponse
	for i := range got.Accounts {
		if got.Accounts[i].ID == "gone-1" {
			orphan = &got.Accounts[i]
			break
		}
	}
	if orphan == nil || orphan.Active || orphan.AttemptCount != 1 {
		t.Fatalf("orphan = %+v, want inactive gone-1 with 1 attempt", orphan)
	}

	if rec := doRequest(t, h, http.MethodPost, "/v1/accounts/usage", "", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status = %d, want 405", rec.Code)
	}
}

func TestProvidersCatalogIncludesLiveAndComingSoon(t *testing.T) {
	r := testRouter(t, &fakeExecutor{})
	h := NewHandler(r, testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodGet, "/v1/providers", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var got struct {
		Providers []struct {
			ID   string `json:"id"`
			Kind string `json:"kind"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	kinds := map[string]string{}
	for _, p := range got.Providers {
		kinds[p.ID] = p.Kind
	}
	if kinds["claude"] != "cloud_cli" || kinds["codex"] != "cloud_cli" || kinds["ollama"] != "local" {
		t.Fatalf("live kinds = %v", kinds)
	}
	if kinds["copilot"] != "coming_soon" {
		t.Fatalf("copilot kind = %q, want coming_soon", kinds["copilot"])
	}
	if rec := doRequest(t, h, http.MethodPost, "/v1/providers", "", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /v1/providers status = %d, want 405", rec.Code)
	}
}

func TestAccountsUsageLabelsAmadeusCooldownAsEstimate(t *testing.T) {
	r := testRouter(t, &fakeExecutor{result: router.Result{Stderr: "rate limit", ExitCode: 1}})
	h := NewHandler(r, testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)
	doRequest(t, h, http.MethodPost, "/v1/route", `{"brand":"claude","prompt":"hi"}`, nil)

	rec := doRequest(t, h, http.MethodGet, "/v1/accounts/usage", "", nil)
	var got accountsUsageResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got.Accounts) != 1 || !got.Accounts[0].InCooldown || got.Accounts[0].CooldownKind != cooldownKindAmadeusEstimate || got.Accounts[0].CooldownUntil == nil {
		t.Fatalf("got = %+v, want claude-1 in amadeus_estimate cooldown", got.Accounts)
	}
}

func TestVaultSyncStatusNullWhenNothingCloned(t *testing.T) {
	r := testRouter(t, &fakeExecutor{})
	mem := testMemDeps(t)
	if err := os.WriteFile(mem.VaultClonePath+".active-repo", []byte("https://github.com/stale/repo.git"), 0o600); err != nil {
		t.Fatalf("write stale repo marker: %v", err)
	}
	h := NewHandler(r, testVaultStore(t), "", mem, nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodGet, "/v1/vault/sync-status", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var got vaultSyncStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.LastSyncedAt != nil || got.RepoURL != "" {
		t.Fatalf("status = %+v, want no commit time or repo URL when the clone is absent", got)
	}
}

func TestVaultSyncStatusReportsRealCloneCommitTime(t *testing.T) {
	r := testRouter(t, &fakeExecutor{})
	mem := testMemDeps(t)
	mem.VaultClonePath = testGitRepo(t)
	h := NewHandler(r, testVaultStore(t), "", mem, nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodGet, "/v1/vault/sync-status", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var got vaultSyncStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.LastSyncedAt == nil {
		t.Fatal("LastSyncedAt = nil, want the real repo's commit time")
	}
	if time.Since(*got.LastSyncedAt) > time.Hour {
		t.Fatalf("LastSyncedAt = %v, want close to now (testGitRepo just committed)", got.LastSyncedAt)
	}
}

func TestVaultSyncStatusMethodNotAllowed(t *testing.T) {
	r := testRouter(t, &fakeExecutor{})
	h := NewHandler(r, testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodPost, "/v1/vault/sync-status", "", nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

func TestAuthRejectsMissingOrWrongBearerToken(t *testing.T) {
	r := testRouter(t, &fakeExecutor{result: router.Result{Stdout: "hi", ExitCode: 0}})
	h := NewHandler(r, testVaultStore(t), "correct-token", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	noAuth := doRequest(t, h, http.MethodPost, "/v1/route", `{"brand":"claude","prompt":"hi"}`, nil)
	if noAuth.Code != http.StatusUnauthorized {
		t.Fatalf("no-auth status = %d, want 401", noAuth.Code)
	}

	wrongAuth := doRequest(t, h, http.MethodPost, "/v1/route", `{"brand":"claude","prompt":"hi"}`, map[string]string{"Authorization": "Bearer wrong-token"})
	if wrongAuth.Code != http.StatusUnauthorized {
		t.Fatalf("wrong-auth status = %d, want 401", wrongAuth.Code)
	}
}

func TestAuthAcceptsCorrectBearerToken(t *testing.T) {
	r := testRouter(t, &fakeExecutor{result: router.Result{Stdout: "hi", ExitCode: 0}})
	h := NewHandler(r, testVaultStore(t), "correct-token", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodPost, "/v1/route", `{"brand":"claude","prompt":"hi"}`, map[string]string{"Authorization": "Bearer correct-token"})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
}

func TestAuthDisabledWhenTokenEmpty(t *testing.T) {
	r := testRouter(t, &fakeExecutor{result: router.Result{Stdout: "hi", ExitCode: 0}})
	h := NewHandler(r, testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodPost, "/v1/route", `{"brand":"claude","prompt":"hi"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (auth disabled); body=%s", rec.Code, rec.Body.String())
	}
}

func TestMemoryPendingListsProposals(t *testing.T) {
	mem := testMemDeps(t)
	id, err := mem.Queue.Propose(approval.KindVaultWrite, "content")
	if err != nil {
		t.Fatalf("Propose: %v", err)
	}
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", mem, nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodGet, "/v1/memory/pending", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	var got []approval.Proposal
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got) != 1 || got[0].ID != id {
		t.Fatalf("pending = %+v", got)
	}
}

func TestMemoryPendingEmptyListIsJSONArray(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodGet, "/v1/memory/pending", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := rec.Body.String(); got != "[]\n" {
		t.Fatalf("body = %q, want an empty JSON array (not null)", got)
	}
}

func TestMemoryApproveVaultWriteCommitsToClone(t *testing.T) {
	mem := testMemDeps(t)

	// vaultwriter needs a real git repo with a remote to push to.
	bareRepo := filepath.Join(t.TempDir(), "remote.git")
	runGit(t, t.TempDir(), "init", "-q", "--bare", "-b", "main", bareRepo)
	seed := t.TempDir()
	runGit(t, seed, "init", "-q", "-b", "main")
	runGit(t, seed, "config", "user.email", "test@example.com")
	runGit(t, seed, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(seed, "seed.md"), []byte("seed"), 0o644); err != nil {
		t.Fatalf("write seed: %v", err)
	}
	runGit(t, seed, "add", "seed.md")
	runGit(t, seed, "commit", "-q", "-m", "seed")
	runGit(t, seed, "remote", "add", "origin", bareRepo)
	runGit(t, seed, "push", "-q", "origin", "main")
	runGit(t, t.TempDir(), "clone", "-q", bareRepo, mem.VaultClonePath)
	runGit(t, mem.VaultClonePath, "config", "user.email", "test@example.com")
	runGit(t, mem.VaultClonePath, "config", "user.name", "Test")
	configureTestReadyVaultClone(t, mem)

	id, err := mem.Queue.Propose(approval.KindVaultWrite, "---\ntype: devlog\n---\n\nözet")
	if err != nil {
		t.Fatalf("Propose: %v", err)
	}

	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", mem, nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)
	rec := doRequest(t, h, http.MethodPost, "/v1/memory/approve", `{"id":"`+id+`"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	entries, err := os.ReadDir(filepath.Join(mem.VaultClonePath, "Dev Logs"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("Dev Logs/ entries = %v, err=%v, want exactly one written file", entries, err)
	}
	if len(mem.Queue.Pending()) != 0 {
		t.Fatalf("Pending() should be empty after approval, got %+v", mem.Queue.Pending())
	}
}

func TestMemoryApproveVaultWriteFailureLeavesProposalPendingForRetry(t *testing.T) {
	mem := testMemDeps(t) // VaultClonePath is a plain temp dir, not a git repo - Write will fail
	mem.Syncer = &fakeMemorySyncer{readyClonePath: mem.VaultClonePath}
	id, err := mem.Queue.Propose(approval.KindVaultWrite, "content")
	if err != nil {
		t.Fatalf("Propose: %v", err)
	}

	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", mem, nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)
	rec := doRequest(t, h, http.MethodPost, "/v1/memory/approve", `{"id":"`+id+`"}`, nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 (write failure); body=%s", rec.Code, rec.Body.String())
	}

	pending := mem.Queue.Pending()
	if len(pending) != 1 || pending[0].ID != id {
		t.Fatalf("Pending() after failed write = %+v, want the proposal still pending and retryable", pending)
	}
}

func TestMemoryRejectDoesNotWriteToVault(t *testing.T) {
	mem := testMemDeps(t)
	id, _ := mem.Queue.Propose(approval.KindVaultWrite, "content")

	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", mem, nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)
	rec := doRequest(t, h, http.MethodPost, "/v1/memory/reject", `{"id":"`+id+`"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	if _, err := os.Stat(filepath.Join(mem.VaultClonePath, "Dev Logs")); !os.IsNotExist(err) {
		t.Fatalf("Dev Logs/ should not exist - a rejected proposal must never reach vaultwriter")
	}
}

func TestMemoryDecideUnknownIDReturns404(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)
	rec := doRequest(t, h, http.MethodPost, "/v1/memory/approve", `{"id":"does-not-exist"}`, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404; body=%s", rec.Code, rec.Body.String())
	}
}

func TestRouteWithAgentIDResolvesBrand(t *testing.T) {
	r := testRouter(t, &fakeExecutor{result: router.Result{Stdout: "hi", ExitCode: 0}}, router.WithAgents(testAgentsTable(t)))
	h := NewHandler(r, testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodPost, "/v1/route", `{"agent_id":"hera","prompt":"hi"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var resp routeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.AccountID != "claude-1" {
		t.Fatalf("AccountID = %q, want claude-1 (agent_id=hera resolves to brand claude)", resp.AccountID)
	}
}

func TestRouteUnknownAgentIDReturns400(t *testing.T) {
	r := testRouter(t, &fakeExecutor{}, router.WithAgents(testAgentsTable(t)))
	h := NewHandler(r, testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodPost, "/v1/route", `{"agent_id":"does-not-exist","prompt":"hi"}`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
}

func TestAgentsListsConfiguredRoster(t *testing.T) {
	r := testRouter(t, &fakeExecutor{}, router.WithAgents(testAgentsTable(t)))
	h := NewHandler(r, testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodGet, "/v1/agents", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var got []agentResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("agents = %+v, want exactly 1 (hera)", got)
	}
	if got[0].ID != "hera" || got[0].Name != "Hera" || got[0].Brand != "claude" {
		t.Fatalf("agents[0] = %+v, want id=hera name=Hera brand=claude", got[0])
	}
	if got[0].Running == nil || len(got[0].Running) != 0 {
		t.Fatalf("agents[0].Running = %v, want empty non-nil slice (no instance running)", got[0].Running)
	}
}

func TestAgentsIncludesRunningInstance(t *testing.T) {
	r := testRouter(t, &fakeExecutor{}, router.WithAgents(testAgentsTable(t)))
	h := NewHandler(r, testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	// Simulate an in-flight agent run (what Route does internally while a
	// CLI subprocess is executing) without needing real subprocess timing.
	r.Instances().Add(router.Instance{SessionID: "sess-1", AgentID: "hera", AgentName: "Hera"})
	r.Instances().Update("sess-1", "claude-1", "claude")

	rec := doRequest(t, h, http.MethodGet, "/v1/agents", "", nil)
	var got []agentResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got) != 1 || len(got[0].Running) != 1 {
		t.Fatalf("agents = %+v, want hera with exactly 1 running instance", got)
	}
	running := got[0].Running[0]
	if running.SessionID != "sess-1" || running.AccountID != "claude-1" || running.Brand != "claude" {
		t.Fatalf("running = %+v, want session_id=sess-1 account_id=claude-1 brand=claude", running)
	}

	r.Instances().Delete("sess-1")
	rec = doRequest(t, h, http.MethodGet, "/v1/agents", "", nil)
	got = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got[0].Running) != 0 {
		t.Fatalf("agents[0].Running = %v, want empty after Delete (heartbeat: gone once the run ends)", got[0].Running)
	}
}

func TestAgentsEmptyRosterWhenNoAgentTableConfigured(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodGet, "/v1/agents", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Body.String(); got != "[]\n" {
		t.Fatalf("body = %q, want %q (empty array, not null)", got, "[]\n")
	}
}

func TestTaskVerificationProfilesListsSafeSelectionMetadata(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil,
		testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil,
		WithTaskVerificationProfiles([]taskrunner.VerificationPolicy{{
			ID: "code-safe", AgentID: "coder", ChangedFiles: []string{"value.txt"},
			TestCommand: []string{"/bin/sh", "secret-argument"},
		}}))

	rec := doRequest(t, h, http.MethodGet, "/v1/task-verification-profiles", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Body.String(); !strings.Contains(got, `"id":"code-safe"`) ||
		!strings.Contains(got, `"agent_id":"coder"`) || strings.Contains(got, "secret-argument") {
		t.Fatalf("body = %s", got)
	}
}

func TestTaskVerificationWorktreeCleanupUsesOnlyPathTaskID(t *testing.T) {
	var cleaned int64
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil,
		testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil,
		WithTaskVerificationWorktreeCleanup(func(_ context.Context, taskID int64) error {
			cleaned = taskID
			return nil
		}))

	rec := doRequest(t, h, http.MethodDelete, "/v1/task-verification-worktrees/73", "", nil)
	if rec.Code != http.StatusNoContent || cleaned != 73 {
		t.Fatalf("status = %d, cleaned = %d, body = %s", rec.Code, cleaned, rec.Body.String())
	}
	rec = doRequest(t, h, http.MethodDelete, "/v1/task-verification-worktrees/not-an-id", "", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body = %s", rec.Code, rec.Body.String())
	}
}

func TestAgentsMethodNotAllowed(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	// POST is now a valid create operation on /v1/agents (Amadeus#9) - DELETE
	// on the collection (no {id}) is the one that's genuinely unsupported.
	rec := doRequest(t, h, http.MethodDelete, "/v1/agents", "", nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405; body=%s", rec.Code, rec.Body.String())
	}
}

func TestAgentCreate(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	body := `{"id":"sage","name":"Sage","persona":"calm planner","task":"CEO","brand":"claude","extra_args":["--model","opus"]}`
	rec := doRequest(t, h, http.MethodPost, "/v1/agents", body, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, want 201; body=%s", rec.Code, rec.Body.String())
	}

	rec = doRequest(t, h, http.MethodGet, "/v1/agents", "", nil)
	if !strings.Contains(rec.Body.String(), `"id":"sage"`) {
		t.Fatalf("GET /v1/agents after create = %s, want it to contain the new agent", rec.Body.String())
	}
}

func TestAgentCreateDuplicate(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	body := `{"id":"hera","name":"Hera 2","brand":"claude"}`
	rec := doRequest(t, h, http.MethodPost, "/v1/agents", body, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409 (hera is already in testAgentsTable); body=%s", rec.Code, rec.Body.String())
	}
}

func TestAgentCreateMissingField(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodPost, "/v1/agents", `{"id":"new-agent","name":"New"}`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (missing brand); body=%s", rec.Code, rec.Body.String())
	}
}

func TestAgentUpdate(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	body := `{"name":"Hera Renamed","persona":"still playful","task":"coder","brand":"codex"}`
	rec := doRequest(t, h, http.MethodPut, "/v1/agents/hera", body, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("update status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"name":"Hera Renamed"`) {
		t.Fatalf("update response = %s, want it to reflect the new name", rec.Body.String())
	}

	rec = doRequest(t, h, http.MethodGet, "/v1/agents", "", nil)
	if !strings.Contains(rec.Body.String(), `"name":"Hera Renamed"`) {
		t.Fatalf("GET /v1/agents after update = %s, want it to reflect the new name", rec.Body.String())
	}
}

// TestAgentCreateAndUpdateRoundTripAccountIDAndFlags is the regression test
// for a real bug (Amadeus#20, 2026-09-01): handleAgentCreate/handleAgentUpdate
// used to rebuild agents.Agent from agentWriteRequest without AccountID/
// AllowLocalFallback at all, so ANY update through the API silently zeroed an
// existing agent's account pin - e.g. renaming Crook would have dropped its
// ollama-qwen3-8b pin with no warning.
func TestAgentCreateAndUpdateRoundTripAccountIDAndFlags(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	body := `{"id":"sage","name":"Sage","brand":"ollama","account_id":"ollama-qwen3-8b","allow_local_fallback":true}`
	rec := doRequest(t, h, http.MethodPost, "/v1/agents", body, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, want 201; body=%s", rec.Code, rec.Body.String())
	}
	created := rec.Body.String()
	for _, want := range []string{`"account_id":"ollama-qwen3-8b"`, `"allow_local_fallback":true`} {
		if !strings.Contains(created, want) {
			t.Fatalf("create response = %s, want it to contain %s", created, want)
		}
	}

	// An update that re-sends the same account_id/flags (the real client's
	// contract - dashboard-backend always echoes the agent's current full
	// state back on write, same pattern skill_ids already uses) must keep
	// them, not just an update that happens to omit them.
	update := `{"name":"Sage Renamed","brand":"ollama","account_id":"ollama-qwen3-8b","allow_local_fallback":true}`
	rec = doRequest(t, h, http.MethodPut, "/v1/agents/sage", update, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("update status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	updated := rec.Body.String()
	for _, want := range []string{`"name":"Sage Renamed"`, `"account_id":"ollama-qwen3-8b"`, `"allow_local_fallback":true`} {
		if !strings.Contains(updated, want) {
			t.Fatalf("update response = %s, want it to contain %s", updated, want)
		}
	}
}

func TestAgentUpdateUnknown(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodPut, "/v1/agents/does-not-exist", `{"name":"X","brand":"claude"}`, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404; body=%s", rec.Code, rec.Body.String())
	}
}

func TestAgentDelete(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodDelete, "/v1/agents/hera", "", nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete status = %d, want 204; body=%s", rec.Code, rec.Body.String())
	}

	rec = doRequest(t, h, http.MethodGet, "/v1/agents", "", nil)
	if strings.Contains(rec.Body.String(), `"id":"hera"`) {
		t.Fatalf("GET /v1/agents after delete = %s, want hera to be gone", rec.Body.String())
	}
}

// testAccountsTableSeeded returns an accounts.Table pre-populated with one
// local account ("ollama-1") - the accounts-CRUD mirror of testAgentsTable's
// seeded "hera".
func testAccountsTableSeeded(t *testing.T) *accounts.Table {
	t.Helper()
	table := accounts.New()
	if err := table.Add(accounts.Account{ID: "ollama-1", Brand: "ollama", Command: "ollama", Model: "qwen3:8b", Local: true, Active: true}); err != nil {
		t.Fatalf("seed Add: %v", err)
	}
	return table
}

func TestAccountCreate(t *testing.T) {
	accountTable := testAccountsTable(t)
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), accountTable, testAccountAuthDeps(t), nil)

	body := `{"id":"ollama-2","brand":"ollama","command":"ollama","model":"qwen2.5:7b","local":true,"active":true}`
	rec := doRequest(t, h, http.MethodPost, "/v1/accounts", body, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, want 201; body=%s", rec.Code, rec.Body.String())
	}
	if _, ok := accountTable.Resolve("ollama-2"); !ok {
		t.Fatal("Resolve(ollama-2) after create: not found in the live table")
	}
}

func TestAccountCreateDuplicate(t *testing.T) {
	accountTable := testAccountsTableSeeded(t)
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), accountTable, testAccountAuthDeps(t), nil)

	body := `{"id":"ollama-1","brand":"ollama","command":"ollama"}`
	rec := doRequest(t, h, http.MethodPost, "/v1/accounts", body, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409 (ollama-1 already seeded); body=%s", rec.Code, rec.Body.String())
	}
}

func TestAccountUpdate(t *testing.T) {
	accountTable := testAccountsTableSeeded(t)
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), accountTable, testAccountAuthDeps(t), nil)

	body := `{"brand":"ollama","command":"ollama","model":"qwen3:8b","local":true,"active":false}`
	rec := doRequest(t, h, http.MethodPut, "/v1/accounts/ollama-1", body, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("update status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	a, ok := accountTable.Resolve("ollama-1")
	if !ok || a.Active {
		t.Fatalf("ollama-1 after update = %+v (ok=%v), want Active=false", a, ok)
	}
}

func TestAccountUpdateUnknown(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodPut, "/v1/accounts/does-not-exist", `{"brand":"ollama","command":"ollama"}`, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404; body=%s", rec.Code, rec.Body.String())
	}
}

func TestAccountDelete(t *testing.T) {
	accountTable := testAccountsTableSeeded(t)
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), accountTable, testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodDelete, "/v1/accounts/ollama-1", "", nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete status = %d, want 204; body=%s", rec.Code, rec.Body.String())
	}
	if _, ok := accountTable.Resolve("ollama-1"); ok {
		t.Fatal("Resolve(ollama-1) after delete: still found")
	}
}

func TestAccountDeleteUnknown(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodDelete, "/v1/accounts/does-not-exist", "", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404; body=%s", rec.Code, rec.Body.String())
	}
}

func TestAccountLoginStartAndPoll(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodPost, "/v1/accounts/login", `{"account_id":"claude-3","brand":"claude"}`, nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("start status = %d, want 202; body=%s", rec.Code, rec.Body.String())
	}
	var started accountLoginJobResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &started); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if started.SessionID == "" || started.AccountID != "claude-3" {
		t.Fatalf("started job = %+v, want a non-empty session_id and account_id=claude-3", started)
	}

	rec = doRequest(t, h, http.MethodGet, "/v1/accounts/login/"+started.SessionID, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("poll status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
}

func TestAccountLoginStartMissingFieldReturns400(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodPost, "/v1/accounts/login", `{"brand":"claude"}`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (missing account_id); body=%s", rec.Code, rec.Body.String())
	}
}

// The login writes into <base>/<account_id> and reports that exact path -
// the same directory every consumer of the account later derives (H1).
func TestAccountLoginUsesTheDerivedConfigDir(t *testing.T) {
	deps := testAccountAuthDeps(t)
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), deps, nil)

	rec := doRequest(t, h, http.MethodPost, "/v1/accounts/login", `{"account_id":"claude-3","brand":"claude"}`, nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202; body=%s", rec.Code, rec.Body.String())
	}
	var started accountLoginJobResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &started); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if want := filepath.Join(deps.ConfigBaseDir, "claude-3"); started.ConfigDir != want {
		t.Fatalf("config_dir = %q, want %q", started.ConfigDir, want)
	}
}

// An account_id is a path component, not a path: Start would otherwise
// MkdirAll anywhere the gateway can write.
func TestAccountLoginRejectsTraversingAccountID(t *testing.T) {
	deps := testAccountAuthDeps(t)
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), deps, nil)

	escaped := filepath.Join(filepath.Dir(deps.ConfigBaseDir), "escaped")
	for _, id := range []string{"../escaped", "sub/claude-3", ".."} {
		rec := doRequest(t, h, http.MethodPost, "/v1/accounts/login", `{"account_id":"`+id+`","brand":"claude"}`, nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("account_id %q: status = %d, want 400; body=%s", id, rec.Code, rec.Body.String())
		}
	}
	if _, err := os.Stat(escaped); err == nil {
		t.Fatalf("%s was created outside the config base dir", escaped)
	}
}

func TestAccountLoginPollUnknownSessionReturns404(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodGet, "/v1/accounts/login/does-not-exist", "", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404; body=%s", rec.Code, rec.Body.String())
	}
}

func TestAccountLoginSecondStartWhileRunningReturns409(t *testing.T) {
	// A slow-exiting fake subprocess so the first job is still verifiably
	// "running" when the second Start is attempted immediately after -
	// testAccountAuthDeps's instant `exit 0` risks a real race here.
	slowBuild := func(ctx context.Context, brand, configDir string) (*exec.Cmd, error) {
		return exec.CommandContext(ctx, "sh", "-c", "sleep 5"), nil
	}
	deps := &AccountAuthDeps{Jobs: accountauth.NewJobTable(slowBuild, 5*time.Second), ConfigBaseDir: filepath.Join(t.TempDir(), "accounts")}
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), deps, nil)

	rec := doRequest(t, h, http.MethodPost, "/v1/accounts/login", `{"account_id":"claude-3","brand":"claude"}`, nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("first start status = %d, want 202; body=%s", rec.Code, rec.Body.String())
	}

	rec = doRequest(t, h, http.MethodPost, "/v1/accounts/login", `{"account_id":"codex-2","brand":"codex"}`, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("second start status = %d, want 409; body=%s", rec.Code, rec.Body.String())
	}
}

func TestAccountLoginCancel(t *testing.T) {
	// A slow-exiting fake subprocess - unlike testAccountAuthDeps's instant
	// `exit 0`, so there's still something running for Cancel to actually
	// catch (otherwise the job may have already finished before Cancel runs).
	slowBuild := func(ctx context.Context, brand, configDir string) (*exec.Cmd, error) {
		return exec.CommandContext(ctx, "sh", "-c", "sleep 5"), nil
	}
	deps := &AccountAuthDeps{Jobs: accountauth.NewJobTable(slowBuild, 5*time.Second), ConfigBaseDir: filepath.Join(t.TempDir(), "accounts")}
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), deps, nil)

	rec := doRequest(t, h, http.MethodPost, "/v1/accounts/login", `{"account_id":"claude-3","brand":"claude"}`, nil)
	var started accountLoginJobResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &started); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	rec = doRequest(t, h, http.MethodPost, "/v1/accounts/login/"+started.SessionID+"/cancel", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var cancelled accountLoginJobResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &cancelled); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if cancelled.Status != "cancelled" {
		t.Fatalf("Status = %q, want cancelled", cancelled.Status)
	}
}

func TestAccountLoginCodeReachesTheWaitingLogin(t *testing.T) {
	build := func(ctx context.Context, brand, configDir string) (*exec.Cmd, error) {
		return exec.CommandContext(ctx, "sh", "-c", `echo "https://claude.ai/oauth/authorize?abc"; read code; test "$code" = "abcd#efgh"`), nil
	}
	deps := &AccountAuthDeps{Jobs: accountauth.NewJobTable(build, 5*time.Second), ConfigBaseDir: filepath.Join(t.TempDir(), "accounts")}
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), deps, nil)

	var job accountLoginJobResponse
	read := func(rec *httptest.ResponseRecorder) {
		t.Helper()
		if err := json.Unmarshal(rec.Body.Bytes(), &job); err != nil {
			t.Fatal(err)
		}
	}
	read(doRequest(t, h, http.MethodPost, "/v1/accounts/login", `{"account_id":"claude-3","brand":"claude"}`, nil))
	at := "/v1/accounts/login/" + job.SessionID
	for end := time.Now().Add(3 * time.Second); !job.NeedsCode; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("needs_code never came")
		}
		read(doRequest(t, h, http.MethodGet, at, "", nil))
	}
	for _, c := range []struct {
		path, body string
		want       int
	}{
		{at, `{"code":"abcd"}`, http.StatusBadRequest},
		{at, `nope`, http.StatusBadRequest},
		{"/v1/accounts/login/other", `{"code":"abcd#efgh"}`, http.StatusNotFound},
		{at, `{"code":"abcd#efgh"}`, http.StatusOK},
	} {
		if rec := doRequest(t, h, http.MethodPost, c.path+"/code", c.body, nil); rec.Code != c.want {
			t.Fatalf("%s: status %d, want %d: %s", c.body, rec.Code, c.want, rec.Body.String())
		}
	}
	for end := time.Now().Add(3 * time.Second); job.Status != "done"; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("status %q", job.Status)
		}
		read(doRequest(t, h, http.MethodGet, at, "", nil))
	}
	if rec := doRequest(t, h, http.MethodPost, at+"/code", `{"code":"abcd#efgh"}`, nil); rec.Code != http.StatusConflict {
		t.Fatalf("after the end: %d", rec.Code)
	}
}

func TestAccountLoginCancelUnknownSessionReturns404(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodPost, "/v1/accounts/login/does-not-exist/cancel", "", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404; body=%s", rec.Code, rec.Body.String())
	}
}

func TestCORSHeadersOnRealResponse(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	req := httptest.NewRequest(http.MethodGet, "/v1/agents", nil)
	req.Header.Set("Origin", "http://localhost:5183")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "http://localhost:5183" {
		t.Fatalf("Access-Control-Allow-Origin = %q, want the request's Origin reflected back", got)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (CORS headers must not block the real response)", rec.Code)
	}
}

func TestCORSAllowlistOnlyReflectsListedOrigin(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t),
		testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil,
		WithAllowedOrigins([]string{"https://dashboard.example.com", "null"}))

	for _, tc := range []struct {
		origin string
		want   string
	}{
		{"https://dashboard.example.com", "https://dashboard.example.com"},
		{"null", "null"},
		{"https://evil.example.com", ""},
	} {
		req := httptest.NewRequest(http.MethodGet, "/v1/agents", nil)
		req.Header.Set("Origin", tc.origin)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != tc.want {
			t.Errorf("Origin %q: Access-Control-Allow-Origin = %q, want %q", tc.origin, got, tc.want)
		}
	}
}

func TestCORSNoneNeverAllowsAnOrigin(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t),
		testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil,
		WithAllowedOrigins([]string{"none"}))

	for _, tc := range []struct {
		method, origin string
	}{
		{http.MethodGet, "https://dashboard.example.com"},
		{http.MethodGet, "null"},
		{http.MethodGet, "http://localhost:5183"},
		{http.MethodGet, "none"},
		{http.MethodOptions, "https://dashboard.example.com"},
	} {
		req := httptest.NewRequest(tc.method, "/v1/agents", nil)
		req.Header.Set("Origin", tc.origin)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
			t.Errorf("%s Origin %q: Access-Control-Allow-Origin = %q, want empty", tc.method, tc.origin, got)
		}
	}
}

func TestCORSPreflightOptions(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	req := httptest.NewRequest(http.MethodOptions, "/v1/agents", nil)
	req.Header.Set("Origin", "http://localhost:5183")
	req.Header.Set("Access-Control-Request-Method", "POST")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("OPTIONS status = %d, want 204", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Methods"); got == "" {
		t.Fatal("Access-Control-Allow-Methods header missing on preflight response")
	}
}

func TestAgentDeleteUnknown(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodDelete, "/v1/agents/does-not-exist", "", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404; body=%s", rec.Code, rec.Body.String())
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v (dir=%s): %v (%s)", args, dir, err, out)
	}
}

func TestUserProfileEndpoint(t *testing.T) {
	store := agents.NewUserProfileStore(filepath.Join(t.TempDir(), "user-profile.json"))
	handler := NewHandler(
		testRouter(t, &fakeExecutor{}), testVaultStore(t), "profile-test-token",
		testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil,
		WithUserProfileStore(store),
	)

	doProfileRequest := func(method string, body []byte, authorized bool) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "/v1/profile", bytes.NewReader(body))
		if authorized {
			req.Header.Set("Authorization", "Bearer profile-test-token")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	if got := doProfileRequest(http.MethodGet, nil, false).Code; got != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET status = %d, want 401", got)
	}
	get := doProfileRequest(http.MethodGet, nil, true)
	if get.Code != http.StatusOK {
		t.Fatalf("empty GET status = %d, want 200: %s", get.Code, get.Body)
	}
	var saved agents.UserProfile
	if err := json.Unmarshal(get.Body.Bytes(), &saved); err != nil || saved != (agents.UserProfile{}) {
		t.Fatalf("empty GET profile = (%+v, %v), want empty profile", saved, err)
	}

	want := agents.UserProfile{
		FullName: "Ada Example", Nickname: "Ada", WorkDescription: "Research",
		Instructions: "Use concise answers.",
	}
	body, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("Marshal(profile): %v", err)
	}
	put := doProfileRequest(http.MethodPut, body, true)
	if put.Code != http.StatusOK {
		t.Fatalf("PUT status = %d, want 200: %s", put.Code, put.Body)
	}
	if err := json.Unmarshal(put.Body.Bytes(), &saved); err != nil || saved != want {
		t.Fatalf("PUT profile = (%+v, %v), want %+v", saved, err, want)
	}
	get = doProfileRequest(http.MethodGet, nil, true)
	if get.Code != http.StatusOK {
		t.Fatalf("saved GET status = %d, want 200: %s", get.Code, get.Body)
	}
	if err := json.Unmarshal(get.Body.Bytes(), &saved); err != nil || saved != want {
		t.Fatalf("saved GET profile = (%+v, %v), want %+v", saved, err, want)
	}

	tooLong, err := json.Marshal(agents.UserProfile{FullName: strings.Repeat("A", agents.MaxUserProfileFullName+1)})
	if err != nil {
		t.Fatalf("Marshal(over-limit profile): %v", err)
	}
	if got := doProfileRequest(http.MethodPut, tooLong, true).Code; got != http.StatusBadRequest {
		t.Fatalf("over-limit PUT status = %d, want 400", got)
	}
	get = doProfileRequest(http.MethodGet, nil, true)
	if err := json.Unmarshal(get.Body.Bytes(), &saved); err != nil || saved != want {
		t.Fatalf("profile after rejected PUT = (%+v, %v), want previous profile %+v", saved, err, want)
	}
}
