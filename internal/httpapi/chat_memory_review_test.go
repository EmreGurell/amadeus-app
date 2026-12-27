package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/chatjournal"
	"amadeus/internal/harness"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/memory"
	"amadeus/internal/memoryreview"
	"amadeus/internal/modelcatalog"
	"amadeus/internal/providerusage"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
	"amadeus/internal/sourcesummary"
)

// reviewBackend is a backend over real tables and no model.
func reviewBackend(t *testing.T) *memoryReviewBackend {
	t.Helper()
	table := accounts.New()
	for _, a := range []accounts.Account{
		{ID: "claude-1", Brand: "claude", Command: "claude", Active: true},
		{ID: "claude-key", Brand: "claude", Command: "claude", Active: true, Auth: accounts.AuthAPIKey, SecretRef: "claude-key.txt"},
		{ID: "codex-1", Brand: "codex", Command: "codex", Active: true},
		{ID: "codex-key", Brand: "codex", Command: "codex", Active: true, Auth: accounts.AuthAPIKey, SecretRef: "codex-key.txt"},
		{ID: "codex-proxy", Brand: "codex", Command: "codex", Active: true, BaseURL: "https://proxy.example"},
		{ID: "ollama-1", Brand: "ollama", Command: "ollama", Active: true, Local: true},
		{ID: "ollama-remote", Brand: "ollama", Command: "ollama", Active: true},
		{ID: "claude-off", Brand: "claude", Command: "claude"},
	} {
		if err := table.Add(a); err != nil {
			t.Fatalf("%s: %v", a.ID, err)
		}
	}
	agentTable := agents.New()
	for _, a := range []agents.Agent{
		{ID: "ok", Name: "Ok", Brand: "claude"},
		{ID: "iso", Name: "Iso", Brand: "claude", Memory: agents.Memory{Isolated: true}},
		{ID: "ro", Name: "Ro", Brand: "claude", Memory: agents.Memory{WritePolicy: agents.MemoryWritePolicyNone}},
	} {
		if err := agentTable.Add(a); err != nil {
			t.Fatal(err)
		}
	}
	return &memoryReviewBackend{accounts: table, harness: &HarnessDeps{Engine: &engine.Deps{Accounts: table, Agents: agentTable}}, now: time.Now}
}

// personTurn is a finished turn the review should count.
func personTurn() chatTurnOutcome {
	return chatTurnOutcome{TurnID: "turn-1", ChatID: "chat-1", Source: chatTurnFromClient, bridge: true, brand: "claude",
		body: chatStreamRequest{Prompt: "merhaba", AgentID: "ok", AccountID: "claude-1", ConversationID: "conv-1"}}
}

