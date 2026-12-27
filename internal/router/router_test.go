package router

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/receipt"
	"amadeus/internal/roles"
)

// fakeExecutor scripts a canned Result (or error) per account ID, and
// records the order accounts were invoked in (and the args each call got).
type fakeExecutor struct {
	byAccount  map[string]Result
	errs       map[string]error
	calls      []string
	argCalls   [][]string
	dirCalls   []string
	agentsSeen []*agents.Agent
}

func (f *fakeExecutor) Run(_ context.Context, a accounts.Account, _ string, args []string, workDir string, agent *agents.Agent) (Result, error) {
	f.calls = append(f.calls, a.ID)
	f.argCalls = append(f.argCalls, args)
	f.dirCalls = append(f.dirCalls, workDir)
	f.agentsSeen = append(f.agentsSeen, cloneAgent(agent))
	if err, ok := f.errs[a.ID]; ok {
		return Result{}, err
	}
	return f.byAccount[a.ID], nil
}

func cloneAgent(agent *agents.Agent) *agents.Agent {
	if agent == nil {
		return nil
	}
	copy := *agent
	return &copy
}

// withTestCodexHome gives a Router the accounts config base dir the real
// gateway always passes (-accounts-config-base-dir, main.go), with a
// derived home for testPool's codex-1 so codex candidates can have their
// per-agent profile written - since 3a-2 a codex candidate without a
// resolvable CODEX_HOME is skipped, not run.
func withTestCodexHome(t *testing.T) Option {
	t.Helper()
	base := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "codex-1"), 0o755); err != nil {
		t.Fatalf("mkdir codex home: %v", err)
	}
	return WithAccountsConfigBaseDir(base)
}

func testPool(t *testing.T) *accounts.Table {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.yaml")
	// Amadeus#27 6h: real (if empty) directories, not merely plausible-
	// looking strings - Router.candidates() now checks ResolveConfigDir
	// before ever offering a non-local account as a candidate, so a test
	// combining this pool with an accounts-config-base-dir option (e.g.
	// withTestCodexHome) must not have claude-1/claude-2/codex-1
	// spuriously filtered out just because config_path was never a
	// directory that actually exists on disk.
	claude1Dir := filepath.Join(dir, "claude-1")
	claude2Dir := filepath.Join(dir, "claude-2")
	codex1Dir := filepath.Join(dir, "codex-1")
	for _, d := range []string{claude1Dir, claude2Dir, codex1Dir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	content := fmt.Sprintf(`
accounts:
  - id: claude-1
    brand: claude
    config_env: CLAUDE_CONFIG_DIR
    config_path: %s
    command: claude
    active: true
  - id: claude-2
    brand: claude
    config_env: CLAUDE_CONFIG_DIR
    config_path: %s
    command: claude
    active: true
  - id: codex-1
    brand: codex
    config_env: CODEX_HOME
    config_path: %s
    command: codex
    active: true
`, claude1Dir, claude2Dir, codex1Dir)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write accounts.yaml: %v", err)
	}
	p, err := accounts.Load(path)
	if err != nil {
		t.Fatalf("accounts.Load: %v", err)
	}
	return p
}

func readReceiptLines(t *testing.T, dir string) []receipt.Receipt {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir %s: %v", dir, err)
	}
	var out []receipt.Receipt
	for _, e := range entries {
		f, err := os.Open(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("open %s: %v", e.Name(), err)
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			var r receipt.Receipt
			if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
				t.Fatalf("unmarshal receipt: %v", err)
			}
			out = append(out, r)
		}
		f.Close()
	}
	return out
}

// A CLI that ran and exited non-zero for a reason other than a rate limit is
// a failed run. Route still returns its output (the caller decides what to do
// with it), but nothing downstream may read that Response as a success: the
// receipt says error and Diagnostic says why (QA-2).
func TestRouteNonZeroExitIsAFailedRunWithDiagnostic(t *testing.T) {
	pool := testPool(t)
	exec := &fakeExecutor{byAccount: map[string]Result{
		"claude-1": {Stdout: "yarım cevap", Stderr: `login failed: token="alpha beta"`, ExitCode: 1},
	}}
	receiptDir := t.TempDir()
	r := New(pool, exec, receipt.NewWriter(receiptDir))

	resp, err := r.Route(context.Background(), Request{Brand: "claude", Prompt: "hi"})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if resp.ExitCode != 1 || resp.Output != "yarım cevap" {
		t.Fatalf("resp = %+v", resp)
	}
	if !strings.Contains(resp.Diagnostic, "exit code 1") || !strings.Contains(resp.Diagnostic, "login failed") {
		t.Fatalf("Diagnostic = %q", resp.Diagnostic)
	}
	if strings.Contains(resp.Diagnostic, "alpha beta") {
		t.Fatalf("Diagnostic leaked the secret: %q", resp.Diagnostic)
	}
	if len(exec.calls) != 1 {
		t.Fatalf("calls = %v, want no failover for a non-rate-limit exit", exec.calls)
	}

	receipts := readReceiptLines(t, receiptDir)
	if len(receipts) != 1 || receipts[0].Result != receipt.ResultError {
		t.Fatalf("receipts = %+v, want 1 error receipt", receipts)
	}
	if receipts[0].ErrorMessage != resp.Diagnostic {
		t.Fatalf("receipt %q vs response %q differ", receipts[0].ErrorMessage, resp.Diagnostic)
	}
}

