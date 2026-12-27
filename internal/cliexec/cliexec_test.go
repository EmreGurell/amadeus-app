package cliexec

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/callerenv"
	"amadeus/internal/router"
)

func TestBuildArgs(t *testing.T) {
	cases := []struct {
		name   string
		brand  string
		prompt string
		extra  []string
		want   []string
	}{
		{"claude", "claude", "hi", nil, []string{"-p", "hi", "--output-format", "json"}},
		{"codex", "codex", "hi", nil, []string{"exec", "--json", "--", "hi"}},
		{"codex with extra", "codex", "hi", []string{"-c", "x=1"}, []string{"exec", "--json", "-c", "x=1", "--", "hi"}},
		{"claude with extra", "claude", "hi", []string{"--foo", "bar"}, []string{"-p", "hi", "--output-format", "json", "--foo", "bar"}},
		{"unknown brand", "future-local-llm", "hi", nil, []string{"hi"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := buildArgs(accounts.Account{Brand: c.brand}, c.prompt, c.extra)
			if !equalSlices(got, c.want) {
				t.Fatalf("buildArgs(%q, %q, %v) = %v, want %v", c.brand, c.prompt, c.extra, got, c.want)
			}
		})
	}
}

// TestBuildArgsOllama covers Amadeus#14: unlike claude/codex, the model
// comes from Account.Model (not a static flag) since a brand-agnostic
// account table can carry more than one Ollama model.
func TestBuildArgsOllama(t *testing.T) {
	got := buildArgs(accounts.Account{Brand: "ollama", Model: "qwen3:8b"}, "hi", nil)
	want := []string{"run", "qwen3:8b", "hi"}
	if !equalSlices(got, want) {
		t.Fatalf("buildArgs(ollama) = %v, want %v", got, want)
	}
}

func TestBuildArgsOllamaWithExtraArgs(t *testing.T) {
	got := buildArgs(accounts.Account{Brand: "ollama", Model: "qwen3:8b"}, "hi", []string{"--verbose"})
	want := []string{"run", "qwen3:8b", "hi", "--verbose"}
	if !equalSlices(got, want) {
		t.Fatalf("buildArgs(ollama, extra) = %v, want %v", got, want)
	}
}

// TestApplyParsedOutputLeavesOllamaUnparsed locks in Amadeus#14's explicit
// out-of-scope decision: Ollama has no structured output mode, so Stdout
// stays raw and CostUSD stays nil - same shape as any other unrecognized
// brand, not a special case.
func TestApplyParsedOutputLeavesOllamaUnparsed(t *testing.T) {
	result := router.Result{Stdout: "the sky is blue"}
	applyParsedOutput(&result, "ollama")
	if result.Stdout != "the sky is blue" {
		t.Fatalf("Stdout = %q, want unchanged", result.Stdout)
	}
	if result.CostUSD != nil {
		t.Fatalf("CostUSD = %v, want nil (cost/token tracking intentionally out of scope for Ollama)", result.CostUSD)
	}
}

// account.Brand is left as an unrecognized value on purpose here: buildArgs's
// default case treats the prompt as the sole positional argument, so "-c"
// as prompt plus a shell script as an extra arg drives `sh -c '<script>'`
// without cliexec needing a brand-specific "sh" case just for tests.
func shAccount(t *testing.T, configPath string) accounts.Account {
	t.Helper()
	return accounts.Account{
		ID:         "sh-test",
		Brand:      "test-shell",
		ConfigEnv:  "AMADEUS_TEST_CONFIG_DIR",
		ConfigPath: configPath,
		Command:    "sh",
		Active:     true,
	}
}

// derivedBase returns a config base dir that already has <base>/<id> for each
// id - the per-machine layout accounts.ResolveConfigDir derives and the login
// flow creates (H1).
func derivedBase(t *testing.T, ids ...string) string {
	t.Helper()
	base := t.TempDir()
	for _, id := range ids {
		if err := os.MkdirAll(filepath.Join(base, id), 0o700); err != nil {
			t.Fatalf("mkdir derived config dir: %v", err)
		}
	}
	return base
}

