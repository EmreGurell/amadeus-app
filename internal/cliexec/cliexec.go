// Package cliexec is the real router.Executor: it runs an account's CLI as a
// subprocess, isolated via that account's config-dir env var, and maps
// brand + prompt + args to the CLI's actual invocation shape.
package cliexec

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/agyacp"
	"amadeus/internal/bridgeauth"
	"amadeus/internal/callerenv"
	"amadeus/internal/envfilter"
	"amadeus/internal/router"
	"amadeus/internal/sessioncarry"
	"amadeus/internal/systemresources"
	"amadeus/internal/turnbudget"
)

// maxScanLine caps how long a single JSON/JSONL line from a CLI's structured
// output can be before bufio.Scanner gives up - large enough for real code
// dumps in a response, small enough to not read an unbounded amount into memory.
const maxScanLine = 10 * 1024 * 1024

const claudeMCPToolIdleTimeoutEnv = "CLAUDE_CODE_MCP_TOOL_IDLE_TIMEOUT"

// DefaultTimeout is the inactivity limit for streaming CLI invocations.
const DefaultTimeout = turnbudget.DefaultInactivityTimeout

// resolveTimeout picks agent.TimeoutSeconds over the executor's own Timeout
// when the agent declares one (OA-03 Faz D) - a persisted per-agent policy
// is meant to bound that agent's turns regardless of which account serves
// them, so it wins over the executor-wide default rather than the other way
// around. Falls back to base, then DefaultTimeout, exactly as before this
// field existed.
func resolveTimeout(base time.Duration, agent *agents.Agent) time.Duration {
	if agent != nil && agent.TimeoutSeconds > 0 {
		return time.Duration(agent.TimeoutSeconds) * time.Second
	}
	if base > 0 {
		return base
	}
	return DefaultTimeout
}

// Executor runs accounts' CLIs as real subprocesses. Zero value uses DefaultTimeout.
type UsageObserver interface {
	BeginTurn(accounts.Account) func()
	ObserveClaude(accounts.Account, json.RawMessage, time.Time)
}

type Executor struct {
	Usage     UsageObserver
	Processes *systemresources.Registry
	Timeout   time.Duration
	// OllamaHTTPClient overrides the Ollama API client, mainly for tests.
	OllamaHTTPClient *http.Client
	// ConfigBaseDir is THIS machine's account config root. An account's own
	// config dir is derived from it as <base>/<account_id> rather than read
	// off the account record, whose config_path belongs to whichever machine
	// ran the login - see internal/accounts.ResolveConfigDir.
	ConfigBaseDir string
}

// New returns an Executor with DefaultTimeout, resolving account config dirs
// under configBaseDir (accounts.DefaultConfigBaseDir is the usual value).
func New(configBaseDir string) *Executor {
	return &Executor{Timeout: DefaultTimeout, ConfigBaseDir: configBaseDir, Processes: systemresources.NewRegistry()}
}

// inheritedEnvAllowlist is every variable name accountEnv passes through
// from the gateway process's own environment (OA-03 faz A1). Deliberately
// an allowlist, not a denylist that tries to name every secret to strip -
// a denylist is only ever as complete as the list of secrets someone
// remembered to add to it, and the gateway process's own environment
// today holds real credentials (the gateway's own bearer token, the
// GitHub OAuth client secret - all exported by the launcher scripts)
// that a claude/codex CLI subprocess has no legitimate reason to
// ever see.
//
// The list itself lives in internal/envfilter so the Bash tool's allowlist mode
// starts from the same names (H5.2a).
//
// Chosen for what a real CLI binary and the npx-spawned MCP servers it
// launches (Amadeus#13 skill wiring) plausibly need to run at all -
// resolving its own binary and Node/npm, finding a home directory for
// its own cache/config fallbacks, and behaving reasonably for locale/
// terminal output - not for anything Amadeus-specific. Live-verify
// against a real claude/codex invocation (including an npx-based MCP
// skill) before trusting this list is complete; too narrow fails loudly
// (the CLI or an MCP server refuses to start), which is the safe
// direction to be wrong in - never too wide.
var inheritedEnvAllowlist = envfilter.BaseNames()

// accountEnv builds the subprocess environment for one account: a fixed
// allowlist of the gateway process's own environment (see
// inheritedEnvAllowlist) plus, for accounts that isolate a login, the
// config-dir env var pointed at this machine's directory for that
// account.
//
// An account with no ConfigEnv (local-only CLIs, Amadeus#14) has no login to
// isolate and needs no config directory resolution.
func (e *Executor) accountEnv(account accounts.Account) ([]string, error) {
	return e.buildAccountEnv(account, true)
}