func TestRouteSuccessFirstTry(t *testing.T) {
	pool := testPool(t)
	exec := &fakeExecutor{byAccount: map[string]Result{
		"claude-1": {Stdout: "hello", ExitCode: 0},
	}}
	receiptDir := t.TempDir()
	r := New(pool, exec, receipt.NewWriter(receiptDir))

	resp, err := r.Route(context.Background(), Request{Brand: "claude", Prompt: "hi"})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if resp.AccountID != "claude-1" {
		t.Fatalf("AccountID = %q, want claude-1", resp.AccountID)
	}
	if len(exec.calls) != 1 {
		t.Fatalf("calls = %v, want exactly [claude-1]", exec.calls)
	}

	receipts := readReceiptLines(t, receiptDir)
	if len(receipts) != 1 || receipts[0].Result != receipt.ResultSuccess {
		t.Fatalf("receipts = %+v, want 1 success receipt", receipts)
	}
}

func TestRouteFailoverSameBrandFirst(t *testing.T) {
	pool := testPool(t)
	exec := &fakeExecutor{byAccount: map[string]Result{
		"claude-1": {Stderr: "429 rate limit exceeded", ExitCode: 1},
		"claude-2": {Stdout: "hello from claude-2", ExitCode: 0},
	}}
	receiptDir := t.TempDir()
	r := New(pool, exec, receipt.NewWriter(receiptDir))

	resp, err := r.Route(context.Background(), Request{Brand: "claude", Prompt: "hi"})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if resp.AccountID != "claude-2" {
		t.Fatalf("AccountID = %q, want claude-2 (failover within brand)", resp.AccountID)
	}
	if got, want := exec.calls, []string{"claude-1", "claude-2"}; !equalSlices(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}

	receipts := readReceiptLines(t, receiptDir)
	if len(receipts) != 2 {
		t.Fatalf("receipts = %+v, want 2 entries", receipts)
	}
	if receipts[0].Result != receipt.ResultRateLimited || receipts[0].AccountID != "claude-1" {
		t.Fatalf("first receipt = %+v, want rate_limited for claude-1", receipts[0])
	}
	if receipts[1].Result != receipt.ResultSuccess || receipts[1].AccountID != "claude-2" {
		t.Fatalf("second receipt = %+v, want success for claude-2", receipts[1])
	}
}

// Amadeus#27 1a: "failover yalnız aynı provider'ın hesapları arasında olur,
// hesaplar tükenince başka provider'a geçilmez" - reversing #1's own
// earlier "aynı marka → herhangi bir marka" decision (docs/specs/
// 01-provider-coklu-hesap.md's own "Çelişki" note). A brand-specific
// request whose own accounts are all rate-limited must return
// ErrNoAvailableAccount, never reach a different brand's account - codex-1
// must not even be attempted.
func TestRouteNeverCrossesBrandsWhenBrandExhausted(t *testing.T) {
	pool := testPool(t)
	exec := &fakeExecutor{byAccount: map[string]Result{
		"claude-1": {Stderr: "rate limit", ExitCode: 1},
		"claude-2": {Stderr: "quota exceeded", ExitCode: 1},
		"codex-1":  {Stdout: "must not run", ExitCode: 0},
	}}
	receiptDir := t.TempDir()
	// Amadeus#27 1b review finding: a 20ms ctx against the default 5min
	// cooldown/30s poll interval never lets awaitAccountRecovery's internal
	// timer fire before ctx does, so Route's outer loop never actually
	// re-runs candidates() a second time - the isolation rule was only
	// proven for a SINGLE pass, not across a real wait-then-retry cycle.
	// Both shrunk here so the ctx window comfortably covers several full
	// passes (claude-1/claude-2 never recover in this fixture, so Route
	// keeps retrying until ctx fires).
	r := New(pool, exec, receipt.NewWriter(receiptDir),
		WithCooldown(2*time.Millisecond), WithAccountWaitPollInterval(2*time.Millisecond))

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := r.Route(ctx, Request{Brand: "claude", Prompt: "hi", WaitForAccount: true})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded (still waiting on claude, never crossing to codex)", err)
	}
	if len(exec.calls) < 4 {
		t.Fatalf("calls = %v, want several full passes (claude-1/claude-2 repeated) to prove this across a real wait-retry cycle", exec.calls)
	}
	for _, id := range exec.calls {
		if id != "claude-1" && id != "claude-2" {
			t.Fatalf("calls = %v, codex-1 must never be attempted, in any pass", exec.calls)
		}
	}
}

func TestRouteAllAccountsRateLimited(t *testing.T) {
	pool := testPool(t)
	exec := &fakeExecutor{byAccount: map[string]Result{
		"claude-1": {Stderr: "rate limit", ExitCode: 1},
		"claude-2": {Stderr: "rate limit", ExitCode: 1},
		"codex-1":  {Stderr: "429", ExitCode: 1},
	}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()))

	// Amadeus#27 1b: exhaustion now waits (see nearby wait-specific tests)
	// rather than failing immediately - a short-deadline ctx observes the
	// same "still exhausted, nothing to return" state without waiting out
	// the real 5-minute cooldown.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := r.Route(ctx, Request{Brand: "claude", Prompt: "hi", WaitForAccount: true})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
}

func TestRouteAnyBrandUsesConfigOrder(t *testing.T) {
	pool := testPool(t)
	exec := &fakeExecutor{byAccount: map[string]Result{
		"claude-1": {Stdout: "hi", ExitCode: 0},
	}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()))

	resp, err := r.Route(context.Background(), Request{Brand: "any", Prompt: "hi"})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if resp.AccountID != "claude-1" {
		t.Fatalf("AccountID = %q, want claude-1 (first active account in config order)", resp.AccountID)
	}
}

func TestRouteCooldownSkipsRateLimitedAccountOnNextCall(t *testing.T) {
	pool := testPool(t)
	exec := &fakeExecutor{byAccount: map[string]Result{
		"claude-1": {Stderr: "rate limit", ExitCode: 1},
		"claude-2": {Stdout: "hi", ExitCode: 0},
	}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()))

	if _, err := r.Route(context.Background(), Request{Brand: "claude", Prompt: "hi"}); err != nil {
		t.Fatalf("first Route: %v", err)
	}

	exec.calls = nil
	resp, err := r.Route(context.Background(), Request{Brand: "claude", Prompt: "hi again"})
	if err != nil {
		t.Fatalf("second Route: %v", err)
	}
	if resp.AccountID != "claude-2" {
		t.Fatalf("AccountID = %q, want claude-2", resp.AccountID)
	}
	if got, want := exec.calls, []string{"claude-2"}; !equalSlices(got, want) {
		t.Fatalf("calls = %v, want %v (claude-1 should be skipped, still in cooldown)", got, want)
	}
}

