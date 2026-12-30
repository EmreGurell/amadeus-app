package httpapi

import (
	"amadeus/internal/bridgeauth"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	neturl "net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/callerenv"
	"amadeus/internal/harness"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/conversation"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/pending"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/sessionworker"
	"amadeus/internal/harness/tools"
	"amadeus/internal/knowledgegraph"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

func TestRetryInboxBusy(t *testing.T) {
	t.Run("retries until success", func(t *testing.T) {
		attempts := 0
		result, err := retryInboxBusy(func() (string, error) {
			attempts++
			if attempts < harnessInterruptMaxAttempts {
				return "", sessionlog.ErrInboxBusy
			}
			return "ok", nil
		})
		if err != nil || result != "ok" || attempts != harnessInterruptMaxAttempts {
			t.Fatalf("retry result=%q err=%v attempts=%d", result, err, attempts)
		}
	})

	t.Run("stops after the attempt limit", func(t *testing.T) {
		attempts := 0
		_, err := retryInboxBusy(func() (struct{}, error) {
			attempts++
			return struct{}{}, sessionlog.ErrInboxBusy
		})
		if !errors.Is(err, sessionlog.ErrInboxBusy) || attempts != harnessInterruptMaxAttempts {
			t.Fatalf("retry err=%v attempts=%d", err, attempts)
		}
	})
}

type fakeHarnessCLIExecutor struct {
	mu          sync.Mutex
	resumeIDs   []string
	args        [][]string
	workdirs    []string
	nextSession int
}

func TestApprovalEventCarriesOnceOnly(t *testing.T) {
	complex := approvalEvent(approval.Request{Tool: "Bash", Summary: "a && b &"})
	if complex.OnceOnly == nil || !*complex.OnceOnly {
		t.Fatal("approval event did not explicitly mark complex bash as once-only")
	}

	simple := approvalEvent(approval.Request{Tool: "Bash", Summary: "ls -la"})
	if simple.OnceOnly == nil || *simple.OnceOnly {
		t.Fatal("approval event did not explicitly mark simple bash as reusable")
	}
	encoded, err := json.Marshal(simple)
	if err != nil {
		t.Fatalf("marshal simple approval event: %v", err)
	}
	if !strings.Contains(string(encoded), `"once_only":false`) {
		t.Fatalf("simple approval event JSON omitted explicit false: %s", encoded)
	}
}

// fakeHarnessMCPExecutor acts like a provider CLI at the only boundary this
// acceptance needs: it discovers the invocation-local Amadeus MCP server,
// emits the provider's normalized tool event, and waits on the real HTTP tool
// call. That exercises the same approval and cancellation contexts as the
// actual Claude/Codex processes without spending model quota.
type fakeHarnessMCPExecutor struct {
	mu    sync.Mutex
	calls int
}

func (f *fakeHarnessMCPExecutor) Run(context.Context, accounts.Account, string, []string, string, *agents.Agent) (router.Result, error) {
	return router.Result{}, nil
}

func (f *fakeHarnessMCPExecutor) RunStream(ctx context.Context, _ accounts.Account, _ string, args []string, _ string, _ string, _ *agents.Agent, onEvent func(router.StreamEvent)) (router.Result, error) {
	f.mu.Lock()
	f.calls++
	f.mu.Unlock()

	url, err := harnessMCPURL(args)
	if err != nil {
		return router.Result{}, err
	}
	input := json.RawMessage(`{"path":"cli-approved.txt","content":"approved"}`)
	onEvent(router.StreamEvent{Type: "tool_use", Tool: "Write", Input: input})
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"Write","arguments":` + string(input) + `}}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		return router.Result{}, err
	}
	authorizeFakeCLI(req)
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		return router.Result{}, err
	}
	defer response.Body.Close()
	output, err := io.ReadAll(response.Body)
	if err != nil {
		return router.Result{}, err
	}
	if response.StatusCode != http.StatusOK {
		return router.Result{}, fmt.Errorf("fake CLI MCP status %d: %s", response.StatusCode, output)
	}
	onEvent(router.StreamEvent{Type: "tool_result", Tool: "Write", Output: string(output)})
	onEvent(router.StreamEvent{Type: "text", Delta: "tamam"})
	onEvent(router.StreamEvent{Type: "done", CLISessionID: "provider-session"})
	return router.Result{}, nil
}

func (f *fakeHarnessMCPExecutor) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func harnessMCPURL(args []string) (string, error) {
	url, err := harnessMCPURLOnly(args)
	if err == nil {
		rememberFakeCLIAuth(url, args)
	}
	return url, err
}

// fakeCLIAuth holds what a real CLI would present to a bridge, by bridge host:
// the Authorization header of Claude's --mcp-config, or the bearer token Codex
// reads from its environment. Discovering the URL is when the fake learns it.
var fakeCLIAuth sync.Map

func rememberFakeCLIAuth(rawURL string, args []string) {
	u, err := neturl.Parse(rawURL)
	if err != nil {
		return
	}
	for i, arg := range args {
		if arg != "--mcp-config" || i+1 >= len(args) {
			continue
		}
		config, err := os.ReadFile(args[i+1])
		if err != nil {
			return
		}
		var decoded struct {
			Servers map[string]struct {
				Headers map[string]string `json:"headers"`
			} `json:"mcpServers"`
		}
		if json.Unmarshal(config, &decoded) == nil {
			if auth := decoded.Servers["amadeus"].Headers["Authorization"]; auth != "" {
				fakeCLIAuth.Store(u.Host, auth)
			}
		}
		return
	}
	// A Codex subprocess reads it from its own environment (cliexec puts it
	// there); an in-process fake has it from the registry for the same args.
	token := os.Getenv(bridgeauth.EnvName)
	for _, e := range bridgeauth.AppendEnv(nil, args) {
		if t, ok := strings.CutPrefix(e, bridgeauth.EnvName+"="); ok {
			token = t
		}
	}
	if token != "" {
		fakeCLIAuth.Store(u.Host, "Bearer "+token)
	}
	// The headers helper route: run what Codex would run.
	for i := 0; i+1 < len(args); i++ {
		if v, ok := strings.CutPrefix(args[i+1], "mcp_servers.amadeus."+bridgeauth.HelperKey+"="); ok && args[i] == "-c" {
			fields := strings.Fields(strings.Trim(v, `"`))
			var out bytes.Buffer
			if len(fields) == 3 && bridgeauth.RunHeaders(fields[2:], &out) == nil {
				var headers map[string]string
				if json.Unmarshal(out.Bytes(), &headers) == nil && headers["Authorization"] != "" {
					fakeCLIAuth.Store(u.Host, headers["Authorization"])
				}
			}
		}
	}
}

// authorizeFakeCLI sets the header the fake CLI's real counterpart would send.
func authorizeFakeCLI(req *http.Request) {
	if auth, ok := fakeCLIAuth.Load(req.URL.Host); ok {
		req.Header.Set("Authorization", auth.(string))
	}
}

func harnessMCPURLOnly(args []string) (string, error) {
	for i, arg := range args {
		if arg == "--mcp-config" && i+1 < len(args) {
			config, err := os.ReadFile(args[i+1])
			if err != nil {
				return "", err
			}
			var decoded struct {
				Servers map[string]struct {
					URL string `json:"url"`
				} `json:"mcpServers"`
			}
			if err := json.Unmarshal(config, &decoded); err != nil {
				return "", err
			}
			if server, ok := decoded.Servers["amadeus"]; ok && server.URL != "" {
				return server.URL, nil
			}
		}
		const codexPrefix = "mcp_servers.amadeus.url="
		if strings.HasPrefix(arg, codexPrefix) {
			return strconv.Unquote(strings.TrimPrefix(arg, codexPrefix))
		}
	}
	return "", errors.New("fake CLI: Amadeus MCP URL not found")
}

// goalBridgeCLI is a provider CLI (Claude or Codex) on a main chat's approval
// bridge, scripted turn by turn (H7.1d-1): each run lists the bridge's tools
// (tools/list), calls the turn's tools through the real MCP server - their
// cards included - and ends as scripted. No real CLI runs.
type goalBridgeCLI struct {
	mu     sync.Mutex
	script []goalBridgeTurn
	runs   int
	// lists are the tool names each run was offered.
	lists [][]string
	// listBytes are the raw tools/list results each run was offered.
	listBytes []string
	// announce: every run says its CLI session first (a "session" event), as
	// the Claude CLI's init line does (H7.1d-2).
	announce bool
	// args, resumes and prompts are each run's argv, the CLI session it was
	// asked to resume ("" for none) and its user message.
	args             [][]string
	resumes, prompts []string
	// envs is the environment each run's process would get from its context
	// (callerenv): the session id and the extras a run was given.
	envs [][]string
	// workDirs is the directory each run was started in.
	workDirs []string
}

// runEnvs is each run's context-carried environment so far.
func (g *goalBridgeCLI) runEnvs() [][]string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([][]string(nil), g.envs...)
}

// goalBridgeTurn is one scripted CLI turn: its tool calls, then its end -
// "" a done with the usage below (Codex: what it reports), "hang" waits to
// be stopped (waiting closes first), "limit" a usage limit, "fail" a CLI error,
// both after a text. H7.1d-2: "empty" a done with no text, "is_error" the
// Claude CLI's error result (errText) after a text and an exit code (exit),
// "is_error_then_done" that error and then a text and a done in the same run
// (the turn went on), "epoch" a usage limit stating its reset (epoch, unix
// seconds).
type goalBridgeTurn struct {
	calls                     []goalBridgeCall
	input, output, cacheWrite int
	end                       string
	waiting                   chan struct{}
	errText                   string
	exit                      int
	epoch                     int64
	// afterCall, when set, runs after each call's result (its index).
	afterCall func(i int)
	// session, when set, is the CLI session the run names instead of the
	// brand's own (H7.1d-2 fix 1: another session fails the chat's bind).
	session string
	// acceptInput opens the run's input port (a message given to the running
	// turn is accepted); gate, when set, holds the run before it names its
	// session until it is closed (H7.1d-2 fix 2: a message is accepted, then
	// the bind fails).
	acceptInput bool
	gate        chan struct{}
}

type goalBridgeCall struct{ name, input string }

// RunStreamWithInput is RunStream for a run that takes messages while it runs
// (acceptInput); any other run is as RunStream.
func (g *goalBridgeCLI) RunStreamWithInput(ctx context.Context, a accounts.Account, prompt string, args []string, workDir string, cliSessionID string, agent *agents.Agent, input *router.TurnInput, onEvent func(router.StreamEvent)) (router.Result, error) {
	g.mu.Lock()
	accept := g.runs < len(g.script) && g.script[g.runs].acceptInput
	g.mu.Unlock()
	if accept {
		input.Open(&fakeInputPort{accept: true, delivered: make(chan []router.TurnInputMessage, 4)})
	}
	return g.RunStream(ctx, a, prompt, args, workDir, cliSessionID, agent, onEvent)
}

func (g *goalBridgeCLI) queue(turns ...goalBridgeTurn) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.script = append(g.script, turns...)
}

func (g *goalBridgeCLI) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.runs
}

func (g *goalBridgeCLI) offered() ([][]string, []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([][]string(nil), g.lists...), append([]string(nil), g.listBytes...)
}

func (g *goalBridgeCLI) Run(context.Context, accounts.Account, string, []string, string, *agents.Agent) (router.Result, error) {
	return router.Result{}, nil
}

// runArgs, resumed and prompted are each run's argv, resumed CLI session and
// user message so far.
func (g *goalBridgeCLI) runArgs() [][]string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([][]string(nil), g.args...)
}

func (g *goalBridgeCLI) resumed() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.resumes...)
}

func (g *goalBridgeCLI) prompted() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.prompts...)
}

// runWorkDirs is the working directory each run was started in.
func (g *goalBridgeCLI) runWorkDirs() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.workDirs...)
}