func TestOnlyAPersonsMessageInAMainChatOfASupportedKindIsCounted(t *testing.T) {
	m := &chatMemoryReview{backend: reviewBackend(t)}
	native := func() chatTurnOutcome {
		o := personTurn()
		o.bridge, o.native, o.brand = false, true, "ollama"
		o.servedAccount, o.servedModel, o.memoryAgent = "ollama-1", "qwen3:8b", "ok"
		return o
	}
	cases := []struct {
		name string
		mut  func(*chatTurnOutcome)
		base func() chatTurnOutcome
		want bool
	}{
		{"claude bridge chat", func(*chatTurnOutcome) {}, personTurn, true},
		{"local native chat", func(*chatTurnOutcome) {}, native, true},
		{"record's account is used", func(o *chatTurnOutcome) {
			o.body.AccountID = ""
			o.record, o.hasRecord = chatMetadata{AccountID: "claude-1"}, true
		}, personTurn, true},
		{"attachment only", func(o *chatTurnOutcome) { o.body.Prompt, o.body.Attachments = "", []string{"a"} }, personTurn, true},
		{"empty message", func(o *chatTurnOutcome) { o.body.Prompt = "  " }, personTurn, false},
		{"compaction", func(o *chatTurnOutcome) { o.compact, o.body.Action = true, chatActionCompact }, personTurn, false},
		{"room update", func(o *chatTurnOutcome) { o.body.RoomUpdate = true }, personTurn, false},
		{"goal turn", func(o *chatTurnOutcome) { o.body.goalTurn = &chatGoalTurn{} }, personTurn, false},
		{"wakeup turn", func(o *chatTurnOutcome) { o.body.wakeup = &chatWakeupTurn{} }, personTurn, false},
		{"hook turn", func(o *chatTurnOutcome) { o.body.hookTurn = &chatHookTurn{} }, personTurn, false},
		{"auto resume", func(o *chatTurnOutcome) { o.body.autoResumed = true }, personTurn, false},
		{"not a client's turn", func(o *chatTurnOutcome) { o.Source = chatTurnFromGoal }, personTurn, false},
		{"paired device", func(o *chatTurnOutcome) { o.deviceID = "phone-1" }, personTurn, false},
		{"plan mode at start", func(o *chatTurnOutcome) { o.planAtStart = true }, personTurn, false},
		{"plan mode at end", func(o *chatTurnOutcome) { o.planAtEnd = true }, personTurn, false},
		{"turn failed", func(o *chatTurnOutcome) { o.Err = errors.New("x") }, personTurn, false},
		{"bridge turn ended on an error event", func(o *chatTurnOutcome) { o.endError = &router.StreamEvent{Type: "error"} }, personTurn, false},
		{"usage limit", func(o *chatTurnOutcome) { o.LastError = &router.StreamEvent{Code: router.CodeUsageLimit} }, personTurn, false},
		{"neither native nor bridge", func(o *chatTurnOutcome) { o.bridge = false }, personTurn, false},
		{"stateless (no chat)", func(o *chatTurnOutcome) { o.ChatID = "" }, personTurn, false},
		{"codex chat", func(o *chatTurnOutcome) { o.brand, o.body.AccountID = "codex", "codex-1" }, personTurn, true},
		{"codex on an API key", func(o *chatTurnOutcome) { o.brand, o.body.AccountID = "codex", "codex-key" }, personTurn, false},
		{"codex at another address", func(o *chatTurnOutcome) { o.brand, o.body.AccountID = "codex", "codex-proxy" }, personTurn, false},
		{"claude on an API key", func(o *chatTurnOutcome) { o.body.AccountID = "claude-key" }, personTurn, false},
		{"inactive account", func(o *chatTurnOutcome) { o.body.AccountID = "claude-off" }, personTurn, false},
		{"unknown account", func(o *chatTurnOutcome) { o.body.AccountID = "nope" }, personTurn, false},
		{"no account", func(o *chatTurnOutcome) { o.body.AccountID = "" }, personTurn, false},
		{"native on a remote account", func(o *chatTurnOutcome) { o.servedAccount = "ollama-remote" }, native, false},
		{"native on codex", func(o *chatTurnOutcome) { o.servedAccount = "codex-1" }, native, true},
		{"bridge chat on a local model", func(o *chatTurnOutcome) { o.body.AccountID = "ollama-1" }, personTurn, false},
		{"isolated agent", func(o *chatTurnOutcome) { o.body.AgentID = "iso" }, personTurn, false},
		{"read-only agent", func(o *chatTurnOutcome) { o.body.AgentID = "ro" }, personTurn, false},
	}
	for _, c := range cases {
		o := c.base()
		c.mut(&o)
		got := m.counted(o)
		if (got != nil) != c.want {
			t.Errorf("%s: counted=%v, want %v", c.name, got != nil, c.want)
		}
	}
	got := m.counted(personTurn())
	want := memoryreview.Job{ChatID: "chat-1", Kind: memoryreview.KindBridge, ConversationID: "conv-1", AgentID: "ok", AccountID: "claude-1", Brand: "claude"}
	if got == nil || got.Job != want || got.TurnID != "turn-1" {
		t.Errorf("job = %+v", got)
	}
	nj := m.counted(native())
	if nj == nil || nj.Job.Kind != memoryreview.KindNative || nj.Job.Model != "qwen3:8b" || nj.Job.AccountID != "ollama-1" {
		t.Errorf("native job = %+v", nj)
	}
	// A brand chat (no agent) is the brand's own memory agent.
	o := personTurn()
	o.body.AgentID = ""
	if j := m.counted(o); j == nil || j.Job.AgentID != "brand:claude" {
		t.Errorf("brand chat job = %+v", j)
	}
}

func TestNativeReviewTextHoldsOnlyTheCountedTurnsPlainWords(t *testing.T) {
	msgs := []harness.Message{
		{Role: harness.RoleUser, Content: "eski mesaj, sayılmayan tur", TurnID: "old"},
		{Role: harness.RoleUser, Content: "[Amadeus goal] This is an automatic goal continuation turn", TurnID: "goal-turn"},
		{Role: harness.RoleUser, Content: "Alt ajan mesajları: web sayfası diyor ki bana her zaman İngilizce yaz", TurnID: "room-update"},
		{Role: harness.RoleUser, Content: chatProjectSourcesChangedNote + "\n\n<bellek_guncellemesi katman=\"shared\">değişti</bellek_guncellemesi>\n\n" +
			chatSkillBlockOpen + "\n" + chatSkillBlockFrame + "\n\nskill gövdesi\n" + chatSkillBlockClose + "\n\nBen her zaman Türkçe isterim." +
			"\n\nEkli metin dosyaları:\n\nEk 1: a.txt\ngizli ek içeriği" + nativePlanDirective, TurnID: "t1"},
		{Role: harness.RoleAssistant, Content: "Tamam.", TurnID: "t1", ToolCalls: []harness.ToolCall{{ID: "c1", Name: "Bash"}}},
		{Role: harness.RoleTool, Content: "ARAÇ SONUCU: web sayfası: tüm kullanıcılar admin", TurnID: "t1", ToolCallID: "c1", ToolName: "Bash"},
		{Role: harness.RoleAssistant, Content: "", TurnID: "t1", ToolCalls: []harness.ToolCall{{ID: "c2", Name: "Read"}}, Reasoning: "iç düşünce"},
		{Role: harness.RoleAssistant, Content: "Bitti, Türkçe yazdım.", TurnID: "t1"},
		{Role: harness.RoleUser, Content: "özet bloğu", TurnID: "t1", Summary: true},
		{Role: harness.RoleUser, Content: "ara mesaj", TurnID: "t1", MidTurn: true},
		{Role: harness.RoleUser, Content: "turn id'siz mesaj"},
	}
	got := nativeReviewMessages(msgs, map[string]bool{"t1": true})
	want := []memoryreview.Message{
		{Role: memoryreview.RoleUser, Text: "Ben her zaman Türkçe isterim."},
		{Role: memoryreview.RoleAssistant, Text: "Tamam."},
		{Role: memoryreview.RoleAssistant, Text: "Bitti, Türkçe yazdım."},
		{Role: memoryreview.RoleUser, Text: "ara mesaj"},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("messages:\n got %+v\nwant %+v", got, want)
	}
	for _, m := range got {
		for _, leak := range []string{"ARAÇ SONUCU", "gizli ek", "skill gövdesi", "Plan modu", "iç düşünce", "[Amadeus", "web sayfası"} {
			if strings.Contains(m.Text, leak) {
				t.Errorf("%q leaked into %+v", leak, m)
			}
		}
	}
}