// TestRouteFailoverOnSessionLimit locks in the real claude CLI failure text
// observed on 2026-08-21 ("You've hit your session limit · resets 1am
// (Europe/Istanbul)", exit code 1, delivered on stdout, not stderr) - the
// experimental task TASKS.md Faz 1 called for before DefaultRateLimitDetector
// could move past placeholder.
func TestRouteFailoverOnSessionLimit(t *testing.T) {
	pool := testPool(t)
	exec := &fakeExecutor{byAccount: map[string]Result{
		"claude-1": {Stdout: "You've hit your session limit · resets 1am (Europe/Istanbul)\n", ExitCode: 1},
		"claude-2": {Stdout: "hello from claude-2", ExitCode: 0},
	}}
	receiptDir := t.TempDir()
	r := New(pool, exec, receipt.NewWriter(receiptDir))

	resp, err := r.Route(context.Background(), Request{Brand: "claude", Prompt: "hi"})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if resp.AccountID != "claude-2" {
		t.Fatalf("AccountID = %q, want claude-2 (failover on session-limit text)", resp.AccountID)
	}

	receipts := readReceiptLines(t, receiptDir)
	if len(receipts) != 2 || receipts[0].Result != receipt.ResultRateLimited || receipts[0].AccountID != "claude-1" {
		t.Fatalf("receipts = %+v, want rate_limited for claude-1 first", receipts)
	}
}

func testRoles(t *testing.T) *roles.Table {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "roles.yaml")
	content := `
roles:
  - id: ceo
    brand: claude
    extra_args: ["--model", "opus"]
  - id: qa
    brand: codex
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write roles.yaml: %v", err)
	}
	table, err := roles.Load(path)
	if err != nil {
		t.Fatalf("roles.Load: %v", err)
	}
	return table
}

func TestRouteRoleResolvesBrandAndArgs(t *testing.T) {
	pool := testPool(t)
	exec := &fakeExecutor{byAccount: map[string]Result{
		"claude-1": {Stdout: "hi", ExitCode: 0},
	}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithRoles(testRoles(t)))

	resp, err := r.Route(context.Background(), Request{Role: "ceo", Prompt: "hi"})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if resp.AccountID != "claude-1" {
		t.Fatalf("AccountID = %q, want claude-1 (ceo role resolves to brand claude)", resp.AccountID)
	}
	if len(exec.argCalls) != 1 || !equalSlices(exec.argCalls[0], []string{"--model", "opus"}) {
		t.Fatalf("args = %v, want [--model opus] (role's extra_args)", exec.argCalls)
	}
}

func TestRouteRoleMergesExtraArgsWithRequestArgs(t *testing.T) {
	pool := testPool(t)
	exec := &fakeExecutor{byAccount: map[string]Result{
		"claude-1": {Stdout: "hi", ExitCode: 0},
	}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithRoles(testRoles(t)))

	_, err := r.Route(context.Background(), Request{Role: "ceo", Prompt: "hi", Args: []string{"--verbose"}})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	want := []string{"--model", "opus", "--verbose"}
	if len(exec.argCalls) != 1 || !equalSlices(exec.argCalls[0], want) {
		t.Fatalf("args = %v, want %v (role's extra_args before request Args)", exec.argCalls, want)
	}
}

func TestRouteUnknownRoleErrors(t *testing.T) {
	pool := testPool(t)
	exec := &fakeExecutor{}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithRoles(testRoles(t)))

	_, err := r.Route(context.Background(), Request{Role: "does-not-exist", Prompt: "hi"})
	if err == nil {
		t.Fatal("Route: expected error for unknown role, got nil")
	}
	if len(exec.calls) != 0 {
		t.Fatalf("calls = %v, want none (should fail before selecting an account)", exec.calls)
	}
}

func TestRouteRoleWithoutTableErrors(t *testing.T) {
	pool := testPool(t)
	exec := &fakeExecutor{}
	r := New(pool, exec, receipt.NewWriter(t.TempDir())) // no WithRoles

	_, err := r.Route(context.Background(), Request{Role: "ceo", Prompt: "hi"})
	if err == nil {
		t.Fatal("Route: expected error when Role is set but no role table configured, got nil")
	}
}

func TestRoutePassesWorkDirToExecutor(t *testing.T) {
	pool := testPool(t)
	exec := &fakeExecutor{byAccount: map[string]Result{
		"claude-1": {Stdout: "hi", ExitCode: 0},
	}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()))

	_, err := r.Route(context.Background(), Request{Brand: "claude", Prompt: "hi", WorkDir: "/tmp/some-worktree"})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if len(exec.dirCalls) != 1 || exec.dirCalls[0] != "/tmp/some-worktree" {
		t.Fatalf("dirCalls = %v, want [/tmp/some-worktree]", exec.dirCalls)
	}
}

func testAgents(t *testing.T) *agents.Table {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "agents.yaml")
	content := `
agents:
  - id: hera
    name: Hera
    brand: claude
    extra_args: ["--model", "sonnet"]
  - id: crook
    name: Crook
    brand: codex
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