func (g *goalBridgeCLI) RunStream(ctx context.Context, a accounts.Account, prompt string, args []string, workDir string, cliSessionID string, _ *agents.Agent, onEvent func(router.StreamEvent)) (router.Result, error) {
	g.mu.Lock()
	var turn goalBridgeTurn
	if g.runs < len(g.script) {
		turn = g.script[g.runs]
	}
	g.runs++
	g.workDirs = append(g.workDirs, workDir)
	g.args = append(g.args, append([]string(nil), args...))
	g.envs = append(g.envs, callerenv.Append(ctx, nil))
	g.resumes = append(g.resumes, cliSessionID)
	g.prompts = append(g.prompts, prompt)
	announce := g.announce
	g.mu.Unlock()
	if turn.gate != nil {
		// A first event opens the stream (its headers carry the turn's id).
		onEvent(router.StreamEvent{Type: "text", Delta: "."})
		select {
		case <-turn.gate:
		case <-ctx.Done():
			return router.Result{}, ctx.Err()
		}
	}
	if announce {
		session := a.Brand + "-session"
		if turn.session != "" {
			session = turn.session
		}
		onEvent(router.StreamEvent{Type: "session", CLISessionID: session})
	}
	url, err := harnessMCPURL(args)
	if err != nil {
		return router.Result{}, err
	}
	list, err := mcpRPC(ctx, url, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if err != nil {
		return router.Result{}, err
	}
	var listed struct {
		Result json.RawMessage `json:"result"`
	}
	var tools struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(list, &listed); err != nil {
		return router.Result{}, err
	}
	if err := json.Unmarshal(listed.Result, &tools); err != nil {
		return router.Result{}, err
	}
	names := make([]string, 0, len(tools.Tools))
	for _, t := range tools.Tools {
		names = append(names, t.Name)
	}
	g.mu.Lock()
	g.lists = append(g.lists, names)
	g.listBytes = append(g.listBytes, string(listed.Result))
	g.mu.Unlock()
	for i, c := range turn.calls {
		id := "call_" + strconv.Itoa(i+1)
		onEvent(router.StreamEvent{Type: "tool_use", Tool: c.name, CallID: id, Input: json.RawMessage(c.input)})
		body := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":` + strconv.Quote(c.name) + `,"arguments":` + c.input + `}}`
		raw, err := mcpRPC(ctx, url, body)
		if err != nil {
			return router.Result{}, err
		}
		var res struct {
			Result struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
				IsError bool `json:"isError"`
			} `json:"result"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return router.Result{}, err
		}
		text := ""
		for _, part := range res.Result.Content {
			text += part.Text
		}
		onEvent(router.StreamEvent{Type: "tool_result", Tool: c.name, CallID: id, Output: text, IsError: res.Result.IsError})
		if turn.afterCall != nil {
			turn.afterCall(i)
		}
	}
	switch turn.end {
	case "hang":
		// The stream answers at its first event.
		onEvent(router.StreamEvent{Type: "text", Delta: "çalışıyor"})
		close(turn.waiting)
		<-ctx.Done()
		return router.Result{}, ctx.Err()
	case "limit":
		onEvent(router.StreamEvent{Type: "text", Delta: "yarım"})
		return router.Result{ExitCode: 1, Stderr: "usage limit reached"}, nil
	case "fail":
		onEvent(router.StreamEvent{Type: "text", Delta: "yarım"})
		return router.Result{ExitCode: 1, Stderr: "boom"}, nil
	case "auth":
		// The Claude CLI's typed authentication failure (cliexec's stream parser).
		onEvent(router.StreamEvent{Type: "error", Terminal: true, Code: "authentication_failed", Message: "Authentication failed"})
		return router.Result{ExitCode: 1}, nil
	case "epoch":
		onEvent(router.StreamEvent{Type: "text", Delta: "yarım"})
		return router.Result{ExitCode: 1, Stderr: "Claude AI usage limit reached|" + strconv.FormatInt(turn.epoch, 10)}, nil
	case "is_error", "is_error_then_done":
		// The Claude CLI's error result (cliexec's parseResult).
		onEvent(router.StreamEvent{Type: "text", Delta: "yarım"})
		onEvent(router.StreamEvent{Type: "error", Terminal: true, Message: turn.errText})
		if turn.end == "is_error" {
			return router.Result{ExitCode: turn.exit}, nil
		}
	case "empty":
		onEvent(router.StreamEvent{Type: "done", CLISessionID: a.Brand + "-session", InputTokens: turn.input, OutputTokens: turn.output})
		return router.Result{}, nil
	}
	onEvent(router.StreamEvent{Type: "text", Delta: "tamam"})
	onEvent(router.StreamEvent{Type: "done", CLISessionID: a.Brand + "-session",
		InputTokens: turn.input, OutputTokens: turn.output, CacheCreationInputTokens: turn.cacheWrite})
	if turn.end == "done_then_fail" {
		// The executor fails after it has said done.
		return router.Result{}, fmt.Errorf("yürütücü düştü")
	}
	return router.Result{}, nil
}

// mcpRPC posts one JSON-RPC message to the bridge's MCP server.
func mcpRPC(ctx context.Context, url, body string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	authorizeFakeCLI(req)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	out, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fake CLI MCP status %d: %s", res.StatusCode, out)
	}
	return out, nil
}

// goalBridgeFixture is the desktop chat handler with its approval bridge, a
// session store (the goal record) and the scripted CLI behind the router's
// claude-1 and codex-1 accounts.
type goalBridgeFixture struct {
	cli     *goalBridgeCLI
	r       *router.Router
	deps    *HarnessDeps
	h       http.Handler
	server  *httptest.Server
	starter *chatTurnStarter
	workDir string
}

func newGoalBridgeFixture(t *testing.T, opts ...HandlerOption) *goalBridgeFixture {
	t.Helper()
	return newGoalBridgeFixtureRouted(t, nil, opts...)
}

// newGoalBridgeFixtureRouted is newGoalBridgeFixture with the router's
// options (H7.1d-2: a short cooldown).
func newGoalBridgeFixtureRouted(t *testing.T, routerOpts []router.Option, opts ...HandlerOption) *goalBridgeFixture {
	t.Helper()
	hf := newHarnessFixture(t, "http://127.0.0.1:1")
	t.Cleanup(func() { _ = hf.events.Close() })
	openGoalRoomStore(t, hf.deps)
	sessions, err := NewChatStreamSessions(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &goalBridgeFixture{cli: &goalBridgeCLI{}, deps: hf.deps, workDir: t.TempDir()}
	opts = append([]HandlerOption{WithChatStreamSessions(sessions), captureChatStarter(&f.starter)}, opts...)
	f.r = prefixRouter(t, f.cli, routerOpts...)
	f.h = NewHandler(f.r, testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t),
		testAccountsTable(t), testAccountAuthDeps(t), hf.deps, opts...)
	f.server = httptest.NewServer(f.h)
	t.Cleanup(f.server.Close)
	t.Cleanup(func() { StopGoalLoop(hf.deps) })
	return f
}

// goalBridgeStream is a chat turn's event stream.
type goalBridgeStream struct {
	turnID  string
	decoder *json.Decoder
	seen    []router.StreamEvent
}

// start posts a chat turn (the fixture's folder unless body names one).
func (f *goalBridgeFixture) start(t *testing.T, body map[string]any) *goalBridgeStream {
	t.Helper()
	if _, ok := body["workdir"]; !ok && body["cli_session_id"] == nil {
		body["workdir"] = f.workDir
	}
	if _, ok := body["prompt"]; !ok {
		body["prompt"] = "devam"
	}
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.server.URL+"/v1/chat/stream", strings.NewReader(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	if res.StatusCode != http.StatusOK {
		out, _ := io.ReadAll(res.Body)
		t.Fatalf("chat status %d: %s", res.StatusCode, out)
	}
	return &goalBridgeStream{turnID: res.Header.Get("X-Amadeus-Turn-Id"), decoder: json.NewDecoder(res.Body)}
}

// until reads up to the next event of type typ and returns it.
func (s *goalBridgeStream) until(t *testing.T, typ string) router.StreamEvent {
	t.Helper()
	for {
		var ev router.StreamEvent
		if err := s.decoder.Decode(&ev); err != nil {
			t.Fatalf("waiting for %s after %v: %v", typ, streamTypes(s.seen), err)
		}
		s.seen = append(s.seen, ev)
		if ev.Type == typ {
			return ev
		}
	}
}

// rest reads the stream to its end; it returns every event the stream had.
func (s *goalBridgeStream) rest(t *testing.T) []router.StreamEvent {
	t.Helper()
	for {
		var ev router.StreamEvent
		if err := s.decoder.Decode(&ev); err == io.EOF {
			return s.seen
		} else if err != nil {
			t.Fatalf("stream after %v: %v", streamTypes(s.seen), err)
		}
		s.seen = append(s.seen, ev)
	}
}

func streamTypes(events []router.StreamEvent) []string {
	out := make([]string, 0, len(events))
	for _, ev := range events {
		out = append(out, ev.Type)
	}
	return out
}

// turn runs a whole chat turn with no card and returns its events.
func (f *goalBridgeFixture) turn(t *testing.T, body map[string]any) []router.StreamEvent {
	t.Helper()
	return f.start(t, body).rest(t)
}

// decide answers a card.
func (f *goalBridgeFixture) decide(t *testing.T, approvalID, decision string) {
	t.Helper()
	if res := doRequest(t, f.h, http.MethodPost, "/v1/harness/approvals/"+approvalID, `{"decision":"`+decision+`"}`, nil); res.Code != http.StatusOK {
		t.Fatalf("decision %s: %d %s", decision, res.Code, res.Body.String())
	}
}

// H7.1d-1 acceptance 8: a gateway turn on the bridge (a goal turn's body
// here) never writes the chat's recorded mode and runs on its kept mode,
// narrowed to a choice made after the claim, its gate attached through it
// (gatewayTurnMode.attach); it has no person to approve a goal's raise.
func TestGoalBridgeGatewayTurnKeepsTheChatsMode(t *testing.T) {
	f := newGoalBridgeFixture(t)
	ctx := context.Background()
	sessionID := f.chat(t, "claude", map[string]any{"approval_mode": "auto_risky"})
	g := f.seed(t, sessionID, 8)
	if mode, _ := f.deps.Engine.Room.SessionApprovalMode(ctx, sessionID); mode != "auto_risky" {
		t.Fatalf("recorded mode %q", mode)
	}
	attached := make(chan string, 4)
	chatGatewayGateAttached = func(chatID string, mode agents.ApprovalMode) { attached <- chatID + " " + string(mode) }
	t.Cleanup(func() { chatGatewayGateAttached = nil })
	kept, mode, err := claimGoalTurnMode(ctx, f.deps, sessionID, "")
	if err != nil || mode != agents.ApprovalModeAutoRisky {
		t.Fatalf("claim %q %v", mode, err)
	}
	// The person narrows the chat after the claim.
	if err := f.deps.Engine.Room.SetSessionApprovalMode(ctx, sessionID, "ask"); err != nil {
		t.Fatal(err)
	}
	f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{{tools.ToolSetGoalBudget, `{"max_turns":20}`}}, input: 3})
	body := chatStreamRequest{Brand: "claude", CLISessionID: "claude-session", Prompt: "hedef turu", DisplayPrompt: "Hedef turu 1/8",
		ApprovalMode: agents.ApprovalModeFullAuto, resumeMode: kept, goalTurn: &chatGoalTurn{goalID: g.ID, notice: "Hedef turu 1/8"}}
	turnID, failure := f.starter.startDetached(ctx, body, chatTurnCaller{source: chatTurnFromGoal})
	if failure != nil {
		kept.release()
		t.Fatal(failure.err)
	}
	if events := replayTurn(t, f.server.URL, turnID); len(events) == 0 {
		t.Fatal("no events")
	}
	select {
	case got := <-attached:
		if got != sessionID+" ask" {
			t.Fatalf("gate attached %q", got)
		}
	default:
		t.Fatal("the gateway turn's gate was not attached through its kept mode")
	}
	if mode, _ := f.deps.Engine.Room.SessionApprovalMode(ctx, sessionID); mode != "ask" {
		t.Fatalf("the gateway turn wrote the chat's mode: %q", mode)
	}
	// No person: the raise is refused, not carded.
	if cur, _, _ := f.deps.Engine.Room.SessionGoal(ctx, sessionID); cur.MaxTurns != 8 {
		t.Fatalf("goal %+v", cur)
	}
}

func TestHarnessRecorderDefersFailureUntilFinalWorkerAttempt(t *testing.T) {
	store, err := sessionlog.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.Append(context.Background(), sessionlog.Event{
		SessionID: "retry-session", TurnID: "retry-turn", Type: sessionlog.TurnStarted,
	}); err != nil {
		t.Fatal(err)
	}

	intermediate := newHarnessEventRecorder(store, "retry-session", "retry-turn", "codex-1")
	intermediate.deferFailure = true
	if err := intermediate.Record(context.Background(), router.StreamEvent{Type: "error", Message: "temporary"}); err != nil {
		t.Fatal(err)
	}
	if err := intermediate.Fail(context.Background(), errors.New("temporary")); err != nil {
		t.Fatal(err)
	}

	final := newHarnessEventRecorder(store, "retry-session", "retry-turn", "codex-1")
	if err := final.Record(context.Background(), router.StreamEvent{Type: "error", Message: "terminal"}); err != nil {
		t.Fatal(err)
	}
	if err := final.Record(context.Background(), router.StreamEvent{Type: "error", Message: "late duplicate"}); err != nil {
		t.Fatal(err)
	}
	events, err := store.After(context.Background(), "retry-session", 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	failed := 0
	for _, event := range events {
		if event.Type == sessionlog.TurnFailed {
			failed++
		}
	}
	if failed != 1 {
		t.Fatalf("turn.failed count = %d, events=%+v", failed, events)
	}
}

// TestHarnessRecorderCorrelatesParallelToolResultsByCallID is OA-09's core
// regression test (2026-09-13 audit, live evidence): a real capture of two
// parallel calls (Bash + Penpot's MCP tool) had the Bash timeout's result
// land on the Penpot item instead - the old recorder tracked exactly one
// mutable toolID, overwritten by whichever tool_use was recorded most
// recently. Reproduces the same shape (two tool_use events before either
// result arrives) AND the reversed-order case (the second call's result
// completes first) - both directions must land on the correct item.
func TestHarnessRecorderCorrelatesParallelToolResultsByCallID(t *testing.T) {
	store, err := sessionlog.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.Append(context.Background(), sessionlog.Event{
		SessionID: "parallel-session", TurnID: "parallel-turn", Type: sessionlog.TurnStarted,
	}); err != nil {
		t.Fatal(err)
	}

	r := newHarnessEventRecorder(store, "parallel-session", "parallel-turn", "claude-1")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(r.Record(context.Background(), router.StreamEvent{Type: "tool_use", Tool: "Bash", CallID: "call-bash"}))
	must(r.Record(context.Background(), router.StreamEvent{Type: "tool_use", Tool: "penpot", CallID: "call-penpot"}))
	// Reversed order on purpose: the SECOND call's result (penpot) completes
	// first - the live bug's exact shape, where result order does not match
	// tool_use order.
	must(r.Record(context.Background(), router.StreamEvent{Type: "tool_result", CallID: "call-penpot", Output: "penpot ok"}))
	must(r.Record(context.Background(), router.StreamEvent{Type: "tool_result", CallID: "call-bash", Output: "bash timeout", IsError: true}))

	events, err := store.After(context.Background(), "parallel-session", 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	byItem := map[string][]sessionlog.Event{}
	for _, e := range events {
		byItem[e.ItemID] = append(byItem[e.ItemID], e)
	}

	var bashItem, penpotItem string
	for _, e := range events {
		if e.Type != sessionlog.ToolCalled {
			continue
		}
		var payload router.StreamEvent
		if err := json.Unmarshal(e.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		switch payload.Tool {
		case "Bash":
			bashItem = e.ItemID
		case "penpot":
			penpotItem = e.ItemID
		}
	}
	if bashItem == "" || penpotItem == "" || bashItem == penpotItem {
		t.Fatalf("bashItem=%q penpotItem=%q, want two distinct non-empty items", bashItem, penpotItem)
	}

	resultPayload := func(itemID string) router.StreamEvent {
		t.Helper()
		for _, e := range byItem[itemID] {
			if e.Type != sessionlog.ToolCompleted {
				continue
			}
			var payload router.StreamEvent
			if err := json.Unmarshal(e.Payload, &payload); err != nil {
				t.Fatal(err)
			}
			return payload
		}
		t.Fatalf("no ToolCompleted recorded under item %q", itemID)
		return router.StreamEvent{}
	}

	if got := resultPayload(bashItem); got.Output != "bash timeout" || !got.IsError {
		t.Fatalf("bash item's result = %+v, want the bash timeout result, not the penpot one", got)
	}
	if got := resultPayload(penpotItem); got.Output != "penpot ok" || got.IsError {
		t.Fatalf("penpot item's result = %+v, want the penpot result, not the bash one", got)
	}
}

type fakeHarnessKnowledgeGraph struct {
	mu        sync.Mutex
	refreshes []string
}

func (*fakeHarnessKnowledgeGraph) Query(context.Context, string, knowledgegraph.Query) (string, error) {
	return "graph result", nil
}

func (f *fakeHarnessKnowledgeGraph) Refresh(_ context.Context, workdir string) (knowledgegraph.Freshness, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refreshes = append(f.refreshes, workdir)
	return knowledgegraph.Freshness{Mode: "incremental"}, nil
}

func (f *fakeHarnessCLIExecutor) Run(context.Context, accounts.Account, string, []string, string, *agents.Agent) (router.Result, error) {
	return router.Result{}, nil
}

func (f *fakeHarnessCLIExecutor) RunStream(_ context.Context, _ accounts.Account, _ string, args []string, workdir, resumeID string, _ *agents.Agent, onEvent func(router.StreamEvent)) (router.Result, error) {
	f.mu.Lock()
	f.resumeIDs = append(f.resumeIDs, resumeID)
	f.args = append(f.args, append([]string(nil), args...))
	f.workdirs = append(f.workdirs, workdir)
	f.nextSession++
	providerID := fmt.Sprintf("provider-%d", f.nextSession)
	f.mu.Unlock()
	onEvent(router.StreamEvent{Type: "text", Delta: "CLI yanıtı"})
	onEvent(router.StreamEvent{Type: "done", CLISessionID: providerID})
	return router.Result{ExitCode: 0}, nil
}

func TestQueuedClaudeDriverResumesFromEventLogWithWorkdirGraphBridge(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	if err := f.deps.Engine.Accounts.Add(accounts.Account{
		ID: "claude-cli", Brand: "claude", Command: "claude", Active: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.deps.Engine.Agents.Add(agents.Agent{
		ID: "claude-worker", Name: "Claude Worker", Brand: "claude",
		AccountID: "claude-cli", Engine: agents.EngineBridge,
	}); err != nil {
		t.Fatal(err)
	}
	graph := &fakeHarnessKnowledgeGraph{}
	f.deps.Engine.KnowledgeGraph = graph
	cli := &fakeHarnessCLIExecutor{}
	f.deps.Router = router.New(f.deps.Engine.Accounts, cli, receipt.NewWriter(t.TempDir()),
		router.WithAgents(f.deps.Engine.Agents))

	for i := 1; i <= 2; i++ {
		body, err := json.Marshal(harnessStreamRequest{
			AgentID: "claude-worker", AccountID: "claude-cli", SessionID: "s-cli",
			CommandID: fmt.Sprintf("cmd-%d", i), TurnID: fmt.Sprintf("turn-%d", i),
			Prompt: fmt.Sprintf("prompt-%d", i), WorkDir: f.workDir,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.deps.executeQueuedTurn(context.Background(), sessionlog.Command{
			ID: fmt.Sprintf("cmd-%d", i), SessionID: "s-cli", Type: "turn.start", Payload: body,
		}, sessionworker.Attempt{Number: 1, Max: 1}); err != nil {
			t.Fatalf("turn %d: %v", i, err)
		}
	}

	if !reflect.DeepEqual(cli.resumeIDs, []string{"", "provider-1"}) {
		t.Fatalf("resume ids = %v", cli.resumeIDs)
	}
	if !reflect.DeepEqual(cli.workdirs, []string{f.workDir, f.workDir}) {
		t.Fatalf("workdirs = %v", cli.workdirs)
	}
	for _, args := range cli.args {
		joined := strings.Join(args, " ")
		if !strings.Contains(joined, "--strict-mcp-config") || !strings.Contains(joined, "CodeGraph") {
			t.Fatalf("workdir graph bridge args missing: %v", args)
		}
	}
	providerID, err := f.events.LatestProviderSessionID(context.Background(), "s-cli")
	if err != nil || providerID != "provider-2" {
		t.Fatalf("persisted provider id = %q, err=%v", providerID, err)
	}
	if !reflect.DeepEqual(graph.refreshes, []string{f.workDir, f.workDir, f.workDir, f.workDir}) {
		t.Fatalf("graph refresh lifecycle = %v", graph.refreshes)
	}
}

// codexHomesFor gives the harness router the accounts config base dir the
// real gateway always passes, with a derived home per listed account so a
// codex candidate can have its per-agent profile written (3a-2: a codex
// candidate without a resolvable CODEX_HOME is skipped, never run on the
// process's own ~/.codex).
func codexHomesFor(t *testing.T, accountIDs ...string) router.Option {
	t.Helper()
	base := t.TempDir()
	for _, id := range accountIDs {
		if err := os.MkdirAll(filepath.Join(base, id), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", id, err)
		}
	}
	return router.WithAccountsConfigBaseDir(base)
}

func TestQueuedCodexDriverResumesWithInvocationLocalGraphBridge(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	personal := filepath.Join(home, ".agents", "skills", "personal", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(personal), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(personal, []byte("---\nname: personal\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	if err := f.deps.Engine.Accounts.Add(accounts.Account{
		ID: "codex-cli", Brand: "codex", Command: "codex", Active: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.deps.Engine.Agents.Add(agents.Agent{
		ID: "codex-worker", Name: "Codex Worker", Brand: "codex",
		AccountID: "codex-cli", Engine: agents.EngineCLI,
	}); err != nil {
		t.Fatal(err)
	}
	f.deps.Engine.KnowledgeGraph = &fakeHarnessKnowledgeGraph{}
	cli := &fakeHarnessCLIExecutor{}
	f.deps.Router = router.New(f.deps.Engine.Accounts, cli, receipt.NewWriter(t.TempDir()),
		router.WithAgents(f.deps.Engine.Agents), codexHomesFor(t, "codex-cli"))

	for i := 1; i <= 2; i++ {
		body, err := json.Marshal(harnessStreamRequest{
			AgentID: "codex-worker", AccountID: "codex-cli", SessionID: "s-codex",
			CommandID: fmt.Sprintf("codex-cmd-%d", i), TurnID: fmt.Sprintf("codex-turn-%d", i),
			Prompt: fmt.Sprintf("prompt-%d", i), WorkDir: f.workDir,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.deps.executeQueuedTurn(context.Background(), sessionlog.Command{
			ID: fmt.Sprintf("codex-cmd-%d", i), SessionID: "s-codex", Type: "turn.start", Payload: body,
		}, sessionworker.Attempt{Number: 1, Max: 1}); err != nil {
			t.Fatalf("turn %d: %v", i, err)
		}
	}

	if !reflect.DeepEqual(cli.resumeIDs, []string{"", "provider-1"}) {
		t.Fatalf("resume ids = %v", cli.resumeIDs)
	}
	for _, args := range cli.args {
		joined := strings.Join(args, " ")
		if !strings.Contains(joined, "--ignore-user-config") ||
			!strings.Contains(joined, "mcp_servers.amadeus.url=") ||
			!strings.Contains(joined, "mcp_servers.amadeus.default_tools_approval_mode=\"approve\"") {
			t.Fatalf("Codex graph bridge override missing: %v", args)
		}
		if !strings.Contains(joined, strings.Join(codexBridgeIsolationArgs, " ")) {
			t.Fatalf("Codex bridge isolation missing: %v", args)
		}
		if got, want := codexConfigValue(args, "skills.config"), `[{path="`+personal+`",enabled=false}]`; got != want {
			t.Fatalf("queued turn skills.config = %s, want %s", got, want)
		}
	}
	providerID, err := f.events.LatestProviderSessionID(context.Background(), "s-codex")
	if err != nil || providerID != "provider-2" {
		t.Fatalf("persisted provider id = %q, err=%v", providerID, err)
	}
}

func TestQueuedCLIDriversApprovalInterruptAndReplay(t *testing.T) {
	for _, tc := range []struct {
		brand  string
		engine agents.EngineMode
	}{
		{brand: "claude", engine: agents.EngineBridge},
		{brand: "codex", engine: agents.EngineCLI},
	} {
		t.Run(tc.brand+" approval", func(t *testing.T) {
			runCLIApprovalAcceptance(t, tc.brand, tc.engine)
		})
		t.Run(tc.brand+" interrupt", func(t *testing.T) {
			runCLIInterruptAcceptance(t, tc.brand, tc.engine)
		})
	}
}

func runCLIApprovalAcceptance(t *testing.T, brand string, mode agents.EngineMode) {
	t.Helper()
	f, executor, agentID, accountID := newCLIAcceptanceFixture(t, brand, mode)
	body, cancel, workerDone := queueCLIAcceptance(t, f, agentID, accountID, "approve")
	parked := waitForBrokerPending(t, f)
	decision := f.do(t, http.MethodPost, "/v1/harness/approvals/"+parked.ID, `{"decision":"once"}`)
	if decision.Code != http.StatusOK {
		cancel()
		t.Fatalf("approval status = %d: %s", decision.Code, decision.Body.String())
	}
	waitForHarnessStatus(t, f, "cli-approve", "completed")
	stopCLIAcceptanceWorker(t, cancel, workerDone)
	content, err := os.ReadFile(filepath.Join(f.workDir, "cli-approved.txt"))
	if err != nil || string(content) != "approved" {
		t.Fatalf("approved CLI output = %q, err=%v", content, err)
	}
	assertCLIApprovalEvents(t, replayHarnessEvents(t, f, "cli-approve"))
	assertCLICommandReplay(t, f, executor, body)
}

func runCLIInterruptAcceptance(t *testing.T, brand string, mode agents.EngineMode) {
	t.Helper()
	f, executor, agentID, accountID := newCLIAcceptanceFixture(t, brand, mode)
	body, cancel, workerDone := queueCLIAcceptance(t, f, agentID, accountID, "interrupt")
	waitForBrokerPending(t, f)
	interrupted := f.do(t, http.MethodPost, "/v1/harness/turns/cli-turn-interrupt/interrupt", "")
	if interrupted.Code != http.StatusAccepted {
		cancel()
		t.Fatalf("interrupt status = %d: %s", interrupted.Code, interrupted.Body.String())
	}
	waitForHarnessStatus(t, f, "cli-interrupt", "interrupted")
	stopCLIAcceptanceWorker(t, cancel, workerDone)
	events := replayHarnessEvents(t, f, "cli-interrupt")
	if countHarnessEvents(events, sessionlog.TurnInterrupted) != 1 ||
		countHarnessEvents(events, sessionlog.TurnFailed) != 0 ||
		countHarnessEvents(events, sessionlog.TurnCompleted) != 0 {
		t.Fatalf("interrupt terminal events = %+v", events)
	}
	assertCLICommandReplay(t, f, executor, body)
	if _, err := os.Stat(filepath.Join(f.workDir, "cli-approved.txt")); !os.IsNotExist(err) {
		t.Fatalf("interrupted write changed disk: %v", err)
	}
}

func queueCLIAcceptance(t *testing.T, f *harnessFixture, agentID, accountID, scenario string) (string, context.CancelFunc, <-chan error) {
	t.Helper()
	body := cliAcceptanceBody(t, f, agentID, accountID, scenario)
	if queued := f.do(t, http.MethodPost, "/v1/harness/turns", body); queued.Code != http.StatusAccepted {
		t.Fatalf("queue status = %d: %s", queued.Code, queued.Body.String())
	}
	ctx, cancel := context.WithCancel(context.Background())
	workerDone := make(chan error, 1)
	go func() { workerDone <- f.deps.RunWorker(ctx, scenario+"-worker") }()
	return body, cancel, workerDone
}

func stopCLIAcceptanceWorker(t *testing.T, cancel context.CancelFunc, workerDone <-chan error) {
	t.Helper()
	cancel()
	if err := <-workerDone; err != nil {
		t.Fatal(err)
	}
}

func assertCLIApprovalEvents(t *testing.T, events []sessionlog.Event) {
	t.Helper()
	for _, want := range []sessionlog.Type{
		sessionlog.ToolCalled, sessionlog.ApprovalAsked, sessionlog.ApprovalDecided,
		sessionlog.ToolCompleted, sessionlog.AssistantMessage, sessionlog.TurnCompleted,
	} {
		if countHarnessEvents(events, want) != 1 {
			t.Errorf("%s count = %d, events=%+v", want, countHarnessEvents(events, want), events)
		}
	}
}

func assertCLICommandReplay(t *testing.T, f *harnessFixture, executor *fakeHarnessMCPExecutor, body string) {
	t.Helper()
	replayed := f.do(t, http.MethodPost, "/v1/harness/turns", body)
	if replayed.Code != http.StatusAccepted || !strings.Contains(replayed.Body.String(), `"replayed":true`) {
		t.Fatalf("command replay = %d: %s", replayed.Code, replayed.Body.String())
	}
	if executor.count() != 1 {
		t.Fatalf("provider calls after replay = %d, want 1", executor.count())
	}
}

func newCLIAcceptanceFixture(t *testing.T, brand string, mode agents.EngineMode) (*harnessFixture, *fakeHarnessMCPExecutor, string, string) {
	t.Helper()
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	accountID := brand + "-acceptance-account"
	agentID := brand + "-acceptance-agent"
	if err := f.deps.Engine.Accounts.Add(accounts.Account{
		ID: accountID, Brand: brand, Command: brand, Active: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.deps.Engine.Agents.Add(agents.Agent{
		ID: agentID, Name: brand + " acceptance", Brand: brand,
		AccountID: accountID, Engine: mode,
	}); err != nil {
		t.Fatal(err)
	}
	executor := &fakeHarnessMCPExecutor{}
	f.deps.Router = router.New(f.deps.Engine.Accounts, executor, receipt.NewWriter(t.TempDir()),
		router.WithAgents(f.deps.Engine.Agents), codexHomesFor(t, accountID))
	return f, executor, agentID, accountID
}

func cliAcceptanceBody(t *testing.T, f *harnessFixture, agentID, accountID, scenario string) string {
	t.Helper()
	request := harnessStreamRequest{
		AgentID: agentID, AccountID: accountID, SessionID: "cli-" + scenario,
		CommandID: "cli-command-" + scenario, TurnID: "cli-turn-" + scenario,
		Prompt: "write the acceptance file", WorkDir: f.workDir,
	}
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func waitForHarnessStatus(t *testing.T, f *harnessFixture, sessionID, status string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		projection, err := f.events.ReadProjection(context.Background(), sessionID)
		if err == nil && projection.Status == status {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("%s session did not reach %s", sessionID, status)
}

func replayHarnessEvents(t *testing.T, f *harnessFixture, sessionID string) []sessionlog.Event {
	t.Helper()
	replay := f.do(t, http.MethodGet, "/v1/harness/events?session_id="+sessionID, "")
	if replay.Code != http.StatusOK {
		t.Fatalf("replay status = %d: %s", replay.Code, replay.Body.String())
	}
	return decodeSessionEvents(t, replay.Body.String())
}

func countHarnessEvents(events []sessionlog.Event, typ sessionlog.Type) int {
	count := 0
	for _, event := range events {
		if event.Type == typ {
			count++
		}
	}
	return count
}

// fakeOllama serves the /api/chat wire format the native engine's Ollama
// adapter speaks, replaying one scripted turn per request.
//
// A real HTTP server rather than a stub Provider: the endpoints under test
// assemble their own provider from the account table, so faking anything above
// the wire would skip exactly the wiring being tested.
type fakeOllama struct {
	turns       []string
	started     chan struct{}
	release     chan struct{}
	blockFirst  bool
	releaseOnce sync.Once

	// Guarded: the server's handler goroutine writes calls while the test
	// goroutine reads it to wait for a background run.
	mu       sync.Mutex
	calls    int
	requests []fakeOllamaRequest
}

type fakeOllamaRequest struct {
	Messages []struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	} `json:"messages"`
	Tools []struct {
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	} `json:"tools"`
}

func (f *fakeOllama) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *fakeOllama) request(index int) fakeOllamaRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests[index]
}

func (f *fakeOllama) unblock() {
	if f.release != nil {
		f.releaseOnce.Do(func() { close(f.release) })
	}
}

func (f *fakeOllama) start(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/chat" {
			http.NotFound(w, r)
			return
		}
		var request fakeOllamaRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		idx := f.calls
		f.calls++
		f.requests = append(f.requests, request)
		f.mu.Unlock()
		if idx == 0 && f.blockFirst {
			close(f.started)
			<-f.release
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		if idx < len(f.turns) {
			fmt.Fprint(w, f.turns[idx])
			return
		}
		fmt.Fprint(w, finalTurn("bitti"))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func savePausedWriteSession(t *testing.T, f *harnessFixture, sessionID, approvalID, content string) string {
	t.Helper()
	call := tools.Call{ID: "c1", Name: "Write",
		Input: json.RawMessage(fmt.Sprintf(`{"path":"a.txt","content":%q}`, content))}
	messages, err := harness.MarshalMessages([]harness.Message{
		{Role: harness.RoleUser, Content: "a.txt yaz"},
		{Role: harness.RoleAssistant, ToolCalls: []harness.ToolCall{
			{ID: "c1", Name: "Write", Input: call.Input},
		}},
	})
	if err != nil {
		t.Fatalf("MarshalMessages: %v", err)
	}
	req := approval.Classify(call)
	req.ID, req.SessionID = approvalID, sessionID
	if err := f.pending.Save(pending.Session{
		SessionID: sessionID, ApprovalID: approvalID, AgentID: "hera", AccountID: "ollama-1",
		Brand: "ollama", Model: "qwen3:8b", WorkDir: f.workDir,
		Messages: messages, PendingCall: call, Request: req,
	}); err != nil {
		t.Fatalf("pending.Save: %v", err)
	}
	return filepath.Join(f.workDir, "a.txt")
}

func waitForCall(t *testing.T, fake *fakeOllama) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for fake.count() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("sahte sağlayıcı hiç çağrılmadı")
		}
		time.Sleep(time.Millisecond)
	}
}

// toolTurn is a turn where the model asks for one tool call.
func toolTurn(name, args string) string {
	return fmt.Sprintf(`{"model":"qwen3:8b","message":{"role":"assistant","content":"","tool_calls":[{"id":"c1","function":{"name":%q,"arguments":%s}}]},"done":false}
{"model":"qwen3:8b","message":{"role":"assistant","content":""},"done":true,"done_reason":"stop","prompt_eval_count":10,"eval_count":5}
`, name, args)
}

// finalTurn is a turn where the model just answers.
func finalTurn(text string) string {
	return fmt.Sprintf(`{"model":"qwen3:8b","message":{"role":"assistant","content":%q},"done":false}
{"model":"qwen3:8b","message":{"role":"assistant","content":""},"done":true,"done_reason":"stop","prompt_eval_count":10,"eval_count":5}
`, text)
}

// harnessFixture is a fully wired native engine over a temp workdir.
type harnessFixture struct {
	deps    *HarnessDeps
	handler http.Handler
	// router is the handler's: its cooldown record is the native main
	// chat's too (H3.2c).
	router        *router.Router
	workDir       string
	pending       *pending.Store
	conversations *conversation.Store
	broker        *approval.Broker
	events        *sessionlog.Store
}

func newHarnessFixture(t *testing.T, ollamaURL string, opts ...HandlerOption) *harnessFixture {
	t.Helper()

	workDir := t.TempDir()
	stateDir := t.TempDir()
	pendingStore, err := pending.NewStore(filepath.Join(stateDir, "pending"))
	if err != nil {
		t.Fatalf("pending.NewStore: %v", err)
	}
	conversationStore, err := conversation.NewStore(filepath.Join(stateDir, "conversations"))
	if err != nil {
		t.Fatalf("conversation.NewStore: %v", err)
	}

	accountTable := accounts.New()
	if err := accountTable.Add(accounts.Account{
		ID: "ollama-1", Brand: "ollama", Command: "ollama",
		Model: "qwen3:8b", BaseURL: ollamaURL, Local: true, Active: true,
	}); err != nil {
		t.Fatalf("account Add: %v", err)
	}

	agentTable := agents.New()
	if err := agentTable.Add(agents.Agent{
		ID: "hera", Name: "Hera", Brand: "ollama", Engine: agents.EngineNative,
	}); err != nil {
		t.Fatalf("agent Add: %v", err)
	}
	if err := agentTable.Add(agents.Agent{
		ID: "cli-only", Name: "CLI", Brand: "ollama", Engine: agents.EngineCLI,
	}); err != nil {
		t.Fatalf("agent Add: %v", err)
	}
	if err := agentTable.Add(agents.Agent{
		ID: "cli-readonly", Name: "CLI RO", Brand: "ollama", Engine: agents.EngineCLI,
		FilesystemAccess: agents.FilesystemAccessReadOnly,
	}); err != nil {
		t.Fatalf("agent Add: %v", err)
	}

	broker := approval.NewBroker()
	engineDeps := &engine.Deps{
		Accounts:  accountTable,
		Agents:    agentTable,
		Pending:   pendingStore,
		Asker:     broker,
		AuditPath: filepath.Join(t.TempDir(), "approvals.jsonl"),
	}
	deps := NewHarnessDeps(engineDeps, broker, pendingStore, conversationStore)
	eventStore, err := sessionlog.OpenMemory()
	if err != nil {
		t.Fatalf("sessionlog.OpenMemory: %v", err)
	}
	deps.Events = eventStore

	r := testRouter(t, &fakeExecutor{})
	return &harnessFixture{
		deps: deps,
		handler: NewHandler(r, testVaultStore(t), "", testMemDeps(t),
			agentTable, testRoomsDeps(t), testSkillsDeps(t), accountTable, testAccountAuthDeps(t), deps, opts...),
		router:        r,
		workDir:       workDir,
		pending:       pendingStore,
		conversations: conversationStore,
		broker:        broker,
		events:        eventStore,
	}
}

func TestHarnessStreamRejectsWorkdirOutsideAllowedRoots(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1", WithAllowedWorkdirRoots([]string{t.TempDir()}))

	w := f.do(t, http.MethodPost, "/v1/harness/stream",
		`{"prompt":"selam","session_id":"s1","agent_id":"hera","workdir":"`+f.workDir+`"}`)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), errWorkdirOutsideRoots.Error()) {
		t.Errorf("hata dış kökü açıklamıyor: %s", w.Body.String())
	}
	if strings.Contains(w.Body.String(), f.workDir) {
		t.Errorf("hata denenen yolu sızdırıyor: %s", w.Body.String())
	}
}

func (f *harnessFixture) do(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, path, nil)
	} else {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	return w
}

func decodeEvents(t *testing.T, body string) []router.StreamEvent {
	t.Helper()
	var out []router.StreamEvent
	sc := bufio.NewScanner(strings.NewReader(body))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var ev router.StreamEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("NDJSON satırı çözümlenemedi (%q): %v", line, err)
		}
		out = append(out, ev)
	}
	return out
}

func eventsOfType(events []router.StreamEvent, typ string) []router.StreamEvent {
	var out []router.StreamEvent
	for _, e := range events {
		if e.Type == typ {
			out = append(out, e)
		}
	}
	return out
}

func decodeSessionEvents(t *testing.T, body string) []sessionlog.Event {
	t.Helper()
	var response struct {
		Events []sessionlog.Event `json:"events"`
	}
	if err := json.Unmarshal([]byte(body), &response); err != nil {
		t.Fatalf("session events çözümlenemedi: %v", err)
	}
	return response.Events
}

// A gateway started without -harness-dir has the routes but no engine. 503
// says "configured off", which is true; 404 would say the feature does not
// exist, which is not.
func TestHarnessEndpointsReportNotConfigured(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil,
		testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, "/v1/harness/stream", `{"prompt":"x"}`},
		{http.MethodPost, "/v1/harness/turns", `{"prompt":"x"}`},
		{http.MethodGet, "/v1/harness/sessions", ""},
		{http.MethodGet, "/v1/harness/events", ""},
		{http.MethodPost, "/v1/harness/approvals/ap-1", `{"decision":"once"}`},
	} {
		var r *http.Request
		if tc.body == "" {
			r = httptest.NewRequest(tc.method, tc.path, nil)
		} else {
			r = httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s = %d, want 503", tc.method, tc.path, w.Code)
		}
	}
}

func TestHarnessTurnEndpointsRejectAttachments(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	for _, path := range []string{
		"/v1/harness/turns",
		"/v1/harness/stream",
		"/v1/harness/turns/turn-1/steer",
	} {
		t.Run(path, func(t *testing.T) {
			w := f.do(t, http.MethodPost, path, `{"attachments":[]}`)
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "attachments are not supported") {
				t.Fatalf("POST %s status=%d body=%s, want explicit attachment rejection", path, w.Code, w.Body.String())
			}
		})
	}
}

func TestHarnessStreamValidatesRequest(t *testing.T) {
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))

	cases := []struct {
		name string
		body string
		want string
	}{
		{"prompt yok", `{"session_id":"s1","agent_id":"hera","workdir":"` + f.workDir + `"}`, "prompt"},
		{"session_id yok", `{"prompt":"selam","agent_id":"hera","workdir":"` + f.workDir + `"}`, "session_id"},
		{"workdir yok", `{"prompt":"selam","session_id":"s1","agent_id":"hera"}`, "workdir"},
		{"workdir yok olan yol", `{"prompt":"selam","session_id":"s1","agent_id":"hera","workdir":"/yok/boyle/bir/yer"}`, "workdir"},
		{"ajan yok", `{"prompt":"selam","session_id":"s1","agent_id":"","workdir":"` + f.workDir + `"}`, "agent_id"},
		{"bilinmeyen ajan", `{"prompt":"selam","session_id":"s1","agent_id":"yok","workdir":"` + f.workDir + `"}`, "ajan"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := f.do(t, http.MethodPost, "/v1/harness/stream", tc.body)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (body %s)", w.Code, w.Body.String())
			}
			if !strings.Contains(w.Body.String(), tc.want) {
				t.Errorf("hata %q içermiyor: %s", tc.want, w.Body.String())
			}
		})
	}
}

// An agent on the CLI engine reaching the native endpoint is a routing
// mistake. Running it anyway would change which credential is spent and which
// permission model applies, so it has to be refused with a fixable message.
func TestHarnessStreamRefusesNonNativeAgent(t *testing.T) {
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))

	w := f.do(t, http.MethodPost, "/v1/harness/stream",
		`{"prompt":"selam","session_id":"s1","agent_id":"cli-only","workdir":"`+f.workDir+`"}`)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", w.Code)
	}
	if !strings.Contains(w.Body.String(), "native") {
		t.Errorf("hata çözümü söylemiyor: %s", w.Body.String())
	}
}

func TestHarnessStreamRunsATurn(t *testing.T) {
	fake := &fakeOllama{turns: []string{finalTurn("merhaba Ada")}}
	f := newHarnessFixture(t, fake.start(t))

	w := f.do(t, http.MethodPost, "/v1/harness/stream",
		`{"prompt":"selam","session_id":"s1","agent_id":"hera","workdir":"`+f.workDir+`"}`)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/x-ndjson" {
		t.Errorf("Content-Type = %q", ct)
	}
	events := decodeEvents(t, w.Body.String())
	if len(eventsOfType(events, "text")) == 0 {
		t.Errorf("metin event'i yok: %+v", events)
	}
	if len(eventsOfType(events, "done")) != 1 {
		t.Errorf("done event'i = %d, want 1", len(eventsOfType(events, "done")))
	}
}

func TestHarnessStreamPersistsReplayableTurnEvents(t *testing.T) {
	fake := &fakeOllama{turns: []string{finalTurn("merhaba Ada")}}
	f := newHarnessFixture(t, fake.start(t))

	stream := f.do(t, http.MethodPost, "/v1/harness/stream",
		`{"prompt":"selam","session_id":"s-events","agent_id":"hera","workdir":"`+f.workDir+`"}`)
	if stream.Code != http.StatusOK {
		t.Fatalf("stream status = %d: %s", stream.Code, stream.Body.String())
	}
	if stream.Header().Get("X-Amadeus-Command-ID") == "" || stream.Header().Get("X-Amadeus-Turn-ID") == "" {
		t.Fatal("sunucu üretilen command_id ve turn_id başlıklarını döndürmedi")
	}

	replay := f.do(t, http.MethodGet, "/v1/harness/events?session_id=s-events", "")
	if replay.Code != http.StatusOK {
		t.Fatalf("replay status = %d: %s", replay.Code, replay.Body.String())
	}
	events := decodeSessionEvents(t, replay.Body.String())
	want := []sessionlog.Type{
		sessionlog.SessionCreated, sessionlog.TurnStarted, sessionlog.UserMessage,
		sessionlog.AssistantMessage, sessionlog.TurnCompleted,
	}
	if len(events) != len(want) {
		t.Fatalf("event sayısı = %d, want %d: %+v", len(events), len(want), events)
	}
	for i := range want {
		if events[i].Type != want[i] || events[i].Seq != int64(i+1) {
			t.Errorf("event[%d] = %s seq=%d, want %s seq=%d", i, events[i].Type, events[i].Seq, want[i], i+1)
		}
	}
	var assistant struct {
		Content string `json:"content"`
	}
	if err := json.Unmarshal(events[3].Payload, &assistant); err != nil || assistant.Content != "merhaba Ada" {
		t.Errorf("assistant payload = %s, err=%v", events[3].Payload, err)
	}

	after := f.do(t, http.MethodGet, "/v1/harness/events?session_id=s-events&after_seq=3&limit=2", "")
	if got := decodeSessionEvents(t, after.Body.String()); len(got) != 2 || got[0].Seq != 4 {
		t.Errorf("cursor replay = %+v", got)
	}
}

func TestHarnessStreamReplaysCommandWithoutRunningProviderAgain(t *testing.T) {
	fake := &fakeOllama{turns: []string{finalTurn("bir kez")}}
	f := newHarnessFixture(t, fake.start(t))
	body := `{"prompt":"selam","session_id":"s-idempotent","command_id":"cmd-1","turn_id":"turn-1","agent_id":"hera","workdir":"` + f.workDir + `"}`

	first := f.do(t, http.MethodPost, "/v1/harness/stream", body)
	second := f.do(t, http.MethodPost, "/v1/harness/stream", body)
	if first.Code != http.StatusOK || second.Code != http.StatusOK {
		t.Fatalf("statuses = %d, %d", first.Code, second.Code)
	}
	if second.Header().Get("X-Amadeus-Command-Replayed") != "true" {
		t.Error("tekrar yanıtı replay olarak işaretlenmedi")
	}
	if fake.count() != 1 {
		t.Errorf("provider çağrısı = %d, want 1", fake.count())
	}
	events, err := f.events.After(context.Background(), "s-idempotent", 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 5 {
		t.Errorf("tekrar yeni event yazdı: %+v", events)
	}
}

func TestHarnessTurnQueuesAndWorkerCompletesWithoutClientConnection(t *testing.T) {
	fake := &fakeOllama{turns: []string{finalTurn("arka planda bitti")}}
	f := newHarnessFixture(t, fake.start(t))
	body := `{"prompt":"çalış","session_id":"s-async","command_id":"cmd-async","turn_id":"turn-async","agent_id":"hera","workdir":"` + f.workDir + `"}`

	queued := f.do(t, http.MethodPost, "/v1/harness/turns", body)
	if queued.Code != http.StatusAccepted {
		t.Fatalf("queue status = %d: %s", queued.Code, queued.Body.String())
	}
	var response harnessTurnResponse
	if err := json.Unmarshal(queued.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Status != "queued" || response.Replayed || response.CommandID != "cmd-async" {
		t.Fatalf("queue response = %+v", response)
	}
	if fake.count() != 0 {
		t.Fatal("HTTP kabul isteği modeli doğrudan çalıştırdı")
	}

	replayed := f.do(t, http.MethodPost, "/v1/harness/turns", body)
	if replayed.Code != http.StatusAccepted {
		t.Fatalf("replay status = %d: %s", replayed.Code, replayed.Body.String())
	}
	if err := json.Unmarshal(replayed.Body.Bytes(), &response); err != nil || !response.Replayed {
		t.Fatalf("replay response = %+v, err=%v", response, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.deps.RunWorker(ctx, "test-worker") }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		projection, err := f.events.ReadProjection(context.Background(), "s-async")
		if err == nil && projection.Status == "completed" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("worker turu tamamlamadı: projection=%+v err=%v", projection, err)
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if fake.count() != 1 {
		t.Errorf("provider calls = %d, want 1", fake.count())
	}
	events, err := f.events.After(context.Background(), "s-async", 0, 20)
	if err != nil || len(events) != 5 || events[len(events)-1].Type != sessionlog.TurnCompleted {
		t.Errorf("async events = %+v, err=%v", events, err)
	}
}

func TestHarnessSteerRunsAsNextDurableTurn(t *testing.T) {
	fake := &fakeOllama{
		turns:      []string{finalTurn("ilk cevap"), finalTurn("yönlendirilmiş cevap")},
		blockFirst: true, started: make(chan struct{}), release: make(chan struct{}),
	}
	defer fake.unblock()
	f := newHarnessFixture(t, fake.start(t))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.deps.RunWorker(ctx, "steer-worker") }()

	startBody := `{"prompt":"ilk işi yap","session_id":"s-steer-live","command_id":"cmd-first",` +
		`"turn_id":"turn-first","agent_id":"hera","workdir":"` + f.workDir + `"}`
	if w := f.do(t, http.MethodPost, "/v1/harness/turns", startBody); w.Code != http.StatusAccepted {
		cancel()
		t.Fatalf("start = %d: %s", w.Code, w.Body.String())
	}
	select {
	case <-fake.started:
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("ilk tur başlamadı")
	}
	// max_turns makes this steer one that cannot join the running turn
	// (H2.8a, steerJoinsRunningTurn): it still runs as the next durable turn.
	// A qualifying steer joins the turn instead
	// (TestSteerJoinsAtTurnEndAfterTheStreamedAnswer).
	steerBody := `{"prompt":"önce testleri çalıştır","session_id":"s-steer-live","command_id":"cmd-next",` +
		`"turn_id":"turn-next","agent_id":"hera","workdir":"` + f.workDir + `","max_turns":5}`
	if w := f.do(t, http.MethodPost, "/v1/harness/turns/turn-first/steer", steerBody); w.Code != http.StatusAccepted {
		cancel()
		t.Fatalf("steer = %d: %s", w.Code, w.Body.String())
	}
	fake.unblock()
	waitForCompletedTurns(t, f.events, "s-steer-live", 2)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if fake.count() != 2 {
		t.Fatalf("provider calls = %d, want 2", fake.count())
	}
	events, err := f.events.After(context.Background(), "s-steer-live", 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	var prompts []string
	for _, event := range events {
		if event.Type == sessionlog.UserMessage {
			var payload struct {
				Content string `json:"content"`
			}
			_ = json.Unmarshal(event.Payload, &payload)
			prompts = append(prompts, payload.Content)
		}
	}
	if !reflect.DeepEqual(prompts, []string{"ilk işi yap", "önce testleri çalıştır"}) {
		t.Errorf("prompt sırası = %v", prompts)
	}
}

func waitForCompletedTurns(t *testing.T, store *sessionlog.Store, sessionID string, turns int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		projection, err := store.ReadProjection(context.Background(), sessionID)
		if err == nil && projection.Status == "completed" && projection.Turns == turns {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("%s oturumunda %d tur tamamlanmadı", sessionID, turns)
}

func TestHarnessTurnWorkerContinuesAfterSeparateApproval(t *testing.T) {
	fake := &fakeOllama{turns: []string{
		toolTurn("Write", `{"path":"async.txt","content":"onaylandı"}`),
		finalTurn("tamam"),
	}}
	f := newHarnessFixture(t, fake.start(t))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.deps.RunWorker(ctx, "approval-worker") }()

	body := `{"prompt":"dosyayı yaz","session_id":"s-approval-async","command_id":"cmd-approval-async","turn_id":"turn-approval-async","agent_id":"hera","workdir":"` + f.workDir + `"}`
	queued := f.do(t, http.MethodPost, "/v1/harness/turns", body)
	if queued.Code != http.StatusAccepted {
		cancel()
		t.Fatalf("queue status = %d: %s", queued.Code, queued.Body.String())
	}
	parked := waitForBrokerPending(t, f)
	decision := f.do(t, http.MethodPost, "/v1/harness/approvals/"+parked.ID, `{"decision":"once"}`)
	if decision.Code != http.StatusOK {
		cancel()
		t.Fatalf("approval status = %d: %s", decision.Code, decision.Body.String())
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		projection, err := f.events.ReadProjection(context.Background(), "s-approval-async")
		if err == nil && projection.Status == "completed" && projection.PendingApprovals == 0 {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("approved worker did not complete: projection=%+v err=%v", projection, err)
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(filepath.Join(f.workDir, "async.txt"))
	if err != nil || string(content) != "onaylandı" {
		t.Fatalf("approved output = %q, err=%v", content, err)
	}
}

func TestHarnessStreamContinuesConversationAndIsolatesSessions(t *testing.T) {
	fake := &fakeOllama{turns: []string{
		finalTurn("birinci cevap"),
		finalTurn("ikinci cevap"),
		finalTurn("başka oturum"),
	}}
	f := newHarnessFixture(t, fake.start(t))

	for _, tc := range []struct {
		session string
		prompt  string
	}{
		{"same", "birinci soru"},
		{"same", "ikinci soru"},
		{"fresh", "temiz soru"},
	} {
		w := f.do(t, http.MethodPost, "/v1/harness/stream",
			`{"prompt":`+fmt.Sprintf("%q", tc.prompt)+`,"session_id":`+fmt.Sprintf("%q", tc.session)+
				`,"agent_id":"hera","workdir":"`+f.workDir+`"}`)
		if w.Code != http.StatusOK {
			t.Fatalf("%s stream = %d: %s", tc.session, w.Code, w.Body.String())
		}
	}

	// 2026-09-11 identity fix: "hera" only sets Name (no Persona/Task), but
	// agents.RuntimeContext now produces real content from Name alone, so a
	// leading system message appears where it previously didn't (empty
	// systemPrompt used to mean no message at all).
	second := fake.request(1)
	if len(second.Messages) != 4 {
		t.Fatalf("ikinci tur mesajları = %+v, want system+önceki user+assistant ve yeni user", second.Messages)
	}
	if second.Messages[0].Role != "system" || !strings.Contains(second.Messages[0].Content, "Hera") {
		t.Errorf("ilk mesaj (system, Hera kimliğini taşımalı) = %+v", second.Messages[0])
	}
	if second.Messages[1].Content != "birinci soru" ||
		second.Messages[2].Content != "birinci cevap" ||
		second.Messages[3].Content != "ikinci soru" {
		t.Errorf("ikinci tur konuşması = %+v", second.Messages)
	}

	fresh := fake.request(2)
	if len(fresh.Messages) != 2 || fresh.Messages[0].Role != "system" || fresh.Messages[1].Content != "temiz soru" {
		t.Errorf("yeni session önceki konuşmayı sızdırdı: %+v", fresh.Messages)
	}
}

func TestHarnessSessionGrantCarriesNonBash(t *testing.T) {
	fake := &fakeOllama{turns: []string{
		toolTurn("Write", `{"path":"a.txt","content":"ilk"}`),
		finalTurn("yazdım"),
		toolTurn("Write", `{"path":"a.txt","content":"ikinci"}`),
		finalTurn("yine yazdım"),
	}}
	f := newHarnessFixture(t, fake.start(t))
	decisionErr := make(chan error, 1)
	go func() {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if requests := f.broker.Pending(); len(requests) == 1 {
				decisionErr <- f.broker.Decide(requests[0].ID, approval.DecisionSession)
				return
			}
			time.Sleep(time.Millisecond)
		}
		decisionErr <- fmt.Errorf("onay isteği gelmedi")
	}()

	body := `{"prompt":"yaz","session_id":"grant-write","agent_id":"hera","workdir":"` + f.workDir + `"}`
	first := f.do(t, http.MethodPost, "/v1/harness/stream", body)
	if err := <-decisionErr; err != nil {
		t.Fatal(err)
	}
	if first.Code != http.StatusOK {
		t.Fatalf("ilk stream = %d: %s", first.Code, first.Body.String())
	}
	if grants := f.deps.carriedSessionGrants("grant-write"); !containsString(grants, "Write:*") {
		t.Fatalf("taşınan izinler = %v, want Write:*", grants)
	}

	secondDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		secondDone <- f.do(t, http.MethodPost, "/v1/harness/stream", body)
	}()
	select {
	case second := <-secondDone:
		if second.Code != http.StatusOK {
			t.Fatalf("ikinci stream = %d: %s", second.Code, second.Body.String())
		}
		if cards := eventsOfType(decodeEvents(t, second.Body.String()), "approval_request"); len(cards) != 0 {
			t.Fatalf("taşınan non-bash izin yine soruldu: %+v", cards)
		}
	case <-time.After(5 * time.Second):
		if requests := f.broker.Pending(); len(requests) == 1 {
			_ = f.broker.Decide(requests[0].ID, approval.DecisionDeny)
		}
		t.Fatal("ikinci tur taşınan non-bash izinde bloke oldu")
	}
}

func TestHarnessSessionGrantTransferFiltersBash(t *testing.T) {
	deps := &HarnessDeps{}
	deps.rememberSessionGrants("s1", []string{"Bash:git status", "Write:*"})

	grants := deps.carriedSessionGrants("s1")
	if !containsString(grants, "Write:*") {
		t.Fatalf("non-bash izin taşınmadı: %v", grants)
	}
	for _, grant := range grants {
		if strings.HasPrefix(grant, "Bash:") {
			t.Fatalf("bash izni turlar arasına taşındı: %v", grants)
		}
	}
}

func TestHarnessSessionGrantsEvictLeastRecentlyUsed(t *testing.T) {
	deps := &HarnessDeps{}
	for i := 0; i < maxRememberedSessionGrants; i++ {
		sessionID := fmt.Sprintf("session-%03d", i)
		deps.rememberSessionGrants(sessionID, []string{"Write:*"})
		deps.sessionGrantLastTouched[sessionID] = time.Date(2000, 1, 1, 0, 0, i, 0, time.UTC)
	}

	// Both reading carried grants and remembering new ones refresh recency.
	deps.carriedSessionGrants("session-000")
	deps.rememberSessionGrants("session-001", []string{"Read:*"})
	deps.rememberSessionGrants("session-new", []string{"Write:*"})

	if got := len(deps.sessionGrants); got != maxRememberedSessionGrants {
		t.Fatalf("session grant sayısı = %d, want %d", got, maxRememberedSessionGrants)
	}
	if grants := deps.carriedSessionGrants("session-000"); !containsString(grants, "Write:*") {
		t.Fatalf("okunarak dokunulan oturum düşürüldü: %v", grants)
	}
	if grants := deps.carriedSessionGrants("session-001"); !containsString(grants, "Read:*") {
		t.Fatalf("yazılarak dokunulan oturum düşürüldü: %v", grants)
	}
	if grants := deps.carriedSessionGrants("session-002"); len(grants) != 0 {
		t.Fatalf("en eski oturum düşürülmedi: %v", grants)
	}

	deps.rememberSessionGrants("session-002", []string{"Read:*"})
	if grants := deps.carriedSessionGrants("session-002"); !containsString(grants, "Read:*") {
		t.Fatalf("düşürülen oturum yeniden izin alamadı: %v", grants)
	}
	if got := len(deps.sessionGrants); got != maxRememberedSessionGrants {
		t.Fatalf("yeniden izin sonrası session grant sayısı = %d, want %d", got, maxRememberedSessionGrants)
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestHarnessStreamRejectsConcurrentRunForSameSessionAndReleasesIt(t *testing.T) {
	fake := &fakeOllama{
		turns:      []string{finalTurn("birinci"), finalTurn("ikinci")},
		started:    make(chan struct{}),
		release:    make(chan struct{}),
		blockFirst: true,
	}
	f := newHarnessFixture(t, fake.start(t))
	defer fake.unblock()
	body := `{"prompt":"selam","session_id":"same","agent_id":"hera","workdir":"` + f.workDir + `"}`

	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		firstDone <- f.do(t, http.MethodPost, "/v1/harness/stream", body)
	}()
	select {
	case <-fake.started:
	case <-time.After(5 * time.Second):
		t.Fatal("ilk stream sağlayıcıya ulaşmadı")
	}

	conflict := f.do(t, http.MethodPost, "/v1/harness/stream", body)
	if conflict.Code != http.StatusConflict {
		t.Fatalf("eşzamanlı ikinci stream = %d, want 409: %s", conflict.Code, conflict.Body.String())
	}
	if !strings.Contains(conflict.Body.String(), "zaten çalışıyor") {
		t.Errorf("409 nedeni açıklamıyor: %s", conflict.Body.String())
	}

	fake.unblock()
	if first := <-firstDone; first.Code != http.StatusOK {
		t.Fatalf("ilk stream = %d: %s", first.Code, first.Body.String())
	}

	after := f.do(t, http.MethodPost, "/v1/harness/stream", body)
	if after.Code != http.StatusOK {
		t.Fatalf("ilk bittikten sonraki stream = %d, want 200: %s", after.Code, after.Body.String())
	}
}

// TestHarnessStreamSurvivesClientDisconnect is Amadeus#27 6a-5b's own
// acceptance test: TASKS.md Faz 8 #4's complaint was literally "laptop
// kapanınca tur ölür" - this proves closing the connection now only loses
// the live NDJSON tail, not the turn itself. It cancels the REQUEST's own
// context (what a dropped connection does to req.Context() in a real
// net/http server) while the fake provider is deliberately still blocked
// mid-call, then checks three separate signs of "the turn kept going and
// cleaned up correctly, entirely on its own": the session lock is released
// once the (still in-flight) turn actually finishes, the assistant's
// message lands in conversation history, and the durable event log ends in
// TurnCompleted - none of which the disconnected caller stuck around to see.
func TestHarnessStreamSurvivesClientDisconnect(t *testing.T) {
	fake := &fakeOllama{
		turns:   []string{finalTurn("bağlantı kesilse de bitti")},
		started: make(chan struct{}), release: make(chan struct{}), blockFirst: true,
	}
	f := newHarnessFixture(t, fake.start(t))
	body := `{"prompt":"selam","session_id":"s-disconnect","agent_id":"hera","workdir":"` + f.workDir + `"}`

	reqCtx, cancelReq := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodPost, "/v1/harness/stream", strings.NewReader(body)).WithContext(reqCtx)
	rec := httptest.NewRecorder()
	served := make(chan struct{})
	go func() {
		defer close(served)
		f.handler.ServeHTTP(rec, req)
	}()

	select {
	case <-fake.started:
	case <-time.After(5 * time.Second):
		t.Fatal("sağlayıcı hiç çağrılmadı")
	}

	// The "client" is gone now - handleHarnessStream must return promptly
	// without waiting for the (still-blocked) model call.
	cancelReq()
	select {
	case <-served:
	case <-time.After(5 * time.Second):
		t.Fatal("ServeHTTP bağlantı kesilince dönmedi")
	}

	// A second request for the same session, sent right after the first
	// "disconnected", must still see it as running - proving the turn is
	// genuinely still in flight server-side, not silently abandoned.
	stillRunning := f.do(t, http.MethodPost, "/v1/harness/stream", body)
	if stillRunning.Code != http.StatusConflict {
		t.Fatalf("kopuk istemcinin turu artık çalışmıyor gibi görünüyor: status=%d body=%s", stillRunning.Code, stillRunning.Body.String())
	}

	fake.unblock()

	deadline := time.Now().Add(5 * time.Second)
	for {
		f.deps.runningMu.Lock()
		_, running := f.deps.running["s-disconnect"]
		f.deps.runningMu.Unlock()
		if !running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("arka plandaki tur bitmedi (session kilidi hâlâ tutuluyor)")
		}
		time.Sleep(time.Millisecond)
	}

	messages, err := f.conversations.Load("s-disconnect")
	if err != nil {
		t.Fatalf("Conversations.Load: %v", err)
	}
	found := false
	for _, m := range messages {
		if m.Role == harness.RoleAssistant && strings.Contains(m.Content, "bağlantı kesilse de bitti") {
			found = true
		}
	}
	if !found {
		t.Fatalf("asistan cevabı kalıcı hale gelmedi: %+v", messages)
	}

	events, err := f.events.After(context.Background(), "s-disconnect", 0, 20)
	if err != nil || len(events) == 0 || events[len(events)-1].Type != sessionlog.TurnCompleted {
		t.Fatalf("event log = %+v, err=%v", events, err)
	}
}

func TestHarnessStreamAllowsDifferentSessionsConcurrently(t *testing.T) {
	fake := &fakeOllama{
		turns:      []string{finalTurn("birinci"), finalTurn("ikinci")},
		started:    make(chan struct{}),
		release:    make(chan struct{}),
		blockFirst: true,
	}
	f := newHarnessFixture(t, fake.start(t))
	defer fake.unblock()

	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		firstDone <- f.do(t, http.MethodPost, "/v1/harness/stream",
			`{"prompt":"selam","session_id":"s1","agent_id":"hera","workdir":"`+f.workDir+`"}`)
	}()
	select {
	case <-fake.started:
	case <-time.After(5 * time.Second):
		t.Fatal("ilk stream sağlayıcıya ulaşmadı")
	}

	second := f.do(t, http.MethodPost, "/v1/harness/stream",
		`{"prompt":"selam","session_id":"s2","agent_id":"hera","workdir":"`+f.workDir+`"}`)
	if second.Code != http.StatusOK {
		t.Fatalf("farklı session stream'i = %d, want 200: %s", second.Code, second.Body.String())
	}

	fake.unblock()
	if first := <-firstDone; first.Code != http.StatusOK {
		t.Fatalf("ilk stream = %d: %s", first.Code, first.Body.String())
	}
}

// A read-only tool runs without anyone being asked - the gate's rule table,
// reached through the real endpoint.
func TestHarnessStreamRunsAReadOnlyToolWithoutAsking(t *testing.T) {
	fake := &fakeOllama{turns: []string{
		toolTurn("Read", `{"path":"notes.md"}`),
		finalTurn("okudum"),
	}}
	f := newHarnessFixture(t, fake.start(t))
	if err := os.WriteFile(filepath.Join(f.workDir, "notes.md"), []byte("durum: eski"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	w := f.do(t, http.MethodPost, "/v1/harness/stream",
		`{"prompt":"notes.md oku","session_id":"s1","agent_id":"hera","workdir":"`+f.workDir+`"}`)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	events := decodeEvents(t, w.Body.String())
	if len(eventsOfType(events, "approval_request")) != 0 {
		t.Error("salt okuma aracı için onay istendi")
	}
	results := eventsOfType(events, "tool_result")
	if len(results) != 1 || !strings.Contains(results[0].Output, "durum: eski") {
		t.Errorf("tool_result = %+v", results)
	}
}

// The full live path: the loop stops, the card reaches the stream, the
// decision arrives on a second request, and the file on disk actually changes.
func TestHarnessStreamPausesForApprovalAndResumesOnDecision(t *testing.T) {
	fake := &fakeOllama{turns: []string{
		toolTurn("Write", `{"path":"a.txt","content":"yeni"}`),
		finalTurn("yazdım"),
	}}
	f := newHarnessFixture(t, fake.start(t))

	// The decision comes from a second request while the first is still
	// streaming, which is the only way this flow ever happens for real.
	go func() {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			p := f.broker.Pending()
			if len(p) == 1 {
				f.do(t, http.MethodPost, "/v1/harness/approvals/"+p[0].ID, `{"decision":"once"}`)
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()

	w := f.do(t, http.MethodPost, "/v1/harness/stream",
		`{"prompt":"a.txt yaz","session_id":"s1","agent_id":"hera","workdir":"`+f.workDir+`"}`)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	events := decodeEvents(t, w.Body.String())

	cards := eventsOfType(events, "approval_request")
	if len(cards) != 1 {
		t.Fatalf("approval_request = %d, want 1: %+v", len(cards), events)
	}
	card := cards[0]
	if card.ApprovalID == "" {
		t.Error("kart onay kimliği taşımıyor - karar gönderilecek adres yok")
	}
	if card.Tool != "Write" || card.Risk != string(approval.RiskWrite) {
		t.Errorf("kart = %+v", card)
	}
	if len(card.Signatures) == 0 {
		t.Error("kart izin kapsamını göstermiyor - bilinçli bir 'always' kararı verilemez")
	}
	if !strings.Contains(string(card.Input), "a.txt") {
		t.Errorf("kart araç girdisini taşımıyor: %s", card.Input)
	}

	// The decisive check, the same one every live verification in this issue
	// used: the filesystem actually changed.
	data, err := os.ReadFile(filepath.Join(f.workDir, "a.txt"))
	if err != nil {
		t.Fatalf("onaylanan yazma gerçekleşmedi: %v", err)
	}
	if string(data) != "yeni" {
		t.Errorf("dosya içeriği = %q, want yeni", data)
	}

	// The answered session must not be left looking parked.
	if list, _ := f.pending.List(); len(list) != 0 {
		t.Errorf("cevaplanan oturum diskte kaldı: %+v", list)
	}
	persisted, err := f.events.After(context.Background(), "s1", 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	var asked, decided bool
	for _, event := range persisted {
		asked = asked || event.Type == sessionlog.ApprovalAsked
		decided = decided || event.Type == sessionlog.ApprovalDecided
	}
	if !asked || !decided {
		t.Errorf("onay olayları eksik: %+v", persisted)
	}
	projection, err := f.events.ReadProjection(context.Background(), "s1")
	if err != nil || projection.PendingApprovals != 0 || projection.Status != "completed" {
		t.Errorf("onay sonrası projection = %+v, err=%v", projection, err)
	}
}

func TestHarnessStreamDenyRefusesTheCallButFinishesTheRun(t *testing.T) {
	fake := &fakeOllama{turns: []string{
		toolTurn("Write", `{"path":"a.txt","content":"yeni"}`),
		finalTurn("peki, başka yol deneyeyim"),
	}}
	f := newHarnessFixture(t, fake.start(t))

	go func() {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if p := f.broker.Pending(); len(p) == 1 {
				f.do(t, http.MethodPost, "/v1/harness/approvals/"+p[0].ID, `{"decision":"deny"}`)
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()

	w := f.do(t, http.MethodPost, "/v1/harness/stream",
		`{"prompt":"a.txt yaz","session_id":"s1","agent_id":"hera","workdir":"`+f.workDir+`"}`)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(f.workDir, "a.txt")); !os.IsNotExist(err) {
		t.Error("reddedilen yazma yine de gerçekleşti")
	}
	events := decodeEvents(t, w.Body.String())
	if len(eventsOfType(events, "done")) != 1 {
		t.Errorf("red döngüyü bitirdi - model başka yol deneyemedi: %+v", events)
	}
}

// pre_approved is what makes a night task run to completion without stopping.
func TestHarnessStreamPreApprovedSkipsTheQuestion(t *testing.T) {
	fake := &fakeOllama{turns: []string{
		toolTurn("Write", `{"path":"a.txt","content":"yeni"}`),
		finalTurn("yazdım"),
	}}
	f := newHarnessFixture(t, fake.start(t))

	w := f.do(t, http.MethodPost, "/v1/harness/stream",
		`{"prompt":"a.txt yaz","session_id":"s1","agent_id":"hera","workdir":"`+f.workDir+`",`+
			`"pre_approved":["Write:*"]}`)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	events := decodeEvents(t, w.Body.String())
	if len(eventsOfType(events, "approval_request")) != 0 {
		t.Error("ön-onaylı imza için yine de soruldu")
	}
	if _, err := os.Stat(filepath.Join(f.workDir, "a.txt")); err != nil {
		t.Errorf("ön-onaylı yazma gerçekleşmedi: %v", err)
	}
}

func TestHarnessApprovalValidatesDecision(t *testing.T) {
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))

	for _, d := range []string{`{"decision":"evet"}`, `{"decision":""}`, `{"decision":"auto"}`, `{"decision":"blocked"}`} {
		w := f.do(t, http.MethodPost, "/v1/harness/approvals/ap-1", d)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", d, w.Code)
		}
	}
}

func TestHarnessApprovalUnknownIsNotFound(t *testing.T) {
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))

	w := f.do(t, http.MethodPost, "/v1/harness/approvals/ap-yok", `{"decision":"once"}`)
	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404: %s", w.Code, w.Body.String())
	}
}

func TestHarnessApprovalRunningSessionIsConflict(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	savePausedWriteSession(t, f, "s-running", "ap-running", "bir kez")
	if !f.deps.startSession("s-running") {
		t.Fatal("test session kaydını başlatamadı")
	}
	defer f.deps.finishSession("s-running")

	w := f.do(t, http.MethodPost, "/v1/harness/approvals/ap-running", `{"decision":"once"}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409: %s", w.Code, w.Body.String())
	}
}

func TestHarnessApprovalConcurrentResumeRunsExactlyOnce(t *testing.T) {
	fake := &fakeOllama{turns: []string{finalTurn("devam")}}
	f := newHarnessFixture(t, fake.start(t))
	target := savePausedWriteSession(t, f, "s-race", "ap-race", "bir kez")

	start := make(chan struct{})
	responses := make(chan *httptest.ResponseRecorder, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			responses <- f.do(t, http.MethodPost, "/v1/harness/approvals/ap-race", `{"decision":"once"}`)
		}()
	}
	close(start)

	statuses := map[int]int{}
	for i := 0; i < 2; i++ {
		w := <-responses
		statuses[w.Code]++
	}
	if statuses[http.StatusAccepted] != 1 || statuses[http.StatusNotFound] != 1 {
		t.Fatalf("durumlar = %v, want bir 202 ve bir 404", statuses)
	}

	waitForCall(t, fake)
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, err := os.ReadFile(target)
		if err == nil && string(data) == "bir kez" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("resume aracı tamamlanmadı: data=%q err=%v", data, err)
		}
		time.Sleep(time.Millisecond)
	}

	if calls := fake.count(); calls != 1 {
		t.Errorf("Resume sağlayıcı çağrısı = %d, want tam 1", calls)
	}
}