func TestRunCapturesOutputEnvAndExitCode(t *testing.T) {
	base := derivedBase(t, "sh-test")
	e := New(base)
	// The record still carries another machine's path; the derived one wins.
	acc := shAccount(t, "/tmp/amadeus-test-config")

	result, err := e.Run(context.Background(), acc, "-c", []string{
		`echo "env=$AMADEUS_TEST_CONFIG_DIR"; echo "to stderr" 1>&2; exit 3`,
	}, "", nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.ExitCode != 3 {
		t.Fatalf("ExitCode = %d, want 3", result.ExitCode)
	}
	if want := "env=" + filepath.Join(base, "sh-test"); !strings.Contains(result.Stdout, want) {
		t.Fatalf("Stdout = %q, want it to contain %q", result.Stdout, want)
	}
	if !strings.Contains(result.Stderr, "to stderr") {
		t.Fatalf("Stderr = %q, want it to contain \"to stderr\"", result.Stderr)
	}
}

// The blocking and the streamed path must land on the same directory for the
// same account - two engines, one identity.
func TestRunAndRunStreamShareTheSameConfigDir(t *testing.T) {
	base := derivedBase(t, "sh-test")
	e := New(base)
	acc := shAccount(t, "/tmp/amadeus-test-config")
	acc.Command = writeScript(t, `echo "env=$AMADEUS_TEST_CONFIG_DIR"`)
	acc.Brand = "unrecognized-test-brand"

	blocking, err := e.Run(context.Background(), acc, "hi", nil, "", nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	onEvent, _ := collectStreamEvents()
	streamed, err := e.RunStream(context.Background(), acc, "hi", nil, "", "", nil, onEvent)
	if err != nil {
		t.Fatalf("RunStream: %v", err)
	}

	want := "env=" + filepath.Join(base, "sh-test") + "\n"
	if blocking.Stdout != want || streamed.Stdout != want {
		t.Fatalf("Run=%q RunStream=%q, want both %q", blocking.Stdout, streamed.Stdout, want)
	}
}

// Regression, found in review: a RELATIVE config base dir (the default,
// "accounts") is relative to the gateway's own working directory - but the
// CLI subprocess runs with cmd.Dir set to the request's workdir, a different
// project entirely. A relative CLAUDE_CONFIG_DIR would resolve under THAT
// directory, so the CLI would read a different config dir than the one login,
// skill provisioning and the native engine wrote into.
//
// The fake CLI proves which directory it actually got by reading a marker
// file: a decoy with the same relative layout sits inside the workdir, so a
// relative value produces "WRONG" instead of failing quietly.
func TestConfigDirSurvivesADifferentWorkDir(t *testing.T) {
	const (
		wantMarker  = "RIGHT"
		decoyMarker = "WRONG"
	)

	cases := []struct {
		name       string
		relDir     string // config dir, relative to the gateway's cwd
		configPath string // what the account record carries
	}{
		{name: "derived under a relative base", relDir: filepath.Join("accounts", "sh-test")},
		{name: "relative legacy config_path", relDir: "legacy-cfg", configPath: "legacy-cfg"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gatewayHome := t.TempDir()
			workDir := t.TempDir()
			t.Chdir(gatewayHome)

			writeMarker := func(root, content string) {
				t.Helper()
				dir := filepath.Join(root, c.relDir)
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatalf("mkdir %s: %v", dir, err)
				}
				if err := os.WriteFile(filepath.Join(dir, "marker"), []byte(content), 0o600); err != nil {
					t.Fatalf("write marker: %v", err)
				}
			}
			writeMarker(gatewayHome, wantMarker)
			writeMarker(workDir, decoyMarker) // the decoy a relative path would find

			acc := shAccount(t, c.configPath)
			acc.Brand = "unrecognized-test-brand"
			acc.Command = writeScript(t, `cat "$AMADEUS_TEST_CONFIG_DIR/marker"`)
			// Relative on purpose: this is the flag's own default shape.
			e := New("accounts")

			blocking, err := e.Run(context.Background(), acc, "hi", nil, workDir, nil)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			onEvent, _ := collectStreamEvents()
			streamed, err := e.RunStream(context.Background(), acc, "hi", nil, workDir, "", nil, onEvent)
			if err != nil {
				t.Fatalf("RunStream: %v", err)
			}

			for engine, out := range map[string]string{"Run": blocking.Stdout, "RunStream": streamed.Stdout} {
				if got := strings.TrimSpace(out); got != wantMarker {
					t.Errorf("%s read %q, want %q - the CLI resolved its config dir against %s",
						engine, got, wantMarker, workDir)
				}
			}
		})
	}
}