func TestRouteAgentResolvesBrandAndArgs(t *testing.T) {
	pool := testPool(t)
	exec := &fakeExecutor{byAccount: map[string]Result{
		"claude-1": {Stdout: "hi", ExitCode: 0},
	}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(testAgents(t)))

	resp, err := r.Route(context.Background(), Request{AgentID: "hera", Prompt: "hi"})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if resp.AccountID != "claude-1" {
		t.Fatalf("AccountID = %q, want claude-1 (hera agent resolves to brand claude)", resp.AccountID)
	}
	want := append([]string{"--model", "sonnet"}, claudeIsolation()...)
	if len(exec.argCalls) != 1 || !equalSlices(exec.argCalls[0], want) {
		t.Fatalf("args = %v, want %v (agent's extra_args, then isolation flags last)", exec.argCalls, want)
	}
}

func TestRouteAgentMergesExtraArgsWithRequestArgs(t *testing.T) {
	pool := testPool(t)
	exec := &fakeExecutor{byAccount: map[string]Result{
		"claude-1": {Stdout: "hi", ExitCode: 0},
	}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(testAgents(t)))

	_, err := r.Route(context.Background(), Request{AgentID: "hera", Prompt: "hi", Args: []string{"--verbose"}})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	want := append([]string{"--model", "sonnet", "--verbose"}, claudeIsolation()...)
	if len(exec.argCalls) != 1 || !equalSlices(exec.argCalls[0], want) {
		t.Fatalf("args = %v, want %v (agent's extra_args, request Args, isolation last)", exec.argCalls, want)
	}
}

func TestRouteUnknownAgentErrors(t *testing.T) {
	pool := testPool(t)
	exec := &fakeExecutor{}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(testAgents(t)))

	_, err := r.Route(context.Background(), Request{AgentID: "does-not-exist", Prompt: "hi"})
	if err == nil {
		t.Fatal("Route: expected error for unknown agent, got nil")
	}
	if len(exec.calls) != 0 {
		t.Fatalf("calls = %v, want none (should fail before selecting an account)", exec.calls)
	}
}

// TestRouteDisabledAgentErrors covers the agent screen's "Enabled" toggle
// (Pass 3, 2026-09-11): a disabled agent must be refused with
// ErrAgentDisabled, distinct from ErrUnknownAgent, before an account is even
// selected - same shape as TestRouteUnknownAgentErrors.
func TestRouteDisabledAgentErrors(t *testing.T) {
	table := agents.New()
	if err := table.Add(agents.Agent{ID: "retired", Name: "Retired", Brand: "claude", Disabled: true}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	pool := testPool(t)
	exec := &fakeExecutor{}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(table))

	_, err := r.Route(context.Background(), Request{AgentID: "retired", Prompt: "hi"})
	if !errors.Is(err, ErrAgentDisabled) {
		t.Fatalf("Route: err = %v, want ErrAgentDisabled", err)
	}
	if len(exec.calls) != 0 {
		t.Fatalf("calls = %v, want none (should fail before selecting an account)", exec.calls)
	}
}