func TestHarnessApprovalResumeBuildFailureKeepsDecisionPending(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	savePausedWriteSession(t, f, "s-build-error", "ap-build-error", "yazıldı")
	sess, err := f.pending.Load("s-build-error")
	if err != nil {
		t.Fatal(err)
	}
	sess.AgentID = "missing-after-restart"
	if err := f.pending.Save(sess); err != nil {
		t.Fatal(err)
	}

	w := f.do(t, http.MethodPost, "/v1/harness/approvals/ap-build-error", `{"decision":"once"}`)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500: %s", w.Code, w.Body.String())
	}
	if _, err := f.pending.ByApproval("ap-build-error"); err != nil {
		t.Fatalf("failed resume lost pending decision: %v", err)
	}
	events := replayHarnessEvents(t, f, "s-build-error")
	if countHarnessEvents(events, sessionlog.ApprovalDecided) != 0 {
		t.Fatalf("failed resume persisted an unapplied decision: %+v", events)
	}
	entries, err := os.ReadDir(f.pending.Dir())
	if err != nil || len(entries) != 1 || entries[0].Name() != "s-build-error.json" {
		t.Fatalf("pending files after failed resume = %+v, err=%v", entries, err)
	}
}

func TestHarnessApprovalResumeFailureDoesNotLeakClaim(t *testing.T) {
	fake := &fakeOllama{turns: []string{"{geçersiz-json}\n"}}
	f := newHarnessFixture(t, fake.start(t))
	savePausedWriteSession(t, f, "s-error", "ap-error", "yazıldı")

	w := f.do(t, http.MethodPost, "/v1/harness/approvals/ap-error", `{"decision":"once"}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202: %s", w.Code, w.Body.String())
	}
	waitForCall(t, fake)

	deadline := time.Now().Add(5 * time.Second)
	for {
		entries, err := os.ReadDir(f.pending.Dir())
		if err != nil {
			t.Fatalf("ReadDir: %v", err)
		}
		if len(entries) == 0 {
			break
		}
		if time.Now().After(deadline) {
			var names []string
			for _, entry := range entries {
				names = append(names, entry.Name())
			}
			t.Fatalf("Resume hatasından sonra claim sızdı: %v", names)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestHarnessApprovalResumeBlocksSameSessionStream(t *testing.T) {
	fake := &fakeOllama{
		turns:      []string{finalTurn("resume"), finalTurn("yeni tur")},
		started:    make(chan struct{}),
		release:    make(chan struct{}),
		blockFirst: true,
	}
	f := newHarnessFixture(t, fake.start(t))
	defer fake.unblock()
	savePausedWriteSession(t, f, "s-resume", "ap-resume", "resume")

	w := f.do(t, http.MethodPost, "/v1/harness/approvals/ap-resume", `{"decision":"once"}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("approval = %d, want 202: %s", w.Code, w.Body.String())
	}
	select {
	case <-fake.started:
	case <-time.After(5 * time.Second):
		t.Fatal("arka plan Resume sağlayıcıya ulaşmadı")
	}

	body := `{"prompt":"yeni","session_id":"s-resume","agent_id":"hera","workdir":"` + f.workDir + `"}`
	conflict := f.do(t, http.MethodPost, "/v1/harness/stream", body)
	if conflict.Code != http.StatusConflict {
		t.Fatalf("Resume sırasında stream = %d, want 409: %s", conflict.Code, conflict.Body.String())
	}

	fake.unblock()
	deadline := time.Now().Add(5 * time.Second)
	for {
		after := f.do(t, http.MethodPost, "/v1/harness/stream", body)
		if after.Code == http.StatusOK {
			break
		}
		if after.Code != http.StatusConflict {
			t.Fatalf("Resume sonrası stream = %d: %s", after.Code, after.Body.String())
		}
		if time.Now().After(deadline) {
			t.Fatal("Resume bittikten sonra session kaydı bırakılmadı")
		}
		time.Sleep(time.Millisecond)
	}
}