// An install that predates the derived layout keeps working off its recorded
// path, since that path really is a directory on this machine.
func TestRunFallsBackToLegacyConfigPath(t *testing.T) {
	legacy := t.TempDir()
	e := New(t.TempDir()) // no derived dir for sh-test under it
	acc := shAccount(t, legacy)

	result, err := e.Run(context.Background(), acc, "-c", []string{`echo "env=$AMADEUS_TEST_CONFIG_DIR"`}, "", nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := "env=" + legacy; !strings.Contains(result.Stdout, want) {
		t.Fatalf("Stdout = %q, want it to contain %q", result.Stdout, want)
	}
}

// Neither directory exists: the CLI is never spawned. Running it anyway is
// what produced the live incident - an identity-less CLI exiting 1 in 692 ms
// with nothing but an exit code in the receipt.
func TestRunWithoutAnyConfigDirIsAnError(t *testing.T) {
	e := New(t.TempDir())
	acc := shAccount(t, filepath.Join(t.TempDir(), "another-machine", "sh-test"))

	_, err := e.Run(context.Background(), acc, "-c", []string{`echo ran`}, "", nil)
	if err == nil {
		t.Fatal("Run: expected an error, got nil")
	}
	if !strings.Contains(err.Error(), "sh-test") {
		t.Fatalf("err = %v, want the account id named", err)
	}
}

// Two accounts on one machine never share a config dir, whatever the record
// says - the isolation the whole account pool rests on.
func TestRunIsolatesAccountsByID(t *testing.T) {
	base := derivedBase(t, "sh-one", "sh-two")
	e := New(base)
	shared := "/tmp/amadeus-test-config"

	read := func(id string) string {
		t.Helper()
		acc := shAccount(t, shared)
		acc.ID = id
		result, err := e.Run(context.Background(), acc, "-c", []string{`printf '%s' "$AMADEUS_TEST_CONFIG_DIR"`}, "", nil)
		if err != nil {
			t.Fatalf("Run(%s): %v", id, err)
		}
		return result.Stdout
	}

	one, two := read("sh-one"), read("sh-two")
	if one == two {
		t.Fatalf("both accounts got %q", one)
	}
	if one != filepath.Join(base, "sh-one") || two != filepath.Join(base, "sh-two") {
		t.Fatalf("got %q and %q, want per-account derived dirs under %s", one, two, base)
	}
}

func TestRunSuccessZeroExit(t *testing.T) {
	e := New(derivedBase(t, "sh-test"))
	acc := shAccount(t, "/tmp/amadeus-test-config")

	result, err := e.Run(context.Background(), acc, "-c", []string{"exit 0"}, "", nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.ExitCode != 0 {
		t.Fatalf("ExitCode = %d, want 0", result.ExitCode)
	}
}

// TestRunOmitsEnvVarWhenConfigEnvEmpty covers Amadeus#14: a local-only
// account (ConfigEnv/ConfigPath both empty, no login to isolate) must not
// leak a bare "=value" entry into the subprocess environment. Brand is left
// unrecognized (same rationale as shAccount above) so buildArgs's default
// case passes the prompt straight through to `sh -c` instead of the
// "ollama" case's `run <model> <prompt>` shape.
func TestRunOmitsEnvVarWhenConfigEnvEmpty(t *testing.T) {
	// No derived dir exists for this account and none is needed: a local
	// account has no login to isolate, so config-dir resolution never runs
	// for it (H1 keeps this behavior exactly as it was).
	e := New(t.TempDir())
	acc := accounts.Account{
		ID:      "local-test",
		Brand:   "test-shell-no-config",
		Command: "sh",
	}

	result, err := e.Run(context.Background(), acc, "-c", []string{`env | grep -c "^=" ; true`}, "", nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := strings.TrimSpace(result.Stdout); got != "0" {
		t.Fatalf("Stdout = %q, want \"0\" (no bare '=value' env entry from an empty ConfigEnv)", got)
	}
}

func TestRunStartFailureReturnsError(t *testing.T) {
	e := New(derivedBase(t, "bad-cmd"))
	acc := accounts.Account{
		ID: "bad-cmd", Brand: "claude",
		ConfigEnv: "X", ConfigPath: "/tmp/x",
		Command: "amadeus-definitely-not-a-real-binary",
	}

	_, err := e.Run(context.Background(), acc, "hi", nil, "", nil)
	if err == nil {
		t.Fatal("Run: expected error for missing binary, got nil")
	}
}

func TestRunUsesWorkDir(t *testing.T) {
	e := New(derivedBase(t, "sh-test"))
	acc := shAccount(t, "/tmp/amadeus-test-config")
	workDir := t.TempDir()

	result, err := e.Run(context.Background(), acc, "-c", []string{"pwd"}, workDir, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	got := strings.TrimSpace(result.Stdout)
	want := workDir
	if realWorkDir, err := filepath.EvalSymlinks(workDir); err == nil {
		want = realWorkDir
	}
	if got != want {
		t.Fatalf("pwd = %q, want %q (WorkDir should set cmd.Dir)", got, want)
	}
}

func TestRunEmptyWorkDirUsesCallerCwd(t *testing.T) {
	e := New(derivedBase(t, "sh-test"))
	acc := shAccount(t, "/tmp/amadeus-test-config")
	callerCwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("os.Getwd: %v", err)
	}

	result, err := e.Run(context.Background(), acc, "-c", []string{"pwd"}, "", nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	got := strings.TrimSpace(result.Stdout)
	want := callerCwd
	if realCwd, err := filepath.EvalSymlinks(callerCwd); err == nil {
		want = realCwd
	}
	if got != want {
		t.Fatalf("pwd = %q, want %q (empty WorkDir should keep existing behavior)", got, want)
	}
}

func TestRunTimeout(t *testing.T) {
	e := &Executor{Timeout: 20 * time.Millisecond, ConfigBaseDir: derivedBase(t, "sh-test")}
	acc := shAccount(t, "/tmp/amadeus-test-config")

	_, err := e.Run(context.Background(), acc, "-c", []string{"sleep 5"}, "", nil)
	if err == nil {
		t.Fatal("Run: expected timeout error, got nil")
	}
	if !strings.Contains(err.Error(), "deadline exceeded") {
		t.Fatalf("err = %v, want it to mention deadline exceeded", err)
	}
}

// TestResolveTimeout covers OA-03 Faz D's precedence table directly: an
// agent's own TimeoutSeconds wins over the executor's Timeout when set,
// falls back to it when not, and both falling through lands on
// DefaultTimeout - the same three-way fallback FilesystemAccess and
// MaxTurns use elsewhere in OA-03.
func TestResolveTimeout(t *testing.T) {
	agentWith := &agents.Agent{TimeoutSeconds: 30}
	agentWithout := &agents.Agent{}

	cases := []struct {
		name  string
		base  time.Duration
		agent *agents.Agent
		want  time.Duration
	}{
		{"agent wins over base", 5 * time.Minute, agentWith, 30 * time.Second},
		{"agent wins with no base", 0, agentWith, 30 * time.Second},
		{"base wins with no agent value", 5 * time.Minute, agentWithout, 5 * time.Minute},
		{"base wins with nil agent", 5 * time.Minute, nil, 5 * time.Minute},
		{"default when nothing set", 0, agentWithout, DefaultTimeout},
		{"default when nil agent and no base", 0, nil, DefaultTimeout},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := resolveTimeout(c.base, c.agent); got != c.want {
				t.Errorf("resolveTimeout(%v, %+v) = %v, want %v", c.base, c.agent, got, c.want)
			}
		})
	}
}

// TestRunAgentTimeoutSecondsOverridesExecutorTimeout is the real-enforcement
// half: an agent's TimeoutSeconds must actually cut a running subprocess
// short, not just win a policy comparison. Same shape as TestRunTimeout,
// but the executor's own Timeout is deliberately generous - only the
// agent's shorter value should be able to kill this in time.
func TestRunAgentTimeoutSecondsOverridesExecutorTimeout(t *testing.T) {
	e := &Executor{Timeout: time.Minute, ConfigBaseDir: derivedBase(t, "sh-test")}
	acc := shAccount(t, "/tmp/amadeus-test-config")
	agent := &agents.Agent{ID: "impatient", TimeoutSeconds: 1}

	start := time.Now()
	_, err := e.Run(context.Background(), acc, "-c", []string{"sleep 5"}, "", agent)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("Run: expected timeout error, got nil")
	}
	if !strings.Contains(err.Error(), "deadline exceeded") {
		t.Fatalf("err = %v, want it to mention deadline exceeded", err)
	}
	if elapsed >= e.Timeout {
		t.Fatalf("Run took %v, want it cut short well before the executor's own %v Timeout", elapsed, e.Timeout)
	}
}

// Fixtures below are trimmed real captures (2026-08-21) from
// `claude -p ... --output-format json` and `codex exec --json ...`, kept
// verbatim in shape so a real format change breaks these tests, not just
// synthetic ones.

const claudeSuccessJSON = `{"is_error":false,"duration_api_ms":1780,"total_cost_usd":0.0693876,"usage":{"input_tokens":2,"output_tokens":4},"result":"OK","type":"result","duration_ms":2315}`

// claudeErrorJSON reproduces a real observed quirk: a non-JSON diagnostic
// line ("[claude-code:unrecognized_model] {...}") precedes the actual result
// line - the parser must skip it, not fail on it.
const claudeErrorJSON = `[claude-code:unrecognized_model] {"model":"definitely-not-a-real-model-xyz","query_source":"sdk"}
{"is_error":true,"total_cost_usd":0,"usage":{"input_tokens":0,"output_tokens":0},"result":"There's an issue with the selected model. It may not exist or you may not have access to it.","type":"result","duration_ms":930}`

// codexSuccessJSONL reproduces the real quirks: a "Reading additional input
// from stdin..." line before any JSON, and two hook-trust warning items
// (type "error") before the real agent_message.
const codexSuccessJSONL = `Reading additional input from stdin...
{"type":"thread.started","thread_id":"01a02177-ee69-7d70-953d-72cf3d8639b9"}
{"type":"item.completed","item":{"id":"item_0","type":"error","message":"--dangerously-bypass-hook-trust is enabled."}}
{"type":"turn.started"}
{"type":"item.completed","item":{"id":"item_2","type":"agent_message","text":"OK"}}
{"type":"turn.completed","usage":{"input_tokens":14310,"output_tokens":5}}`

func TestParseClaudeJSONSuccess(t *testing.T) {
	out := parseClaudeJSON(claudeSuccessJSON)
	if !out.found {
		t.Fatal("found = false, want true")
	}
	if out.responseText != "OK" {
		t.Fatalf("responseText = %q, want %q", out.responseText, "OK")
	}
	if out.inputTokens != 2 || out.outputTokens != 4 {
		t.Fatalf("tokens = (%d, %d), want (2, 4)", out.inputTokens, out.outputTokens)
	}
	if out.costUSD == nil || *out.costUSD != 0.0693876 {
		t.Fatalf("costUSD = %v, want 0.0693876", out.costUSD)
	}
}

func TestParseClaudeJSONSkipsNonJSONPrefixLine(t *testing.T) {
	out := parseClaudeJSON(claudeErrorJSON)
	if !out.found {
		t.Fatal("found = false, want true (should skip the non-JSON diagnostic line and find the real result line)")
	}
	if !strings.Contains(out.responseText, "issue with the selected model") {
		t.Fatalf("responseText = %q, want it to contain the error message", out.responseText)
	}
	if out.inputTokens != 0 || out.outputTokens != 0 {
		t.Fatalf("tokens = (%d, %d), want (0, 0)", out.inputTokens, out.outputTokens)
	}
}

func TestParseClaudeJSONGarbageFallsBackNotFound(t *testing.T) {
	out := parseClaudeJSON("not json at all, the CLI crashed before producing output")
	if out.found {
		t.Fatal("found = true, want false for unparseable input")
	}
}

func TestParseCodexJSONLSuccess(t *testing.T) {
	out := parseCodexJSONL(codexSuccessJSONL)
	if !out.found {
		t.Fatal("found = false, want true")
	}
	// error-type items' Message is included alongside the agent_message's
	// Text, in emission order.
	if !strings.Contains(out.responseText, "hook-trust") || !strings.Contains(out.responseText, "OK") {
		t.Fatalf("responseText = %q, want it to contain both the hook warning and the real answer", out.responseText)
	}
	if out.inputTokens != 14310 || out.outputTokens != 5 {
		t.Fatalf("tokens = (%d, %d), want (14310, 5)", out.inputTokens, out.outputTokens)
	}
}

func TestParseCodexJSONLGarbageFallsBackNotFound(t *testing.T) {
	out := parseCodexJSONL("Reading additional input from stdin...\nnot json either")
	if out.found {
		t.Fatal("found = true, want false for unparseable input")
	}
}

func TestApplyParsedOutputReplacesStdoutOnSuccess(t *testing.T) {
	result := &router.Result{Stdout: claudeSuccessJSON, ExitCode: 0}
	applyParsedOutput(result, "claude")
	if result.Stdout != "OK" {
		t.Fatalf("Stdout = %q, want %q (parsed response text)", result.Stdout, "OK")
	}
	if result.InputTokens != 2 || result.OutputTokens != 4 {
		t.Fatalf("tokens = (%d, %d), want (2, 4)", result.InputTokens, result.OutputTokens)
	}
}

func TestApplyParsedOutputFallsBackOnUnparseable(t *testing.T) {
	raw := "some completely unexpected output, not JSON"
	result := &router.Result{Stdout: raw, ExitCode: 1}
	applyParsedOutput(result, "claude")
	if result.Stdout != raw {
		t.Fatalf("Stdout = %q, want unchanged raw output %q when parsing fails", result.Stdout, raw)
	}
}

func TestApplyParsedOutputIgnoresUnknownBrand(t *testing.T) {
	raw := "whatever a future local-LLM adapter prints"
	result := &router.Result{Stdout: raw, ExitCode: 0}
	applyParsedOutput(result, "future-local-llm")
	if result.Stdout != raw {
		t.Fatalf("Stdout = %q, want unchanged raw output %q for an unrecognized brand", result.Stdout, raw)
	}
}

// --- accountEnv allowlist (OA-03 faz A1) ---

func TestAccountEnvOnlyPassesAllowlistedVariables(t *testing.T) {
	t.Setenv("AMADEUS_TEST_SECRET_CANARY", "should-not-leak")
	base := derivedBase(t, "sh-test")
	e := New(base)
	acc := shAccount(t, "/tmp/amadeus-test-config")

	env, err := e.accountEnv(acc)
	if err != nil {
		t.Fatalf("accountEnv: %v", err)
	}
	for _, kv := range env {
		if strings.HasPrefix(kv, "AMADEUS_TEST_SECRET_CANARY=") {
			t.Fatalf("accountEnv leaked a non-allowlisted variable: %v", env)
		}
	}
	var sawPath bool
	for _, kv := range env {
		if strings.HasPrefix(kv, "PATH=") {
			sawPath = true
		}
	}
	if !sawPath {
		t.Fatalf("accountEnv = %v, want it to include PATH (the test process itself always has one)", env)
	}
}

func TestAccountEnvClaudeMCPToolIdleTimeout(t *testing.T) {
	for _, tc := range []struct {
		name   string
		brand  string
		parent *string
		want   string
	}{
		{name: "claude default", brand: "claude", want: "0"},
		{name: "claude override", brand: "claude", parent: stringPointer("1234"), want: "1234"},
		{name: "claude empty override", brand: "claude", parent: stringPointer(""), want: ""},
		{name: "codex", brand: "codex", parent: stringPointer("1234")},
		{name: "local ollama", brand: "ollama", parent: stringPointer("1234")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(claudeMCPToolIdleTimeoutEnv, "")
			if tc.parent == nil {
				if err := os.Unsetenv(claudeMCPToolIdleTimeoutEnv); err != nil {
					t.Fatal(err)
				}
			} else {
				t.Setenv(claudeMCPToolIdleTimeoutEnv, *tc.parent)
			}
			acc := accounts.Account{ID: "idle-timeout-test", Brand: tc.brand}
			base := ""
			if tc.brand != "ollama" {
				base = derivedBase(t, acc.ID)
				acc.ConfigEnv = "AMADEUS_TEST_CONFIG_DIR"
			}
			env, err := New(base).accountEnv(acc)
			if err != nil {
				t.Fatalf("accountEnv: %v", err)
			}
			count := 0
			for _, entry := range env {
				if strings.HasPrefix(entry, claudeMCPToolIdleTimeoutEnv+"=") {
					count++
					if entry != claudeMCPToolIdleTimeoutEnv+"="+tc.want {
						t.Errorf("idle timeout = %q, want %q", entry, tc.want)
					}
				}
			}
			wantCount := 0
			if tc.brand == "claude" {
				wantCount = 1
			}
			if count != wantCount {
				t.Errorf("idle timeout entries = %d, want %d", count, wantCount)
			}
		})
	}
}

