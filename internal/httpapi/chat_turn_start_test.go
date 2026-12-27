package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/chatjournal"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
	"amadeus/internal/turnregistry"
)

// captureChatStarter hands a test the handler's chat turn starter.
func captureChatStarter(dst **chatTurnStarter) HandlerOption {
	return func(config *handlerConfig) {
		config.chatStarterReady = func(s *chatTurnStarter) { *dst = s }
	}
}

// replayTurn reads a turn from its first event to its end over GET
// /v1/chat/turns/{id}/events, the way a client that connects later does.
func replayTurn(t *testing.T, url, turnID string) []turnregistry.Event {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url+"/v1/chat/turns/"+turnID+"/events?after=0", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(res.Body)
		t.Fatalf("events: %d %s", res.StatusCode, data)
	}
	var out []turnregistry.Event
	scanner := bufio.NewScanner(res.Body)
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	for scanner.Scan() {
		var ev turnregistry.Event
		if err := json.Unmarshal(scanner.Bytes(), &ev); err != nil {
			t.Fatal(err)
		}
		out = append(out, ev)
	}
	return out
}

func listedTurn(t *testing.T, h http.Handler, turnID string) turnregistry.Info {
	t.Helper()
	rec := doRequest(t, h, http.MethodGet, "/v1/chat/turns", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("turns: %d %s", rec.Code, rec.Body.String())
	}
	var turns []turnregistry.Info
	if err := json.Unmarshal(rec.Body.Bytes(), &turns); err != nil {
		t.Fatalf("turns %s: %v", rec.Body.String(), err)
	}
	for _, info := range turns {
		if info.TurnID == turnID {
			return info
		}
	}
	t.Fatalf("turn %s not listed: %s", turnID, rec.Body.String())
	return turnregistry.Info{}
}