// The acceptance criterion: nobody is waiting in memory (the gateway was
// restarted), the decision arrives anyway, and the work still gets done.
func TestHarnessApprovalResumesASessionAfterRestart(t *testing.T) {
	fake := &fakeOllama{turns: []string{finalTurn("devam ettim")}}
	f := newHarnessFixture(t, fake.start(t))

	// A session file exactly as an interrupted run would have left it: the
	// conversation ends with the assistant asking for the tool, and nothing in
	// this process is parked on it.
	target := filepath.Join(f.workDir, "a.txt")
	call := tools.Call{ID: "c1", Name: "Write",
		Input: json.RawMessage(`{"path":"a.txt","content":"restart sonrası"}`)}
	messages, err := harness.MarshalMessages([]harness.Message{
		{Role: harness.RoleUser, Content: "a.txt yaz"},
		{Role: harness.RoleAssistant, ToolCalls: []harness.ToolCall{
			{ID: "c1", Name: "Write", Input: call.Input},
		}},
	})
	if err != nil {
		t.Fatalf("MarshalMessages: %v", err)
	}
	req := approval.Classify(call)
	req.ID, req.SessionID = "ap-restart", "s1"
	_, err = f.events.Dispatch(context.Background(), sessionlog.Command{
		ID: "cmd-restart", SessionID: "s1", Type: "turn.start",
		ActorKind: sessionlog.ActorClient,
	}, []sessionlog.Event{
		{SessionID: "s1", Type: sessionlog.SessionCreated},
		{SessionID: "s1", TurnID: "turn-restart", Type: sessionlog.TurnStarted},
		{SessionID: "s1", TurnID: "turn-restart", Type: sessionlog.UserMessage},
	})
	if err != nil {
		t.Fatalf("session event seed: %v", err)
	}
	// The payload is the real tool_use StreamEvent shape a live ToolCalled
	// event carries (not approvalEvent's approval_request shape) - its
	// CallID ("c1", matching PendingCall.ID below) is what OA-09's
	// resumeEventRecorder now keys the resumed tool_result back to this
	// exact item id ("tool-restart") by.
	if _, err := f.events.Append(context.Background(), sessionlog.Event{
		SessionID: "s1", TurnID: "turn-restart", ItemID: "tool-restart",
		Type: sessionlog.ToolCalled, Payload: mustJSON(router.StreamEvent{
			Type: "tool_use", Tool: call.Name, Input: call.Input, CallID: call.ID,
		}),
	}); err != nil {
		t.Fatalf("tool called seed: %v", err)
	}
	if _, err := f.events.Append(context.Background(), sessionlog.Event{
		SessionID: "s1", TurnID: "turn-restart", ItemID: "ap-restart",
		Type: sessionlog.ApprovalAsked, Payload: mustJSON(approvalEvent(req)),
	}); err != nil {
		t.Fatalf("approval asked seed: %v", err)
	}
	if err := f.pending.Save(pending.Session{
		SessionID: "s1", ApprovalID: "ap-restart", AgentID: "hera", AccountID: "ollama-1",
		Brand: "ollama", Model: "qwen3:8b", WorkDir: f.workDir,
		Messages: messages, PendingCall: call, Request: req,
	}); err != nil {
		t.Fatalf("pending.Save: %v", err)
	}

	w := f.do(t, http.MethodPost, "/v1/harness/approvals/ap-restart", `{"decision":"once"}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202: %s", w.Code, w.Body.String())
	}

	var body harnessDecisionResponse
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("cevap çözümlenemedi: %v", err)
	}
	if !body.Resumed {
		t.Error("resumed = false - karar sadece kabul edildi, iş sürdürülmedi")
	}

	// The run continues in the background, so wait for its effect rather than
	// for the response.
	deadline := time.Now().Add(5 * time.Second)
	for {
		// The file exists, empty, a moment before its content is in.
		data, err := os.ReadFile(target)
		if err == nil && len(data) > 0 {
			if string(data) != "restart sonrası" {
				t.Fatalf("dosya içeriği = %q", data)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("sürdürülen oturum dosyayı hiç yazmadı - restart dayanıklılığı çalışmıyor")
		}
		time.Sleep(5 * time.Millisecond)
	}

	deadline = time.Now().Add(5 * time.Second)
	for {
		messages, err := f.conversations.Load("s1")
		if err == nil && len(messages) >= 4 && messages[len(messages)-1].Content == "devam ettim" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Resume sonucu konuşma deposuna yazılmadı: messages=%+v err=%v", messages, err)
		}
		time.Sleep(time.Millisecond)
	}

	// Retired before the run started, so a second decision cannot replay it.
	if list, _ := f.pending.List(); len(list) != 0 {
		t.Errorf("sürdürülen oturum diskte kaldı: %+v", list)
	}
	var projection sessionlog.Projection
	deadline = time.Now().Add(5 * time.Second)
	for {
		projection, err = f.events.ReadProjection(context.Background(), "s1")
		if err == nil && projection.Status == "completed" && projection.PendingApprovals == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("resume projection = %+v, err=%v", projection, err)
		}
		time.Sleep(time.Millisecond)
	}
	persisted, err := f.events.After(context.Background(), "s1", 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	var completedToolID string
	for _, event := range persisted {
		if event.Type == sessionlog.ToolCompleted {
			completedToolID = event.ItemID
		}
	}
	if completedToolID != "tool-restart" {
		t.Errorf("resume tool completion item_id = %q, want tool-restart", completedToolID)
	}
	again := f.do(t, http.MethodPost, "/v1/harness/approvals/ap-restart", `{"decision":"once"}`)
	if again.Code != http.StatusNotFound {
		t.Errorf("ikinci karar = %d, want 404 - aynı iş iki kez sürdürülmemeli", again.Code)
	}
}

func TestHarnessResumedTurnPublishesNextApprovalAndCanBeInterrupted(t *testing.T) {
	fake := &fakeOllama{turns: []string{
		toolTurn("Write", `{"path":"second.txt","content":"ikinci"}`),
	}}
	f := newHarnessFixture(t, fake.start(t))
	savePausedWriteSession(t, f, "s-resumed-stop", "ap-first", "birinci")
	seedPendingApprovalEvents(t, f, "s-resumed-stop", "turn-resumed-stop")

	first := f.do(t, http.MethodPost, "/v1/harness/approvals/ap-first", `{"decision":"once"}`)
	if first.Code != http.StatusAccepted {
		t.Fatalf("first approval = %d: %s", first.Code, first.Body.String())
	}
	second := waitForBrokerPending(t, f)
	if second.ID == "ap-first" || second.Tool != "Write" {
		t.Fatalf("second approval = %+v", second)
	}
	events := replayHarnessEvents(t, f, "s-resumed-stop")
	if countHarnessEvents(events, sessionlog.ApprovalAsked) != 2 {
		t.Fatalf("resumed approval was not published: %+v", events)
	}

	stopped := f.do(t, http.MethodPost, "/v1/harness/turns/turn-resumed-stop/interrupt", "")
	if stopped.Code != http.StatusAccepted {
		t.Fatalf("interrupt = %d: %s", stopped.Code, stopped.Body.String())
	}
	waitForHarnessStatus(t, f, "s-resumed-stop", "interrupted")
	events = replayHarnessEvents(t, f, "s-resumed-stop")
	if countHarnessEvents(events, sessionlog.TurnInterrupted) != 1 {
		t.Fatalf("resumed interrupt events = %+v", events)
	}
	if _, err := os.Stat(filepath.Join(f.workDir, "second.txt")); !os.IsNotExist(err) {
		t.Fatalf("interrupted second write changed disk: %v", err)
	}
}

func seedPendingApprovalEvents(t *testing.T, f *harnessFixture, sessionID, turnID string) {
	t.Helper()
	sess, err := f.pending.Load(sessionID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.events.Dispatch(context.Background(), sessionlog.Command{
		ID: "seed-" + sessionID, SessionID: sessionID, Type: "turn.start",
	}, []sessionlog.Event{
		{SessionID: sessionID, Type: sessionlog.SessionCreated},
		{SessionID: sessionID, TurnID: turnID, Type: sessionlog.TurnStarted},
		{SessionID: sessionID, TurnID: turnID, Type: sessionlog.UserMessage},
		{SessionID: sessionID, TurnID: turnID, Type: sessionlog.ToolCalled, Payload: mustJSON(approvalEvent(sess.Request))},
		{SessionID: sessionID, TurnID: turnID, ItemID: sess.ApprovalID, Type: sessionlog.ApprovalAsked, Payload: mustJSON(approvalEvent(sess.Request))},
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A denied decision after a restart must still be applied - and must not run
// the tool.
func TestHarnessApprovalResumeHonorsDeny(t *testing.T) {
	fake := &fakeOllama{turns: []string{finalTurn("peki")}}
	f := newHarnessFixture(t, fake.start(t))

	call := tools.Call{ID: "c1", Name: "Write",
		Input: json.RawMessage(`{"path":"a.txt","content":"olmamalı"}`)}
	messages, _ := harness.MarshalMessages([]harness.Message{
		{Role: harness.RoleUser, Content: "yaz"},
		{Role: harness.RoleAssistant, ToolCalls: []harness.ToolCall{
			{ID: "c1", Name: "Write", Input: call.Input},
		}},
	})
	req := approval.Classify(call)
	req.ID, req.SessionID = "ap-deny", "s1"
	if err := f.pending.Save(pending.Session{
		SessionID: "s1", ApprovalID: "ap-deny", AgentID: "hera", AccountID: "ollama-1",
		Brand: "ollama", Model: "qwen3:8b", WorkDir: f.workDir,
		Messages: messages, PendingCall: call, Request: req,
	}); err != nil {
		t.Fatalf("pending.Save: %v", err)
	}

	w := f.do(t, http.MethodPost, "/v1/harness/approvals/ap-deny", `{"decision":"deny"}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202: %s", w.Code, w.Body.String())
	}

	// Give the background run time to finish, then assert nothing was written.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if fake.count() > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(f.workDir, "a.txt")); !os.IsNotExist(err) {
		t.Error("restart sonrası reddedilen çağrı yine de çalıştı")
	}
}