// AccountEnv shares turn isolation with read-only CLI probes without logging identities.
func (e *Executor) AccountEnv(account accounts.Account) ([]string, error) {
	return e.buildAccountEnv(account, false)
}
func (e *Executor) buildAccountEnv(account accounts.Account, warn bool) ([]string, error) {
	// Every CLI this package starts gets its environment here. The router
	// refuses these accounts first; a caller that does not go through it must
	// not start whatever executable the row happens to name (H3.1b).
	if accounts.NativeOnlyBrand(account.Brand) {
		return nil, fmt.Errorf("%s markasının CLI'ı yok, yalnız native motorda çalışır", account.Brand)
	}
	env := make([]string, 0, len(inheritedEnvAllowlist)+2)
	for _, name := range inheritedEnvAllowlist {
		if v, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+v)
		}
	}
	if account.Brand == "claude" {
		// Approval waits can outlast Claude's default MCP silence limit.
		value, ok := os.LookupEnv(claudeMCPToolIdleTimeoutEnv)
		if !ok {
			value = "0"
		}
		env = append(env, claudeMCPToolIdleTimeoutEnv+"="+value)
	}
	if account.ConfigEnv == "" {
		return env, nil
	}
	dir, err := accounts.ResolveConfigDir(e.ConfigBaseDir, account)
	if err != nil {
		return nil, err
	}
	if warn && dir.Warning != "" {
		log.Print(dir.Warning)
	}
	return append(env, account.ConfigEnv+"="+dir.Path), nil
}

// carrySession brings a chat about to be resumed into the account's config
// directory when an earlier login's directory still holds it (sessioncarry).
// Best effort: the turn goes on either way and the CLI says what it misses.
// The log names neither a path nor a chat.
func (e *Executor) carrySession(account accounts.Account, sessionID string) {
	if sessionID == "" || account.ConfigEnv == "" {
		return
	}
	dir, err := accounts.ResolveConfigDir(e.ConfigBaseDir, account)
	if err != nil {
		return // accountEnv reports it
	}
	carried, err := sessioncarry.Ensure(account.Brand, e.ConfigBaseDir, dir.Path, sessionID)
	if err != nil {
		var pathErr *os.PathError
		var linkErr *os.LinkError
		switch {
		case errors.As(err, &pathErr):
			err = pathErr.Err
		case errors.As(err, &linkErr):
			err = linkErr.Err
		}
		log.Printf("cliexec: %s: a chat of an earlier login could not be brought over: %v", account.Brand, err)
	} else if carried {
		log.Printf("cliexec: %s: a chat of an earlier login was brought over", account.Brand)
	}
}

func (e *Executor) agentAccountEnv(account accounts.Account, agent *agents.Agent, sessionID string, args []string) ([]string, []string, error) {
	e.carrySession(account, sessionID)
	env, err := e.accountEnv(account)
	if err != nil || account.Brand != "codex" || agent == nil {
		return env, args, err
	}
	dir, isolated, err := accounts.CodexAgentHome(e.ConfigBaseDir, account, agent.ID, sessionID)
	if err != nil {
		return nil, nil, err
	}
	if !isolated {
		return env, args, nil
	}
	for i := range env {
		if strings.HasPrefix(env[i], "CODEX_HOME=") {
			env[i] = "CODEX_HOME=" + dir.Path
		}
	}
	args = append(append([]string(nil), args...), "-c", `cli_auth_credentials_store="file"`)
	return env, args, nil
}