// A gateway's own bridge turn (fake CLI): no HTTP request, listed, journaled,
// running on after its first subscription is let go, and replayed from its
// first event by a client that connects later.
func TestChatTurnStarterDetachedBridgeTurn(t *testing.T) {
	release := make(chan struct{})
	exec := &chatBudgetExecutor{run: func(ctx context.Context, emit func(router.StreamEvent)) (router.Result, error) {
		emit(router.StreamEvent{Type: "text", Delta: "Kald"})
		select {
		case <-release:
		case <-ctx.Done():
			return router.Result{}, ctx.Err()
		}
		emit(router.StreamEvent{Type: "tool_use", Tool: "Bash", CallID: "call-1", Input: json.RawMessage(`{"command":"ls"}`)})
		emit(router.StreamEvent{Type: "tool_result", Tool: "Bash", CallID: "call-1", Output: "a.txt"})
		emit(router.StreamEvent{Type: "text", Delta: "ığım yerden"})
		emit(router.StreamEvent{Type: "done", CLISessionID: "cli-1"})
		return router.Result{}, nil
	}}
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	t.Cleanup(func() { _ = f.events.Close() })
	sessions, err := NewChatStreamSessions(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	registry := turnregistry.New()
	t.Cleanup(registry.Shutdown)
	var starter *chatTurnStarter
	h := NewHandler(testRouter(t, exec), testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), f.deps,
		WithChatStreamSessions(sessions), WithAttachmentStore(nil), WithChatJournal(cj), WithTurnRegistry(registry), captureChatStarter(&starter))
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	if starter == nil {
		t.Fatal("no starter")
	}
	var mu sync.Mutex
	var startedInfo []chatTurnStartedInfo
	finished := make(chan chatTurnOutcome, 1)
	starter.deps.turnStarted = func(info chatTurnStartedInfo) { mu.Lock(); startedInfo = append(startedInfo, info); mu.Unlock() }
	starter.deps.turnFinished = func(o chatTurnOutcome) { finished <- o }

	// The setup context ends right after: the turn does not.
	setupCtx, cancelSetup := context.WithCancel(context.Background())
	turnID, failure := starter.startDetached(setupCtx, chatStreamRequest{Brand: "claude", Prompt: "devam et",
		ConversationID: "c1", ClientMessageID: "resume:turn-limit"}, chatTurnCaller{source: chatTurnFromGateway})
	cancelSetup()
	if failure != nil {
		t.Fatalf("start: %v", failure)
	}
	info := listedTurn(t, h, turnID)
	if info.State != "running" || info.ConversationID != "c1" || info.Brand != "claude" || info.SessionID == "" {
		t.Fatalf("listed: %+v", info)
	}
	// Nobody reads a turn the gateway started itself until a client attaches
	// to its events, and nobody once that client has left (PUSH-1).
	if n := *listedByTurnID(t, h, turnID).Watchers; n != 0 {
		t.Fatalf("watchers before any client = %d", n)
	}
	watchCtx, leave := context.WithCancel(context.Background())
	watchReq, _ := http.NewRequestWithContext(watchCtx, http.MethodGet, server.URL+"/v1/chat/turns/"+turnID+"/events?after=0", nil)
	watchRes, err := http.DefaultClient.Do(watchReq)
	if err != nil {
		t.Fatal(err)
	}
	if !bufio.NewScanner(watchRes.Body).Scan() {
		t.Fatal("no event replayed")
	}
	if n := *listedByTurnID(t, h, turnID).Watchers; n != 1 {
		t.Fatalf("watchers with a client = %d", n)
	}
	leave()
	watchRes.Body.Close()
	waitListed(t, h, turnID, "client left", func(l listedApprovalTurn) bool { return *l.Watchers == 0 })
	close(release)
	events := replayTurn(t, server.URL, turnID)
	if got := turnEventTypes(events); got != "text,tool_use,tool_result,text,done" {
		t.Fatalf("replayed %s", got)
	}
	if events[0].Seq != 1 || events[0].Delta != "Kald" {
		t.Fatalf("replay did not start at the first event: %+v", events[0])
	}
	outcome := <-finished
	if outcome.TurnID != turnID || outcome.ChatID != info.SessionID || outcome.Source != chatTurnFromGateway ||
		!outcome.ToolUsed || !outcome.TextProduced || !outcome.ProducedWork() || outcome.UsageLimited() || outcome.Err != nil {
		t.Fatalf("outcome: %+v", outcome)
	}
	mu.Lock()
	if len(startedInfo) != 1 || startedInfo[0].TurnID != turnID || startedInfo[0].ChatID != info.SessionID || startedInfo[0].Source != chatTurnFromGateway {
		t.Fatalf("started: %+v", startedInfo)
	}
	mu.Unlock()
	if got := listedTurn(t, h, turnID); got.State != "completed" || got.CLISessionID != "cli-1" {
		t.Fatalf("after the end: %+v", got)
	}

	flushJournal(t, cj)
	code, resp := getItems(t, h, "")
	if code != http.StatusOK {
		t.Fatalf("items: %d", code)
	}
	if got := strings.Join(kinds(resp.Rows), ","); got != "epoch,user_message,item,item,item,terminal" {
		t.Fatalf("journal rows %s", got)
	}
	if um := resp.Rows[1]; um.ClientMessageID != "resume:turn-limit" || um.TurnID != turnID {
		t.Fatalf("user_message: %+v", um)
	}
}