func TestHarnessSessionsListsPausedRuns(t *testing.T) {
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))

	call := tools.Call{ID: "c1", Name: "Bash", Input: json.RawMessage(`{"command":"go test ./..."}`)}
	req := approval.Classify(call)
	req.ID, req.SessionID = "ap-1", "s1"
	if err := f.pending.Save(pending.Session{
		SessionID: "s1", ApprovalID: "ap-1", AgentID: "hera", AccountID: "ollama-1",
		Brand: "ollama", WorkDir: f.workDir, PendingCall: call, Request: req,
	}); err != nil {
		t.Fatalf("pending.Save: %v", err)
	}

	w := f.do(t, http.MethodGet, "/v1/harness/sessions?state=pending", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}

	var body struct {
		Sessions []harnessSessionResponse `json:"sessions"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("cevap çözümlenemedi: %v", err)
	}
	if len(body.Sessions) != 1 {
		t.Fatalf("sessions = %d, want 1", len(body.Sessions))
	}
	s := body.Sessions[0]
	if s.SessionID != "s1" || s.ApprovalID != "ap-1" || s.Tool != "Bash" {
		t.Errorf("oturum = %+v", s)
	}
	if len(s.Signatures) == 0 || s.Signatures[0] != "Bash:go test" {
		t.Errorf("imzalar = %v", s.Signatures)
	}
	if !strings.Contains(string(s.Input), "go test") {
		t.Errorf("araç girdisi listede yok: %s", s.Input)
	}
	if s.CreatedAt == "" {
		t.Error("created_at boş - kaç zamandır beklediği görünmüyor")
	}
}

func TestHarnessSessionsEmptyIsAnEmptyArray(t *testing.T) {
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))

	w := f.do(t, http.MethodGet, "/v1/harness/sessions", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	// An explicit [] rather than null: a client iterating the field should not
	// have to special-case "no sessions".
	if !strings.Contains(w.Body.String(), `"sessions":[]`) {
		t.Errorf("body = %s", w.Body.String())
	}
}

func TestHarnessInterruptCancelsRegisteredTurn(t *testing.T) {
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))
	ctx, cancel := context.WithCancel(context.Background())
	f.deps.registerTurn("turn-stop", cancel)
	defer f.deps.unregisterTurn("turn-stop")

	w := f.do(t, http.MethodPost, "/v1/harness/turns/turn-stop/interrupt", "")
	if w.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202: %s", w.Code, w.Body.String())
	}
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("interrupt registered turn context'ini iptal etmedi")
	}
	if !f.deps.takeInterrupted("turn-stop") {
		t.Fatal("interrupt nedeni worker için kaydedilmedi")
	}
}

// TestHarnessStreamTurnCanBeInterruptedByEndpoint is the other half of
// 6a-5b: since a disconnect no longer stops a live-streamed turn, the
// explicit interrupt endpoint (previously only reachable for the
// queued-worker and resume paths - handleHarnessStream never called
// registerTurn) has to be able to stop one instead, for the case where the
// user is still connected and deliberately wants to cancel.
func TestHarnessStreamTurnCanBeInterruptedByEndpoint(t *testing.T) {
	fake := &fakeOllama{
		turns:   []string{finalTurn("kesilmemeli")},
		started: make(chan struct{}), release: make(chan struct{}), blockFirst: true,
	}
	f := newHarnessFixture(t, fake.start(t))
	defer fake.unblock()
	body := `{"prompt":"selam","session_id":"s-interrupt","turn_id":"turn-interrupt","agent_id":"hera","workdir":"` + f.workDir + `"}`

	served := make(chan *httptest.ResponseRecorder, 1)
	go func() { served <- f.do(t, http.MethodPost, "/v1/harness/stream", body) }()
	select {
	case <-fake.started:
	case <-time.After(5 * time.Second):
		t.Fatal("sağlayıcı hiç çağrılmadı")
	}

	interrupt := f.do(t, http.MethodPost, "/v1/harness/turns/turn-interrupt/interrupt", "")
	if interrupt.Code != http.StatusAccepted {
		t.Fatalf("interrupt status = %d: %s", interrupt.Code, interrupt.Body.String())
	}

	select {
	case w := <-served:
		if w.Code != http.StatusOK {
			t.Fatalf("interrupted stream status = %d: %s", w.Code, w.Body.String())
		}
		events := decodeEvents(t, w.Body.String())
		if len(eventsOfType(events, "error")) == 0 {
			t.Fatalf("interrupt sonrası error event'i yok: %+v", events)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("interrupt edilen stream dönmedi")
	}
}

func TestHarnessInterruptRetiresRestartedPendingTurn(t *testing.T) {
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))
	savePausedWriteSession(t, f, "s-restarted-stop", "ap-restarted-stop", "yazılmamalı")
	seedPendingApprovalEvents(t, f, "s-restarted-stop", "turn-restarted-stop")

	w := f.do(t, http.MethodPost, "/v1/harness/turns/turn-restarted-stop/interrupt", "")
	if w.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202: %s", w.Code, w.Body.String())
	}
	if _, err := f.pending.ByApproval("ap-restarted-stop"); !errors.Is(err, pending.ErrNotFound) {
		t.Fatalf("pending approval was not retired: %v", err)
	}
	projection, err := f.events.ReadProjection(context.Background(), "s-restarted-stop")
	if err != nil {
		t.Fatal(err)
	}
	if projection.Status != "interrupted" || projection.ActiveTurnID != "" {
		t.Fatalf("projection = %+v", projection)
	}
	events := replayHarnessEvents(t, f, "s-restarted-stop")
	if countHarnessEvents(events, sessionlog.TurnInterrupted) != 1 {
		t.Fatalf("interrupt events = %+v", events)
	}

	again := f.do(t, http.MethodPost, "/v1/harness/turns/turn-restarted-stop/interrupt", "")
	if again.Code != http.StatusConflict {
		t.Fatalf("second interrupt = %d, want 409: %s", again.Code, again.Body.String())
	}
}

func TestHarnessInterruptRetiresPendingApprovalBeforeDeferringRunningTurn(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	ctx := context.Background()
	const sessionID = "s-running-pending-approval"
	const turnID = "turn-running-pending-approval"
	savePausedWriteSession(t, f, sessionID, "ap-running-pending-approval", "yazılmamalı")
	sess, err := f.pending.Load(sessionID)
	if err != nil {
		t.Fatal(err)
	}
	approvalPayload := mustJSON(approvalEvent(sess.Request))
	commandPayload := mustJSON(harnessStreamRequest{
		SessionID: sessionID, TurnID: turnID, AgentID: "hera", Prompt: "oda işi", WorkDir: f.workDir,
	})
	_, err = f.events.Enqueue(ctx, sessionlog.Command{
		ID: "running-" + sessionID, SessionID: sessionID, Type: "turn.start",
		ActorKind: sessionlog.ActorClient, Payload: commandPayload,
	}, time.Now())
	if err != nil {
		t.Fatalf("pending onaylı tur enqueue: %v", err)
	}
	for _, event := range []sessionlog.Event{
		{SessionID: sessionID, Type: sessionlog.SessionCreated},
		{SessionID: sessionID, TurnID: turnID, Type: sessionlog.TurnStarted},
		{SessionID: sessionID, TurnID: turnID, Type: sessionlog.UserMessage, Payload: mustJSON(map[string]string{"content": "oda işi"})},
		{SessionID: sessionID, TurnID: turnID, Type: sessionlog.ToolCalled, Payload: approvalPayload},
		{SessionID: sessionID, TurnID: turnID, ItemID: sess.ApprovalID, Type: sessionlog.ApprovalAsked, Payload: approvalPayload},
	} {
		if _, err := f.events.Append(ctx, event); err != nil {
			t.Fatalf("pending onaylı tur olayı append: %v", err)
		}
	}
	claim, err := f.events.ClaimNext(ctx, "pending-approval-interrupt-test", time.Now(), time.Minute)
	if err != nil || claim.Item.Command.ID != "running-"+sessionID {
		t.Fatalf("inbox satırı claim edilemedi: claim=%+v, err=%v", claim, err)
	}
	if _, running, err := f.events.RunningTurnCommand(ctx, turnID); err != nil || !running {
		t.Fatalf("test önkoşulu running inbox satırı yok: running=%v, err=%v", running, err)
	}

	w := f.do(t, http.MethodPost, "/v1/harness/turns/"+turnID+"/interrupt", "")
	if w.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202: %s", w.Code, w.Body.String())
	}
	if _, err := f.pending.ByApproval("ap-running-pending-approval"); !errors.Is(err, pending.ErrNotFound) {
		t.Fatalf("pending approval was not retired: %v", err)
	}
	projection, err := f.events.ReadProjection(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if projection.Status != "interrupted" || projection.ActiveTurnID != "" {
		t.Fatalf("projection = %+v", projection)
	}
	events, err := f.events.After(ctx, sessionID, 0, 20)
	if err != nil || countHarnessEvents(events, sessionlog.TurnInterrupted) != 1 {
		t.Fatalf("turn.interrupted event missing: events=%+v, err=%v", events, err)
	}
	f.deps.runningMu.Lock()
	_, deferred := f.deps.pendingInterrupts[turnID]
	f.deps.runningMu.Unlock()
	if deferred {
		t.Fatal("persisted approval turn was incorrectly added to the deferred interrupt set")
	}
}

func TestHarnessSteerQueuesFollowUpBehindActiveTurn(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	seedActiveTurn(t, f, "s-steer", "turn-active")
	body := `{"prompt":"önce testleri çalıştır","session_id":"s-steer",` +
		`"command_id":"cmd-steer","turn_id":"turn-next","agent_id":"hera","workdir":"` + f.workDir + `"}`

	first := f.do(t, http.MethodPost, "/v1/harness/turns/turn-active/steer", body)
	if first.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202: %s", first.Code, first.Body.String())
	}
	second := f.do(t, http.MethodPost, "/v1/harness/turns/turn-active/steer", body)
	if second.Code != http.StatusAccepted || !strings.Contains(second.Body.String(), `"replayed":true`) {
		t.Fatalf("idempotent tekrar = %d: %s", second.Code, second.Body.String())
	}
	claim, err := f.events.ClaimNext(context.Background(), "steer-worker", time.Now(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if claim.Item.Command.Type != "turn.steer" {
		t.Fatalf("command type = %q, want turn.steer", claim.Item.Command.Type)
	}
	var queued harnessStreamRequest
	if err := json.Unmarshal(claim.Item.Command.Payload, &queued); err != nil {
		t.Fatal(err)
	}
	if queued.TurnID != "turn-next" || queued.Prompt != "önce testleri çalıştır" {
		t.Errorf("queued steer = %+v", queued)
	}
}

func TestCancellingQueuedSteerPreservesActiveTurnAndAllowsSteer(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	const sessionID = "s-steer-cancel-queued"
	seedActiveTurn(t, f, sessionID, "turn-active")
	queuedBody := `{"prompt":"bekleyen işi yap","session_id":"` + sessionID + `",` +
		`"command_id":"cmd-queued","turn_id":"turn-queued","agent_id":"hera","workdir":"` + f.workDir + `"}`

	queued := f.do(t, http.MethodPost, "/v1/harness/turns/turn-active/steer", queuedBody)
	if queued.Code != http.StatusAccepted {
		t.Fatalf("steer queue status = %d: %s", queued.Code, queued.Body.String())
	}
	cancelled := f.do(t, http.MethodPost, "/v1/harness/turns/turn-queued/interrupt", "")
	if cancelled.Code != http.StatusAccepted {
		t.Fatalf("queued turn interrupt status = %d: %s", cancelled.Code, cancelled.Body.String())
	}

	projection, err := f.events.ReadProjection(context.Background(), sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if projection.Status != "running" || projection.ActiveTurnID != "turn-active" {
		t.Fatalf("projection after queued cancellation = %+v, want running turn-active", projection)
	}

	followUpBody := `{"prompt":"aktif tura steer","session_id":"` + sessionID + `",` +
		`"command_id":"cmd-follow-up","turn_id":"turn-follow-up","agent_id":"hera","workdir":"` + f.workDir + `"}`
	followUp := f.do(t, http.MethodPost, "/v1/harness/turns/turn-active/steer", followUpBody)
	if followUp.Code != http.StatusAccepted {
		t.Fatalf("active turn steer after queued cancellation = %d: %s", followUp.Code, followUp.Body.String())
	}
}

func TestRoomTurnCanBeSteeredThroughHarnessEndpoint(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	ctx := context.Background()

	const sessionID = "rm-room-steer.hera"
	if err := NewRoomDispatcher(f.events).Dispatch(ctx, "hera", sessionID, f.workDir, "oda işi", nil); err != nil {
		t.Fatal(err)
	}
	command, found, err := f.events.ActiveCommand(ctx, sessionID)
	if err != nil || !found {
		t.Fatalf("oda komutu = %+v, found=%v, err=%v", command, found, err)
	}
	var roomTurn harnessStreamRequest
	if err := json.Unmarshal(command.Command.Payload, &roomTurn); err != nil {
		t.Fatal(err)
	}
	if _, err := f.events.Append(ctx, sessionlog.Event{
		SessionID: sessionID, TurnID: roomTurn.TurnID, Type: sessionlog.TurnStarted,
		Payload: json.RawMessage(`{}`),
	}); err != nil {
		t.Fatal(err)
	}
	body := `{"prompt":"önce testleri çalıştır","session_id":"` + sessionID + `",` +
		`"command_id":"room-steer-next","turn_id":"room-steer-next-turn",` +
		`"agent_id":"hera","workdir":"` + f.workDir + `"}`
	steered := f.do(t, http.MethodPost, "/v1/harness/turns/"+roomTurn.TurnID+"/steer", body)
	if steered.Code != http.StatusAccepted {
		t.Fatalf("oda steer = %d: %s", steered.Code, steered.Body.String())
	}
	first, err := f.events.ClaimNext(ctx, "room-steer-test", time.Now(), time.Minute)
	if err != nil || first.Item.Command.Type != "turn.start" {
		t.Fatalf("ilk oda komutu = %+v, err=%v", first.Item.Command, err)
	}
	if _, err := f.events.Append(ctx, sessionlog.Event{
		SessionID: sessionID, TurnID: roomTurn.TurnID, Type: sessionlog.TurnCompleted,
		Payload: json.RawMessage(`{}`),
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.events.Finish(ctx, first, nil); err != nil {
		t.Fatal(err)
	}
	steerClaim, err := f.events.ClaimNext(ctx, "room-steer-test", time.Now(), time.Minute)
	if err != nil || steerClaim.Item.Command.Type != "turn.steer" {
		t.Fatalf("steer oda komutu = %+v, err=%v", steerClaim.Item.Command, err)
	}
}

func TestRoomDispatcherPinsTheFirstActiveBrandAccount(t *testing.T) {
	events, err := sessionlog.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = events.Close() })
	pool := accounts.New()
	for _, account := range []accounts.Account{
		{ID: "codex-api", Brand: "codex", Auth: accounts.AuthAPIKey, SecretRef: "codex-key", Active: true},
		{ID: "codex-first", Brand: "codex", Command: "codex", Model: "gpt-5", Active: true},
		{ID: "codex-inactive", Brand: "codex", Command: "codex", Active: false},
		{ID: "codex-second", Brand: "codex", Command: "codex", Active: true},
	} {
		if err := pool.Add(account); err != nil {
			t.Fatal(err)
		}
	}
	const sessionID = "rm-dispatch.~brand-codex"
	dispatcher := NewRoomDispatcher(events, pool)
	if err := dispatcher.Dispatch(context.Background(), "brand:codex", sessionID, t.TempDir(), "codex room turn", nil); err != nil {
		t.Fatal(err)
	}
	command, found, err := events.ActiveCommand(context.Background(), sessionID)
	if err != nil || !found {
		t.Fatalf("queued brand command = %+v, found=%v, err=%v", command, found, err)
	}
	var request harnessStreamRequest
	if err := json.Unmarshal(command.Command.Payload, &request); err != nil {
		t.Fatal(err)
	}
	if request.AgentID != "brand:codex" || request.AccountID != "codex-first" || request.Model != "gpt-5" || request.SessionID != sessionID {
		t.Fatalf("queued brand request = %+v, want first active Codex account", request)
	}
	if err := NewRoomDispatcher(events, accounts.New()).Dispatch(context.Background(), "brand:claude", "rm-no-claude-account.~brand-claude", t.TempDir(), "no account", nil); err == nil || !strings.Contains(err.Error(), "CLI hesabı yok") {
		t.Fatalf("brand dispatch without CLI account error = %v", err)
	}
}

func TestRoomDispatcherPrefersTheAccountThatWroteTheLatestProviderSession(t *testing.T) {
	events, err := sessionlog.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = events.Close() })
	pool := accounts.New()
	for _, account := range []accounts.Account{
		{ID: "codex-first", Brand: "codex", Command: "codex", Active: true},
		{ID: "codex-previous", Brand: "codex", Command: "codex", Active: true},
	} {
		if err := pool.Add(account); err != nil {
			t.Fatal(err)
		}
	}
	const sessionID = "rm-account-preference.~brand-codex"
	if _, err := events.Append(context.Background(), sessionlog.Event{SessionID: sessionID, Type: sessionlog.SessionCreated}); err != nil {
		t.Fatal(err)
	}
	if _, err := events.Append(context.Background(), sessionlog.Event{SessionID: sessionID, TurnID: "prior", Type: sessionlog.TurnStarted}); err != nil {
		t.Fatal(err)
	}
	prior := newHarnessEventRecorder(events, sessionID, "prior", "codex-previous")
	if err := prior.Record(context.Background(), router.StreamEvent{Type: "done", CLISessionID: "provider-prior"}); err != nil {
		t.Fatal(err)
	}
	if err := prior.Complete(context.Background()); err != nil {
		t.Fatal(err)
	}

	if err := NewRoomDispatcher(events, pool).Dispatch(context.Background(), "brand:codex", sessionID, t.TempDir(), "continue", nil); err != nil {
		t.Fatal(err)
	}
	command, found, err := events.ActiveCommand(context.Background(), sessionID)
	if err != nil || !found {
		t.Fatalf("queued brand command = %+v, found=%v, err=%v", command, found, err)
	}
	var request harnessStreamRequest
	if err := json.Unmarshal(command.Command.Payload, &request); err != nil {
		t.Fatal(err)
	}
	if request.AccountID != "codex-previous" {
		t.Fatalf("selected account = %q, want account that wrote the latest provider session", request.AccountID)
	}
}

func TestPrepareHarnessTurnUsesTheSelectedBrandAccountModel(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	if err := f.deps.Engine.Accounts.Add(accounts.Account{ID: "codex-brand", Brand: "codex", Command: "codex", Model: "gpt-5", Active: true}); err != nil {
		t.Fatal(err)
	}
	f.deps.Router = testRouter(t, &fakeExecutor{})
	body := harnessStreamRequest{
		AgentID: "brand:codex", AccountID: "codex-brand", SessionID: "rm-brand.~brand-codex",
		Prompt: "review", WorkDir: f.workDir,
	}
	if err := prepareHarnessTurn(&body, f.deps, nil); err != nil {
		t.Fatal(err)
	}
	if body.Model != "gpt-5" {
		t.Fatalf("brand harness model = %q, want selected account model gpt-5", body.Model)
	}
}

func TestRegisteredRoomTurnCanBeInterrupted(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	ctx := context.Background()

	const sessionID = "rm-room-interrupt.hera"
	if err := NewRoomDispatcher(f.events).Dispatch(ctx, "hera", sessionID, f.workDir, "oda işi", nil); err != nil {
		t.Fatal(err)
	}
	command, found, err := f.events.ActiveCommand(ctx, sessionID)
	if err != nil || !found {
		t.Fatalf("oda komutu = %+v, found=%v, err=%v", command, found, err)
	}
	var roomTurn harnessStreamRequest
	if err := json.Unmarshal(command.Command.Payload, &roomTurn); err != nil {
		t.Fatal(err)
	}
	if _, err := f.events.Append(ctx, sessionlog.Event{
		SessionID: sessionID, TurnID: roomTurn.TurnID, Type: sessionlog.TurnStarted,
		Payload: json.RawMessage(`{}`),
	}); err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.deps.registerTurn(roomTurn.TurnID, cancel)
	defer f.deps.unregisterTurn(roomTurn.TurnID)
	interrupted := f.do(t, http.MethodPost, "/v1/harness/turns/"+roomTurn.TurnID+"/interrupt", "")
	if interrupted.Code != http.StatusAccepted {
		t.Fatalf("oda interrupt = %d: %s", interrupted.Code, interrupted.Body.String())
	}
	select {
	case <-runCtx.Done():
	case <-time.After(time.Second):
		t.Fatal("oda worker turunun context'i iptal edilmedi")
	}
	if !f.deps.takeInterrupted(roomTurn.TurnID) {
		t.Fatal("oda worker turu interrupt nedeni ile işaretlenmedi")
	}
}

func TestHarnessInterruptHandlesClaimRacingQueuedCancellation(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	ctx := context.Background()
	const sessionID = "rm-room-interrupt-claim-race.hera"
	if err := NewRoomDispatcher(f.events).Dispatch(ctx, "hera", sessionID, f.workDir, "oda işi", nil); err != nil {
		t.Fatal(err)
	}
	command, found, err := f.events.ActiveCommand(ctx, sessionID)
	if err != nil || !found {
		t.Fatalf("kuyruk oda komutu = %+v, found=%v, err=%v", command, found, err)
	}
	var roomTurn harnessStreamRequest
	if err := json.Unmarshal(command.Command.Payload, &roomTurn); err != nil {
		t.Fatal(err)
	}

	var claim sessionlog.Claim
	var claimErr error
	f.deps.beforeQueuedTurnCancel = func() {
		claim, claimErr = f.events.ClaimNext(ctx, "interrupt-race-worker", time.Now(), time.Minute)
	}
	interrupted := f.do(t, http.MethodPost, "/v1/harness/turns/"+roomTurn.TurnID+"/interrupt", "")
	if claimErr != nil || claim.Item.Command.ID != command.Command.ID {
		t.Fatalf("cancel öncesi worker claim = %+v, err=%v", claim, claimErr)
	}
	if interrupted.Code != http.StatusAccepted {
		t.Fatalf("claim yarışı interrupt = %d, want 202: %s", interrupted.Code, interrupted.Body.String())
	}

	f.deps.runningMu.Lock()
	_, pending := f.deps.pendingInterrupts[roomTurn.TurnID]
	f.deps.runningMu.Unlock()
	if !pending {
		t.Fatal("claim edilmiş ancak kaydedilmemiş tur için kesme bekletilmedi")
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	f.deps.registerTurn(roomTurn.TurnID, cancel)
	defer f.deps.unregisterTurn(roomTurn.TurnID)
	select {
	case <-runCtx.Done():
	case <-time.After(time.Second):
		t.Fatal("registerTurn yarışta bekletilen kesmeyi uygulamadı")
	}
	if !f.deps.takeInterrupted(roomTurn.TurnID) {
		t.Fatal("claim yarışı sonrası tur kesinti nedeni ile işaretlenmedi")
	}

	recorder := newHarnessEventRecorder(f.events, sessionID, roomTurn.TurnID, claim.Item.Command.ActorID)
	if err := recorder.Interrupt(ctx); err != nil {
		t.Fatalf("turn.interrupted yazılamadı: %v", err)
	}
	f.deps.unregisterTurn(roomTurn.TurnID)
	if err := f.events.Finish(ctx, claim, nil); err != nil {
		t.Fatal(err)
	}
}

func TestClaimedRoomTurnCanBeInterruptedBeforeRegistration(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	ctx := context.Background()
	const sessionID = "rm-room-claimed-interrupt.hera"
	if err := NewRoomDispatcher(f.events).Dispatch(ctx, "hera", sessionID, f.workDir, "oda işi", nil); err != nil {
		t.Fatal(err)
	}
	claim, err := f.events.ClaimNext(ctx, "room-interrupt-test", time.Now(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	var roomTurn harnessStreamRequest
	if err := json.Unmarshal(claim.Item.Command.Payload, &roomTurn); err != nil {
		t.Fatal(err)
	}

	interrupted := f.do(t, http.MethodPost, "/v1/harness/turns/"+roomTurn.TurnID+"/interrupt", "")
	if interrupted.Code != http.StatusAccepted {
		t.Fatalf("claim edilmiş oda interrupt = %d: %s", interrupted.Code, interrupted.Body.String())
	}
	f.deps.runningMu.Lock()
	_, pending := f.deps.pendingInterrupts[roomTurn.TurnID]
	f.deps.runningMu.Unlock()
	if !pending {
		t.Fatal("kayıtsız claim edilmiş tur için kesme isteği bekletilmedi")
	}

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.deps.registerTurn(roomTurn.TurnID, cancel)
	defer f.deps.unregisterTurn(roomTurn.TurnID)
	select {
	case <-runCtx.Done():
	case <-time.After(time.Second):
		t.Fatal("registerTurn bekleyen kesme isteğini uygulamadı")
	}
	if !f.deps.takeInterrupted(roomTurn.TurnID) {
		t.Fatal("register sonrası tur kesinti nedeni ile işaretlenmedi")
	}

	recorder := newHarnessEventRecorder(f.events, sessionID, roomTurn.TurnID, claim.Item.Command.ActorID)
	if err := recorder.Interrupt(ctx); err != nil {
		t.Fatalf("turn.interrupted yazılamadı: %v", err)
	}
	events, err := f.events.After(ctx, sessionID, 0, 20)
	if err != nil || countHarnessEvents(events, sessionlog.TurnInterrupted) != 1 {
		t.Fatalf("kayıt sonrası interrupt olayları = %+v, err=%v", events, err)
	}

	f.deps.unregisterTurn(roomTurn.TurnID)
	if err := f.events.Finish(ctx, claim, nil); err != nil {
		t.Fatal(err)
	}
	f.deps.runningMu.Lock()
	_, pending = f.deps.pendingInterrupts[roomTurn.TurnID]
	_, markedInterrupted := f.deps.interrupted[roomTurn.TurnID]
	f.deps.runningMu.Unlock()
	if pending || markedInterrupted {
		t.Fatalf("tur bittiğinde kesinti durumu temizlenmedi: pending=%v interrupted=%v", pending, markedInterrupted)
	}
	unknown := f.do(t, http.MethodPost, "/v1/harness/turns/turn-unknown/interrupt", "")
	if unknown.Code != http.StatusConflict {
		t.Fatalf("bilinmeyen turn interrupt = %d, want 409: %s", unknown.Code, unknown.Body.String())
	}
}

func TestHarnessInterruptRejectsFinishedClaimedTurn(t *testing.T) {
	for _, terminalForRequestedTurn := range []bool{true, false} {
		name := "finished requested turn"
		if !terminalForRequestedTurn {
			name = "finished earlier turn"
		}
		t.Run(name, func(t *testing.T) {
			f := newHarnessFixture(t, "http://127.0.0.1:1")
			ctx := context.Background()
			const sessionID = "rm-room-finished-interrupt.hera"
			if err := NewRoomDispatcher(f.events).Dispatch(ctx, "hera", sessionID, f.workDir, "oda işi", nil); err != nil {
				t.Fatal(err)
			}
			claim, err := f.events.ClaimNext(ctx, "finished-interrupt-test", time.Now(), time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			var roomTurn harnessStreamRequest
			if err := json.Unmarshal(claim.Item.Command.Payload, &roomTurn); err != nil {
				t.Fatal(err)
			}

			terminalTurnID := "previous-turn"
			wantStatus := http.StatusAccepted
			wantDeferred := true
			if terminalForRequestedTurn {
				terminalTurnID = roomTurn.TurnID
				wantStatus = http.StatusConflict
				wantDeferred = false
			}
			for _, event := range []sessionlog.Event{
				{SessionID: sessionID, Type: sessionlog.SessionCreated},
				{SessionID: sessionID, TurnID: terminalTurnID, Type: sessionlog.TurnStarted},
				{SessionID: sessionID, TurnID: terminalTurnID, Type: sessionlog.TurnCompleted},
			} {
				if _, err := f.events.Append(ctx, event); err != nil {
					t.Fatalf("terminal turn event append: %v", err)
				}
			}

			response := f.do(t, http.MethodPost, "/v1/harness/turns/"+roomTurn.TurnID+"/interrupt", "")
			if response.Code != wantStatus {
				t.Fatalf("interrupt status = %d, want %d: %s", response.Code, wantStatus, response.Body.String())
			}
			f.deps.runningMu.Lock()
			_, deferred := f.deps.pendingInterrupts[roomTurn.TurnID]
			f.deps.runningMu.Unlock()
			if deferred != wantDeferred {
				t.Fatalf("deferred interrupt = %v, want %v", deferred, wantDeferred)
			}
		})
	}
}

func TestFinishedInboxTurnClearsDeferredInterrupt(t *testing.T) {
	store, err := sessionlog.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const sessionID = "s-finished-interrupt-cleanup"
	const turnID = "turn-finished-interrupt-cleanup"
	command := sessionlog.Command{
		ID: "cmd-finished-interrupt-cleanup", SessionID: sessionID, Type: "turn.start",
		ActorKind: sessionlog.ActorClient,
		Payload:   mustJSON(harnessStreamRequest{SessionID: sessionID, TurnID: turnID}),
	}
	if _, err := store.Enqueue(context.Background(), command, time.Time{}); err != nil {
		t.Fatal(err)
	}
	deps := &HarnessDeps{Events: store, pendingInterrupts: map[string]struct{}{}}
	worker, err := sessionworker.New(sessionworker.Config{
		Store: store, OwnerID: "finish-cleanup-test", LeaseTTL: time.Minute,
		PollInterval: time.Millisecond, RetryDelay: 0, MaxAttempts: 1,
		Execute: func(context.Context, sessionlog.Command, sessionworker.Attempt) error {
			// Simulate an interrupt landing after the executor unregisters and
			// before the worker commits the inbox command's Finish.
			deps.runningMu.Lock()
			deps.pendingInterrupts[turnID] = struct{}{}
			deps.runningMu.Unlock()
			return nil
		},
		OnFinish: deps.clearFinishedTurnInterrupt,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	deps.runningMu.Lock()
	_, deferred := deps.pendingInterrupts[turnID]
	deps.runningMu.Unlock()
	if deferred {
		t.Fatal("finished inbox turn retained a deferred interrupt")
	}
}

func TestHarnessInterruptCancelsQueuedRoomTurn(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	const sessionID = "rm-room-queued.hera"
	if err := NewRoomDispatcher(f.events).Dispatch(context.Background(), "hera", sessionID, f.workDir, "bekleyen oda işi", nil); err != nil {
		t.Fatal(err)
	}
	command, found, err := f.events.ActiveCommand(context.Background(), sessionID)
	if err != nil || !found {
		t.Fatalf("kuyruk oda komutu = %+v, found=%v, err=%v", command, found, err)
	}
	var body harnessStreamRequest
	if err := json.Unmarshal(command.Command.Payload, &body); err != nil {
		t.Fatal(err)
	}
	f.deps.runningMu.Lock()
	if f.deps.pendingInterrupts == nil {
		f.deps.pendingInterrupts = make(map[string]struct{})
	}
	f.deps.pendingInterrupts[body.TurnID] = struct{}{}
	f.deps.runningMu.Unlock()
	interrupted := f.do(t, http.MethodPost, "/v1/harness/turns/"+body.TurnID+"/interrupt", "")
	if interrupted.Code != http.StatusAccepted {
		t.Fatalf("kuyruk oda interrupt = %d: %s", interrupted.Code, interrupted.Body.String())
	}
	f.deps.runningMu.Lock()
	_, deferred := f.deps.pendingInterrupts[body.TurnID]
	f.deps.runningMu.Unlock()
	if deferred {
		t.Fatal("cancelled queued turn retained a deferred interrupt")
	}
	if _, found, err := f.events.ActiveCommand(context.Background(), sessionID); err != nil || found {
		t.Fatalf("iptal edilen komut hâlâ aktif: found=%v, err=%v", found, err)
	}
	events, err := f.events.After(context.Background(), sessionID, 0, 20)
	if err != nil || countHarnessEvents(events, sessionlog.TurnInterrupted) != 1 {
		t.Fatalf("kuyruk interrupt olayları = %+v, err=%v", events, err)
	}
}

func TestHarnessInterruptCancelsEveryQueuedTurnAndStopsActiveTurn(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	ctx := context.Background()
	const sessionID = "rm-room-cancel-all.hera"
	const activeTurnID = "turn-active-cancel-all"
	seedActiveTurn(t, f, sessionID, activeTurnID)

	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	f.deps.registerTurn(activeTurnID, cancelRun)
	defer f.deps.unregisterTurn(activeTurnID)

	queuedTurns := []string{"turn-queued-start", "turn-queued-steer"}
	queuedTypes := []string{"turn.start", "turn.steer"}
	for i, turnID := range queuedTurns {
		_, err := f.events.Enqueue(ctx, sessionlog.Command{
			ID: "command-" + turnID, SessionID: sessionID, Type: queuedTypes[i],
			Payload: mustJSON(harnessStreamRequest{
				SessionID: sessionID, TurnID: turnID, AgentID: "hera",
				WorkDir: f.workDir, Prompt: turnID,
			}),
		}, time.Time{})
		if err != nil {
			t.Fatalf("enqueue %s: %v", turnID, err)
		}
	}
	f.deps.runningMu.Lock()
	if f.deps.pendingInterrupts == nil {
		f.deps.pendingInterrupts = make(map[string]struct{})
	}
	for _, turnID := range queuedTurns {
		f.deps.pendingInterrupts[turnID] = struct{}{}
	}
	f.deps.runningMu.Unlock()

	response := f.do(t, http.MethodPost,
		"/v1/harness/turns/"+activeTurnID+"/interrupt?cancel_queued=1", "")
	if response.Code != http.StatusAccepted {
		t.Fatalf("interrupt status = %d: %s", response.Code, response.Body.String())
	}
	var body struct {
		CancelledQueued int `json:"cancelled_queued"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("interrupt response: %v", err)
	}
	if body.CancelledQueued != len(queuedTurns) {
		t.Fatalf("cancelled_queued = %d, want %d", body.CancelledQueued, len(queuedTurns))
	}
	f.deps.runningMu.Lock()
	for _, turnID := range queuedTurns {
		if _, pending := f.deps.pendingInterrupts[turnID]; pending {
			f.deps.runningMu.Unlock()
			t.Fatalf("cancelled queued turn %s retained a deferred interrupt", turnID)
		}
	}
	f.deps.runningMu.Unlock()
	select {
	case <-runCtx.Done():
	case <-time.After(time.Second):
		t.Fatal("active turn context was not cancelled")
	}

	projection, err := f.events.ReadProjection(ctx, sessionID)
	if err != nil || projection.ActiveTurnID != activeTurnID {
		t.Fatalf("queued cancellation changed active turn projection: %+v, err=%v", projection, err)
	}
	if _, err := f.events.ClaimNext(ctx, "cancel-all-test", time.Now(), time.Minute); err != sessionlog.ErrInboxEmpty {
		t.Fatalf("claim after cancellation = %v, want empty inbox", err)
	}
	for _, turnID := range queuedTurns {
		finished, err := f.events.HasTerminalTurnEvent(ctx, sessionID, turnID)
		if err != nil || !finished {
			t.Fatalf("queued turn %s interruption event = %v, err=%v", turnID, finished, err)
		}
	}
	events, err := f.events.After(ctx, sessionID, 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	if starts := countHarnessEvents(events, sessionlog.TurnStarted); starts != 1 {
		t.Fatalf("turn.started count = %d, want only the active turn", starts)
	}
}

