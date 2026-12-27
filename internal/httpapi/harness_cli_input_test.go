package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/cliexec"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

// H2.8b: a steer posted while a queued Claude CLI or bridge turn runs is
// taken into that turn's running process. The criterion tests run the real
// cliexec executor against a fake claude script that waits on stdin for the
// steer; the no-loss tests use a programmable executor so every window can be
// reached on purpose. No test sleeps to order anything.

const claudeInputAccount = "claude-input-acc"
const claudeInputAgent = "claude-input-agent"

func newClaudeInputFixture(t *testing.T, executor router.Executor, command string, mode agents.EngineMode) *harnessFixture {
	t.Helper()
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	if err := f.deps.Engine.Accounts.Add(accounts.Account{
		ID: claudeInputAccount, Brand: "claude", Command: command, Active: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.deps.Engine.Agents.Add(agents.Agent{
		ID: claudeInputAgent, Name: "Claude input", Brand: "claude",
		AccountID: claudeInputAccount, Engine: mode,
	}); err != nil {
		t.Fatal(err)
	}
	f.deps.Router = router.New(f.deps.Engine.Accounts, executor, receipt.NewWriter(t.TempDir()),
		router.WithAgents(f.deps.Engine.Agents))
	return f
}

func claudeBody(f *harnessFixture, session, commandID, turnID, prompt string, extra ...string) string {
	b := fmt.Sprintf(`{"prompt":%q,"session_id":%q,"command_id":%q,"turn_id":%q,"agent_id":%q,"workdir":%q`,
		prompt, session, commandID, turnID, claudeInputAgent, f.workDir)
	for _, e := range extra {
		b += "," + e
	}
	return b + "}"
}

// watchCLIFeeds reports every feed of a running Claude CLI turn.
func watchCLIFeeds(t *testing.T) <-chan int {
	t.Helper()
	feeds := make(chan int, 64)
	old := afterCLIInputFeed
	afterCLIInputFeed = func(_ string, delivered int) { feeds <- delivered }
	t.Cleanup(func() { afterCLIInputFeed = old })
	return feeds
}

func waitFeed(t *testing.T, feeds <-chan int, want int) {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case got := <-feeds:
			if got == want {
				return
			}
		case <-timeout:
			t.Fatalf("no feed that delivered %d", want)
		}
	}
}

func countType(types []string, typ sessionlog.Type) int {
	n := 0
	for _, s := range types {
		if s == string(typ) {
			n++
		}
	}
	return n
}

func completedDone(t *testing.T, f *harnessFixture, session string) router.StreamEvent {
	t.Helper()
	events, err := f.events.After(context.Background(), session, 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if e.Type == sessionlog.TurnCompleted {
			var done router.StreamEvent
			if err := json.Unmarshal(e.Payload, &done); err != nil {
				t.Fatal(err)
			}
			return done
		}
	}
	t.Fatal("no turn.completed")
	return router.StreamEvent{}
}