// TestRouteAgentModelBecomesFlag covers the new Model field (Pass 3):
// claude/codex turns get "--model <value>" ahead of the agent's own
// ExtraArgs (mirrors the per-turn StreamRequest.Model override's own
// "after ExtraArgs" placement note, just from the other side - the agent's
// static default has to lose to a later --model if one shows up in
// req.Args, which is exactly what "before" achieves for a last-flag-wins CLI).
func TestRouteAgentModelBecomesFlag(t *testing.T) {
	table := agents.New()
	if err := table.Add(agents.Agent{ID: "reviewer", Name: "Reviewer", Brand: "claude", Model: "opus", ExtraArgs: []string{"--verbose"}}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	pool := testPool(t)
	exec := &fakeExecutor{byAccount: map[string]Result{"claude-1": {Stdout: "hi", ExitCode: 0}}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(table))

	if _, err := r.Route(context.Background(), Request{AgentID: "reviewer", Prompt: "hi"}); err != nil {
		t.Fatalf("Route: %v", err)
	}
	want := append([]string{"--model", "opus", "--verbose"}, claudeIsolation()...)
	if len(exec.argCalls) != 1 || !equalSlices(exec.argCalls[0], want) {
		t.Fatalf("args = %v, want %v", exec.argCalls, want)
	}
}

// TestRouteAgentModelIgnoredForOllama covers Agent.Model's own doc comment:
// an ollama agent's model comes from the serving Account, not the agent -
// setting Model on an ollama-brand agent must not add a --model flag (which
// `ollama run <model> <prompt>` doesn't even accept in that position).
func TestRouteAgentModelIgnoredForOllama(t *testing.T) {
	table := agents.New()
	if err := table.Add(agents.Agent{ID: "librarian", Name: "Librarian", Brand: "ollama", Model: "qwen3:14b"}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	pool := testPoolWithLocal(t)
	exec := &fakeExecutor{byAccount: map[string]Result{"ollama-1": {Stdout: "hi", ExitCode: 0}}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(table))

	if _, err := r.Route(context.Background(), Request{AgentID: "librarian", Prompt: "hi"}); err != nil {
		t.Fatalf("Route: %v", err)
	}
	if len(exec.argCalls) != 1 || len(exec.argCalls[0]) != 0 {
		t.Fatalf("args = %v, want none (ollama ignores Agent.Model)", exec.argCalls)
	}
}

func TestRouteAgentWithoutTableErrors(t *testing.T) {
	pool := testPool(t)
	exec := &fakeExecutor{}
	r := New(pool, exec, receipt.NewWriter(t.TempDir())) // no WithAgents

	_, err := r.Route(context.Background(), Request{AgentID: "hera", Prompt: "hi"})
	if err == nil {
		t.Fatal("Route: expected error when AgentID is set but no agent table configured, got nil")
	}
}

// TestRouteAgentWinsOverRole locks in Amadeus#6's resolution order: AgentID
// and Role are independent tables, and if both are set on a Request, AgentID
// takes over entirely - Role is not consulted at all.
func TestRouteAgentWinsOverRole(t *testing.T) {
	pool := testPool(t)
	exec := &fakeExecutor{byAccount: map[string]Result{
		"codex-1": {Stdout: "hi", ExitCode: 0},
	}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(testAgents(t)), WithRoles(testRoles(t)), withTestCodexHome(t))

	// "ceo" role resolves to brand claude; "crook" agent resolves to brand
	// codex. If AgentID wins, we should land on codex-1, not a claude account.
	resp, err := r.Route(context.Background(), Request{AgentID: "crook", Role: "ceo", Prompt: "hi"})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if resp.AccountID != "codex-1" {
		t.Fatalf("AccountID = %q, want codex-1 (AgentID must win over Role)", resp.AccountID)
	}
}

func TestRouteTracksInstanceDuringCallAndDeletesAfter(t *testing.T) {
	pool := testPool(t)
	exec := &fakeExecutor{byAccount: map[string]Result{
		"claude-1": {Stdout: "hi", ExitCode: 0},
	}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(testAgents(t)))

	resp, err := r.Route(context.Background(), Request{AgentID: "hera", SessionID: "sess-1", Prompt: "hi"})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if resp.AccountID != "claude-1" {
		t.Fatalf("AccountID = %q, want claude-1", resp.AccountID)
	}

	// The instance is only tracked while Route is in flight - by the time it
	// returns, the entry must already be gone (Amadeus#6: heartbeat visibility,
	// not a completion log).
	if _, ok := r.Instances().Get("sess-1"); ok {
		t.Fatal("Instances().Get(sess-1): still tracked after Route returned, want deleted")
	}
}

func TestRouteInstanceReflectsFailoverAccount(t *testing.T) {
	pool := testPool(t)
	exec := &fakeExecutor{byAccount: map[string]Result{
		"claude-1": {Stderr: "rate limit", ExitCode: 1},
	}}
	// hera resolves to brand claude, which has two accounts (claude-1,
	// claude-2) - claude-1 is rate-limited, so the instance should be
	// observed pointing at claude-1, then updated to claude-2 mid-flight.
	// We can't observe the intermediate state directly in a synchronous
	// call, so instead assert the final Response landed on claude-2 while
	// still exercising the Update path (covered by fakeExecutor call order).
	exec.byAccount["claude-2"] = Result{Stdout: "hi", ExitCode: 0}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(testAgents(t)))

	resp, err := r.Route(context.Background(), Request{AgentID: "hera", SessionID: "sess-1", Prompt: "hi"})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if resp.AccountID != "claude-2" {
		t.Fatalf("AccountID = %q, want claude-2 (failover after claude-1 rate limit)", resp.AccountID)
	}
	if got, want := exec.calls, []string{"claude-1", "claude-2"}; !equalSlices(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}
	if _, ok := r.Instances().Get("sess-1"); ok {
		t.Fatal("Instances().Get(sess-1): still tracked after Route returned, want deleted")
	}
}

func TestRouteWithoutSessionIDDoesNotTrackInstance(t *testing.T) {
	pool := testPool(t)
	exec := &fakeExecutor{byAccount: map[string]Result{
		"claude-1": {Stdout: "hi", ExitCode: 0},
	}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(testAgents(t)))

	if _, err := r.Route(context.Background(), Request{AgentID: "hera", Prompt: "hi"}); err != nil {
		t.Fatalf("Route: %v", err)
	}
	if len(r.Instances().List()) != 0 {
		t.Fatalf("Instances().List() = %v, want empty (no SessionID set)", r.Instances().List())
	}
}

func TestRouteWithoutAgentIDDoesNotTrackInstanceEvenWithSessionID(t *testing.T) {
	pool := testPool(t)
	exec := &fakeExecutor{byAccount: map[string]Result{
		"claude-1": {Stdout: "hi", ExitCode: 0},
	}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()))

	if _, err := r.Route(context.Background(), Request{Brand: "claude", SessionID: "sess-1", Prompt: "hi"}); err != nil {
		t.Fatalf("Route: %v", err)
	}
	if len(r.Instances().List()) != 0 {
		t.Fatalf("Instances().List() = %v, want empty (no AgentID set)", r.Instances().List())
	}
}

func TestRouteReadsProfileForEachInvocationWithoutChangingRoster(t *testing.T) {
	profiles := agents.NewUserProfileStore(filepath.Join(t.TempDir(), "user-profile.json"))
	first := agents.UserProfile{Nickname: "Ada"}
	if err := profiles.Save(first); err != nil {
		t.Fatalf("Save(first profile): %v", err)
	}
	pool := testPool(t)
	exec := &fakeExecutor{byAccount: map[string]Result{"claude-1": {Stdout: "ok", ExitCode: 0}}}
	agentTable := agents.New()
	configured := agents.Agent{ID: "reviewer", Name: "Reviewer", Persona: "Careful.", Brand: "claude"}
	if err := agentTable.Add(configured); err != nil {
		t.Fatalf("Agent Add: %v", err)
	}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(agentTable), WithUserProfileStore(profiles))

	if _, err := r.Route(context.Background(), Request{AgentID: "reviewer", Prompt: "first"}); err != nil {
		t.Fatalf("first Route: %v", err)
	}
	if len(exec.agentsSeen) != 1 || exec.agentsSeen[0] == nil {
		t.Fatalf("first invocation agent = %+v, want profile-bearing agent", exec.agentsSeen)
	}
	if got := agents.RuntimeContext(*exec.agentsSeen[0]); !strings.Contains(got, "Address them as: Ada") || !strings.Contains(got, "Careful.") {
		t.Fatalf("first invocation identity = %q, want configured agent and latest profile", got)
	}
	if original, _ := agentTable.Resolve("reviewer"); original.UserProfile != nil {
		t.Fatalf("agent roster was mutated with runtime profile: %+v", original.UserProfile)
	}

	second := agents.UserProfile{Nickname: "Grace"}
	if err := profiles.Save(second); err != nil {
		t.Fatalf("Save(second profile): %v", err)
	}
	if _, err := r.Route(context.Background(), Request{Brand: "claude", Prompt: "second"}); err != nil {
		t.Fatalf("second Route: %v", err)
	}
	if len(exec.agentsSeen) != 2 || exec.agentsSeen[1] == nil || exec.agentsSeen[1].Name != "" {
		t.Fatalf("raw brand chat invocation agent = %+v, want profile-only synthetic context", exec.agentsSeen)
	}
	if got := agents.RuntimeContext(*exec.agentsSeen[1]); !strings.Contains(got, "Address them as: Grace") || strings.Contains(got, "Address them as: Ada") {
		t.Fatalf("raw brand chat identity = %q, want current profile only", got)
	}

	if err := profiles.Save(agents.UserProfile{}); err != nil {
		t.Fatalf("Save(empty profile): %v", err)
	}
	if _, err := r.Route(context.Background(), Request{Brand: "claude", Prompt: "empty profile"}); err != nil {
		t.Fatalf("empty profile Route: %v", err)
	}
	if got := exec.agentsSeen[2]; got != nil {
		t.Fatalf("empty-profile raw invocation agent = %+v, want nil to preserve today's no-identity path", got)
	}
}