// A gateway's own native turn (fake provider).
func TestChatTurnStarterDetachedNativeTurn(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	var starter *chatTurnStarter
	f := newNativeChatFixture(t, WithChatJournal(cj), captureChatStarter(&starter))
	f.llm.queue(sseText("Devam ediyorum."))
	finished := make(chan chatTurnOutcome, 1)
	starter.deps.turnFinished = func(o chatTurnOutcome) { finished <- o }

	turnID, failure := starter.startDetached(context.Background(), chatStreamRequest{AgentID: "kirke", Prompt: "selam",
		WorkDir: f.workDir, ConversationID: "c1", ClientMessageID: "resume:turn-n"}, chatTurnCaller{source: chatTurnFromGateway})
	if failure != nil {
		t.Fatalf("start: %v", failure)
	}
	info := listedTurn(t, f.handler, turnID)
	if info.ConversationID != "c1" || info.SessionID == "" {
		t.Fatalf("listed: %+v", info)
	}
	events := replayTurn(t, f.server.URL, turnID)
	if len(events) == 0 || events[0].Seq != 1 || events[len(events)-1].Type != "done" {
		t.Fatalf("replayed %s", turnEventTypes(events))
	}
	text := ""
	for _, ev := range events {
		if ev.Type == "text" {
			text += ev.Delta
		}
	}
	if text != "Devam ediyorum." {
		t.Fatalf("text %q in %s", text, turnEventTypes(events))
	}
	if o := <-finished; o.TurnID != turnID || !o.TextProduced || o.ToolUsed || o.UsageLimited() {
		t.Fatalf("outcome: %+v", o)
	}
	flushJournal(t, cj)
	code, resp := getItems(t, f.handler, "")
	if code != http.StatusOK || len(resp.Rows) < 3 || resp.Rows[1].Kind != chatjournal.KindUserMessage ||
		resp.Rows[1].ClientMessageID != "resume:turn-n" || resp.Rows[len(resp.Rows)-1].Kind != chatjournal.KindTerminal {
		t.Fatalf("journal: %d %s", code, strings.Join(kinds(resp.Rows), ","))
	}
}

// startDetached lets go of the first subscription without receiving anything:
// a generated image stays until someone takes it, and is released when the
// turn is retired with nobody having taken it.
func TestChatTurnStarterDetachedKeepsUndeliveredImagesRule(t *testing.T) {
	for _, delivered := range []bool{false, true} {
		t.Run(map[bool]string{false: "nobody", true: "client"}[delivered], func(t *testing.T) {
			store, err := NewAttachmentStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			image := filepath.Join(t.TempDir(), "image.png")
			writeAttachmentTestPNG(t, image)
			pool := accounts.New()
			if err := pool.Add(accounts.Account{ID: "fake", Brand: "gemini", Command: "fake", Active: true}); err != nil {
				t.Fatal(err)
			}
			r := router.New(pool, &chatBudgetExecutor{run: func(_ context.Context, emit func(router.StreamEvent)) (router.Result, error) {
				emit(router.StreamEvent{Type: "image_generation", Status: "completed", ImagePath: image})
				return router.Result{}, nil
			}}, receipt.NewWriter(t.TempDir()))
			registry := turnregistry.New()
			t.Cleanup(registry.Shutdown)
			var starter *chatTurnStarter
			h := NewHandler(r, nil, "", nil, nil, nil, nil, pool, nil, nil, WithTurnRegistry(registry), WithAttachmentStore(store), captureChatStarter(&starter))
			server := httptest.NewServer(h)
			t.Cleanup(server.Close)
			finished := make(chan chatTurnOutcome, 1)
			starter.deps.turnFinished = func(o chatTurnOutcome) { finished <- o }
			turnID, failure := starter.startDetached(context.Background(), chatStreamRequest{Brand: "gemini", Prompt: "draw"}, chatTurnCaller{source: chatTurnFromGateway})
			if failure != nil {
				t.Fatal(failure)
			}
			if o := <-finished; !o.ImageMade || !o.ProducedWork() {
				t.Fatalf("outcome: %+v", o)
			}
			waitTurn(t, registry)
			count := func() int {
				entries, err := os.ReadDir(store.root)
				if err != nil {
					t.Fatal(err)
				}
				return len(entries)
			}
			if count() != 1 {
				t.Fatal("the image was released before anyone could take it")
			}
			if delivered {
				events := replayTurn(t, server.URL, turnID)
				if len(events) != 1 || events[0].Attachment == nil {
					t.Fatalf("replay: %+v", events)
				}
			}
			if w := turnRequest(h, http.MethodPost, "/v1/chat/turns/"+turnID+"/ack", ""); w.Code != http.StatusNoContent {
				t.Fatalf("ack: %d", w.Code)
			}
			want := 0
			if delivered {
				want = 1
			}
			if got := count(); got != want {
				t.Fatalf("after ack %d image(s), want %d", got, want)
			}
		})
	}
}

