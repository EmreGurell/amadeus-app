package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/chatjournal"
	"amadeus/internal/harness/memory"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

// H4.1e: the memory block pinned to a bridge (CLI) chat's identity text.

// memoryChatExecutor is prefixRecordingExecutor that can, during a turn, make
// the CLI's own Memory write through the turn's bridge (a real MCP call), and
// report its compaction as the CLI does.
type memoryChatExecutor struct {
	prefixRecordingExecutor
	// write, when set, is the Memory tool's arguments the next turn sends
	// through the bridge before it ends; cleared once used.
	write     string
	writeText string
	// beforeWrite runs inside the turn right before that write.
	beforeWrite func()
	// compactEvent makes a compaction turn report the "compact" event the
	// CLI sends when it has compacted its conversation.
	compactEvent bool
	// failStart, when set, makes the next turn fail the way a CLI that could
	// not be started does: an error, no event, nothing recorded. Cleared once
	// used.
	failStart error
	// dieAfterPrompt, when set, makes the next turn's CLI take the prompt
	// (the call is recorded, identity text included) and then end with this
	// error and no other event: a process that died, or one that only
	// reported an error (errorEvent: an "error" event first). Cleared once
	// used.
	dieAfterPrompt error
	errorEvent     bool
	// listScopes makes every turn list the bridge's tools and record the
	// Memory tool's scope enum in scopes (nil: no Memory tool).
	listScopes bool
	scopes     [][]string
}