func TestProfileTextIsRedactedFromReceiptDiagnostics(t *testing.T) {
	profile := agents.UserProfile{Nickname: "PrivateNickname", Instructions: "Private instruction text."}
	profiles := agents.NewUserProfileStore(filepath.Join(t.TempDir(), "user-profile.json"))
	if err := profiles.Save(profile); err != nil {
		t.Fatalf("Save(profile): %v", err)
	}
	receiptDir := t.TempDir()
	exec := &fakeExecutor{byAccount: map[string]Result{
		"claude-1": {ExitCode: 1, Stderr: "CLI echoed PrivateNickname and Private instruction text."},
	}}
	r := New(testPool(t), exec, receipt.NewWriter(receiptDir), WithUserProfileStore(profiles))
	if _, err := r.Route(context.Background(), Request{Brand: "claude", Prompt: "hello"}); err != nil {
		t.Fatalf("Route: %v", err)
	}

	entries, err := os.ReadDir(receiptDir)
	if err != nil {
		t.Fatalf("ReadDir(receipts): %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("receipt files = %v, want one file", entries)
	}
	data, err := os.ReadFile(filepath.Join(receiptDir, entries[0].Name()))
	if err != nil {
		t.Fatalf("ReadFile(receipt): %v", err)
	}
	for _, private := range []string{profile.Nickname, profile.Instructions} {
		if strings.Contains(string(data), private) {
			t.Fatalf("receipt contains user profile text %q: %s", private, data)
		}
	}
	if !strings.Contains(string(data), "[user profile]") {
		t.Fatalf("receipt diagnostic = %s, want the profile redaction marker", data)
	}
}

func TestAccountStatusesAllActiveNoCooldown(t *testing.T) {
	pool := testPool(t)
	r := New(pool, &fakeExecutor{}, receipt.NewWriter(t.TempDir()))

	statuses := r.AccountStatuses()
	if len(statuses) != 3 {
		t.Fatalf("len(statuses) = %d, want 3", len(statuses))
	}
	want := []AccountStatus{
		{ID: "claude-1", Brand: "claude", Active: true},
		{ID: "claude-2", Brand: "claude", Active: true},
		{ID: "codex-1", Brand: "codex", Active: true},
	}
	for i, w := range want {
		got := statuses[i]
		if got.ID != w.ID || got.Brand != w.Brand || got.Active != w.Active {
			t.Fatalf("statuses[%d] = %+v, want %+v", i, got, w)
		}
		if got.InCooldown {
			t.Fatalf("statuses[%d].InCooldown = true, want false", i)
		}
	}
}

func TestAccountStatusesReflectsCooldownAfterRateLimit(t *testing.T) {
	pool := testPool(t)
	exec := &fakeExecutor{byAccount: map[string]Result{
		"claude-1": {Stderr: "rate limit", ExitCode: 1},
		"claude-2": {Stdout: "hi", ExitCode: 0},
	}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()))

	if _, err := r.Route(context.Background(), Request{Brand: "claude", Prompt: "hi"}); err != nil {
		t.Fatalf("Route: %v", err)
	}

	statuses := r.AccountStatuses()
	for _, s := range statuses {
		switch s.ID {
		case "claude-1":
			if !s.InCooldown {
				t.Fatalf("claude-1.InCooldown = false, want true (just rate-limited)")
			}
			if s.CooldownUntil.IsZero() {
				t.Fatal("claude-1.CooldownUntil is zero, want a future time")
			}
		case "claude-2", "codex-1":
			if s.InCooldown {
				t.Fatalf("%s.InCooldown = true, want false", s.ID)
			}
		}
	}
}