// Run implements router.Executor. workDir, if non-empty, becomes the
// subprocess's cmd.Dir - set per-invocation (exec.Cmd is created fresh each
// call), so concurrent Run calls with different workDir values are safe.
// agent, if non-nil, has its identity/policy (agents.RuntimeContext) injected
// into the invocation - see prepareIdentity for how, per brand. nil is the
// pre-2026-09-11 behavior (role-based/agent-less routing has no identity to
// inject).
func (e *Executor) Run(ctx context.Context, account accounts.Account, prompt string, args []string, workDir string, agent *agents.Agent) (router.Result, error) {
	timeout := resolveTimeout(e.Timeout, agent)
	ctx, cancel := turnbudget.WithTimeout(ctx, timeout)
	defer cancel()

	if account.Brand == agyacp.Brand {
		result, err := e.runAntigravity(ctx, cancel, account, prompt, args, workDir, "", agent, nil, nil, nil)
		if result.ReportedFailure != "" {
			// Nobody listens to events here: the exit code says it failed.
			result.ExitCode = 1
		}
		return result, err
	}

	env, args, err := e.agentAccountEnv(account, agent, "", args)
	if err != nil {
		return router.Result{}, fmt.Errorf("cliexec: %s (account %s): %w", account.Command, account.ID, err)
	}
	// The error is the person-facing refusal (cage on, no safe bridge route);
	// it goes out as is, before anything is started.
	runEnv, args, err := bridgeauth.PrepareCodex(account.Command, callerenv.Append(ctx, env), args)
	if err != nil {
		return router.Result{}, err
	}

	identity := ""
	if agent != nil {
		identity = agents.RuntimeContext(*agent)
	}
	idArgs, promptPrefix, effectiveWorkDir, cleanupIdentity, err := prepareIdentity(account.Brand, identity, workDir, args...)
	if err != nil {
		return router.Result{}, fmt.Errorf("cliexec: %s (account %s): %w", account.Command, account.ID, err)
	}
	defer func() { _ = cleanupIdentity() }()

	cmd := exec.CommandContext(ctx, account.Command, buildArgs(account, promptPrefix+prompt, append(idArgs, args...))...)
	doneArgv, err := shortenArgv(cmd, account.Brand, promptPrefix+prompt)
	if err != nil {
		return router.Result{}, err
	}
	defer doneArgv()
	cmd.Env = runEnv
	// Cancelling this call must stop the agent's whole process tree, not just
	// the process Amadeus started - see isolateProcessGroup.
	isolateProcessGroup(cmd)
	if effectiveWorkDir != "" {
		cmd.Dir = effectiveWorkDir
	}

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if e.Usage != nil {
		defer e.Usage.BeginTurn(account)()
	}
	runErr := cmd.Start()
	if runErr == nil {
		release := e.Processes.Track(ctx, cmd.Process.Pid, cancel)
		runErr = cmd.Wait()
		release()
	}
	result := router.Result{Stdout: stdout.String(), Stderr: stderr.String()}
	applyParsedOutput(&result, account.Brand)

	if ctx.Err() != nil {
		// Timed out or was cancelled - an infrastructure failure, not a
		// CLI-level signal for the router's rate-limit detector to read.
		return result, fmt.Errorf("cliexec: %s (account %s): %w", account.Command, account.ID, turnbudget.Error(ctx))
	}

	var exitErr *exec.ExitError
	switch {
	case runErr == nil:
		result.ExitCode = 0
		return result, nil
	case errors.As(runErr, &exitErr):
		// Process ran and exited non-zero - not an Executor-level error, the
		// router's rate-limit detector inspects this via Result.
		result.ExitCode = exitErr.ExitCode()
		return result, nil
	default:
		// Failed to even start (binary missing, permission denied, ...).
		return result, fmt.Errorf("cliexec: start %s (account %s): %w", account.Command, account.ID, runErr)
	}
}

// buildArgs maps prompt + extra args to one CLI's actual invocation shape.
// Unknown brands pass the prompt through as the sole positional argument -
// the CLI-agnostic pool doesn't hardcode which brands exist.
func buildArgs(account accounts.Account, prompt string, extra []string) []string {
	var base []string
	switch account.Brand {
	case "claude":
		// --output-format json: structured envelope carries the actual
		// response text plus token/cost usage - see applyParsedOutput
		// (Amadeus#5). Confirmed 2026-08-21 to stay valid JSON on API
		// errors too (is_error:true, result holds the error text).
		base = []string{"-p", prompt, "--output-format", "json"}
	case "codex":
		// --json: JSONL event stream, one event per line - see
		// parseCodexJSONL. Flags go before the prompt and the prompt after
		// "--", as in buildCodexStreamArgs: a prompt such as "help" or "-V"
		// would otherwise be read as a subcommand or flag.
		return append(append([]string{"exec", "--json"}, extra...), "--", prompt)
	case "ollama":
		// `ollama run <model> <prompt>` runs one-shot (non-interactive, since
		// a prompt arg is given) and prints the plain-text response to
		// stdout - no structured output mode, so applyParsedOutput's default
		// case leaves it unparsed on purpose (Amadeus#14: no cost/token
		// tracking for local models). account.Model is required for this
		// brand; an empty Model produces `ollama run <prompt>`, which ollama
		// itself will reject.
		base = []string{"run", account.Model, prompt}
	default:
		base = []string{prompt}
	}
	return append(base, extra...)
}