func (f *memoryChatExecutor) RunStream(ctx context.Context, account accounts.Account, prompt string, args []string, workDir string, cliSession string, agent *agents.Agent, onEvent func(router.StreamEvent)) (router.Result, error) {
	f.mu.Lock()
	write, before, failStart, listScopes := f.write, f.beforeWrite, f.failStart, f.listScopes
	die, errorEvent := f.dieAfterPrompt, f.errorEvent
	f.write, f.beforeWrite, f.failStart, f.dieAfterPrompt, f.errorEvent = "", nil, nil, nil, false
	f.mu.Unlock()
	if failStart != nil {
		return router.Result{}, failStart
	}
	if die != nil {
		identity := ""
		if agent != nil {
			identity = agents.RuntimeContext(*agent)
		}
		f.mu.Lock()
		f.calls = append(f.calls, prefixCall{prompt: prompt, identity: identity, cliSession: cliSession, args: append([]string(nil), args...)})
		f.mu.Unlock()
		if errorEvent {
			onEvent(router.StreamEvent{Type: "error", Message: die.Error()})
		}
		return router.Result{}, die
	}
	if listScopes {
		url, err := harnessMCPURL(args)
		if err != nil {
			return router.Result{}, err
		}
		scopes, err := memoryScopeEnum(ctx, url)
		if err != nil {
			return router.Result{}, err
		}
		f.mu.Lock()
		f.scopes = append(f.scopes, scopes)
		f.mu.Unlock()
	}
	if write != "" {
		if before != nil {
			before()
		}
		url, err := harnessMCPURL(args)
		if err != nil {
			return router.Result{}, err
		}
		raw, err := mcpPost(ctx, url, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"Memory","arguments":`+write+`}}`)
		if err != nil {
			return router.Result{}, err
		}
		f.mu.Lock()
		f.writeText = mcpResultText(raw)
		f.mu.Unlock()
	}
	return f.prefixRecordingExecutor.RunStream(ctx, account, prompt, args, workDir, cliSession, agent, onEvent)
}

func (f *memoryChatExecutor) RunCompactStream(ctx context.Context, account accounts.Account, args []string, workDir string, cliSession string, agent *agents.Agent, onEvent func(router.StreamEvent)) (router.Result, error) {
	if f.compactEvent {
		wrapped := onEvent
		onEvent = func(e router.StreamEvent) {
			if e.Type == "done" {
				wrapped(router.StreamEvent{Type: "compact", CompactTrigger: "manual"})
			}
			wrapped(e)
		}
	}
	return f.prefixRecordingExecutor.RunCompactStream(ctx, account, args, workDir, cliSession, agent, onEvent)
}

// RunForkStream opens the branch the way the CLI does (H2.8c): a new session
// of its own, the branch's message alone, the parent named. It is recorded
// as a call whose cliSession is "fork:" and the parent's id.
func (f *memoryChatExecutor) RunForkStream(_ context.Context, _ accounts.Account, fork router.StreamFork, _ string, args []string, _ string, agent *agents.Agent, _ []router.StreamAttachment, onStart func() error, onEvent func(router.StreamEvent)) (router.Result, error) {
	if onStart != nil {
		if err := onStart(); err != nil {
			return router.Result{}, err
		}
	}
	identity := ""
	if agent != nil {
		identity = agents.RuntimeContext(*agent)
	}
	f.mu.Lock()
	f.calls = append(f.calls, prefixCall{prompt: fork.Prompt, identity: identity, cliSession: "fork:" + fork.ParentCLISessionID, args: append([]string(nil), args...)})
	f.mu.Unlock()
	onEvent(router.StreamEvent{Type: "session", CLISessionID: f.providerID(), ForkMode: router.ForkModeSession})
	onEvent(router.StreamEvent{Type: "text", Delta: "ok"})
	onEvent(router.StreamEvent{Type: "done", CLISessionID: f.providerID()})
	return router.Result{}, nil
}

func (f *memoryChatExecutor) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// memoryScopeEnum is the Memory tool's scope enum on the bridge at url (nil:
// no Memory tool). Runs on the fake CLI's goroutine: errors, never t.Fatal.
func memoryScopeEnum(ctx context.Context, url string) ([]string, error) {
	raw, err := mcpPost(ctx, url, `{"jsonrpc":"2.0","id":9,"method":"tools/list"}`)
	if err != nil {
		return nil, err
	}
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "data:"))
		var decoded struct {
			Result *struct {
				Tools []struct {
					Name        string `json:"name"`
					InputSchema struct {
						Properties struct {
							Scope struct {
								Enum []string `json:"enum"`
							} `json:"scope"`
						} `json:"properties"`
					} `json:"inputSchema"`
				} `json:"tools"`
			} `json:"result"`
		}
		if json.Unmarshal([]byte(line), &decoded) != nil || decoded.Result == nil {
			continue
		}
		for _, tool := range decoded.Result.Tools {
			if tool.Name == "Memory" {
				return tool.InputSchema.Properties.Scope.Enum, nil
			}
		}
		return nil, nil
	}
	return nil, fmt.Errorf("tools/list: %q", raw)
}

type memoryChat struct {
	h        http.Handler
	exec     *memoryChatExecutor
	store    *memory.Store
	agents   *agents.Table
	deps     *HarnessDeps
	journal  *ChatJournal
	projects *prefixProjects
	stateDir string
	sessions *ChatStreamSessions
	router   *router.Router
	pool     *accounts.Table
}

// newMemoryChat is a desktop chat handler whose engine has a memory store and
// two Claude bridge agents: ares and lone (memory.isolated).
func newMemoryChat(t *testing.T) *memoryChat {
	t.Helper()
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	t.Cleanup(func() { _ = f.events.Close() })
	store, err := memory.Open(filepath.Join(t.TempDir(), "memory"))
	if err != nil {
		t.Fatal(err)
	}
	f.deps.Engine.Memory = store
	table := f.deps.Engine.Agents
	for _, a := range []agents.Agent{
		{ID: "ares", Name: "Ares", Brand: "claude", Engine: agents.EngineBridge},
		{ID: "lone", Name: "Lone", Brand: "claude", Engine: agents.EngineBridge, Memory: agents.Memory{Isolated: true}},
	} {
		if err := table.Add(a); err != nil {
			t.Fatal(err)
		}
	}
	projects := &prefixProjects{sources: map[int]string{64: prefixSource(1, "Kaynak"), 65: prefixSource(2, "Başka")}}
	server := httptest.NewServer(projects)
	t.Cleanup(server.Close)
	exec := &memoryChatExecutor{}
	// prefixRouter's accounts, the pool kept so a test can take one away.
	pool := accounts.New()
	for _, a := range []accounts.Account{
		{ID: "claude-1", Brand: "claude", Command: "claude", Active: true},
		{ID: "codex-1", Brand: "codex", Command: "codex", Active: true},
	} {
		if err := pool.Add(a); err != nil {
			t.Fatal(err)
		}
	}
	r := router.New(pool, exec, receipt.NewWriter(t.TempDir()), router.WithAgents(table),
		router.WithProjectInstructions(agents.NewProjectInstructionsClient(server.URL, "")))
	journal, _ := openTestChatJournal(t, chatjournal.Options{})
	c := &memoryChat{exec: exec, store: store, agents: table, deps: f.deps, journal: journal, projects: projects,
		stateDir: t.TempDir(), router: r, pool: pool}
	c.restart(t)
	return c
}

// restart is a gateway started again over the same state directory: the
// chats' records are read back from the disk (NewChatStreamSessions), the
// memory, the agents and the CLI are the same.
func (c *memoryChat) restart(t *testing.T) {
	t.Helper()
	sessions, err := NewChatStreamSessions(c.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	c.sessions = sessions
	c.h = NewHandler(c.router, testVaultStore(t), "", testMemDeps(t), c.agents, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t),
		testAccountAuthDeps(t), c.deps, WithChatStreamSessions(sessions), WithChatJournal(c.journal))
}

// postFailed sends one chat turn that is expected to fail and returns what
// the client got.
func (c *memoryChat) postFailed(t *testing.T, body string) string {
	t.Helper()
	response := httptest.NewRecorder()
	c.h.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/chat/stream", strings.NewReader(body)))
	if response.Code == http.StatusOK && !strings.Contains(response.Body.String(), `"type":"error"`) {
		t.Fatalf("turn did not fail: %s", response.Body.String())
	}
	return response.Body.String()
}

// pin is the memory pin on the record of the chat the CLI named provider, as
// the store holds it (read through the alias, from the disk).
func (c *memoryChat) pin(t *testing.T, provider string) memory.CLIPin {
	t.Helper()
	meta, err := c.sessions.chatMetadataForCLI(provider)
	if err != nil {
		t.Fatal(err)
	}
	if meta.ID == "" {
		t.Fatalf("no record for %s", provider)
	}
	if meta.Memory == nil {
		return memory.CLIPin{}
	}
	return *meta.Memory
}

// prepareHook sets testHookChatBridgePrepare for this chat's turns only.
func (c *memoryChat) prepareHook(t *testing.T, fn func() error) {
	t.Helper()
	hook := func(turn *chatTurn) error {
		if turn.deps.sessions != c.sessions {
			return nil
		}
		return fn()
	}
	testHookChatBridgePrepare.Store(&hook)
	t.Cleanup(func() { testHookChatBridgePrepare.Store(nil) })
}

// prepareTurnHook is prepareHook with the turn handed to fn.
func (c *memoryChat) prepareTurnHook(t *testing.T, fn func(*chatTurn) error) {
	t.Helper()
	hook := func(turn *chatTurn) error {
		if turn.deps.sessions != c.sessions {
			return nil
		}
		return fn(turn)
	}
	testHookChatBridgePrepare.Store(&hook)
	t.Cleanup(func() { testHookChatBridgePrepare.Store(nil) })
}

// post sends one chat turn and returns what the client got.
func (c *memoryChat) post(t *testing.T, body string) string {
	t.Helper()
	response := httptest.NewRecorder()
	c.h.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/chat/stream", strings.NewReader(body)))
	if response.Code != http.StatusOK || strings.Contains(response.Body.String(), `"type":"error"`) {
		t.Fatalf("chat status=%d body=%s", response.Code, response.Body.String())
	}
	return response.Body.String()
}

func (c *memoryChat) writeShared(t *testing.T, content string) {
	t.Helper()
	if err := c.store.Write(memory.FileMemory, content); err != nil {
		t.Fatal(err)
	}
}

func (c *memoryChat) writeAgent(t *testing.T, agentID, content string) {
	t.Helper()
	sc, ok := memory.AgentScope(agentID)
	if !ok {
		t.Fatalf("no agent scope for %q", agentID)
	}
	if err := c.store.WriteScope(sc, memory.FileMemory, content); err != nil {
		t.Fatal(err)
	}
}

func (c *memoryChat) writeProject(t *testing.T, id int, content string) {
	t.Helper()
	sc, ok := memory.ProjectScope(id)
	if !ok {
		t.Fatalf("no project scope for %d", id)
	}
	if err := c.store.WriteScope(sc, memory.FileMemory, content); err != nil {
		t.Fatal(err)
	}
}

// memoryTarget is how a chat names its target: a raw brand or an agent.
type memoryTarget struct{ name, field string }

var memoryTargets = []memoryTarget{
	{"claude", `"brand":"claude"`},
	{"codex", `"brand":"codex"`},
	// A Codex agent's turn needs the account's config dir (its skills
	// profile), which this fixture has not; the Codex identity path is the
	// brand's.
	{"claude agent", `"agent_id":"ares"`},
}

// newSession makes the next turn's CLI name another session, for a second
// chat in the same test.
func (c *memoryChat) newSession(id string) {
	c.exec.mu.Lock()
	c.exec.provider = id
	c.exec.mu.Unlock()
}

const memoryResume = `,"cli_session_id":"provider-prefix"`

func memoryBody(target, extra string, n int) string {
	return fmt.Sprintf(`{%s,"conversation_id":"mc","client_message_id":"m%d"%s}`, target, n, extra)
}

// Kabul 1, 2, 3: the first turn's identity text carries the block at its end;
// the next turns send it byte for byte, the disk changed or not; a change
// another session made reaches the next turn's user message once, never the
// identity text, the journal or the client.
func TestBridgeChatPinsTheMemoryBlock(t *testing.T) {
	for _, target := range memoryTargets {
		t.Run(target.name, func(t *testing.T) {
			c := newMemoryChat(t)
			c.writeShared(t, "Karar: veritabanı SQLite kalır.")
			c.post(t, memoryBody(target.field, `,"prompt":"bir"`, 1))
			c.post(t, memoryBody(target.field, `,"prompt":"iki"`+memoryResume, 2))
			c.writeShared(t, "Karar: veritabanı Postgres'e taşınır.")
			third := c.post(t, memoryBody(target.field, `,"prompt":"üç"`+memoryResume, 3))
			c.post(t, memoryBody(target.field, `,"prompt":"dört"`+memoryResume, 4))

			pinned := c.exec.call(t, 0).identity
			if !strings.HasSuffix(pinned, "</kalici_bellek>") || !strings.Contains(pinned, "veritabanı SQLite kalır") ||
				!strings.Contains(pinned, "# Ortak katman") {
				t.Fatalf("first identity has no block at its end:\n%s", pinned)
			}
			if strings.Contains(pinned, "Postgres") {
				t.Fatalf("first identity has the later text:\n%s", pinned)
			}
			for i := 0; i < 4; i++ {
				if got := c.exec.call(t, i).identity; got != pinned {
					t.Fatalf("turn %d identity changed:\n got %q\nwant %q", i, got, pinned)
				}
			}
			for i, want := range []string{"bir", "iki"} {
				if got := c.exec.call(t, i).prompt; got != want {
					t.Fatalf("turn %d prompt = %q, want %q", i, got, want)
				}
			}
			note := c.exec.call(t, 2).prompt
			if !strings.HasPrefix(note, `<bellek_guncellemesi katman="ortak">`) || !strings.Contains(note, "Postgres'e taşınır") ||
				!strings.HasSuffix(note, "</bellek_guncellemesi>\n\nüç") {
				t.Fatalf("third turn did not get the update:\n%s", note)
			}
			if got := c.exec.call(t, 3).prompt; got != "dört" {
				t.Fatalf("the update was sent again: %q", got)
			}
			for i := 0; i < 4; i++ {
				for _, arg := range c.exec.call(t, i).args {
					if strings.Contains(arg, "kalici_bellek") || strings.Contains(arg, "bellek_guncellemesi") {
						t.Fatalf("turn %d args carry memory text: %q", i, arg)
					}
				}
			}
			if strings.Contains(third, "bellek_guncellemesi") || strings.Contains(third, "Postgres") {
				t.Fatalf("the client got the update: %s", third)
			}
			flushJournal(t, c.journal)
			page, err := c.journal.J.Read(context.Background(), "mc", 0, 0, 500, 0)
			if err != nil {
				t.Fatal(err)
			}
			var shown []string
			for _, row := range rowsOfKind(page.Rows, chatjournal.KindUserMessage) {
				shown = append(shown, decodeRow[chatjournal.UserMessageData](t, row).Text)
			}
			if strings.Join(shown, "|") != "bir|iki|üç|dört" {
				t.Fatalf("journal user messages = %q", shown)
			}
		})
	}
}

// Kabul 8: with every layer empty the identity text and the message are what
// they were before the block existed; a store with no record of memory at all
// keeps the record as it was.
func TestBridgeChatWithEmptyMemoryKeepsTheBytes(t *testing.T) {
	profileStore := agents.NewUserProfileStore(filepath.Join(t.TempDir(), "user-profile.json"))
	if err := profileStore.Save(agents.UserProfile{Nickname: "Ada", Instructions: "User-level rule."}); err != nil {
		t.Fatal(err)
	}
	const wantIdentity = "About the user (from Amadeus settings): Address them as: Ada\nUser's instructions for Amadeus:\nUser-level rule."
	for _, brand := range []string{"claude", "codex"} {
		t.Run(brand, func(t *testing.T) {
			f := newHarnessFixture(t, "http://127.0.0.1:1")
			t.Cleanup(func() { _ = f.events.Close() })
			store, err := memory.Open(filepath.Join(t.TempDir(), "memory"))
			if err != nil {
				t.Fatal(err)
			}
			f.deps.Engine.Memory = store
			exec := &prefixRecordingExecutor{}
			sessions, err := NewChatStreamSessions(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			h := NewHandler(prefixRouter(t, exec, router.WithUserProfileStore(profileStore)), testVaultStore(t), "", testMemDeps(t), nil,
				testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), f.deps, WithChatStreamSessions(sessions))
			postPrefixChat(t, h, `{"brand":"`+brand+`","prompt":"ilk mesaj"}`)
			postPrefixChat(t, h, `{"brand":"`+brand+`","prompt":"ikinci mesaj","cli_session_id":"provider-prefix"}`)
			for i, want := range []string{"ilk mesaj", "ikinci mesaj"} {
				got := exec.call(t, i)
				if got.prompt != want || got.identity != wantIdentity {
					t.Fatalf("turn %d: prompt %q identity %q", i, got.prompt, got.identity)
				}
			}
		})
	}
}

// Kabul 4: an isolated agent's block and updates have no shared text; the
// project layer is in a project chat's block only; a brand chat has no agent
// layer.
func TestBridgeChatMemoryViewFollowsTheChat(t *testing.T) {
	t.Run("isolated agent", func(t *testing.T) {
		c := newMemoryChat(t)
		c.writeShared(t, "ORTAK-METIN")
		c.writeAgent(t, "lone", "LONE-AJAN")
		c.post(t, memoryBody(`"agent_id":"lone"`, `,"prompt":"bir"`, 1))
		c.writeShared(t, "ORTAK-YENI")
		c.post(t, memoryBody(`"agent_id":"lone"`, `,"prompt":"iki"`+memoryResume, 2))
		c.writeAgent(t, "lone", "LONE-YENI")
		c.post(t, memoryBody(`"agent_id":"lone"`, `,"prompt":"üç"`+memoryResume, 3))
		first := c.exec.call(t, 0).identity
		if !strings.Contains(first, "LONE-AJAN") || strings.Contains(first, "ORTAK") || strings.Contains(first, "Ortak katman") {
			t.Fatalf("isolated identity:\n%s", first)
		}
		if got := c.exec.call(t, 1).prompt; got != "iki" {
			t.Fatalf("a shared change reached an isolated agent: %q", got)
		}
		third := c.exec.call(t, 2)
		if !strings.Contains(third.prompt, `katman="ajan"`) || !strings.Contains(third.prompt, "LONE-YENI") || strings.Contains(third.prompt, "ORTAK") {
			t.Fatalf("isolated update: %q", third.prompt)
		}
		if third.identity != first {
			t.Fatalf("identity moved")
		}
	})
	t.Run("project layer", func(t *testing.T) {
		c := newMemoryChat(t)
		c.writeProject(t, 64, "PROJE-64-NOTU")
		c.post(t, `{"brand":"claude","prompt":"projesiz"}`)
		c.newSession("provider-two")
		c.post(t, `{"brand":"claude","prompt":"projeli","chat_project_id":64}`)
		if got := c.exec.call(t, 0).identity; strings.Contains(got, "PROJE-64") || strings.Contains(got, "kalici_bellek") {
			t.Fatalf("chat without a project got the project layer:\n%s", got)
		}
		if got := c.exec.call(t, 1).identity; !strings.Contains(got, "PROJE-64-NOTU") || !strings.Contains(got, "# Proje katmanı") {
			t.Fatalf("project chat has no project layer:\n%s", got)
		}
	})
	t.Run("brand chat", func(t *testing.T) {
		c := newMemoryChat(t)
		c.writeShared(t, "ORTAK-METIN")
		c.writeAgent(t, "ares", "ARES-AJAN")
		c.post(t, `{"brand":"claude","prompt":"marka"}`)
		c.newSession("provider-two")
		c.post(t, `{"agent_id":"ares","prompt":"ajan"}`)
		brand := c.exec.call(t, 0).identity
		if !strings.Contains(brand, "ORTAK-METIN") || strings.Contains(brand, "ARES-AJAN") || strings.Contains(brand, "Ajan katmanı") {
			t.Fatalf("brand chat identity:\n%s", brand)
		}
		if got := c.exec.call(t, 1).identity; !strings.Contains(got, "ARES-AJAN") || !strings.Contains(got, "# Ajan katmanı") {
			t.Fatalf("agent chat identity:\n%s", got)
		}
	})
}

// Kabul 5: a view change pins the block again; the old layer's text is sent
// nowhere and no update is added.
func TestBridgeChatViewChangePinsAgain(t *testing.T) {
	t.Run("project removed", func(t *testing.T) {
		c := newMemoryChat(t)
		c.writeShared(t, "ORTAK-METIN")
		c.writeProject(t, 64, "PROJE-64-NOTU")
		c.post(t, memoryBody(`"brand":"claude"`, `,"prompt":"bir","chat_project_id":64`, 1))
		c.writeProject(t, 64, "PROJE-64-YENI")
		c.post(t, memoryBody(`"brand":"claude"`, `,"prompt":"iki"`+memoryResume, 2))
		c.post(t, memoryBody(`"brand":"claude"`, `,"prompt":"üç"`+memoryResume, 3))
		if got := c.exec.call(t, 0).identity; !strings.Contains(got, "PROJE-64-NOTU") {
			t.Fatalf("first identity:\n%s", got)
		}
		second := c.exec.call(t, 1)
		if strings.Contains(second.identity, "PROJE-64") || !strings.Contains(second.identity, "ORTAK-METIN") {
			t.Fatalf("pinned again identity:\n%s", second.identity)
		}
		if second.prompt != "iki" {
			t.Fatalf("view change added an update: %q", second.prompt)
		}
		third := c.exec.call(t, 2)
		if third.identity != second.identity || third.prompt != "üç" {
			t.Fatalf("after the repin: prompt %q identity moved %v", third.prompt, third.identity != second.identity)
		}
	})
	t.Run("agent isolated", func(t *testing.T) {
		c := newMemoryChat(t)
		c.writeShared(t, "ORTAK-METIN")
		c.writeAgent(t, "ares", "ARES-AJAN")
		c.post(t, memoryBody(`"agent_id":"ares"`, `,"prompt":"bir"`, 1))
		ares, _ := c.agents.Resolve("ares")
		ares.Memory.Isolated = true
		if err := c.agents.Update("ares", ares); err != nil {
			t.Fatal(err)
		}
		c.writeShared(t, "ORTAK-YENI")
		c.post(t, memoryBody(`"agent_id":"ares"`, `,"prompt":"iki"`+memoryResume, 2))
		if got := c.exec.call(t, 0).identity; !strings.Contains(got, "ORTAK-METIN") {
			t.Fatalf("first identity:\n%s", got)
		}
		second := c.exec.call(t, 1)
		if strings.Contains(second.identity, "ORTAK") || strings.Contains(second.prompt, "ORTAK") || !strings.Contains(second.identity, "ARES-AJAN") {
			t.Fatalf("isolation did not pin again: prompt %q identity:\n%s", second.prompt, second.identity)
		}
		if second.prompt != "iki" {
			t.Fatalf("view change added an update: %q", second.prompt)
		}
	})
}

// Kabul 6: a new CLI session (a chat with no session id: first turn, fork)
// and a compaction the gateway saw take the block from the disk again.
func TestBridgeChatNewSessionAndCompactionPinAgain(t *testing.T) {
	for _, brand := range []string{"claude", "codex"} {
		t.Run(brand, func(t *testing.T) {
			c := newMemoryChat(t)
			c.exec.compactEvent = true
			target := `"brand":"` + brand + `"`
			c.writeShared(t, "SURUM-A")
			c.post(t, memoryBody(target, `,"prompt":"bir"`, 1))
			c.writeShared(t, "SURUM-B")
			c.post(t, memoryBody(target, `,"action":"compact"`+memoryResume, 2))
			c.post(t, memoryBody(target, `,"prompt":"iki"`+memoryResume, 3))
			c.post(t, memoryBody(target, `,"prompt":"üç"`+memoryResume, 4))
			c.newSession("provider-new")
			c.writeShared(t, "SURUM-C")
			c.post(t, `{`+target+`,"prompt":"yeni"}`)

			first := c.exec.call(t, 0).identity
			compaction := c.exec.call(t, 1)
			if compaction.identity != first || compaction.prompt != "<compact>" {
				t.Fatalf("compaction turn: prompt %q, identity moved %v", compaction.prompt, compaction.identity != first)
			}
			after := c.exec.call(t, 2)
			if !strings.Contains(after.identity, "SURUM-B") || strings.Contains(after.identity, "SURUM-A") || after.prompt != "iki" {
				t.Fatalf("after the compaction: prompt %q identity:\n%s", after.prompt, after.identity)
			}
			if got := c.exec.call(t, 3); got.identity != after.identity || got.prompt != "üç" {
				t.Fatalf("turn after the repin: prompt %q", got.prompt)
			}
			fresh := c.exec.call(t, 4)
			if !strings.Contains(fresh.identity, "SURUM-C") || fresh.prompt != "yeni" {
				t.Fatalf("new session: prompt %q identity:\n%s", fresh.prompt, fresh.identity)
			}
		})
	}
}

// Kabul 7: the chat's own Memory write, made through its bridge during a
// turn, is known to the chat: no update comes back on the next turn. A change
// another session made in between still does.
func TestBridgeChatOwnMemoryWriteIsNotReported(t *testing.T) {
	for _, target := range []memoryTarget{{"claude", `"brand":"claude"`}, {"codex", `"brand":"codex"`}} {
		t.Run(target.name, func(t *testing.T) {
			c := newMemoryChat(t)
			c.writeShared(t, "ILK")
			auto := `,"approval_mode":"full_auto"`
			c.post(t, memoryBody(target.field, `,"prompt":"bir"`+auto, 1))
			c.exec.mu.Lock()
			c.exec.write = `{"action":"write","scope":"shared","file":"MEMORY","content":"KENDI-YAZIMI"}`
			c.exec.mu.Unlock()
			c.post(t, memoryBody(target.field, `,"prompt":"iki"`+auto+memoryResume, 2))
			if got, _ := c.store.Read(memory.FileMemory); got != "KENDI-YAZIMI" {
				t.Fatalf("the bridge write did not land (%q): %s", got, c.exec.writeText)
			}
			c.post(t, memoryBody(target.field, `,"prompt":"üç"`+auto+memoryResume, 3))
			if got := c.exec.call(t, 2).prompt; got != "üç" {
				t.Fatalf("own write came back as an update: %q", got)
			}
			c.writeShared(t, "YABANCI")
			c.post(t, memoryBody(target.field, `,"prompt":"dört"`+auto+memoryResume, 4))
			if got := c.exec.call(t, 3).prompt; !strings.Contains(got, "YABANCI") {
				t.Fatalf("a foreign write after the own one was not reported: %q", got)
			}
			pinned := c.exec.call(t, 0).identity
			for i := 1; i < 4; i++ {
				if c.exec.call(t, i).identity != pinned {
					t.Fatalf("turn %d identity moved", i)
				}
			}
		})
	}
}

// The own write over a change another session made inside the same turn,
// before the write: the layer is still reported on the next turn
// (memory.ApplyOwnWrite), with the chat's own text in it too.
func TestBridgeChatOwnWriteOverAForeignChangeIsReported(t *testing.T) {
	c := newMemoryChat(t)
	c.writeShared(t, "ILK")
	auto := `,"approval_mode":"full_auto"`
	c.post(t, memoryBody(`"brand":"claude"`, `,"prompt":"bir"`+auto, 1))
	c.exec.mu.Lock()
	c.exec.beforeWrite = func() { c.writeShared(t, "YABANCI") }
	c.exec.write = `{"action":"add","scope":"shared","file":"MEMORY","content":"KENDI"}`
	c.exec.mu.Unlock()
	c.post(t, memoryBody(`"brand":"claude"`, `,"prompt":"iki"`+auto+memoryResume, 2))
	if got := c.exec.call(t, 1).prompt; got != "iki" {
		t.Fatalf("turn 2 prompt = %q", got)
	}
	c.post(t, memoryBody(`"brand":"claude"`, `,"prompt":"üç"`+auto+memoryResume, 3))
	if got := c.exec.call(t, 2).prompt; !strings.Contains(got, "YABANCI") || !strings.Contains(got, "KENDI") {
		t.Fatalf("foreign change under the own write not reported: %q", got)
	}
}

// Kabul 9: a record written before the block existed (no memory field) is
// pinned on its first turn, once; the field is on disk afterwards.
func TestBridgeChatLegacyRecordIsPinnedOnce(t *testing.T) {
	c := newMemoryChat(t)
	c.writeShared(t, "ORTAK-METIN")
	store := c.deps.Engine.Memory
	// A gateway without memory wrote the record: nothing pinned.
	c.deps.Engine.Memory = nil
	c.post(t, memoryBody(`"brand":"claude"`, `,"prompt":"bir"`, 1))
	if got := c.exec.call(t, 0).identity; strings.Contains(got, "kalici_bellek") {
		t.Fatalf("no store, still a block:\n%s", got)
	}
	record := filepath.Join(c.stateDir, "chat-stream", chatAlias("provider-prefix", "claude")+".json")
	if raw, err := os.ReadFile(record); err != nil || strings.Contains(string(raw), `"memory"`) {
		t.Fatalf("legacy record = %s (%v)", raw, err)
	}
	c.deps.Engine.Memory = store
	c.post(t, memoryBody(`"brand":"claude"`, `,"prompt":"iki"`+memoryResume, 2))
	c.post(t, memoryBody(`"brand":"claude"`, `,"prompt":"üç"`+memoryResume, 3))
	second, third := c.exec.call(t, 1), c.exec.call(t, 2)
	if !strings.Contains(second.identity, "ORTAK-METIN") || second.prompt != "iki" {
		t.Fatalf("legacy record not pinned: prompt %q identity:\n%s", second.prompt, second.identity)
	}
	if third.identity != second.identity || third.prompt != "üç" {
		t.Fatalf("pinned more than once")
	}
	raw, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	var meta map[string]json.RawMessage
	if err := json.Unmarshal(raw, &meta); err != nil {
		t.Fatal(err)
	}
	if _, ok := meta["memory"]; !ok {
		t.Fatalf("pin not on disk: %s", raw)
	}
}

// Kabul 9, the other half: what a gateway built before the field does with a
// record that has it. Its chatMetadata decodes with encoding/json, which
// ignores a field the struct does not name, and save writes the struct back:
// the pin is dropped, nothing fails, and this version pins again on the next
// turn (as for any legacy record).
func TestChatMetadataUnknownFieldIsDroppedByAnOlderDecoder(t *testing.T) {
	newer := chatMetadata{ID: "chat-x", Brand: "claude", Memory: &memory.CLIPin{View: "shared", Block: "<kalici_bellek>x</kalici_bellek>"}}
	raw, err := json.Marshal(newer)
	if err != nil {
		t.Fatal(err)
	}
	// The fields an older gateway's record had (a subset is enough to show
	// the decoder's rule).
	var older struct {
		ID    string `json:"id"`
		Brand string `json:"brand"`
	}
	if err := json.Unmarshal(raw, &older); err != nil {
		t.Fatalf("an older decoder fails on the new field: %v", err)
	}
	rewritten, err := json.Marshal(older)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rewritten), "kalici_bellek") {
		t.Fatalf("an older save kept the field: %s", rewritten)
	}
}

// A native main chat's turn shares applyTurnContext with the bridge's, but
// its loop pins the block on its own conversation (H4.1a): the bridge pin
// must neither be made on its record nor add a second update to its message.
func TestNativeChatTurnTakesNoBridgePin(t *testing.T) {
	c := newMemoryChat(t)
	c.writeShared(t, "ORTAK-METIN")
	sessions, err := NewChatStreamSessions(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rec, err := sessions.acquire(chatStreamRequest{Brand: "claude"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	turn := &chatTurn{deps: chatStreamDeps{harness: c.deps, sessions: sessions}, brand: "claude", session: rec,
		native: &nativeChatTurn{}, body: chatStreamRequest{Prompt: "selam", DisplayPrompt: "selam"}}
	turn.applyTurnContext()
	if turn.memoryBlock != "" || turn.body.Prompt != "selam" || sessions.memoryPin(rec).Pinned() {
		t.Fatalf("native turn got a bridge pin: block %q prompt %q", turn.memoryBlock, turn.body.Prompt)
	}
}

// Plan mode (Claude): the block is read-only information, so it is pinned in
// plan mode too, as on the native loop.
func TestBridgeChatPlanModeKeepsTheBlock(t *testing.T) {
	c := newMemoryChat(t)
	c.writeShared(t, "ORTAK-METIN")
	c.post(t, memoryBody(`"brand":"claude"`, `,"prompt":"plan","plan_mode":true`, 1))
	if got := c.exec.call(t, 0).identity; !strings.Contains(got, "ORTAK-METIN") {
		t.Fatalf("plan mode identity has no block:\n%s", got)
	}
}

// fix1 F1: the agent's memory policy is read once, at the turn's start. The
// agent is isolated after the pin was made and before the bridge is built:
// the pin, the Memory tool and the gate keep the view of the turn's start;
// the next turn sees the change as a view change and pins again.
func TestBridgeChatMemoryPolicyIsReadOncePerTurn(t *testing.T) {
	c := newMemoryChat(t)
	c.writeShared(t, "ORTAK-METIN")
	c.writeAgent(t, "ares", "ARES-AJAN")
	c.exec.listScopes = true
	c.prepareHook(t, func() error {
		ares, _ := c.agents.Resolve("ares")
		if ares.Memory.Isolated {
			return nil
		}
		ares.Memory.Isolated = true
		return c.agents.Update("ares", ares)
	})
	c.post(t, memoryBody(`"agent_id":"ares"`, `,"prompt":"bir"`, 1))
	c.post(t, memoryBody(`"agent_id":"ares"`, `,"prompt":"iki"`+memoryResume, 2))

	first, second := c.exec.call(t, 0), c.exec.call(t, 1)
	if !strings.Contains(first.identity, "ORTAK-METIN") {
		t.Fatalf("first pin lost the shared layer:\n%s", first.identity)
	}
	c.exec.mu.Lock()
	scopes := c.exec.scopes
	c.exec.mu.Unlock()
	if len(scopes) != 2 || strings.Join(scopes[0], ",") != "shared,agent" {
		t.Fatalf("first turn's Memory tool scopes = %v, want the pinned view's [shared agent]", scopes)
	}
	if strings.Contains(second.identity, "ORTAK") || !strings.Contains(second.identity, "ARES-AJAN") || second.prompt != "iki" {
		t.Fatalf("next turn did not pin the isolated view: prompt %q identity:\n%s", second.prompt, second.identity)
	}
	if strings.Join(scopes[1], ",") != "agent" {
		t.Fatalf("next turn's Memory tool scopes = %v, want [agent]", scopes[1])
	}
}

// fix1 F2: a turn that ends before its prompt reached the CLI advances
// nothing: the update it carried is sent again on the next turn, the record's
// known digests and full-text count unchanged. A turn that reached the CLI
// sends it once.
func TestBridgeChatUpdateIsKeptUntilTheCLIHasIt(t *testing.T) {
	for name, fail := range map[string]func(t *testing.T, c *memoryChat) (undo func()){
		"no account": func(t *testing.T, c *memoryChat) func() {
			account, _ := c.pool.Resolve("claude-1")
			account.Active = false
			if err := c.pool.Update("claude-1", account); err != nil {
				t.Fatal(err)
			}
			return func() {
				account.Active = true
				if err := c.pool.Update("claude-1", account); err != nil {
					t.Fatal(err)
				}
			}
		},
		"bridge not prepared": func(t *testing.T, c *memoryChat) func() {
			fail := true
			c.prepareHook(t, func() error {
				if fail {
					return fmt.Errorf("bridge hazırlanamadı")
				}
				return nil
			})
			return func() { fail = false }
		},
		"CLI not started": func(t *testing.T, c *memoryChat) func() {
			c.exec.mu.Lock()
			c.exec.failStart = fmt.Errorf("cliexec: start claude: no such file")
			c.exec.mu.Unlock()
			return func() {}
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := newMemoryChat(t)
			c.writeShared(t, "SURUM-A")
			c.post(t, memoryBody(`"brand":"claude"`, `,"prompt":"bir"`, 1))
			c.writeShared(t, "SURUM-B")
			before := c.pin(t, "provider-prefix")
			undo := fail(t, c)
			c.postFailed(t, memoryBody(`"brand":"claude"`, `,"prompt":"iki"`+memoryResume, 2))
			undo()
			if after := c.pin(t, "provider-prefix"); !memory.EqualCLIPin(after, before) {
				t.Fatalf("a turn that never reached the CLI advanced the pin:\n got %+v\nwant %+v", after, before)
			}
			if n := c.exec.callCount(); n != 1 {
				t.Fatalf("the failed turn reached the CLI (%d calls)", n)
			}
			c.post(t, memoryBody(`"brand":"claude"`, `,"prompt":"üç"`+memoryResume, 3))
			third := c.exec.call(t, 1)
			if !strings.Contains(third.prompt, "SURUM-B") || !strings.HasSuffix(third.prompt, "\n\nüç") {
				t.Fatalf("the update was lost: %q", third.prompt)
			}
			if got := c.pin(t, "provider-prefix"); got.Full != before.Full+1 {
				t.Fatalf("full-text count = %d, want %d", got.Full, before.Full+1)
			}
			c.post(t, memoryBody(`"brand":"claude"`, `,"prompt":"dört"`+memoryResume, 4))
			if got := c.exec.call(t, 2).prompt; got != "dört" {
				t.Fatalf("the update was sent again after it reached the CLI: %q", got)
			}
			if c.exec.call(t, 1).identity != c.exec.call(t, 0).identity || c.exec.call(t, 2).identity != c.exec.call(t, 0).identity {
				t.Fatalf("identity moved")
			}
		})
	}
}

// fix1 F3: the memory cannot be read when the block is pinned. The chat is
// pinned with an empty block, which holds: once the disk reads again, the
// identity text keeps its bytes and the layers come as an update, once.
func TestBridgeChatUnreadableMemoryPinsAnEmptyBlock(t *testing.T) {
	c := newMemoryChat(t)
	c.writeShared(t, "ORTAK-METIN")
	link := filepath.Join(c.store.Dir(), "agents")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatal(err)
	}
	c.post(t, memoryBody(`"agent_id":"ares"`, `,"prompt":"bir"`, 1))
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	c.post(t, memoryBody(`"agent_id":"ares"`, `,"prompt":"iki"`+memoryResume, 2))
	c.post(t, memoryBody(`"agent_id":"ares"`, `,"prompt":"üç"`+memoryResume, 3))
	first, second, third := c.exec.call(t, 0), c.exec.call(t, 1), c.exec.call(t, 2)
	if strings.Contains(first.identity, "kalici_bellek") || first.prompt != "bir" {
		t.Fatalf("unreadable first turn: prompt %q identity:\n%s", first.prompt, first.identity)
	}
	if second.identity != first.identity || third.identity != first.identity {
		t.Fatalf("identity moved once the disk read again:\n%s", second.identity)
	}
	if !strings.Contains(second.prompt, `katman="ortak"`) || !strings.Contains(second.prompt, "ORTAK-METIN") || !strings.HasSuffix(second.prompt, "\n\niki") {
		t.Fatalf("the layers did not come as an update: %q", second.prompt)
	}
	if third.prompt != "üç" {
		t.Fatalf("update sent twice: %q", third.prompt)
	}
}

// fix1 F3: the view changed and the new one cannot be read. The old view's
// block is not kept: the chat is pinned empty, and the old view's layer is
// sent nowhere, then or after the disk reads again.
func TestBridgeChatUnreadableNewViewDropsTheOldBlock(t *testing.T) {
	c := newMemoryChat(t)
	c.writeShared(t, "ORTAK-METIN")
	c.writeProject(t, 64, "PROJE-64-NOTU")
	c.post(t, memoryBody(`"agent_id":"ares"`, `,"prompt":"bir","chat_project_id":64`, 1))
	link := filepath.Join(c.store.Dir(), "agents")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatal(err)
	}
	c.post(t, memoryBody(`"agent_id":"ares"`, `,"prompt":"iki"`+memoryResume, 2))
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	c.post(t, memoryBody(`"agent_id":"ares"`, `,"prompt":"üç"`+memoryResume, 3))
	if got := c.exec.call(t, 0).identity; !strings.Contains(got, "PROJE-64-NOTU") {
		t.Fatalf("first identity:\n%s", got)
	}
	second, third := c.exec.call(t, 1), c.exec.call(t, 2)
	for i, call := range []prefixCall{second, third} {
		if strings.Contains(call.identity, "kalici_bellek") || strings.Contains(call.identity, "PROJE-64") ||
			strings.Contains(call.prompt, "PROJE-64") {
			t.Fatalf("turn %d sent the old view's text: prompt %q identity:\n%s", i+2, call.prompt, call.identity)
		}
	}
	if second.prompt != "iki" || third.identity != second.identity || !strings.Contains(third.prompt, "ORTAK-METIN") {
		t.Fatalf("after the empty pin: prompts %q / %q", second.prompt, third.prompt)
	}
}

// fix1 F4: a branch request whose fork the CLI opens. The branch's CLI call
// gets the block as the disk holds it now; the pin is on the branch's own
// record; the parent's pin and identity text do not move, and the parent is
// told of the change on its own next turn.
func TestBridgeChatForkPinsItsOwnBlock(t *testing.T) {
	c := newMemoryChat(t)
	c.writeShared(t, "SURUM-A")
	// A branch names its parent by the CLI's own session id, a uuid
	// (chatStreamFork.usable).
	c.newSession(forkParentID)
	c.post(t, memoryBody(`"brand":"claude"`, `,"prompt":"bir"`, 1))
	parentPin := c.pin(t, forkParentID)
	c.writeShared(t, "SURUM-B")
	c.newSession(forkBranchID)
	c.post(t, `{"brand":"claude","conversation_id":"dal","client_message_id":"d1","prompt":"önceki bağlam\n\ndal","display_prompt":"dal",`+
		`"fork":{"cli_session_id":"`+forkParentID+`","anchor":"`+forkAnchor+`","prompt":"dal"}}`)
	fork := c.exec.call(t, 1)
	if fork.cliSession != "fork:"+forkParentID {
		t.Fatalf("the branch was not opened as a fork: session %q prompt %q", fork.cliSession, fork.prompt)
	}
	if !strings.Contains(fork.identity, "SURUM-B") || strings.Contains(fork.identity, "SURUM-A") || fork.prompt != "dal" {
		t.Fatalf("fork call: prompt %q identity:\n%s", fork.prompt, fork.identity)
	}
	forkPin := c.pin(t, forkBranchID)
	if !forkPin.Pinned() || !strings.Contains(forkPin.Block, "SURUM-B") {
		t.Fatalf("the branch's record has no pin of its own: %+v", forkPin)
	}
	if got := c.pin(t, forkParentID); !memory.EqualCLIPin(got, parentPin) {
		t.Fatalf("the parent's pin moved:\n got %+v\nwant %+v", got, parentPin)
	}
	c.newSession(forkParentID)
	c.post(t, memoryBody(`"brand":"claude"`, `,"prompt":"iki","cli_session_id":"`+forkParentID+`"`, 2))
	parent := c.exec.call(t, 2)
	if parent.identity != c.exec.call(t, 0).identity || !strings.Contains(parent.prompt, "SURUM-B") {
		t.Fatalf("parent's next turn: prompt %q, identity moved %v", parent.prompt, parent.identity != c.exec.call(t, 0).identity)
	}
}

// fix1 F6: the pin is on the chat's record on the disk: a gateway started
// again reads it back, the identity text keeps its bytes, and a change made
// while it was down comes as an update.
func TestBridgeChatMemoryPinSurvivesRestart(t *testing.T) {
	c := newMemoryChat(t)
	c.writeShared(t, "SURUM-A")
	c.post(t, memoryBody(`"brand":"claude"`, `,"prompt":"bir"`, 1))
	c.writeShared(t, "SURUM-B")
	c.restart(t)
	c.post(t, memoryBody(`"brand":"claude"`, `,"prompt":"iki"`+memoryResume, 2))
	c.post(t, memoryBody(`"brand":"claude"`, `,"prompt":"üç"`+memoryResume, 3))
	first, second, third := c.exec.call(t, 0), c.exec.call(t, 1), c.exec.call(t, 2)
	if second.identity != first.identity || third.identity != first.identity {
		t.Fatalf("identity moved across the restart:\n%s\n---\n%s", first.identity, second.identity)
	}
	if !strings.Contains(second.prompt, "SURUM-B") || third.prompt != "üç" {
		t.Fatalf("after the restart: prompts %q / %q", second.prompt, third.prompt)
	}
}

// fix2 F1: a repin's block reached the CLI and the turn ended before the
// delivery signal (the process died and the gateway came up again, or the CLI
// reported nothing but an error). The record holds that block anyway (it was
// saved before the prompt went out): the CLI session's next turn sends the
// same bytes, and the disk's change since comes as an update.
func TestBridgeChatRepinHoldsWhenTheTurnDiesAfterThePrompt(t *testing.T) {
	for _, tc := range []struct {
		name                string
		errorEvent, restart bool
	}{
		{"process died, gateway restarted", false, true},
		{"only an error event", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newMemoryChat(t)
			c.writeShared(t, "SURUM-A")
			c.writeProject(t, 64, "PROJE-64")
			c.post(t, memoryBody(`"brand":"claude"`, `,"prompt":"bir","chat_project_id":64`, 1))
			c.exec.mu.Lock()
			c.exec.dieAfterPrompt = fmt.Errorf("claude: signal: killed")
			c.exec.errorEvent = tc.errorEvent
			c.exec.mu.Unlock()
			// The project leaves the chat: a view change, the block pinned again.
			c.postFailed(t, memoryBody(`"brand":"claude"`, `,"prompt":"iki"`+memoryResume, 2))
			repinned := c.exec.call(t, 1)
			if !strings.Contains(repinned.identity, "SURUM-A") || strings.Contains(repinned.identity, "PROJE-64") {
				t.Fatalf("the view change did not pin again:\n%s", repinned.identity)
			}
			if repinned.prompt != "iki" {
				t.Fatalf("a repin turn carried an update: %q", repinned.prompt)
			}
			if tc.restart {
				c.restart(t)
			}
			c.writeShared(t, "SURUM-B")
			c.post(t, memoryBody(`"brand":"claude"`, `,"prompt":"üç"`+memoryResume, 3))
			c.post(t, memoryBody(`"brand":"claude"`, `,"prompt":"dört"`+memoryResume, 4))
			third, fourth := c.exec.call(t, 2), c.exec.call(t, 3)
			if third.identity != repinned.identity || fourth.identity != repinned.identity {
				t.Fatalf("the CLI session's identity text moved after the repin it took:\n got %q\nwant %q", third.identity, repinned.identity)
			}
			if !strings.Contains(third.prompt, "SURUM-B") || !strings.HasSuffix(third.prompt, "\n\nüç") {
				t.Fatalf("the change did not come as an update: %q", third.prompt)
			}
			if fourth.prompt != "dört" {
				t.Fatalf("the update was sent again: %q", fourth.prompt)
			}
			if pin := c.pin(t, "provider-prefix"); pin.Block == "" || !strings.HasSuffix(repinned.identity, pin.Block) {
				t.Fatalf("the record's block is not the one the CLI got: %+v", pin)
			}
		})
	}
}

// fix2 F1: the repin cannot be saved. The turn sends no block the record does
// not hold (the record keeps its old pin, of another view: no block at all);
// the next turn pins again, saves, and sends what it saved.
func TestBridgeChatUnsavedRepinSendsNoBlock(t *testing.T) {
	c := newMemoryChat(t)
	c.writeShared(t, "SURUM-A")
	c.writeProject(t, 64, "PROJE-64")
	c.post(t, memoryBody(`"brand":"claude"`, `,"prompt":"bir","chat_project_id":64`, 1))
	before := c.pin(t, "provider-prefix")
	c.sessions.mu.Lock()
	c.sessions.failSave = func(meta chatMetadata) error {
		if meta.Memory != nil && meta.Memory.View != before.View {
			return fmt.Errorf("disk dolu")
		}
		return nil
	}
	c.sessions.mu.Unlock()
	c.post(t, memoryBody(`"brand":"claude"`, `,"prompt":"iki"`+memoryResume, 2))
	c.sessions.mu.Lock()
	c.sessions.failSave = nil
	c.sessions.mu.Unlock()
	second := c.exec.call(t, 1)
	held := c.pin(t, "provider-prefix")
	if strings.Contains(second.identity, "kalici_bellek") && (held.View == before.View || !strings.HasSuffix(second.identity, held.Block)) {
		t.Fatalf("turn 2 sent a block its record does not hold:\nrecord %+v\nidentity:\n%s", held, second.identity)
	}
	if !memory.EqualCLIPin(held, before) || strings.Contains(second.identity, "kalici_bellek") {
		t.Fatalf("an unsaved repin: record %+v, want the old pin and a turn without a block:\n%s", held, second.identity)
	}
	if strings.Contains(second.identity, "PROJE-64") || strings.Contains(second.prompt, "PROJE-64") || second.prompt != "iki" {
		t.Fatalf("turn 2 sent the old view: prompt %q identity:\n%s", second.prompt, second.identity)
	}
	c.post(t, memoryBody(`"brand":"claude"`, `,"prompt":"üç"`+memoryResume, 3))
	c.post(t, memoryBody(`"brand":"claude"`, `,"prompt":"dört"`+memoryResume, 4))
	third, fourth := c.exec.call(t, 2), c.exec.call(t, 3)
	pin := c.pin(t, "provider-prefix")
	if pin.View == before.View || pin.Block == "" || !strings.HasSuffix(third.identity, pin.Block) || !strings.Contains(third.identity, "SURUM-A") {
		t.Fatalf("turn 3 did not pin and save: record %+v identity:\n%s", pin, third.identity)
	}
	if fourth.identity != third.identity || third.prompt != "üç" || fourth.prompt != "dört" {
		t.Fatalf("after the saved repin: prompts %q / %q", third.prompt, fourth.prompt)
	}
}

// fix2 F2: an old turn's Memory write lands after the turn closed (its
// bridge's handler was still running), once a newer turn pinned another
// view. The old turn's pending pin is not applied: the record keeps the
// newer pin, and its turns keep their identity text.
func TestBridgeChatLateOwnWriteKeepsTheNewerPin(t *testing.T) {
	for _, tc := range []struct{ name, oldTurn string }{
		// The old turn moves the chat to another view (A -> B).
		{"old turn repinning", `,"prompt":"iki"`},
		// The old turn keeps the view and carries an update.
		{"old turn carrying an update", `,"prompt":"iki","chat_project_id":64`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newMemoryChat(t)
			c.writeShared(t, "SURUM-A")
			c.writeProject(t, 64, "PROJE-64")
			c.writeProject(t, 65, "PROJE-65")
			c.post(t, memoryBody(`"brand":"claude"`, `,"prompt":"bir","chat_project_id":64`, 1))
			c.writeShared(t, "SURUM-B")
			var late func(memory.Change)
			c.prepareTurnHook(t, func(turn *chatTurn) error {
				if late != nil {
					return nil
				}
				late = turn.chatBridgeEngineRequest(turn.session, turn.bridgeAgentID(), "claude-1", nil, nil, 0).MemoryWritten
				return fmt.Errorf("bridge kapandı")
			})
			c.postFailed(t, memoryBody(`"brand":"claude"`, tc.oldTurn+memoryResume, 2))
			if late == nil {
				t.Fatal("the old turn's bridge request was not taken")
			}
			c.post(t, memoryBody(`"brand":"claude"`, `,"prompt":"üç","chat_project_id":65`+memoryResume, 3))
			newer := c.pin(t, "provider-prefix")
			if !strings.Contains(newer.Block, "PROJE-65") {
				t.Fatalf("turn 3 did not pin its view: %+v", newer)
			}
			// The old turn's write, to a layer of the newer view, whose
			// before the newer pin does not know: nothing for the pin to take.
			change := memory.Change{Scope: memory.Shared(), File: memory.FileMemory, Action: memory.ActionWrite, Before: "eski", After: "yeni"}
			late(change)
			if got := c.pin(t, "provider-prefix"); got.View != newer.View || got.Block != newer.Block {
				t.Fatalf("the late write put the old turn's pin back:\n got %+v\nwant %+v", got, newer)
			}
			// Once more while the newer chat runs a turn (-race).
			done := make(chan struct{})
			go func() {
				defer close(done)
				late(change)
			}()
			c.post(t, memoryBody(`"brand":"claude"`, `,"prompt":"dört","chat_project_id":65`+memoryResume, 4))
			<-done
			c.post(t, memoryBody(`"brand":"claude"`, `,"prompt":"beş","chat_project_id":65`+memoryResume, 5))
			if got := c.pin(t, "provider-prefix"); got.View != newer.View || got.Block != newer.Block {
				t.Fatalf("the late write moved the newer pin:\n got %+v\nwant %+v", got, newer)
			}
			third := c.exec.call(t, 1)
			for i := 2; i <= 3; i++ {
				if call := c.exec.call(t, i); call.identity != third.identity || strings.Contains(call.prompt, "kalici") {
					t.Fatalf("turn %d after the late write: prompt %q, identity moved %v", i+2, call.prompt, call.identity != third.identity)
				}
			}
		})
	}
}

// fix3: an old turn's Memory write lands after its chat's record was evicted
// (makeRoom, capacity) and the chat was opened again from the disk as a new
// record that pinned another view. The old callback holds the evicted record:
// its write is dropped, and neither the record in memory nor the one on the
// disk takes the old pin; a gateway started again sends the newer pin's bytes.
func TestBridgeChatLateWriteOnAnEvictedRecordIsDropped(t *testing.T) {
	c := newMemoryChat(t)
	c.writeShared(t, "SURUM-A")
	c.writeProject(t, 64, "PROJE-64")
	c.writeProject(t, 65, "PROJE-65")
	c.post(t, memoryBody(`"brand":"claude"`, `,"prompt":"bir","chat_project_id":64`, 1))
	c.writeShared(t, "SURUM-B")
	var late func(memory.Change)
	var evicted *chatSession
	c.prepareTurnHook(t, func(turn *chatTurn) error {
		if late != nil {
			return nil
		}
		evicted = turn.session
		late = turn.chatBridgeEngineRequest(turn.session, turn.bridgeAgentID(), "claude-1", nil, nil, 0).MemoryWritten
		// The turn ends before the CLI had the prompt: its update stays
		// pending on the old record.
		return fmt.Errorf("bridge kapandı")
	})
	c.postFailed(t, memoryBody(`"brand":"claude"`, `,"prompt":"iki","chat_project_id":64`+memoryResume, 2))
	if late == nil {
		t.Fatal("the old turn's bridge request was not taken")
	}
	// Capacity: other chats fill the store until the oldest idle record (the
	// chat's) is evicted.
	for i := 0; i < maxChatSessions; i++ {
		filler, err := c.sessions.acquire(chatStreamRequest{Brand: "claude"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		c.sessions.release(filler)
	}
	c.sessions.mu.Lock()
	for _, held := range c.sessions.records {
		if held == evicted {
			c.sessions.mu.Unlock()
			t.Fatal("the chat's record was not evicted")
		}
	}
	c.sessions.mu.Unlock()
	// Opened again: a new record from the disk, pinning another view.
	c.post(t, memoryBody(`"brand":"claude"`, `,"prompt":"üç","chat_project_id":65`+memoryResume, 3))
	newer := c.pin(t, "provider-prefix")
	if !strings.Contains(newer.Block, "PROJE-65") {
		t.Fatalf("turn 3 did not pin its view: %+v", newer)
	}
	third := c.exec.call(t, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		late(memory.Change{Scope: memory.Shared(), File: memory.FileMemory, Action: memory.ActionWrite, Before: "eski", After: "yeni"})
	}()
	_ = c.pin(t, "provider-prefix")
	<-done
	if got := c.pin(t, "provider-prefix"); !memory.EqualCLIPin(got, newer) {
		t.Fatalf("the late write moved the record in memory:\n got %+v\nwant %+v", got, newer)
	}
	data, err := os.ReadFile(filepath.Join(c.sessions.dir, chatAlias("provider-prefix", "claude")+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var onDisk chatMetadata
	if err := json.Unmarshal(data, &onDisk); err != nil {
		t.Fatal(err)
	}
	if onDisk.Memory == nil || !memory.EqualCLIPin(*onDisk.Memory, newer) {
		t.Fatalf("the late write moved the record on the disk:\n got %+v\nwant %+v", onDisk.Memory, newer)
	}
	c.restart(t)
	c.post(t, memoryBody(`"brand":"claude"`, `,"prompt":"dört","chat_project_id":65`+memoryResume, 4))
	if fourth := c.exec.call(t, 2); fourth.identity != third.identity {
		t.Fatalf("identity moved after the late write and a restart:\n got %q\nwant %q", fourth.identity, third.identity)
	}
}

// fix2 F2, the record's rules: a pin is replaced only for the revision it was
// read at, a commit lands only on that revision, a clear moves it on, and an
// own write goes to the pin held now.
func TestChatMemoryRevisionGuardsThePin(t *testing.T) {
	sessions, err := NewChatStreamSessions(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rec, err := sessions.acquire(chatStreamRequest{Brand: "claude"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	a := memory.CLIPin{View: "shared", Block: "A", Known: memory.Digests{"shared/MEMORY": "a1"}}
	rev, err := sessions.pinMemory(rec, 0, a)
	if err != nil || rev != 1 {
		t.Fatalf("first pin: rev %d err %v", rev, err)
	}
	if _, err := sessions.pinMemory(rec, 0, memory.CLIPin{View: "shared,project:1", Block: "B"}); err != errMemoryPinMoved {
		t.Fatalf("a pin read at an old revision replaced the record's: %v", err)
	}
	c := memory.CLIPin{View: "shared,project:2", Block: "C", Known: memory.Digests{"shared/MEMORY": "a1"}}
	if rev, err = sessions.pinMemory(rec, 1, c); err != nil || rev != 2 {
		t.Fatalf("newer pin: rev %d err %v", rev, err)
	}
	sessions.commitMemory(rec, 1, func(memory.CLIPin) memory.CLIPin { return a })
	if got, _ := sessions.memoryState(rec); got.Block != "C" {
		t.Fatalf("an old revision's commit landed: %+v", got)
	}
	sessions.updateMemory(rec, func(p memory.CLIPin) memory.CLIPin {
		return p.OwnWrite(memory.Change{Scope: memory.Shared(), File: memory.FileMemory, Before: "a1", After: "a2"})
	})
	if got, _ := sessions.memoryState(rec); got.Block != "C" || got.Known["shared/MEMORY"] != "a2" {
		t.Fatalf("own write on the held pin: %+v", got)
	}
	sessions.clearMemory(rec)
	if got, rev := sessions.memoryState(rec); got.Pinned() || rev != 3 {
		t.Fatalf("clear: %+v rev %d", got, rev)
	}
	sessions.commitMemory(rec, 2, func(memory.CLIPin) memory.CLIPin { return c })
	if got, _ := sessions.memoryState(rec); got.Pinned() {
		t.Fatalf("a commit landed on a cleared pin: %+v", got)
	}
}