// The core's failures are the HTTP handler's answers, status and body.
func TestChatTurnStarterErrorsMatchTheHTTPAnswers(t *testing.T) {
	type check struct {
		name   string
		body   string
		status int
	}
	compare := func(t *testing.T, h http.Handler, starter *chatTurnStarter, c check) {
		t.Helper()
		rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream", c.body, nil)
		if rec.Code != c.status {
			t.Fatalf("%s: HTTP %d %s, want %d", c.name, rec.Code, rec.Body.String(), c.status)
		}
		var body chatStreamRequest
		if err := json.Unmarshal([]byte(c.body), &body); err != nil {
			t.Fatal(err)
		}
		_, failure := starter.start(context.Background(), body, chatTurnCaller{source: chatTurnFromGateway})
		if failure == nil {
			t.Fatalf("%s: the core started a turn", c.name)
		}
		if failure.httpStatus() != c.status {
			t.Fatalf("%s: core status %d, want %d", c.name, failure.httpStatus(), c.status)
		}
		written := httptest.NewRecorder()
		failure.write(written)
		if written.Code != rec.Code || written.Body.String() != rec.Body.String() {
			t.Fatalf("%s: core writes %d %s, handler %d %s", c.name, written.Code, written.Body.String(), rec.Code, rec.Body.String())
		}
	}

	t.Run("bridge", func(t *testing.T) {
		project := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) }))
		t.Cleanup(project.Close)
		f := newHarnessFixture(t, "http://127.0.0.1:1")
		t.Cleanup(func() { _ = f.events.Close() })
		sessions, err := NewChatStreamSessions(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		exec := &fakeStreamExecutor{}
		var starter *chatTurnStarter
		h := NewHandler(testRouter(t, exec, router.WithProjectInstructions(agents.NewProjectInstructionsClient(project.URL, ""))),
			testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), f.deps,
			WithChatStreamSessions(sessions), WithAttachmentStore(nil), captureChatStarter(&starter))
		for _, c := range []check{
			{"no prompt", `{"brand":"claude","prompt":""}`, http.StatusBadRequest},
			{"bad action", `{"brand":"claude","prompt":"x","action":"nope"}`, http.StatusBadRequest},
			{"plan mode brand", `{"brand":"codex","prompt":"x","plan_mode":true}`, http.StatusBadRequest},
			{"missing workdir", `{"brand":"claude","prompt":"x","workdir":"/definitely/not/here"}`, http.StatusBadRequest},
			{"project not found", `{"brand":"claude","prompt":"x","chat_project_id":64}`, http.StatusNotFound},
		} {
			compare(t, h, starter, c)
		}
		if exec.calls != 0 {
			t.Fatalf("a refused turn reached the CLI %d times", exec.calls)
		}
	})

	t.Run("native", func(t *testing.T) {
		var starter *chatTurnStarter
		f := newNativeChatFixture(t, captureChatStarter(&starter))
		for _, c := range []check{
			{"unknown chat", f.body(map[string]any{"cli_session_id": "11111111-2222-3333-4444-555555555555"}), http.StatusConflict},
			{"bad effort", f.body(map[string]any{"effort": "!!"}), http.StatusBadRequest},
		} {
			compare(t, f.handler, starter, c)
		}
		if f.llm.count() != 0 {
			t.Fatalf("a refused turn reached the provider %d times", f.llm.count())
		}
	})
}