func TestAccountStatusesIncludesInactiveAccounts(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.yaml")
	content := `
accounts:
  - id: claude-1
    brand: claude
    config_env: CLAUDE_CONFIG_DIR
    config_path: /tmp/claude-1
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
	r := New(pool, &fakeExecutor{}, receipt.NewWriter(t.TempDir()))

	statuses := r.AccountStatuses()
	if len(statuses) != 1 || statuses[0].Active {
		t.Fatalf("statuses = %+v, want one inactive claude-1 entry", statuses)
	}
}

// testPoolWithLocal returns a pool with one cloud account (claude-1) and two
// Local Ollama accounts (Amadeus#14), both brand "ollama" - covers pinning
// (AccountID) and the general-fallback gate (Local/AllowLocalFallback).
func testPoolWithLocal(t *testing.T) *accounts.Table {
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
  - id: ollama-1
    brand: ollama
    command: ollama
    model: qwen3:8b
    local: true
    active: true
  - id: ollama-2
    brand: ollama
    command: ollama
    model: mistral
    local: true
    active: true
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write accounts.yaml: %v", err)
	}
	p, err := accounts.Load(path)
	if err != nil {
		t.Fatalf("accounts.Load: %v", err)
	}
	return p
}

// agentTable builds an in-memory agents.Table from literal Agent values -
// avoids a YAML fixture per test case for the Amadeus#14 tests below, where
// each case needs a different AccountID/AllowLocalFallback combination.
func agentTable(t *testing.T, list ...agents.Agent) *agents.Table {
	t.Helper()
	table := agents.New()
	for _, a := range list {
		if err := table.Add(a); err != nil {
			t.Fatalf("Add(%s): %v", a.ID, err)
		}
	}
	return table
}

// TestRouteAccountIDPinsAheadOfBrandOrder locks in Amadeus#14: a pinned
// AccountID is tried before the rest of the brand tier, but still goes
// through normal failover (not a hard commit) when the pinned account is
// rate-limited.
func TestRouteAccountIDPinsAheadOfBrandOrder(t *testing.T) {
	pool := testPoolWithLocal(t)
	exec := &fakeExecutor{byAccount: map[string]Result{
		"ollama-1": {ExitCode: 1, Stderr: "rate limit exceeded"},
		"ollama-2": {Stdout: "hi", ExitCode: 0},
	}}
	table := agentTable(t, agents.Agent{ID: "crook", Name: "Crook", Brand: "ollama", AccountID: "ollama-1"})
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(table))

	resp, err := r.Route(context.Background(), Request{AgentID: "crook", Prompt: "hi"})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if len(exec.calls) != 2 || exec.calls[0] != "ollama-1" || exec.calls[1] != "ollama-2" {
		t.Fatalf("calls = %v, want [ollama-1 ollama-2] (pinned account tried first)", exec.calls)
	}
	if resp.AccountID != "ollama-2" {
		t.Fatalf("AccountID = %q, want ollama-2 (fell over after pinned account rate-limited)", resp.AccountID)
	}
}

// Amadeus#27 6h review finding: the preferredAccountID tier shares add()
// with the brand/fallback tiers, so a pinned account with no resolvable
// config dir here must fall through exactly like an unresolved id does
// (TestRouteAccountIDFallsThroughWhenPinnedAccountMissing) - this locks
// that in directly instead of only exercising it through the brand tier.
func TestRouteAccountIDFallsThroughWhenPinnedAccountHasNoResolvableConfigDir(t *testing.T) {
	base := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "claude-2"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	pool := accounts.New()
	for _, a := range []accounts.Account{
		{ID: "claude-1", Brand: "claude", ConfigEnv: "CLAUDE_CONFIG_DIR", ConfigPath: "/does/not/exist/anywhere", Command: "claude", Active: true},
		{ID: "claude-2", Brand: "claude", ConfigEnv: "CLAUDE_CONFIG_DIR", Command: "claude", Active: true},
	} {
		if err := pool.Add(a); err != nil {
			t.Fatalf("pool.Add: %v", err)
		}
	}
	table := agentTable(t, agents.Agent{ID: "crook", Name: "Crook", Brand: "claude", AccountID: "claude-1"})
	exec := &fakeExecutor{byAccount: map[string]Result{
		"claude-1": {Stdout: "must not run", ExitCode: 0},
		"claude-2": {Stdout: "hi", ExitCode: 0},
	}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(table), WithAccountsConfigBaseDir(base))

	resp, err := r.Route(context.Background(), Request{AgentID: "crook", Prompt: "hi"})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if resp.AccountID != "claude-2" {
		t.Fatalf("AccountID = %q, want claude-2 (pinned claude-1 has no resolvable config dir here)", resp.AccountID)
	}
	if len(exec.calls) != 1 || exec.calls[0] != "claude-2" {
		t.Fatalf("exec calls = %v, want exactly one call to claude-2 (pinned claude-1 must never be attempted)", exec.calls)
	}
}

// TestRouteAccountIDFallsThroughWhenPinnedAccountMissing locks in that an
// AccountID pointing at a nonexistent account degrades to normal brand-tier
// routing rather than failing the request outright.
func TestRouteAccountIDFallsThroughWhenPinnedAccountMissing(t *testing.T) {
	pool := testPoolWithLocal(t)
	exec := &fakeExecutor{byAccount: map[string]Result{"ollama-1": {Stdout: "hi", ExitCode: 0}}}
	table := agentTable(t, agents.Agent{ID: "crook", Name: "Crook", Brand: "ollama", AccountID: "does-not-exist"})
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(table))

	resp, err := r.Route(context.Background(), Request{AgentID: "crook", Prompt: "hi"})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if resp.AccountID != "ollama-1" {
		t.Fatalf("AccountID = %q, want ollama-1 (unresolved pin should fall through to brand tier, not error)", resp.AccountID)
	}
}

// Amadeus#27 6h: an account row reaches this environment via centersync
// (its metadata, never its credential), so a candidate whose config
// directory was never actually created HERE must be skipped before
// exec.Run is ever attempted - not discovered only after a wasted CLI
// invocation.
func TestRouteSkipsAccountWithNoResolvableConfigDirOnThisEnvironment(t *testing.T) {
	base := t.TempDir()
	// claude-2 gets a real, resolvable derived dir on this environment;
	// claude-1 (config_path pointing nowhere real) does not.
	if err := os.MkdirAll(filepath.Join(base, "claude-2"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	pool := accounts.New()
	for _, a := range []accounts.Account{
		{ID: "claude-1", Brand: "claude", ConfigEnv: "CLAUDE_CONFIG_DIR", ConfigPath: "/does/not/exist/anywhere", Command: "claude", Active: true},
		{ID: "claude-2", Brand: "claude", ConfigEnv: "CLAUDE_CONFIG_DIR", Command: "claude", Active: true},
	} {
		if err := pool.Add(a); err != nil {
			t.Fatalf("pool.Add: %v", err)
		}
	}
	exec := &fakeExecutor{byAccount: map[string]Result{
		"claude-1": {Stdout: "must not run", ExitCode: 0},
		"claude-2": {Stdout: "hi", ExitCode: 0},
	}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAccountsConfigBaseDir(base))

	resp, err := r.Route(context.Background(), Request{Brand: "claude", Prompt: "hi"})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if resp.AccountID != "claude-2" {
		t.Fatalf("AccountID = %q, want claude-2 (claude-1 has no resolvable config dir here)", resp.AccountID)
	}
	if len(exec.calls) != 1 || exec.calls[0] != "claude-2" {
		t.Fatalf("exec calls = %v, want exactly one call to claude-2 (claude-1 must never be attempted)", exec.calls)
	}
}

// A Local account has no login by definition (Account.Local's own doc
// comment) - 6h's resolvability check must exempt it even when
// accountsConfigBaseDir is configured and the account has no directory
// under it at all.
func TestRouteLocalAccountExemptFromConfigDirCheck(t *testing.T) {
	base := t.TempDir() // empty - no subdirectory for any account
	pool := accounts.New()
	if err := pool.Add(accounts.Account{ID: "ollama-1", Brand: "ollama", Command: "ollama", Local: true, Active: true}); err != nil {
		t.Fatalf("pool.Add: %v", err)
	}
	table := agentTable(t, agents.Agent{ID: "crook", Name: "Crook", Brand: "ollama"})
	exec := &fakeExecutor{byAccount: map[string]Result{"ollama-1": {Stdout: "hi", ExitCode: 0}}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(table), WithAccountsConfigBaseDir(base))

	resp, err := r.Route(context.Background(), Request{AgentID: "crook", Prompt: "hi"})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if resp.AccountID != "ollama-1" {
		t.Fatalf("AccountID = %q, want ollama-1 (Local accounts are exempt from the config-dir check)", resp.AccountID)
	}
}

// TestRouteLocalAccountGatedOutOfGeneralFallbackByDefault locks in Amadeus#14's
// safety requirement: an agent with no AllowLocalFallback must never land on
// a Local account through the generic any-brand fallback tier, even when
// every account of its own brand is exhausted.
func TestRouteLocalAccountGatedOutOfGeneralFallbackByDefault(t *testing.T) {
	pool := testPoolWithLocal(t)
	exec := &fakeExecutor{byAccount: map[string]Result{
		"claude-1": {ExitCode: 1, Stderr: "rate limit exceeded"},
		"ollama-1": {Stdout: "hi", ExitCode: 0},
		"ollama-2": {Stdout: "hi", ExitCode: 0},
	}}
	table := agentTable(t, agents.Agent{ID: "hades", Name: "Hades", Brand: "claude"})
	// Amadeus#27 1b review finding: shrunk so the ctx window below
	// comfortably covers several full wait-then-retry passes, not just one
	// - see TestRouteNeverCrossesBrandsWhenBrandExhausted's identical note.
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(table),
		WithCooldown(2*time.Millisecond), WithAccountWaitPollInterval(2*time.Millisecond))

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := r.Route(ctx, Request{AgentID: "hades", Prompt: "hi", WaitForAccount: true})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Route: err = %v, want context.DeadlineExceeded (Local accounts must not silently catch a request with AllowLocalFallback=false)", err)
	}
	if len(exec.calls) < 2 {
		t.Fatalf("calls = %v, want several passes to prove this across a real wait-retry cycle", exec.calls)
	}
	for _, id := range exec.calls {
		if id == "ollama-1" || id == "ollama-2" {
			t.Fatalf("calls = %v, an Ollama (Local) account was tried despite AllowLocalFallback=false", exec.calls)
		}
	}
}

// TestRouteAllowLocalFallbackReachesLocalAccount is the mirror of the above:
// AllowLocalFallback=true lets the same exhausted-brand scenario land on a
// Local account.
func TestRouteAllowLocalFallbackReachesLocalAccount(t *testing.T) {
	pool := testPoolWithLocal(t)
	exec := &fakeExecutor{byAccount: map[string]Result{
		"claude-1": {ExitCode: 1, Stderr: "rate limit exceeded"},
		"ollama-1": {Stdout: "hi", ExitCode: 0},
	}}
	table := agentTable(t, agents.Agent{ID: "hera", Name: "Hera", Brand: "claude", AllowLocalFallback: true})
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(table))

	resp, err := r.Route(context.Background(), Request{AgentID: "hera", Prompt: "hi"})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if resp.Brand != "ollama" {
		t.Fatalf("Brand = %q, want ollama (AllowLocalFallback should reach a Local account once claude is exhausted)", resp.Brand)
	}
}

// TestRouteDirectLocalBrandIgnoresAllowLocalFallbackGate locks in that the
// AllowLocalFallback gate only applies to the generic any-brand fallback
// tier - an agent whose own Brand IS the local brand (a direct target, e.g.
// Crook->ollama) reaches it with no AllowLocalFallback needed.
func TestRouteDirectLocalBrandIgnoresAllowLocalFallbackGate(t *testing.T) {
	pool := testPoolWithLocal(t)
	exec := &fakeExecutor{byAccount: map[string]Result{"ollama-1": {Stdout: "hi", ExitCode: 0}}}
	table := agentTable(t, agents.Agent{ID: "crook", Name: "Crook", Brand: "ollama"})
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(table))

	resp, err := r.Route(context.Background(), Request{AgentID: "crook", Prompt: "hi"})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if resp.AccountID != "ollama-1" {
		t.Fatalf("AccountID = %q, want ollama-1", resp.AccountID)
	}
}

func equalSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