func assistantText(t *testing.T, f *harnessFixture, session string) string {
	t.Helper()
	events, err := f.events.After(context.Background(), session, 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range events {
		if e.Type == sessionlog.AssistantMessage {
			var p struct {
				Content string `json:"content"`
			}
			_ = json.Unmarshal(e.Payload, &p)
			out = append(out, p.Content)
		}
	}
	return strings.Join(out, "|")
}

// writeFakeClaude writes a fake claude: capability probes exit at once
// (closed stdin, --setting-sources "" --tools ""); a turn records argv and
// the prompt, prints head, waits for the next stdin line (the steer), prints
// tail with $uuid set to the steer's uuid, answers the context usage request
// and waits for stdin to close.
func writeFakeClaude(t *testing.T, dir, head, tail string) string {
	t.Helper()
	body := fmt.Sprintf(`#!/bin/sh
if [ "$7" = '--setting-sources' ] && [ "$9" = '--tools' ]; then exit 0; fi
printf '%%s\n' "$@" > %[1]s/args
IFS= read -r prompt; printf '%%s\n' "$prompt" > %[1]s/prompt
cat <<'EOF'
%[2]s
EOF
IFS= read -r steer || exit 7
printf '%%s\n' "$steer" > %[1]s/steer
uuid=$(printf '%%s' "$steer" | sed 's/.*"uuid":"\([^"]*\)".*/\1/')
cat <<EOF
%[3]s
EOF
IFS= read -r request
printf '%%s\n' '{"type":"control_response","response":{"subtype":"error","request_id":"amadeus_context_usage","error":"yok"}}'
cat > /dev/null
`, shellQuoteTest(dir), head, tail)
	path := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func shellQuoteTest(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

// The steer arrives while a tool runs: the CLI reads it at the tool boundary
// and answers both in one result.
const fakeClaudeToolHead = `{"type":"system","subtype":"init","session_id":"cli-s1"}
{"type":"user","isReplay":true,"uuid":"cli-own","message":{"role":"user","content":"ilk iş"},"session_id":"cli-s1"}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"sleep 10"}}]},"session_id":"cli-s1"}`

const fakeClaudeToolTail = `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"bitti"}]},"session_id":"cli-s1"}
{"type":"user","isReplay":true,"uuid":"$uuid","message":{"role":"user","content":[{"type":"text","text":"ek"}]},"session_id":"cli-s1"}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"ALPHA BANANA"}]},"session_id":"cli-s1"}
{"type":"result","subtype":"success","is_error":false,"session_id":"cli-s1","result":"ALPHA BANANA","total_cost_usd":0.002,"usage":{"input_tokens":3,"output_tokens":5},"user_message_uuids":["cli-own","$uuid"]}`

// The steer arrives after the last tool boundary: the CLI ends its turn, then
// runs the steer as a second CLI turn in the same process.
const fakeClaudeLateHead = `{"type":"system","subtype":"init","session_id":"cli-s1"}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"ALPHA"}]},"session_id":"cli-s1"}`

const fakeClaudeLateTail = `{"type":"result","subtype":"success","is_error":false,"session_id":"cli-s1","result":"ALPHA","total_cost_usd":0.001,"usage":{"input_tokens":2,"output_tokens":100},"model_usage_since_last_result":{"m":{"costUSD":0.001}}}
{"type":"command_lifecycle","command_uuid":"$uuid","state":"started"}
{"type":"system","subtype":"init","session_id":"cli-s1"}
{"type":"user","isReplay":true,"uuid":"$uuid","message":{"role":"user","content":[{"type":"text","text":"ek"}]},"session_id":"cli-s1"}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"BANANA"}]},"session_id":"cli-s1"}
{"type":"result","subtype":"success","is_error":false,"session_id":"cli-s1","result":"BANANA","total_cost_usd":0.004,"usage":{"input_tokens":2,"output_tokens":7},"model_usage_since_last_result":{"m":{"costUSD":0.003}},"user_message_uuids":["$uuid"]}`

// The shape seen live (2026-11-21): the running Claude turn is a room
// delivery - enqueued by the server, pinned to the participant's account,
// with an inherited approval mode - and the steer is the desktop's bare body,
// which names no account. It joins the running process.
func TestDesktopSteerJoinsARunningRoomDeliveredClaudeTurn(t *testing.T) {
	dir := t.TempDir()
	script := writeFakeClaude(t, dir, fakeClaudeToolHead, fakeClaudeToolTail)
	f := newClaudeInputFixture(t, cliexec.New(t.TempDir()), script, agents.EngineBridge)
	feeds := watchCLIFeeds(t)
	stop := startWorker(t, f)
	defer stop()

	roomPayload := claudeBody(f, "s-cli-room", "room-cmd", "room-turn", "odadan gelen görev",
		fmt.Sprintf(`"account_id":%q`, claudeInputAccount), `"inherited_approval_mode":"auto"`)
	if _, err := f.events.Enqueue(context.Background(), sessionlog.Command{
		ID: "room-cmd", SessionID: "s-cli-room", Type: "turn.start", ActorKind: sessionlog.ActorServer, ActorID: claudeInputAgent,
		Origin: mustJSON(map[string]any{"transport": "room"}), Payload: json.RawMessage(roomPayload),
	}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	waitFeed(t, feeds, 0) // the turn's process can take input
	desktopBody := fmt.Sprintf(`{"session_id":"s-cli-room","agent_id":%q,"workdir":%q,"prompt":"sonuna BANANA ekle","command_id":"cmd-desktop","turn_id":"turn-desktop"}`,
		claudeInputAgent, f.workDir)
	postSteer(t, f, "room-turn", desktopBody)
	waitFeed(t, feeds, 1)
	waitForCompletedTurnsOrDump(t, f, "s-cli-room", 1)
	waitInboxStatus(t, f, "room-cmd", "completed")

	steer, err := os.ReadFile(filepath.Join(dir, "steer"))
	if err != nil || !strings.Contains(string(steer), "sonuna BANANA ekle") {
		t.Fatalf("the CLI's stdin line = %q (%v)", steer, err)
	}
	if st := inboxStatus(t, f, "cmd-desktop"); st != sessionlog.StatusAbsorbed {
		t.Fatalf("steer status = %q", st)
	}
	types := eventTypes(t, f, "s-cli-room")
	if countType(types, sessionlog.TurnStarted) != 1 || countType(types, sessionlog.TurnCompleted) != 1 {
		t.Fatalf("events = %v", types)
	}
	if got := strings.ReplaceAll(assistantText(t, f, "s-cli-room"), "|", ""); got != "ALPHA BANANA" {
		t.Fatalf("assistant = %q", got)
	}
}

// The same for a raw brand participant with two Claude accounts of different
// models: the room pinned the running turn to the second (the one that wrote
// the session before), while the steer endpoint, asked for no account,
// resolves the first and writes its model into the steer. That model is not
// the steer's own wish and does not keep it out of the turn.
func TestDesktopSteerJoinsARunningBrandTurnPinnedToAnotherAccount(t *testing.T) {
	dir := t.TempDir()
	script := writeFakeClaude(t, dir, fakeClaudeToolHead, fakeClaudeToolTail)
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	for _, account := range []accounts.Account{
		{ID: "claude-first", Brand: "claude", Command: script, Model: "m-a", Active: true},
		{ID: "claude-pinned", Brand: "claude", Command: script, Model: "m-b", Active: true},
	} {
		if err := f.deps.Engine.Accounts.Add(account); err != nil {
			t.Fatal(err)
		}
	}
	f.deps.Router = router.New(f.deps.Engine.Accounts, cliexec.New(t.TempDir()), receipt.NewWriter(t.TempDir()),
		router.WithAgents(f.deps.Engine.Agents))
	feeds := watchCLIFeeds(t)
	stop := startWorker(t, f)
	defer stop()

	const session = "rm-steer.~brand-claude"
	roomPayload := fmt.Sprintf(`{"prompt":"odadan gelen görev","session_id":%q,"command_id":"room-cmd","turn_id":"room-turn","agent_id":"brand:claude","account_id":"claude-pinned","model":"m-b","workdir":%q,"inherited_approval_mode":"auto"}`,
		session, f.workDir)
	if _, err := f.events.Enqueue(context.Background(), sessionlog.Command{
		ID: "room-cmd", SessionID: session, Type: "turn.start", ActorKind: sessionlog.ActorServer, ActorID: "brand:claude",
		Origin: mustJSON(map[string]any{"transport": "room"}), Payload: json.RawMessage(roomPayload),
	}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	waitFeed(t, feeds, 0) // the turn's process can take input
	desktopBody := fmt.Sprintf(`{"session_id":%q,"agent_id":"brand:claude","workdir":%q,"prompt":"sonuna BANANA ekle","command_id":"cmd-desktop","turn_id":"turn-desktop"}`,
		session, f.workDir)
	postSteer(t, f, "room-turn", desktopBody)
	waitFeed(t, feeds, 1)
	waitForCompletedTurnsOrDump(t, f, session, 1)
	waitInboxStatus(t, f, "room-cmd", "completed")

	// The stored steer does carry the first account's model: the case under
	// test is the real one.
	// Enqueue under a taken id returns the stored command with a conflict.
	probe, err := f.events.Enqueue(context.Background(), sessionlog.Command{ID: "cmd-desktop", SessionID: "probe-never-used", Type: "probe"}, time.Time{})
	if !errors.Is(err, sessionlog.ErrCommandConflict) {
		t.Fatalf("probe = %v, want a conflict with the stored steer", err)
	}
	var stored harnessStreamRequest
	if err := json.Unmarshal(probe.Item.Command.Payload, &stored); err != nil {
		t.Fatal(err)
	}
	if stored.Model != "m-a" || stored.AccountID != "" || !strings.Contains(string(probe.Item.Command.Origin), `"model_filled":true`) {
		t.Fatalf("stored steer = model %q account %q, origin = %s", stored.Model, stored.AccountID, probe.Item.Command.Origin)
	}
	if st := inboxStatus(t, f, "cmd-desktop"); st != sessionlog.StatusAbsorbed {
		t.Fatalf("steer status = %q", st)
	}
	steer, err := os.ReadFile(filepath.Join(dir, "steer"))
	if err != nil || !strings.Contains(string(steer), "sonuna BANANA ekle") {
		t.Fatalf("the CLI's stdin line = %q (%v)", steer, err)
	}
	types := eventTypes(t, f, session)
	if countType(types, sessionlog.TurnStarted) != 1 || countType(types, sessionlog.TurnCompleted) != 1 {
		t.Fatalf("events = %v", types)
	}
	if args, err := os.ReadFile(filepath.Join(dir, "args")); err != nil || !strings.Contains(string(args), "m-b") {
		t.Fatalf("the running turn's argv = %q (%v), want the pinned account's model", args, err)
	}
}

// Criterion: "Tur sürerken yazılan mesaj aynı turda işleniyor" for Claude CLI
// and bridge turns - 202, the CLI gets it on stdin, no separate turn starts,
// its user.message is under the running turn, the queue is empty, one
// turn.completed. A message written after the last tool boundary (two CLI
// results) is still one gateway turn.
func TestClaudeCLISteerJoinsTheRunningTurn(t *testing.T) {
	for _, mode := range []agents.EngineMode{agents.EngineCLI, agents.EngineBridge} {
		for _, tc := range []struct {
			name, head, tail, answer string
			in, out                  int
		}{
			{"tool", fakeClaudeToolHead, fakeClaudeToolTail, "ALPHA BANANA", 3, 5},
			{"late", fakeClaudeLateHead, fakeClaudeLateTail, "ALPHABANANA", 4, 107},
		} {
			t.Run(string(mode)+"/"+tc.name, func(t *testing.T) {
				dir := t.TempDir()
				script := writeFakeClaude(t, dir, tc.head, tc.tail)
				f := newClaudeInputFixture(t, cliexec.New(t.TempDir()), script, mode)
				feeds := watchCLIFeeds(t)
				stop := startWorker(t, f)
				defer stop()

				postTurn(t, f, claudeBody(f, "s-cli", "cmd-run", "turn-run", "ilk iş"))
				waitFeed(t, feeds, 0) // the turn's process can take input
				resp := postSteer(t, f, "turn-run", claudeBody(f, "s-cli", "cmd-steer", "turn-steer", "sonuna BANANA ekle"))
				if resp.Status != "queued" {
					t.Fatalf("steer response = %+v", resp)
				}
				waitFeed(t, feeds, 1)
				waitForCompletedTurnsOrDump(t, f, "s-cli", 1)
				waitInboxStatus(t, f, "cmd-run", "completed")

				steer, err := os.ReadFile(filepath.Join(dir, "steer"))
				if err != nil || !strings.Contains(string(steer), "sonuna BANANA ekle") || !strings.Contains(string(steer), `"type":"text"`) {
					t.Fatalf("the CLI's stdin line = %q (%v)", steer, err)
				}
				users := userMessages(t, f, "s-cli")
				if len(users) != 2 || users[0] != (loggedUser{"turn-run", "cmd-run", "ilk iş", ""}) ||
					users[1] != (loggedUser{"turn-run", "cmd-steer", "sonuna BANANA ekle", "turn-steer"}) {
					t.Fatalf("user.message events = %+v", users)
				}
				if st := inboxStatus(t, f, "cmd-steer"); st != sessionlog.StatusAbsorbed {
					t.Fatalf("steer status = %q", st)
				}
				types := eventTypes(t, f, "s-cli")
				if countType(types, sessionlog.TurnStarted) != 1 || countType(types, sessionlog.TurnCompleted) != 1 {
					t.Fatalf("events = %v", types)
				}
				// How the answer is split into assistant.message events is
				// a recording artefact: absorbing the steer flushes the text
				// streamed so far, which may or may not include the CLI's
				// first words yet. Only the text itself is asserted.
				if got := strings.ReplaceAll(assistantText(t, f, "s-cli"), "|", ""); got != tc.answer {
					t.Fatalf("assistant = %q", got)
				}
				if done := completedDone(t, f, "s-cli"); done.InputTokens != tc.in || done.OutputTokens != tc.out || done.CLISessionID != "cli-s1" {
					t.Fatalf("turn.completed = %+v", done)
				}
				if queued, err := f.events.QueuedTurnCommands(context.Background(), "s-cli"); err != nil || len(queued) != 0 {
					t.Fatalf("queue = %+v, %v", queued, err)
				}
			})
		}
	}
}

// --- programmable executor for the no-loss windows ---

type fakeInputPort struct {
	mu        sync.Mutex
	accept    bool
	delivered chan []router.TurnInputMessage
	all       []router.TurnInputMessage
}

type fakeInputReservation struct{ p *fakeInputPort }

func (p *fakeInputPort) Reserve() (router.TurnInputReservation, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.accept {
		return nil, false
	}
	return fakeInputReservation{p}, true
}

func (r fakeInputReservation) Deliver(messages []router.TurnInputMessage) error {
	r.p.mu.Lock()
	r.p.all = append(r.p.all, messages...)
	r.p.mu.Unlock()
	r.p.delivered <- messages
	return nil
}

func (fakeInputReservation) Abandon() {}

type fakeInputCall struct {
	ctx     context.Context
	prompt  string
	args    []string
	input   *router.TurnInput
	onEvent func(router.StreamEvent)
	port    *fakeInputPort
}

func (c *fakeInputCall) open(accept bool) {
	c.port.mu.Lock()
	c.port.accept = accept
	c.port.mu.Unlock()
	c.input.Open(c.port)
}

func (c *fakeInputCall) waitDelivery() ([]router.TurnInputMessage, error) {
	select {
	case messages := <-c.port.delivered:
		return messages, nil
	case <-time.After(10 * time.Second):
		return nil, errors.New("fake CLI: nothing delivered")
	}
}

// close reports every delivered message, processed or not.
func (c *fakeInputCall) close(processed bool) {
	c.port.mu.Lock()
	var report []router.TurnInputDelivery
	for _, m := range c.port.all {
		report = append(report, router.TurnInputDelivery{Message: m, Processed: processed})
	}
	c.port.mu.Unlock()
	c.input.Close(c.port, report)
}

func (c *fakeInputCall) finish(text string) {
	c.onEvent(router.StreamEvent{Type: "text", Delta: text})
	c.onEvent(router.StreamEvent{Type: "done", CLISessionID: "fake-session"})
}

type fakeInputExecutor struct {
	mu        sync.Mutex
	turns     []func(*fakeInputCall) (router.Result, error)
	prompts   []string
	withInput []bool
}

func (f *fakeInputExecutor) Run(context.Context, accounts.Account, string, []string, string, *agents.Agent) (router.Result, error) {
	return router.Result{}, nil
}

func (f *fakeInputExecutor) RunStream(ctx context.Context, a accounts.Account, prompt string, args []string, workDir, sessionID string, agent *agents.Agent, onEvent func(router.StreamEvent)) (router.Result, error) {
	return f.RunStreamWithInput(ctx, a, prompt, args, workDir, sessionID, agent, nil, onEvent)
}

func (f *fakeInputExecutor) RunStreamWithInput(ctx context.Context, _ accounts.Account, prompt string, args []string, _, _ string, _ *agents.Agent, input *router.TurnInput, onEvent func(router.StreamEvent)) (router.Result, error) {
	f.mu.Lock()
	n := len(f.prompts)
	f.prompts = append(f.prompts, prompt)
	f.withInput = append(f.withInput, input != nil)
	var turn func(*fakeInputCall) (router.Result, error)
	if n < len(f.turns) {
		turn = f.turns[n]
	}
	f.mu.Unlock()
	call := &fakeInputCall{ctx: ctx, prompt: prompt, args: args, input: input, onEvent: onEvent,
		port: &fakeInputPort{delivered: make(chan []router.TurnInputMessage, 8)}}
	if turn == nil {
		call.finish("cevap: " + prompt)
		return router.Result{}, nil
	}
	return turn(call)
}

func (f *fakeInputExecutor) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.prompts...)
}

func newFakeInputFixture(t *testing.T, mode agents.EngineMode, turns ...func(*fakeInputCall) (router.Result, error)) (*harnessFixture, *fakeInputExecutor) {
	t.Helper()
	executor := &fakeInputExecutor{turns: turns}
	return newClaudeInputFixture(t, executor, "claude", mode), executor
}

// No reservation (the turn cannot take input any more): nothing is absorbed,
// the steer stays queued and runs as the next turn.
func TestClaudeSteerWithoutAReservationRunsAsTheNextTurn(t *testing.T) {
	proceed := make(chan struct{})
	f, executor := newFakeInputFixture(t, agents.EngineCLI, func(c *fakeInputCall) (router.Result, error) {
		c.open(false)
		<-proceed
		c.finish("ilk cevap")
		c.close(true)
		return router.Result{}, nil
	})
	feeds := watchCLIFeeds(t)
	stop := startWorker(t, f)
	defer stop()
	postTurn(t, f, claudeBody(f, "s-norsv", "cmd-run", "turn-run", "ilk iş"))
	waitFeed(t, feeds, 0)
	postSteer(t, f, "turn-run", claudeBody(f, "s-norsv", "cmd-steer", "turn-steer", "bunu da yap"))
	waitFeed(t, feeds, 0)
	close(proceed)
	waitForCompletedTurnsOrDump(t, f, "s-norsv", 2)
	waitInboxStatus(t, f, "cmd-steer", "completed")
	if calls := executor.calls(); strings.Join(calls, "|") != "ilk iş|bunu da yap" {
		t.Fatalf("calls = %v", calls)
	}
	users := userMessages(t, f, "s-norsv")
	if len(users) != 2 || users[1].turnID != "turn-steer" || users[1].commandID != "cmd-steer" {
		t.Fatalf("users = %+v", users)
	}
}

// Absorbed and delivered, but the turn ended successfully without the CLI
// acting on it: it goes back to the queue and runs as the next turn. Its
// user.message under the running turn stays (append-only log); its own turn
// records it again.
func TestClaudeSteerTheCLINeverActedOnRunsAsTheNextTurn(t *testing.T) {
	f, executor := newFakeInputFixture(t, agents.EngineCLI, func(c *fakeInputCall) (router.Result, error) {
		c.open(true)
		if _, err := c.waitDelivery(); err != nil {
			return router.Result{}, err
		}
		c.finish("ilk cevap")
		c.close(false)
		return router.Result{}, nil
	})
	feeds := watchCLIFeeds(t)
	stop := startWorker(t, f)
	defer stop()
	postTurn(t, f, claudeBody(f, "s-unproc", "cmd-run", "turn-run", "ilk iş"))
	waitFeed(t, feeds, 0)
	postSteer(t, f, "turn-run", claudeBody(f, "s-unproc", "cmd-steer", "turn-steer", "bunu da yap"))
	waitFeed(t, feeds, 1)
	waitForCompletedTurnsOrDump(t, f, "s-unproc", 2)
	waitInboxStatus(t, f, "cmd-steer", "completed")
	if calls := executor.calls(); strings.Join(calls, "|") != "ilk iş|bunu da yap" {
		t.Fatalf("calls = %v", calls)
	}
	users := userMessages(t, f, "s-unproc")
	if len(users) != 3 || users[1] != (loggedUser{"turn-run", "cmd-steer", "bunu da yap", "turn-steer"}) ||
		users[2].turnID != "turn-steer" || users[2].commandID != "cmd-steer" {
		t.Fatalf("users = %+v", users)
	}
}

// A non-final attempt fails after the steer was absorbed: the retried attempt
// hands it to its CLI again, with the prompt, and the log keeps one
// user.message for it.
func TestClaudeRetriedTurnHandsAbsorbedSteersBack(t *testing.T) {
	var second []router.TurnInputMessage
	f, executor := newFakeInputFixture(t, agents.EngineCLI,
		func(c *fakeInputCall) (router.Result, error) {
			c.open(true)
			if _, err := c.waitDelivery(); err != nil {
				return router.Result{}, err
			}
			c.close(true)
			return router.Result{}, errors.New("geçici hata")
		},
		func(c *fakeInputCall) (router.Result, error) {
			c.open(true)
			messages, err := c.waitDelivery()
			if err != nil {
				return router.Result{}, err
			}
			second = messages
			c.finish("tamam")
			c.close(true)
			return router.Result{}, nil
		})
	feeds := watchCLIFeeds(t)
	stop := startWorker(t, f)
	defer stop()
	postTurn(t, f, claudeBody(f, "s-retry", "cmd-run", "turn-run", "ilk iş"))
	waitFeed(t, feeds, 0)
	postSteer(t, f, "turn-run", claudeBody(f, "s-retry", "cmd-steer", "turn-steer", "bunu da yap"))
	waitFeed(t, feeds, 1)
	waitFeed(t, feeds, 1) // the retry hands it over again
	waitForCompletedTurnsOrDump(t, f, "s-retry", 1)
	waitInboxStatus(t, f, "cmd-run", "completed")
	if calls := executor.calls(); strings.Join(calls, "|") != "ilk iş|ilk iş" {
		t.Fatalf("calls = %v", calls)
	}
	if len(second) != 1 || second[0] != (router.TurnInputMessage{ID: "cmd-steer", Text: "bunu da yap"}) {
		t.Fatalf("retry got %+v", second)
	}
	if users := userMessages(t, f, "s-retry"); len(users) != 2 || users[1].commandID != "cmd-steer" {
		t.Fatalf("users = %+v", users)
	}
	if st := inboxStatus(t, f, "cmd-steer"); st != sessionlog.StatusAbsorbed {
		t.Fatalf("steer = %q", st)
	}
}

// An interrupted turn keeps the steer it absorbed, like its prompt (H2.8a's
// rule): it is not requeued and runs no turn of its own.
func TestClaudeInterruptedTurnKeepsItsAbsorbedSteer(t *testing.T) {
	f, executor := newFakeInputFixture(t, agents.EngineCLI, func(c *fakeInputCall) (router.Result, error) {
		c.open(true)
		if _, err := c.waitDelivery(); err != nil {
			return router.Result{}, err
		}
		<-c.ctx.Done()
		c.close(false)
		return router.Result{}, c.ctx.Err()
	})
	feeds := watchCLIFeeds(t)
	stop := startWorker(t, f)
	postTurn(t, f, claudeBody(f, "s-int", "cmd-run", "turn-run", "ilk iş"))
	waitFeed(t, feeds, 0)
	postSteer(t, f, "turn-run", claudeBody(f, "s-int", "cmd-steer", "turn-steer", "bunu da yap"))
	waitFeed(t, feeds, 1)
	if w := f.do(t, http.MethodPost, "/v1/harness/turns/turn-run/interrupt", ""); w.Code != http.StatusAccepted {
		t.Fatalf("interrupt = %d: %s", w.Code, w.Body.String())
	}
	waitForHarnessStatus(t, f, "s-int", "interrupted")
	waitInboxStatus(t, f, "cmd-run", "completed")
	stop()
	if st := inboxStatus(t, f, "cmd-steer"); st != sessionlog.StatusAbsorbed {
		t.Fatalf("steer = %q", st)
	}
	if calls := executor.calls(); len(calls) != 1 {
		t.Fatalf("calls = %v", calls)
	}
}

// A steer queued before the turn's process could take input is picked up
// when it can, without another signal.
func TestClaudeSteerQueuedBeforeTheInputOpensJoins(t *testing.T) {
	started, proceed := make(chan struct{}), make(chan struct{})
	f, _ := newFakeInputFixture(t, agents.EngineCLI, func(c *fakeInputCall) (router.Result, error) {
		close(started)
		<-proceed
		c.open(true)
		if _, err := c.waitDelivery(); err != nil {
			return router.Result{}, err
		}
		c.finish("tamam")
		c.close(true)
		return router.Result{}, nil
	})
	feeds := watchCLIFeeds(t)
	stop := startWorker(t, f)
	defer stop()
	postTurn(t, f, claudeBody(f, "s-early", "cmd-run", "turn-run", "ilk iş"))
	<-started
	postSteer(t, f, "turn-run", claudeBody(f, "s-early", "cmd-steer", "turn-steer", "bunu da yap"))
	waitFeed(t, feeds, 0) // signalled, but no process to take it yet
	close(proceed)
	waitFeed(t, feeds, 1)
	waitForCompletedTurnsOrDump(t, f, "s-early", 1)
	if st := inboxStatus(t, f, "cmd-steer"); st != sessionlog.StatusAbsorbed {
		t.Fatalf("steer = %q", st)
	}
}

// A steer that may not join (another model) stays queued, and so does the one
// behind it: order is kept and both run as turns of their own, in order. A
// replayed command id is answered 202 again and absorbed once.
func TestClaudeUnsuitableSteerKeepsOrderAndReplaysAbsorbOnce(t *testing.T) {
	t.Run("order", func(t *testing.T) {
		proceed := make(chan struct{})
		f, executor := newFakeInputFixture(t, agents.EngineCLI, func(c *fakeInputCall) (router.Result, error) {
			c.open(true)
			<-proceed
			c.finish("ilk cevap")
			c.close(true)
			return router.Result{}, nil
		})
		feeds := watchCLIFeeds(t)
		stop := startWorker(t, f)
		defer stop()
		postTurn(t, f, claudeBody(f, "s-order", "cmd-run", "turn-run", "ilk iş"))
		waitFeed(t, feeds, 0)
		postSteer(t, f, "turn-run", claudeBody(f, "s-order", "cmd-a", "turn-a", "başka modelle", `"model":"opus"`))
		waitFeed(t, feeds, 0)
		postSteer(t, f, "turn-run", claudeBody(f, "s-order", "cmd-b", "turn-b", "arkasındaki"))
		waitFeed(t, feeds, 0)
		close(proceed)
		waitForCompletedTurnsOrDump(t, f, "s-order", 3)
		waitInboxStatus(t, f, "cmd-b", "completed")
		if calls := executor.calls(); strings.Join(calls, "|") != "ilk iş|başka modelle|arkasındaki" {
			t.Fatalf("calls = %v", calls)
		}
	})
	t.Run("replay", func(t *testing.T) {
		proceed := make(chan struct{})
		f, _ := newFakeInputFixture(t, agents.EngineCLI, func(c *fakeInputCall) (router.Result, error) {
			c.open(true)
			if _, err := c.waitDelivery(); err != nil {
				return router.Result{}, err
			}
			<-proceed
			c.finish("tamam")
			c.close(true)
			return router.Result{}, nil
		})
		feeds := watchCLIFeeds(t)
		stop := startWorker(t, f)
		defer stop()
		postTurn(t, f, claudeBody(f, "s-replay", "cmd-run", "turn-run", "ilk iş"))
		waitFeed(t, feeds, 0)
		steer := claudeBody(f, "s-replay", "cmd-steer", "turn-steer", "bunu da yap")
		postSteer(t, f, "turn-run", steer)
		waitFeed(t, feeds, 1)
		if again := postSteer(t, f, "turn-run", steer); !again.Replayed || again.Status != sessionlog.StatusAbsorbed {
			t.Fatalf("replay = %+v", again)
		}
		waitFeed(t, feeds, 0)
		close(proceed)
		waitForCompletedTurnsOrDump(t, f, "s-replay", 1)
		if users := userMessages(t, f, "s-replay"); len(users) != 2 {
			t.Fatalf("users = %+v", users)
		}
	})
}

// A steer posted while the CLI waits on an approval card (its tool call is
// parked in the broker) is accepted at once; the CLI reads it after the tool
// finishes, in the same turn.
func TestClaudeSteerDuringAnOpenApprovalCardJoins(t *testing.T) {
	f, _ := newFakeInputFixture(t, agents.EngineBridge, func(c *fakeInputCall) (router.Result, error) {
		c.open(true)
		bridge := &fakeHarnessMCPExecutor{}
		_, err := bridge.RunStream(c.ctx, accounts.Account{}, c.prompt, c.args, "", "", nil, func(ev router.StreamEvent) {
			if ev.Type != "done" {
				c.onEvent(ev)
			}
		})
		if err != nil {
			return router.Result{}, err
		}
		if _, err := c.waitDelivery(); err != nil {
			return router.Result{}, err
		}
		c.finish(" ve ek")
		c.close(true)
		return router.Result{}, nil
	})
	feeds := watchCLIFeeds(t)
	stop := startWorker(t, f)
	defer stop()
	postTurn(t, f, claudeBody(f, "s-appr", "cmd-run", "turn-run", "dosyayı yaz"))
	card := waitForBrokerPending(t, f)
	postSteer(t, f, "turn-run", claudeBody(f, "s-appr", "cmd-steer", "turn-steer", "bir de bunu"))
	waitFeed(t, feeds, 1)
	if w := f.do(t, http.MethodPost, "/v1/harness/approvals/"+card.ID, `{"decision":"once"}`); w.Code != http.StatusOK {
		t.Fatalf("approval = %d: %s", w.Code, w.Body.String())
	}
	waitForCompletedTurnsOrDump(t, f, "s-appr", 1)
	types := eventTypes(t, f, "s-appr")
	asked, steer, completed := -1, -1, -1
	users := 0
	for i, typ := range types {
		switch sessionlog.Type(typ) {
		case sessionlog.ApprovalAsked:
			asked = i
		case sessionlog.UserMessage:
			users++
			if users == 2 {
				steer = i
			}
		case sessionlog.TurnCompleted:
			completed = i
		}
	}
	if asked < 0 || steer < asked || completed < steer {
		t.Fatalf("events = %v", types)
	}
	if st := inboxStatus(t, f, "cmd-steer"); st != sessionlog.StatusAbsorbed {
		t.Fatalf("steer = %q", st)
	}
}

// A steer the CLI would run as one of its slash commands is never written
// into a running turn (seen with the real CLI: a message starting with "/" is
// run as a command, content block or not). The turn can take input, yet
// nothing is absorbed or delivered; the steer stays queued and runs as the
// next turn, as it did before H2.8b.
func TestClaudeSteerThatLooksLikeASlashCommandStaysQueued(t *testing.T) {
	for _, text := range []string{"/compact", "  /cost şimdi"} {
		t.Run(text, func(t *testing.T) {
			proceed := make(chan struct{})
			delivered := make(chan int, 1)
			f, executor := newFakeInputFixture(t, agents.EngineCLI, func(c *fakeInputCall) (router.Result, error) {
				c.open(true)
				<-proceed
				c.port.mu.Lock()
				delivered <- len(c.port.all)
				c.port.mu.Unlock()
				c.finish("ilk cevap")
				c.close(true)
				return router.Result{}, nil
			})
			feeds := watchCLIFeeds(t)
			stop := startWorker(t, f)
			defer stop()
			postTurn(t, f, claudeBody(f, "s-slash", "cmd-run", "turn-run", "ilk iş"))
			waitFeed(t, feeds, 0)
			postSteer(t, f, "turn-run", claudeBody(f, "s-slash", "cmd-steer", "turn-steer", text))
			waitFeed(t, feeds, 0) // the feed ran and took nothing
			if st := inboxStatus(t, f, "cmd-steer"); st != "queued" {
				t.Fatalf("steer status while the turn runs = %q, want queued", st)
			}
			close(proceed)
			if n := <-delivered; n != 0 {
				t.Fatalf("%d message(s) written into the running turn", n)
			}
			waitForCompletedTurnsOrDump(t, f, "s-slash", 2)
			waitInboxStatus(t, f, "cmd-steer", "completed")
			if calls := executor.calls(); len(calls) != 2 || strings.TrimSpace(calls[1]) != strings.TrimSpace(text) {
				t.Fatalf("calls = %q", calls)
			}
			users := userMessages(t, f, "s-slash")
			if len(users) != 2 || users[1].turnID != "turn-steer" {
				t.Fatalf("users = %+v", users)
			}
		})
	}
}

func TestLooksLikeSlashCommand(t *testing.T) {
	for text, want := range map[string]bool{
		"/compact": true, " /cost": true, "\n\t/help me": true, "/": true,
		// What a JS trim() or a lenient parser might skip before the slash.
		"\ufeff/cost": true, "\u200b/cost": true, "\u00a0\u2060 /cost": true, "\x00/cost": true,
		"dur, /tmp altına yazma": false, "a/b": false, "": false, "bölü / işareti": false,
	} {
		if got := looksLikeSlashCommand(text); got != want {
			t.Errorf("looksLikeSlashCommand(%q) = %v, want %v", text, got, want)
		}
	}
}