func TestHarnessInterruptRejectsFinishedTurnWithoutCancellingQueue(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	ctx := context.Background()
	const sessionID = "rm-room-finished-turn-queue.hera"
	const finishedTurnID = "turn-already-finished"
	seedActiveTurn(t, f, sessionID, finishedTurnID)
	if _, err := f.events.Append(ctx, sessionlog.Event{
		SessionID: sessionID, TurnID: finishedTurnID, Type: sessionlog.TurnCompleted,
	}); err != nil {
		t.Fatal(err)
	}
	const queuedTurnID = "turn-still-queued"
	if _, err := f.events.Enqueue(ctx, sessionlog.Command{
		ID: "command-still-queued", SessionID: sessionID, Type: "turn.start",
		Payload: mustJSON(harnessStreamRequest{
			SessionID: sessionID, TurnID: queuedTurnID, AgentID: "hera",
			WorkDir: f.workDir, Prompt: queuedTurnID,
		}),
	}, time.Time{}); err != nil {
		t.Fatal(err)
	}

	response := f.do(t, http.MethodPost,
		"/v1/harness/turns/"+finishedTurnID+"/interrupt?cancel_queued=1", "")
	if response.Code != http.StatusConflict {
		t.Fatalf("finished turn interrupt status = %d, want 409: %s", response.Code, response.Body.String())
	}
	queued, err := f.events.QueuedTurnCommands(ctx, sessionID)
	if err != nil || len(queued) != 1 || queued[0].Command.ID != "command-still-queued" {
		t.Fatalf("queue after stale interrupt = %+v, err=%v", queued, err)
	}
}