// applyParsedOutput tries to extract the real response text and token/cost
// usage from result.Stdout (raw process output, already set by the caller)
// via the brand's structured output mode. On success it REPLACES
// result.Stdout with just the response text - router.DefaultRateLimitDetector
// and everything downstream keeps scanning "Stdout" exactly as before, just
// now populated from parsed text instead of a JSON/JSONL envelope. On
// failure to parse anything (unrecognized brand, or output that isn't valid
// structured output at all - e.g. the CLI crashed before producing any),
// result.Stdout is left untouched as a fallback.
func applyParsedOutput(result *router.Result, brand string) {
	var out parsedOutput
	switch brand {
	case "claude":
		out = parseClaudeJSON(result.Stdout)
	case "codex":
		out = parseCodexJSONL(result.Stdout)
	default:
		return
	}
	if !out.found {
		return
	}
	result.Stdout = out.responseText
	result.InputTokens = out.inputTokens
	result.OutputTokens = out.outputTokens
	result.CostUSD = out.costUSD
}

type parsedOutput struct {
	responseText string
	inputTokens  int
	outputTokens int
	costUSD      *float64
	found        bool
}

// claudeResultEnvelope is claude -p --output-format json's final line - see
// SCOPE.md or Amadeus#5 for a captured real example. Earlier lines (e.g. a
// bare "[claude-code:some_error] {...}" diagnostic prefix) are NOT valid
// JSON on their own and are skipped by the line scanner below, not parsed
// as this type.
type claudeResultEnvelope struct {
	Type         string   `json:"type"`
	Result       string   `json:"result"`
	IsError      bool     `json:"is_error"`
	TotalCostUSD *float64 `json:"total_cost_usd"`
	Usage        struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
	ModelUsageSinceLastResult map[string]claudeTurnModelUsage `json:"model_usage_since_last_result"`
}

// parseClaudeJSON scans raw line by line (claude's stdout can carry
// non-JSON diagnostic lines before the real result) and keeps the LAST line
// that decodes as a claudeResultEnvelope with type "result" - both success
// and is_error:true responses use this envelope.
func parseClaudeJSON(raw string) parsedOutput {
	sc := bufio.NewScanner(strings.NewReader(raw))
	sc.Buffer(make([]byte, 0, 64*1024), maxScanLine)

	var last *claudeResultEnvelope
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var env claudeResultEnvelope
		if err := json.Unmarshal([]byte(line), &env); err != nil {
			continue
		}
		if env.Type == "result" {
			e := env
			last = &e
		}
	}
	if last == nil {
		return parsedOutput{}
	}
	return parsedOutput{
		responseText: last.Result,
		inputTokens:  last.Usage.InputTokens,
		outputTokens: last.Usage.OutputTokens,
		// A blocking call never resumes, so its session total is its own.
		costUSD: claudeTurnCost(last.TotalCostUSD, last.ModelUsageSinceLastResult, false),
		found:   true,
	}
}

// codexEventEnvelope is one line of codex exec --json's JSONL event stream.
// Text carries an agent_message's real content; Message carries an error
// item's text (e.g. a hook-trust warning today, but a real rate-limit
// message could plausibly surface the same way - included in responseText
// so DefaultRateLimitDetector's keyword scan still sees it).
type codexEventEnvelope struct {
	Type string `json:"type"`
	Item *struct {
		Type    string `json:"type"`
		Text    string `json:"text"`
		Message string `json:"message"`
	} `json:"item"`
	Usage *struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

// parseCodexJSONL scans raw line by line (codex's stdout can carry a
// "Reading additional input from stdin..." line before the JSONL events
// start - not valid JSON on its own, skipped like claude's diagnostic lines).
func parseCodexJSONL(raw string) parsedOutput {
	sc := bufio.NewScanner(strings.NewReader(raw))
	sc.Buffer(make([]byte, 0, 64*1024), maxScanLine)

	var textParts []string
	var inputTokens, outputTokens int
	found := false
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] != '{' {
			continue
		}
		var env codexEventEnvelope
		if err := json.Unmarshal([]byte(line), &env); err != nil {
			continue
		}
		found = true
		if env.Item != nil {
			switch env.Item.Type {
			case "agent_message":
				textParts = append(textParts, env.Item.Text)
			case "error":
				textParts = append(textParts, env.Item.Message)
			}
		}
		if env.Type == "turn.completed" && env.Usage != nil {
			inputTokens = env.Usage.InputTokens
			outputTokens = env.Usage.OutputTokens
		}
	}
	if !found {
		return parsedOutput{}
	}
	return parsedOutput{
		responseText: strings.Join(textParts, "\n"),
		inputTokens:  inputTokens,
		outputTokens: outputTokens,
		found:        true,
	}
}