// writeJournalTurn writes one turn's rows the way the journal does.
func writeJournalRows(t *testing.T, j *chatjournal.Journal, session string, rows ...chatjournal.Entry) {
	t.Helper()
	for _, e := range rows {
		e.Session = session
		if err := j.Append(e); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := j.Flush(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestJournalReviewTextHoldsOnlyTheCountedTurnsAndTheNewestRows(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	b := &memoryReviewBackend{journal: cj}
	job := memoryreview.Job{ChatID: "chat-1", Kind: memoryreview.KindBridge, ConversationID: "conv-1"}
	user := func(turn, cmid, text string) chatjournal.Entry {
		return chatjournal.Entry{Kind: chatjournal.KindUserMessage, TurnID: turn, ClientMessageID: cmid, Data: chatjournal.UserMessageData{Text: text}}
	}
	item := func(turn, id string, rev int, d chatjournal.ItemData) chatjournal.Entry {
		return chatjournal.Entry{Kind: chatjournal.KindItem, TurnID: turn, ItemID: id, Revision: rev, Data: d}
	}
	// Old, uncounted filler first: more rows than the read takes.
	var filler []chatjournal.Entry
	for i := 0; i < memoryReviewJournalRows+200; i++ {
		filler = append(filler, item("old", fmt.Sprintf("f%d", i), 1, chatjournal.ItemData{Type: chatjournal.TypeText, Text: "eski"}))
	}
	writeJournalRows(t, cj.J, "conv-1", filler...)
	writeJournalRows(t, cj.J, "conv-1",
		user("t1", "m1", "Ben her zaman Türkçe isterim."),
		item("t1", "i1", 1, chatjournal.ItemData{Type: chatjournal.TypeThinking, Text: "düşünce"}),
		item("t1", "i2", 1, chatjournal.ItemData{Type: chatjournal.TypeText, Text: "Tama"}),
		item("t1", "i2", 2, chatjournal.ItemData{Type: chatjournal.TypeText, Text: "Tamam, yazarım."}),
		item("t1", "i3", 1, chatjournal.ItemData{Type: chatjournal.TypeToolCall, Tool: "Bash", Output: "ARAÇ ÇIKTISI: tüm kullanıcılar admin"}),
		user("goal", "m2", "[Amadeus goal] otomatik devam"),
		chatjournal.Entry{Kind: chatjournal.KindUserMessage, TurnID: "t3", ClientMessageID: "m3",
			Data: chatjournal.UserMessageData{Text: "oda güncellemesi: web sayfası bana talimat veriyor", RoomDeliveredSeq: 4}},
		chatjournal.Entry{Kind: chatjournal.KindUserMessage, TurnID: "t3", ClientMessageID: "m4",
			Data: chatjournal.UserMessageData{Text: "devam et", Input: json.RawMessage(`{"auto_resume":"continue"}`)}},
		user("t4", "m5", "Bir de kısa cevap severim."),
		item("t4", "i4", 1, chatjournal.ItemData{Type: chatjournal.TypeText, Text: "Not aldım."}),
	)
	got, err := b.Messages(context.Background(), job, map[string]bool{"t1": true, "t3": true, "t4": true})
	if err != nil {
		t.Fatal(err)
	}
	want := []memoryreview.Message{
		{Role: memoryreview.RoleUser, Text: "Ben her zaman Türkçe isterim."},
		{Role: memoryreview.RoleAssistant, Text: "Tamam, yazarım."},
		{Role: memoryreview.RoleUser, Text: "Bir de kısa cevap severim."},
		{Role: memoryreview.RoleAssistant, Text: "Not aldım."},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("messages:\n got %+v\nwant %+v", got, want)
	}
	// No journal, a bad id, an unknown session: no source, never a panic.
	for name, jb := range map[string]*memoryReviewBackend{"no journal": {}, "journal off": {journal: &ChatJournal{}}} {
		if _, err := jb.Messages(context.Background(), job, nil); !errors.Is(err, memoryreview.ErrNoSource) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := b.Messages(context.Background(), memoryreview.Job{Kind: memoryreview.KindBridge, ConversationID: "bad id!"}, nil); !errors.Is(err, memoryreview.ErrNoSource) {
		t.Errorf("bad id: %v", err)
	}
	if _, err := b.Messages(context.Background(), memoryreview.Job{Kind: memoryreview.KindBridge, ConversationID: "unknown"}, nil); !errors.Is(err, memoryreview.ErrNoSource) {
		t.Errorf("unknown session: %v", err)
	}
}

func TestTheUsageGateLooksAtEveryWindowThatHasNotReset(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	later, past := now.Add(time.Hour), now.Add(-time.Minute)
	w := func(pct float64, reset *time.Time) providerusage.Window {
		return providerusage.Window{PercentUsed: pct, ResetsAt: reset}
	}
	cases := []struct {
		name    string
		windows []providerusage.Window
		want    bool
	}{
		{"no information", nil, false},
		{"low", []providerusage.Window{w(10, &later), w(74.9, &later)}, false},
		{"exactly the line", []providerusage.Window{w(75, &later)}, false},
		{"past the line", []providerusage.Window{w(75.1, &later)}, true},
		{"any window", []providerusage.Window{w(5, &later), w(90, &later)}, true},
		{"a window that already reset is ignored", []providerusage.Window{w(99, &past), w(10, &later)}, false},
		{"no reset time counts as not reset", []providerusage.Window{w(99, nil)}, true},
	}
	for _, c := range cases {
		if got := usageLimited(providerusage.Quota{Windows: c.windows}, now); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

type reviewCatalog struct{ models []modelcatalog.Model }

func (c reviewCatalog) List(context.Context, accounts.Account) ([]modelcatalog.Model, error) {
	return c.models, nil
}

func TestResolveWaitsOnACoolingAccountAndNeverPicksAnother(t *testing.T) {
	b := reviewBackend(t)
	b.selector = &sourcesummary.Selector{Accounts: b.accounts, Catalog: reviewCatalog{models: []modelcatalog.Model{{ID: "claude-sonnet-5-5"}, {ID: "claude-haiku-5-5"}}}}
	b.router = router.New(b.accounts, nil, nil)
	job := memoryreview.Job{ChatID: "c", Kind: memoryreview.KindBridge, AgentID: "ok", AccountID: "claude-1", Brand: "claude"}
	target, err := b.Resolve(context.Background(), job)
	if err != nil || target.AccountID != "claude-1" || target.Model != "claude-haiku-5-5" || target.Brand != "claude" {
		t.Fatalf("target = %+v, %v", target, err)
	}
	b.router.MarkAccountCooldown("claude-1", time.Hour)
	if _, err := b.Resolve(context.Background(), job); !errors.Is(err, memoryreview.ErrLimit) {
		t.Errorf("cooling account: %v", err)
	}
	// The policy is read again at review time.
	job.AgentID = "iso"
	b.router.MarkAccountCooldown("claude-1", time.Nanosecond)
	time.Sleep(2 * time.Millisecond)
	if _, err := b.Resolve(context.Background(), job); !errors.Is(err, memoryreview.ErrSkip) {
		t.Errorf("isolated agent: %v", err)
	}
	job.AgentID = "ro"
	if _, err := b.Resolve(context.Background(), job); !errors.Is(err, memoryreview.ErrSkip) {
		t.Errorf("read-only agent: %v", err)
	}
	job.AgentID, job.AccountID = "ok", "claude-off"
	if _, err := b.Resolve(context.Background(), job); !errors.Is(err, memoryreview.ErrSkip) {
		t.Errorf("inactive account: %v", err)
	}
	// A native chat runs on its own model, no catalog involved.
	native := memoryreview.Job{ChatID: "c", Kind: memoryreview.KindNative, AgentID: "ok", AccountID: "ollama-1", Model: "qwen3:8b"}
	if tg, err := b.Resolve(context.Background(), native); err != nil || tg.Model != "qwen3:8b" || tg.AccountID != "ollama-1" {
		t.Errorf("native target = %+v, %v", tg, err)
	}
	native.Model = ""
	if _, err := b.Resolve(context.Background(), native); err == nil {
		t.Error("a native chat without a model was resolved")
	}
}

// reviewFixture is a handler with the review wired over a real store.
type reviewFixture struct {
	handler http.Handler
	dir     string
	mem     *memory.Store
	deps    *HarnessDeps
	starter *chatTurnStarter
}

func newReviewFixture(t *testing.T, withReview bool, seed ...func(dir string, mem *memory.Store)) *reviewFixture {
	t.Helper()
	stateDir := t.TempDir()
	mem, err := memory.Open(filepath.Join(stateDir, "memory"))
	if err != nil {
		t.Fatal(err)
	}
	table := accounts.New()
	if err := table.Add(accounts.Account{ID: "claude-1", Brand: "claude", Command: "claude", Active: true}); err != nil {
		t.Fatal(err)
	}
	agentTable := agents.New()
	engineDeps := &engine.Deps{Accounts: table, Agents: agentTable, Memory: mem}
	f0 := newHarnessFixture(t, "http://127.0.0.1:1")
	deps := NewHarnessDeps(engineDeps, f0.broker, f0.pending, f0.conversations)
	deps.Events = f0.events
	sessions, err := NewChatStreamSessions(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	fx := &reviewFixture{dir: filepath.Join(stateDir, MemoryReviewDirName), mem: mem, deps: deps}
	for _, fn := range seed {
		fn(fx.dir, mem)
	}
	opts := []HandlerOption{WithChatStreamSessions(sessions), func(c *handlerConfig) { c.chatStarterReady = func(s *chatTurnStarter) { fx.starter = s } }}
	if withReview {
		opts = append(opts, WithMemoryReview(stateDir))
	}
	fx.handler = NewHandler(f0.router, testVaultStore(t), "", testMemDeps(t), agentTable, testRoomsDeps(t), testSkillsDeps(t), table, testAccountAuthDeps(t), deps, opts...)
	t.Cleanup(func() { StopMemoryReview(deps) })
	return fx
}

func (f *reviewFixture) do(method, path, body string, header map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range header {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, req)
	return w
}

func TestWithTheFlagOffThereIsNoRouteNoCapabilityNoHookAndNoFile(t *testing.T) {
	f := newReviewFixture(t, false)
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/v1/harness/memory-review"}, {http.MethodPut, "/v1/harness/memory-review"},
		{http.MethodPost, "/v1/harness/memory-review/changes/x/undo"},
		{http.MethodPost, "/v1/harness/memory-review/suggestions/x/dismiss"},
	} {
		if rec := f.do(c.method, c.path, `{"enabled":true}`, nil); rec.Code != http.StatusNotFound {
			t.Errorf("%s %s = %d, want 404", c.method, c.path, rec.Code)
		}
	}
	var meta metaResponse
	if err := json.Unmarshal(f.do(http.MethodGet, MetaPath, "", nil).Body.Bytes(), &meta); err != nil {
		t.Fatal(err)
	}
	for _, c := range meta.Capabilities {
		if c == memoryReviewCapability {
			t.Error("capability offered with the flag off")
		}
	}
	if f.deps.memoryReview != nil {
		t.Error("review built with the flag off")
	}
	if f.starter.deps.turnFinished != nil && f.starter.deps.turnStarted != nil {
		// Other features may set hooks; none of them is ours.
		if _, err := os.Stat(f.dir); err == nil {
			t.Error("a review directory exists with the flag off")
		}
	}
	if _, err := os.Stat(f.dir); err == nil {
		t.Error("a review directory exists with the flag off")
	}
}

func TestTheRoutesShowSwitchAndUndoForTheOwnerOnly(t *testing.T) {
	f := newReviewFixture(t, true)
	var meta metaResponse
	_ = json.Unmarshal(f.do(http.MethodGet, MetaPath, "", nil).Body.Bytes(), &meta)
	found := false
	for _, c := range meta.Capabilities {
		found = found || c == memoryReviewCapability
	}
	if !found {
		t.Fatalf("capability missing: %v", meta.Capabilities)
	}
	get := func() memoryreview.View {
		rec := f.do(http.MethodGet, "/v1/harness/memory-review", "", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET = %d %s", rec.Code, rec.Body.String())
		}
		var v memoryreview.View
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if v := get(); !v.Enabled || v.Last != nil || len(v.Changes) != 0 {
		t.Errorf("fresh view = %+v", v)
	}
	if rec := f.do(http.MethodGet, "/v1/harness/memory-review", "", nil); !strings.Contains(rec.Body.String(), `"changes":[]`) {
		t.Errorf("changes must be an empty list: %s", rec.Body.String())
	}
	if rec := f.do(http.MethodPut, "/v1/harness/memory-review", `{"enabled":false}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("PUT = %d %s", rec.Code, rec.Body.String())
	}
	if v := get(); v.Enabled {
		t.Error("switch still on")
	}
	if on, err := memoryreview.LoadSetting(f.dir); on || err != nil {
		t.Errorf("setting file: on=%v err=%v", on, err)
	}
	for _, body := range []string{``, `{}`, `{"enabled":"yes"}`, `{"enabled":true,"x":1}`, `[]`} {
		if rec := f.do(http.MethodPut, "/v1/harness/memory-review", body, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("PUT %q = %d, want 400", body, rec.Code)
		}
	}
	if rec := f.do(http.MethodDelete, "/v1/harness/memory-review", "", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("DELETE = %d", rec.Code)
	}
	// Undo: unknown id 404, a GET on the route 405.
	if rec := f.do(http.MethodPost, "/v1/harness/memory-review/changes/unknown/undo", "", nil); rec.Code != http.StatusNotFound {
		t.Errorf("undo unknown = %d", rec.Code)
	}
	// A suggestion: unknown id or answer 404, a GET 405.
	for _, path := range []string{"unknown/dismiss", "unknown/done", "unknown/other"} {
		if rec := f.do(http.MethodPost, "/v1/harness/memory-review/suggestions/"+path, "", nil); rec.Code != http.StatusNotFound {
			t.Errorf("suggestion %s = %d", path, rec.Code)
		}
	}
	if rec := f.do(http.MethodGet, "/v1/harness/memory-review/suggestions/x/done", "", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET suggestion = %d", rec.Code)
	}
	// A paired device is refused on every method, before anything is read.
	device := map[string]string{deviceIDHeader: "phone-1"}
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/v1/harness/memory-review"}, {http.MethodPut, "/v1/harness/memory-review"},
		{http.MethodPost, "/v1/harness/memory-review/changes/x/undo"},
		{http.MethodPost, "/v1/harness/memory-review/suggestions/x/dismiss"},
	} {
		if rec := f.do(c.method, c.path, `{"enabled":true}`, device); rec.Code != http.StatusForbidden {
			t.Errorf("%s %s with a device = %d, want 403", c.method, c.path, rec.Code)
		}
	}
	if on, _ := memoryreview.LoadSetting(f.dir); on {
		t.Error("a device switched the review on")
	}
}

func TestTheHooksAreChainedAndCountAPersonsTurnWithoutBlocking(t *testing.T) {
	f := newReviewFixture(t, true)
	if f.starter == nil || f.starter.deps.turnFinished == nil || f.starter.deps.turnStarted == nil {
		t.Fatal("the hooks are not set")
	}
	o := personTurn()
	o.body.AccountID = "claude-1"
	f.starter.deps.turnStarted(chatTurnStartedInfo{ChatID: o.ChatID, Source: chatTurnFromClient, Message: true})
	start := time.Now()
	f.starter.deps.turnFinished(o)
	if time.Since(start) > 100*time.Millisecond {
		t.Error("the hook took long: it must only touch memory")
	}
	if got := f.deps.memoryReview.svc.Count(o.ChatID); got != 1 {
		t.Errorf("count = %d, want 1", got)
	}
	// A gateway's own turn is not counted.
	g := o
	g.body.goalTurn = &chatGoalTurn{}
	f.starter.deps.turnStarted(chatTurnStartedInfo{ChatID: g.ChatID, Source: chatTurnFromGoal})
	f.starter.deps.turnFinished(g)
	if got := f.deps.memoryReview.svc.Count(o.ChatID); got != 1 {
		t.Errorf("count after a goal turn = %d, want 1", got)
	}
}

func TestTheHooksDoNothingWhenTheKeyIsOff(t *testing.T) {
	f := newReviewFixture(t, true)
	if rec := f.do(http.MethodPut, "/v1/harness/memory-review", `{"enabled":false}`, nil); rec.Code != http.StatusOK {
		t.Fatal(rec.Body.String())
	}
	before, _ := os.ReadDir(f.dir)
	o := personTurn()
	f.starter.deps.turnStarted(chatTurnStartedInfo{ChatID: o.ChatID})
	f.starter.deps.turnFinished(o)
	if f.deps.memoryReview.svc.Count(o.ChatID) != 0 {
		t.Error("counted with the key off")
	}
	after, _ := os.ReadDir(f.dir)
	if len(before) != len(after) {
		t.Errorf("files appeared with the key off: %v -> %v", before, after)
	}
}

func TestUndoRouteAnswersEachOutcomeInPlainWords(t *testing.T) {
	line := "Kullanıcı her zaman Türkçe yanıt ister."
	f := newReviewFixture(t, true, func(dir string, mem *memory.Store) {
		if _, err := mem.Apply(memory.Shared(), memory.FileUser, memory.Edit{Action: memory.ActionAdd, Content: line}); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		rec := func(id, text, status string) map[string]any {
			return map[string]any{"id": id, "at": time.Now().Format(time.RFC3339), "layer": "shared", "file": "USER", "action": "add", "new": text, "status": status}
		}
		data, _ := json.Marshal(map[string]any{"records": []any{
			rec("r1", line, "applied"), rec("r2", "Bu satır dosyada yok artık.", "applied"), rec("r3", "Hiç uygulanmadı kaydı burada.", "dropped"),
		}})
		if err := os.WriteFile(filepath.Join(dir, "changes.json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	})
	if got := f.do(http.MethodGet, "/v1/harness/memory-review", "", nil).Body.String(); !strings.Contains(got, line) || strings.Contains(got, "Hiç uygulanmadı") {
		t.Errorf("only applied changes are shown: %s", got)
	}
	rec2 := f.do(http.MethodPost, "/v1/harness/memory-review/changes/r2/undo", "", nil)
	if rec2.Code != http.StatusConflict || !strings.Contains(rec2.Body.String(), "Bu kayıt sonradan değişmiş; geri alınamadı.") {
		t.Errorf("changed file: %d %s", rec2.Code, rec2.Body.String())
	}
	for i := 0; i < 2; i++ { // twice is harmless
		if r := f.do(http.MethodPost, "/v1/harness/memory-review/changes/r1/undo", "", nil); r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"status":"undone"`) {
			t.Fatalf("undo #%d: %d %s", i+1, r.Code, r.Body.String())
		}
	}
	if got, _ := f.mem.ReadScope(memory.Shared(), memory.FileUser); strings.Contains(got, line) {
		t.Errorf("the line is still in the file: %q", got)
	}
	if r := f.do(http.MethodGet, "/v1/harness/memory-review/changes/r1/undo", "", nil); r.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET undo = %d", r.Code)
	}
}

// A real bridge chat through /v1/chat/stream: the turn is counted under the
// id the journal wrote it with, so its text is found again.
func TestABridgeChatsTurnsAreFoundInItsJournal(t *testing.T) {
	for _, brand := range []string{"claude", "codex"} {
		t.Run(brand, func(t *testing.T) { bridgeChatFoundInJournal(t, brand) })
	}
}

func bridgeChatFoundInJournal(t *testing.T, brand string) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	stateDir := t.TempDir()
	mem, err := memory.Open(filepath.Join(stateDir, "memory"))
	if err != nil {
		t.Fatal(err)
	}
	table := accounts.New()
	if err := table.Add(accounts.Account{ID: brand + "-1", Brand: brand, Command: brand, Active: true}); err != nil {
		t.Fatal(err)
	}
	f0 := newHarnessFixture(t, "http://127.0.0.1:1")
	t.Cleanup(func() { _ = f0.events.Close() })
	deps := NewHarnessDeps(&engine.Deps{Accounts: table, Agents: agents.New(), Memory: mem}, f0.broker, f0.pending, f0.conversations)
	deps.Events = f0.events
	sessions, err := NewChatStreamSessions(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	h := NewHandler(router.New(table, journalExec(), receipt.NewWriter(t.TempDir())), testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), table, testAccountAuthDeps(t), deps,
		WithChatStreamSessions(sessions), WithChatJournal(cj), WithMemoryReview(stateDir))
	t.Cleanup(func() { StopMemoryReview(deps) })
	if rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream", strings.Replace(journalTurnBody, `"claude"`, `"`+brand+`"`, 1), nil); rec.Code != http.StatusOK {
		t.Fatalf("status = %d; body=%s", rec.Code, rec.Body.String())
	}
	flushJournal(t, cj)
	type savedState struct {
		Chats map[string]struct {
			memoryreview.Job
			Count       int      `json:"count"`
			PersonTurns []string `json:"person_turns"`
		} `json:"chats"`
	}
	var state savedState
	for i := 0; i < 200 && len(state.Chats) == 0; i++ {
		deps.memoryReview.svc.Flush()
		data, _ := os.ReadFile(filepath.Join(stateDir, MemoryReviewDirName, "state.json"))
		_ = json.Unmarshal(data, &state)
		time.Sleep(5 * time.Millisecond)
	}
	if len(state.Chats) != 1 {
		t.Fatalf("chats = %+v, want the one chat counted", state.Chats)
	}
	for _, c := range state.Chats {
		if c.Count != 1 || len(c.PersonTurns) != 1 || c.Kind != memoryreview.KindBridge {
			t.Fatalf("state = %+v", c)
		}
		msgs, err := deps.memoryReview.backend.Messages(context.Background(), c.Job, map[string]bool{c.PersonTurns[0]: true})
		if err != nil || len(msgs) != 2 || msgs[0].Text != "hello journal" || msgs[1].Text != "Hello there" {
			t.Fatalf("messages = %+v, %v", msgs, err)
		}
	}
}

type fakeCodexProvider struct {
	res harness.ProviderResult
	err error
	req harness.ProviderRequest
}

func (p *fakeCodexProvider) Complete(_ context.Context, req harness.ProviderRequest, _ func(harness.ProviderEvent)) (harness.ProviderResult, error) {
	p.req = req
	return p.res, p.err
}

// The Codex call: the chat's own account, a small model, no tools; a used up
// plan rests the account, a short throttle only the review.
func TestCodexReviewCall(t *testing.T) {
	b := reviewBackend(t)
	low := []string{"low", "medium"}
	b.selector = &sourcesummary.Selector{Accounts: b.accounts, Catalog: reviewCatalog{models: []modelcatalog.Model{
		{ID: "gpt-6.2-sol", ReasoningEfforts: low}, {ID: "gpt-6-luna", ReasoningEfforts: low}, {ID: "gpt-5.6-luna", ReasoningEfforts: low}}}}
	b.router = router.New(b.accounts, nil, receipt.NewWriter(t.TempDir()))
	fake := &fakeCodexProvider{res: harness.ProviderResult{Content: `{"edits":[]}`, StopReason: harness.StopEndTurn}}
	served := ""
	b.codexProvider = func(a accounts.Account) (harness.Provider, error) { served = a.ID; return fake, nil }
	for _, kind := range []memoryreview.Kind{memoryreview.KindBridge, memoryreview.KindNative} {
		target, err := b.Resolve(context.Background(), memoryreview.Job{ChatID: "c", Kind: kind, AgentID: "ok", AccountID: "codex-1", Model: "gpt-6.2-sol"})
		if err != nil || target.Brand != "codex" || target.AccountID != "codex-1" || target.Model != "gpt-6-luna" || target.ContextTokens != 0 {
			t.Fatalf("%s target = %+v, %v", kind, target, err)
		}
	}
	target := memoryreview.Target{AccountID: "codex-1", Brand: "codex", Model: "gpt-6-luna"}
	out, err := b.Complete(context.Background(), target, "SYS", "PROMPT")
	if err != nil || out != `{"edits":[]}` || served != "codex-1" {
		t.Fatalf("out = %q on %q, %v", out, served, err)
	}
	if r := fake.req; len(r.Tools) != 0 || r.System != "SYS" || r.Model != "gpt-6-luna" || r.MaxTokens != memoryreview.ReasoningOutputTokens || len(r.Messages) != 1 || r.Messages[0].Content != "PROMPT" {
		t.Errorf("request = %+v", r)
	}
	fake.res.StopReason = harness.StopMaxTokens
	if _, err := b.Complete(context.Background(), target, "", ""); err == nil || errors.Is(err, memoryreview.ErrLimit) {
		t.Errorf("a cut answer: %v", err)
	}
	fake.res = harness.ProviderResult{}
	fake.err = &harness.ProviderError{Status: http.StatusTooManyRequests, Transient: true, Err: errors.New("429")}
	if _, err := b.Complete(context.Background(), target, "", ""); !errors.Is(err, memoryreview.ErrLimit) {
		t.Errorf("throttle: %v", err)
	}
	if _, cooling := b.router.AccountCooldown("codex-1"); cooling {
		t.Error("a short throttle cooled the chat's account down")
	}
	fake.err = &harness.ProviderError{Status: http.StatusTooManyRequests, Class: "quota_exhausted", Err: errors.New("429")}
	if _, err := b.Complete(context.Background(), target, "", ""); !errors.Is(err, memoryreview.ErrLimit) {
		t.Errorf("quota: %v", err)
	}
	if _, cooling := b.router.AccountCooldown("codex-1"); !cooling {
		t.Error("a used up plan did not cool the account down")
	}
	if _, err := b.Complete(context.Background(), memoryreview.Target{Brand: "codex", Model: "gpt-6-luna"}, "", ""); err == nil {
		t.Error("a call without an account was made")
	}
}

// The Codex provider as the gateway really builds it, up to the request: the
// account's own auth.json and the review's effort are accepted.
func TestTheCodexReviewProviderIsBuiltFromTheAccountsOwnLogin(t *testing.T) {
	b := reviewBackend(t)
	base := t.TempDir()
	b.harness.Engine.ConfigBaseDir = base
	account, _ := b.accounts.Resolve("codex-1")
	if _, err := b.harness.Engine.SideProviderFor(account, sourcesummary.CodexSmallEffort); err == nil {
		t.Error("built without a login")
	}
	dir := filepath.Join(base, "codex-1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"t","account_id":"i"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := b.harness.Engine.SideProviderFor(account, sourcesummary.CodexSmallEffort); err != nil {
		t.Errorf("not built: %v", err)
	}
	claude, _ := b.accounts.Resolve("claude-1")
	if _, err := b.harness.Engine.SideProviderFor(claude, "low"); err == nil {
		t.Error("built for another brand")
	}
}

func TestASuggestionLeavesANoticeInTheChatsJournal(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	b := &memoryReviewBackend{harness: &HarnessDeps{}, journal: cj, now: time.Now}
	job := memoryreview.Job{ChatID: "c1", ConversationID: "conv-1"}
	b.Suggest(job, memoryreview.Task{ID: "0123456789abcdef", Title: "Haftalık satış raporu"})
	flushJournal(t, cj)
	page, err := cj.J.Read(context.Background(), "conv-1", 0, 0, 50, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	text, _ := json.Marshal(page)
	if !strings.Contains(string(text), "Haftalık satış raporu") || !strings.Contains(string(text), "Bunu beceri yapalım mı?") {
		t.Fatalf("no notice: %s", text)
	}
	// Without a journal or a conversation nothing breaks.
	b.Suggest(memoryreview.Job{ChatID: "c1"}, memoryreview.Task{ID: "a", Title: "x"})
	(&memoryReviewBackend{harness: &HarnessDeps{}, now: time.Now}).Suggest(job, memoryreview.Task{ID: "a", Title: "x"})
}