func TestHarnessInterruptClosesOrphanActiveTurn(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	const sessionID = "rm-room-orphan-turn.coder"
	const turnID = "turn-orphan"
	seedActiveTurn(t, f, sessionID, turnID)

	response := f.do(t, http.MethodPost, "/v1/harness/turns/"+turnID+"/interrupt?cancel_queued=1", "")
	if response.Code != http.StatusAccepted {
		t.Fatalf("orphan interrupt status = %d, want 202: %s", response.Code, response.Body.String())
	}
	projection, err := f.events.ReadProjection(context.Background(), sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if projection.Status != "interrupted" || projection.ActiveTurnID != "" {
		t.Fatalf("projection = %+v", projection)
	}
	again := f.do(t, http.MethodPost, "/v1/harness/turns/"+turnID+"/interrupt?cancel_queued=1", "")
	if again.Code != http.StatusConflict {
		t.Fatalf("second interrupt = %d, want 409: %s", again.Code, again.Body.String())
	}
}

func TestRecoverOrphanTurnsClosesDeadTurnsAndTheirApprovalCards(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	ctx := context.Background()
	const sessionID = "rm-room-orphans.coder"
	// An old turn that asked for approval and was superseded without ever
	// finishing, then a newer turn that is still marked active.
	if _, err := f.events.Dispatch(ctx, sessionlog.Command{
		ID: "seed-orphans", SessionID: sessionID, Type: "turn.start",
	}, []sessionlog.Event{
		{SessionID: sessionID, Type: sessionlog.SessionCreated},
		{SessionID: sessionID, TurnID: "turn-old", Type: sessionlog.TurnStarted},
		{SessionID: sessionID, TurnID: "turn-old", ItemID: "ap-old", Type: sessionlog.ApprovalAsked, Payload: mustJSON(map[string]any{"tool": "bash"})},
		{SessionID: sessionID, TurnID: "turn-new", Type: sessionlog.TurnStarted},
	}); err != nil {
		t.Fatal(err)
	}

	closed, err := f.deps.RecoverOrphanTurns(ctx)
	if err != nil || closed != 2 {
		t.Fatalf("closed = %d, err = %v, want 2", closed, err)
	}
	projection, err := f.events.ReadProjection(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if projection.ActiveTurnID != "" || projection.PendingApprovals != 0 {
		t.Fatalf("projection = %+v", projection)
	}
	if again, err := f.deps.RecoverOrphanTurns(ctx); err != nil || again != 0 {
		t.Fatalf("second run = %d, %v, want 0", again, err)
	}
}

func TestHarnessQueueDeleteCancelsOnlyTheRequestedQueuedCommand(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	ctx := context.Background()
	const sessionID = "rm-room-delete-one.hera"

	for _, turnID := range []string{"turn-keep", "turn-delete"} {
		_, err := f.events.Enqueue(ctx, sessionlog.Command{
			ID: "command-" + turnID, SessionID: sessionID, Type: "turn.steer",
			Payload: mustJSON(harnessStreamRequest{
				SessionID: sessionID, TurnID: turnID, AgentID: "hera",
				WorkDir: f.workDir, Prompt: turnID,
			}),
		}, time.Time{})
		if err != nil {
			t.Fatalf("enqueue %s: %v", turnID, err)
		}
	}
	f.deps.runningMu.Lock()
	f.deps.pendingInterrupts = map[string]struct{}{
		"turn-keep":   {},
		"turn-delete": {},
	}
	f.deps.runningMu.Unlock()

	path := "/v1/harness/sessions/" + sessionID + "/queue/command-turn-delete"
	response := f.do(t, http.MethodDelete, path, "")
	if response.Code != http.StatusOK {
		t.Fatalf("queue delete status = %d: %s", response.Code, response.Body.String())
	}
	f.deps.runningMu.Lock()
	_, deletedPending := f.deps.pendingInterrupts["turn-delete"]
	_, keptPending := f.deps.pendingInterrupts["turn-keep"]
	f.deps.runningMu.Unlock()
	if deletedPending || !keptPending {
		t.Fatalf("pending interrupts after delete: deleted=%v kept=%v", deletedPending, keptPending)
	}
	items, err := f.events.QueuedTurnCommands(ctx, sessionID)
	if err != nil || len(items) != 1 || items[0].Command.ID != "command-turn-keep" {
		t.Fatalf("remaining queue = %+v, err=%v", items, err)
	}
	again := f.do(t, http.MethodDelete, path, "")
	if again.Code != http.StatusConflict {
		t.Fatalf("repeat queue delete status = %d, want 409: %s", again.Code, again.Body.String())
	}
}

func TestHarnessInterruptWithoutCancelQueuedKeepsDefaultQueueBehavior(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	ctx := context.Background()
	const sessionID = "rm-room-default-interrupt.hera"

	for _, turnID := range []string{"turn-default-target", "turn-default-remains"} {
		_, err := f.events.Enqueue(ctx, sessionlog.Command{
			ID: "command-" + turnID, SessionID: sessionID, Type: "turn.start",
			Payload: mustJSON(harnessStreamRequest{
				SessionID: sessionID, TurnID: turnID, AgentID: "hera",
				WorkDir: f.workDir, Prompt: turnID,
			}),
		}, time.Time{})
		if err != nil {
			t.Fatalf("enqueue %s: %v", turnID, err)
		}
	}

	response := f.do(t, http.MethodPost, "/v1/harness/turns/turn-default-target/interrupt", "")
	if response.Code != http.StatusAccepted {
		t.Fatalf("default interrupt status = %d: %s", response.Code, response.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if _, exists := body["cancelled_queued"]; exists {
		t.Fatalf("default response unexpectedly includes cancelled_queued: %v", body)
	}
	items, err := f.events.QueuedTurnCommands(ctx, sessionID)
	if err != nil || len(items) != 1 || items[0].Command.ID != "command-turn-default-remains" {
		t.Fatalf("default queue behavior = %+v, err=%v", items, err)
	}
}

func TestHarnessSteerRejectsStaleActiveTurn(t *testing.T) {
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))
	seedActiveTurn(t, f, "s-steer", "turn-current")
	body := `{"prompt":"bunu da yap","session_id":"s-steer",` +
		`"agent_id":"hera","workdir":"` + f.workDir + `"}`

	w := f.do(t, http.MethodPost, "/v1/harness/turns/turn-old/steer", body)
	if w.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409: %s", w.Code, w.Body.String())
	}
}

func seedActiveTurn(t *testing.T, f *harnessFixture, sessionID, turnID string) {
	t.Helper()
	_, err := f.events.Dispatch(context.Background(), sessionlog.Command{
		ID: sessionlog.NewID(), SessionID: sessionID, Type: "turn.start",
		ActorKind: sessionlog.ActorClient, Origin: json.RawMessage(`{}`), Payload: json.RawMessage(`{}`),
	}, []sessionlog.Event{
		{SessionID: sessionID, Type: sessionlog.SessionCreated},
		{SessionID: sessionID, TurnID: turnID, Type: sessionlog.TurnStarted},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestHarnessSessionsRejectsUnknownState(t *testing.T) {
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))

	w := f.do(t, http.MethodGet, "/v1/harness/sessions?state=running", "")
	if w.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", w.Code)
	}
}

func TestHarnessEndpointsRejectWrongMethods(t *testing.T) {
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))

	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/v1/harness/stream"},
		{http.MethodGet, "/v1/harness/turns"},
		{http.MethodGet, "/v1/harness/turns/t1/steer"},
		{http.MethodPost, "/v1/harness/sessions"},
		{http.MethodPost, "/v1/harness/events"},
		{http.MethodGet, "/v1/harness/approvals/ap-1"},
	} {
		w := f.do(t, tc.method, tc.path, "")
		if w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s %s = %d, want 405", tc.method, tc.path, w.Code)
		}
	}
}