func stringPointer(value string) *string { return &value }

func TestRunDoesNotLeakUnallowlistedParentEnvToSubprocess(t *testing.T) {
	t.Setenv("AMADEUS_TEST_SECRET_CANARY", "should-not-leak")
	base := derivedBase(t, "sh-test")
	e := New(base)
	acc := shAccount(t, "/tmp/amadeus-test-config")

	result, err := e.Run(context.Background(), acc, "-c", []string{
		`echo "canary=[$AMADEUS_TEST_SECRET_CANARY]"`,
	}, "", nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(result.Stdout, "canary=[]") {
		t.Fatalf("Stdout = %q, want the canary variable to be empty in the subprocess", result.Stdout)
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

func TestRunGivesTheAgentProcessItsSessionIdAndNothingInherited(t *testing.T) {
	t.Setenv("AMADEUS_SESSION_ID", "inherited-from-the-gateway")
	e := New(t.TempDir())
	acc := shAccount(t, t.TempDir())
	script := `printf '%s' "${AMADEUS_SESSION_ID-unset}"`
	with, err := e.Run(callerenv.WithSession(context.Background(), "sess-9"), acc, "-c", []string{script}, "", nil)
	if err != nil || with.Stdout != "sess-9" {
		t.Fatalf("with a session: %q, %v", with.Stdout, err)
	}
	without, err := e.Run(context.Background(), acc, "-c", []string{script}, "", nil)
	if err != nil || without.Stdout != "unset" {
		t.Fatalf("without a session: %q, %v", without.Stdout, err)
	}
}

func TestAgentAccountEnvUsesIsolatedCodexHomeAndFileStore(t *testing.T) {
	base := t.TempDir()
	accountHome := filepath.Join(base, "account")
	if err := os.Mkdir(accountHome, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(accountHome, "auth.json"), []byte("fake"), 0600); err != nil {
		t.Fatal(err)
	}
	command := filepath.Join(base, "codex")
	if err := os.WriteFile(command, []byte("#!/bin/sh\nprintf 'codex-cli 0.160.1\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	account := accounts.Account{ID: "account", Brand: "codex", ConfigEnv: "CODEX_HOME", Command: command}
	env, args, err := New(base).agentAccountEnv(account, &agents.Agent{ID: "agent"}, "", []string{"--ignore-user-config"})
	if err != nil {
		t.Fatal(err)
	}
	home := environmentValue(env, "CODEX_HOME")
	if home == accountHome || !strings.Contains(home, ".amadeus-agents") {
		t.Fatal("agent HOME not selected")
	}
	if !equalSlices(args, []string{"--ignore-user-config", "-c", `cli_auth_credentials_store="file"`}) {
		t.Fatalf("unexpected args: %v", args)
	}
}

// The CLI environment allowlist moved to internal/envfilter (H5.2a); what a
// claude/codex process may inherit must not change with it.
func TestInheritedEnvAllowlistIsUnchanged(t *testing.T) {
	want := []string{"PATH", "HOME", "USER", "LOGNAME", "SHELL", "TMPDIR", "TEMP", "TZ", "LANG", "LC_ALL", "LC_CTYPE", "TERM"}
	if !reflect.DeepEqual(inheritedEnvAllowlist, want) {
		t.Fatalf("inheritedEnvAllowlist = %v, want %v", inheritedEnvAllowlist, want)
	}
}