func TestChatTurnOutcome(t *testing.T) {
	var o chatTurnOutcome
	o.observe(router.StreamEvent{Type: "text", Delta: "  "})
	o.observe(router.StreamEvent{Type: "thinking", Delta: "hmm"})
	if o.ProducedWork() {
		t.Fatal("blank text or thinking is work")
	}
	o.observe(router.StreamEvent{Type: "text", Delta: "yarım"})
	o.observe(router.StreamEvent{Type: "provider_retry"})
	if o.ProducedWork() {
		t.Fatal("text a retry took back still counts")
	}
	o.observe(router.StreamEvent{Type: "image_generation", Status: "failed"})
	if o.ProducedWork() {
		t.Fatal("a failed image is work")
	}
	o.observe(router.StreamEvent{Type: "error", Code: router.CodeUsageLimit, RetrySource: router.RetrySourceProvider})
	if !o.UsageLimited() {
		t.Fatal("limit not seen")
	}
	o.observe(router.StreamEvent{Type: "error", Message: "later"})
	if o.UsageLimited() {
		t.Fatal("a later error is the last one")
	}
	o.observe(router.StreamEvent{Type: "tool_use", Tool: "Read"})
	if !o.ToolUsed || !o.ProducedWork() {
		t.Fatal("tool not seen")
	}
}

// A text that a completed request streamed survives a later request's
// provider_retry: only the failed attempt's own text is taken back.
func TestChatTurnOutcomeTextIsTrackedPerAttempt(t *testing.T) {
	limit := router.StreamEvent{Type: "error", Code: router.CodeUsageLimit, RetrySource: router.RetrySourceProvider}
	cases := []struct {
		name   string
		events []router.StreamEvent
		work   bool
	}{
		{"answer, new message, retried attempt, limit", []router.StreamEvent{
			{Type: "text", Delta: "Tamamlandı."}, {Type: "user_message", Delta: "bir şey daha"},
			{Type: "text", Delta: "yarım"}, {Type: "provider_retry"}, limit}, true},
		{"answer, tool result, retried attempt, limit", []router.StreamEvent{
			{Type: "text", Delta: "Bakıyorum."}, {Type: "tool_result", Tool: "Read"},
			{Type: "text", Delta: "yarım"}, {Type: "provider_retry"}, limit}, true},
		{"answer, compact, account switch, limit", []router.StreamEvent{
			{Type: "text", Delta: "Özet öncesi."}, {Type: "compact"},
			{Type: "text", Delta: "yarım"}, {Type: "provider_retry"}, {Type: "account_switch"}, limit}, true},
		{"only a retried attempt's text", []router.StreamEvent{
			{Type: "text", Delta: "yarım"}, {Type: "provider_retry"}, {Type: "user_message", Delta: "x"}, limit}, false},
		{"retried twice, nothing completed", []router.StreamEvent{
			{Type: "text", Delta: "bir"}, {Type: "provider_retry"}, {Type: "text", Delta: "iki"},
			{Type: "account_switch"}, limit}, false},
		{"text in flight at the end", []router.StreamEvent{
			{Type: "text", Delta: "yarım"}, {Type: "provider_retry"}, {Type: "text", Delta: "yeniden"}, limit}, true},
		{"blank text completed", []router.StreamEvent{
			{Type: "text", Delta: "  "}, {Type: "user_message", Delta: "x"}, {Type: "provider_retry"}, limit}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var o chatTurnOutcome
			for _, ev := range tc.events {
				o.observe(ev)
			}
			if o.ProducedWork() != tc.work || o.TextProduced != tc.work {
				t.Fatalf("produced work %v (text %v), want %v", o.ProducedWork(), o.TextProduced, tc.work)
			}
			if !o.UsageLimited() {
				t.Fatal("the limit was not seen")
			}
		})
	}
}

// turnStarted runs before the turn is let go: even a turn that ends at once
// reaches turnFinished only after turnStarted has returned.
func TestChatTurnStartedHookRunsBeforeTheTurnCanFinish(t *testing.T) {
	var starter *chatTurnStarter
	f := newNativeChatFixture(t, captureChatStarter(&starter))
	var inStarted atomic.Bool
	var finishedCount atomic.Int32
	order := make(chan string, 4)
	finished := make(chan chatTurnOutcome, 1)
	// hold: the started hook waits this long, watching for a finish that
	// must not come (without the fix the turn ran on and finished meanwhile).
	var hold atomic.Int64
	starter.deps.turnStarted = func(info chatTurnStartedInfo) {
		inStarted.Store(true)
		defer inStarted.Store(false)
		before := finishedCount.Load()
		if d := time.Duration(hold.Load()); d > 0 {
			time.Sleep(d)
		}
		if finishedCount.Load() != before {
			order <- "finished before started returned"
			return
		}
		order <- "started"
	}
	starter.deps.turnFinished = func(o chatTurnOutcome) {
		if inStarted.Load() {
			order <- "finished during started"
		}
		finishedCount.Add(1)
		finished <- o
	}
	for i := 0; i < 60; i++ {
		if i < 10 {
			hold.Store(int64(10 * time.Millisecond))
		} else {
			hold.Store(0)
		}
		f.llm.queue(sseText("tamam"))
		turnID, failure := starter.startDetached(context.Background(), chatStreamRequest{AgentID: "kirke", Prompt: "selam",
			WorkDir: f.workDir}, chatTurnCaller{source: chatTurnFromGateway})
		if failure != nil {
			t.Fatalf("start %d: %v", i, failure)
		}
		if got := <-order; got != "started" {
			t.Fatalf("turn %d: %s", i, got)
		}
		select {
		case o := <-finished:
			if o.TurnID != turnID {
				t.Fatalf("turn %d: finished %s", i, o.TurnID)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("turn %d never finished", i)
		}
		select {
		case got := <-order:
			t.Fatalf("turn %d: %s", i, got)
		default:
		}
	}
}

// A started hook that panics still lets its turn run to its end.
func TestChatTurnStartedHookPanicStillReleasesTheTurn(t *testing.T) {
	var starter *chatTurnStarter
	f := newNativeChatFixture(t, captureChatStarter(&starter))
	f.llm.queue(sseText("tamam"))
	finished := make(chan chatTurnOutcome, 1)
	starter.deps.turnStarted = func(chatTurnStartedInfo) { panic("hook") }
	starter.deps.turnFinished = func(o chatTurnOutcome) { finished <- o }
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("the hook's panic was swallowed")
			}
		}()
		_, _ = starter.startDetached(context.Background(), chatStreamRequest{AgentID: "kirke", Prompt: "selam",
			WorkDir: f.workDir}, chatTurnCaller{source: chatTurnFromGateway})
	}()
	select {
	case o := <-finished:
		if !o.TextProduced {
			t.Fatalf("outcome: %+v", o)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the turn never ran")
	}
}

// Without a turnFinished hook (nor the goal loop, H7.1b, which counts every
// native turn toward the chat's goal) nothing watches the turn's events.
func TestChatTurnOutcomeIsNotWatchedWithoutAHook(t *testing.T) {
	var starter *chatTurnStarter
	f := newNativeChatFixture(t, captureChatStarter(&starter))
	starter.deps.goalLoop = nil
	f.llm.queue(sseText("tamam"))
	var watched atomic.Int32
	chatTurnOutcomeObserved = func() { watched.Add(1) }
	t.Cleanup(func() { chatTurnOutcomeObserved = nil })
	turnID, failure := starter.startDetached(context.Background(), chatStreamRequest{AgentID: "kirke", Prompt: "selam",
		WorkDir: f.workDir}, chatTurnCaller{source: chatTurnFromGateway})
	if failure != nil {
		t.Fatal(failure)
	}
	events := replayTurn(t, f.server.URL, turnID)
	if len(events) == 0 || events[len(events)-1].Type != "done" {
		t.Fatalf("replayed %s", turnEventTypes(events))
	}
	if n := watched.Load(); n != 0 {
		t.Fatalf("the outcome watched %d event(s) with no hook", n)
	}

	finished := make(chan chatTurnOutcome, 1)
	starter.deps.turnFinished = func(o chatTurnOutcome) { finished <- o }
	f.llm.queue(sseText("tamam"))
	if _, failure := starter.startDetached(context.Background(), chatStreamRequest{AgentID: "kirke", Prompt: "selam",
		WorkDir: f.workDir}, chatTurnCaller{source: chatTurnFromGateway}); failure != nil {
		t.Fatal(failure)
	}
	<-finished
	if watched.Load() == 0 {
		t.Fatal("the outcome watched nothing with a hook")
	}
}
