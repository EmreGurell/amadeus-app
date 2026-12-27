package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/harness"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/sessionworker"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
	"amadeus/internal/skills"
)

// H6.3a gateway side: restart safety, the id guard, no reminder turn, no wake.

// seatedExploreWorker puts a worker into a chat's sub-agent room with its
// result declared, and queues its turn the way the Explore tool does.
func seatedExploreWorker(t *testing.T, f *harnessFixture, workerID string) (roomID, session string) {
	t.Helper()
	ctx := context.Background()
	store := f.deps.Engine.Room
	roomID = room.NewID()
	if _, err := store.CreateRoomFrom(ctx, room.OriginChat, roomID, "pilot", "chat-1", f.workDir, 10, 5); err != nil {
		t.Fatal(err)
	}
	session = room.SessionIDFor(roomID, workerID)
	if _, err := store.Invite(ctx, roomID, workerID, session, "Arama: x"); err != nil {
		t.Fatal(err)
	}
	if err := store.DeclareResultFor(ctx, roomID, workerID, `{"type":"object"}`, "hash", "ref"); err != nil {
		t.Fatal(err)
	}
	return roomID, session
}

func TestExploreHTTPCannotOpenAnExploreTurn(t *testing.T) {
	f := newRoomHarnessFixture(t, "http://unused.test", "http://unused.test")
	f.deps.EnableExplore()
	body := harnessStreamRequest{AgentID: "explore-abcdef0123", SessionID: "s1", Prompt: "x", WorkDir: f.workDir, AccountID: "ollama-coder"}
	if err := prepareHarnessTurn(&body, f.deps, nil); err == nil || !strings.Contains(err.Error(), "ayrılmış") {
		t.Fatalf("explore kimliği kabul edildi: %v", err)
	}
	w := f.do(t, http.MethodPost, "/v1/harness/turns", `{"prompt":"x","session_id":"s1","agent_id":"explore-abcdef0123","workdir":"`+f.workDir+`"}`)
	if w.Code < 400 || w.Code >= 500 {
		t.Fatalf("HTTP isteği %d: %s", w.Code, w.Body.String())
	}
	if items, _ := f.deps.Events.QueuedTurnCommands(context.Background(), "s1"); len(items) != 0 {
		t.Fatal("kuyruğa tur girdi")
	}
}

func TestExploreRestartClosesAHalfFinishedWorkerTurnWithoutRunningIt(t *testing.T) {
	var provider atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		provider.Add(1)
		http.Error(w, "must not be called", http.StatusInternalServerError)
	}))
	defer server.Close()
	f := newRoomHarnessFixture(t, server.URL, server.URL)
	f.deps.EnableExplore()
	ctx := context.Background()
	workerID := "explore-0011223344"
	roomID, session := seatedExploreWorker(t, f, workerID)

	disp := exploreDispatcher{events: f.deps.Events, deps: f.deps}
	if err := disp.DispatchExplore(ctx, tools.ExploreDispatch{
		Key: "explore:" + roomID + ":" + workerID, AgentID: workerID, SessionID: session, WorkDir: f.workDir,
		Prompt: "find x", AccountID: "ollama-coder", Model: "qwen3:8b", MaxTurns: 10,
	}); err != nil {
		t.Fatal(err)
	}
	// The gateway "restarts": the gate is empty, the command is still queued.
	claim, err := f.deps.Events.ClaimNext(ctx, "test", time.Now(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	runErr := f.deps.executeQueuedTurn(ctx, claim.Item.Command, sessionworker.Attempt{Number: 1, Max: 3, Claim: claim})
	if runErr == nil || !sessionworker.IsPermanent(runErr) {
		t.Fatalf("kalıcı hata bekleniyordu: %v", runErr)
	}
	if provider.Load() != 0 {
		t.Fatal("yarım kalan arama yeniden çalıştırıldı")
	}
	row, found, err := f.deps.Engine.Room.ResultFor(ctx, roomID, workerID)
	if err != nil || !found || row.Status == room.ResultPending || !row.Collected {
		t.Fatalf("sonuç kapanmadı: %+v %v", row, err)
	}
	if p, ok, _ := f.deps.Engine.Room.ParticipantForSession(ctx, session); !ok || p.LeftAt == nil {
		t.Fatalf("işçi odadan çıkmadı: %+v", p)
	}
	if pend, _ := f.deps.Engine.Room.UncollectedResults(ctx); len(pend) != 0 {
		t.Fatalf("uyandırma listesi boş olmalı: %v", pend)
	}
}

func TestExploreLiveWorkerTurnIsNotAbandoned(t *testing.T) {
	f := newRoomHarnessFixture(t, "http://unused.test", "http://unused.test")
	f.deps.EnableExplore()
	f.deps.exploreGate().MarkLive("rm.explore-aa")
	stale, err := f.deps.abandonStaleExplore(context.Background(), markedExploreCmd("explore-aa", "rm.explore-aa"), "rm.explore-aa")
	if stale || err != nil {
		t.Fatalf("canlı arama bırakıldı: %v %v", stale, err)
	}
	if stale, _ := f.deps.abandonStaleExplore(context.Background(), unmarkedRoomCmd("coder", "x"), "x"); stale {
		t.Fatal("normal ajan bayat sayıldı")
	}
}

func TestExploreWorkerGetsNoReminderTurn(t *testing.T) {
	f := newRoomHarnessFixture(t, "http://unused.test", "http://unused.test")
	f.deps.EnableExplore()
	ctx := context.Background()
	workerID := "explore-5566778899"
	roomID, session := seatedExploreWorker(t, f, workerID)
	f.deps.settleOwedResult(ctx, session, "")
	if got := queuedPrompts(t, f, session); len(got) != 0 {
		t.Fatalf("hatırlatma turu açıldı: %q", got)
	}
	row, _, _ := f.deps.Engine.Room.ResultFor(ctx, roomID, workerID)
	if row.Status != room.ResultFailed {
		t.Fatalf("sonuç başarısız olarak kapanmalıydı: %+v", row)
	}
}

func TestExploreResultNeverWakesTheChatButANormalOneStill(t *testing.T) {
	f := newRoomHarnessFixture(t, "http://unused.test", "http://unused.test")
	f.deps.EnableExplore()
	ctx := context.Background()
	store := f.deps.Engine.Room
	roomID, _ := seatedExploreWorker(t, f, "explore-99aabbccdd")
	if _, err := store.CompleteResult(ctx, roomID, "explore-99aabbccdd", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Invite(ctx, roomID, "coder", room.SessionIDFor(roomID, "coder"), "work"); err != nil {
		t.Fatal(err)
	}
	if err := store.DeclareResultFor(ctx, roomID, "coder", `{"type":"object"}`, "h2", "ref2"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CompleteResult(ctx, roomID, "coder", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	pend, err := store.UncollectedResults(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(pend) != 1 || pend[0].Result.AgentID != "coder" {
		t.Fatalf("yalnız normal alt ajan uyandırmalı: %+v", pend)
	}
}

func TestExploreDeliveryNameIsArama(t *testing.T) {
	f := newRoomHarnessFixture(t, "http://unused.test", "http://unused.test")
	if got := f.deps.deliveryName("explore-aabbccddee"); got != "Arama" {
		t.Fatalf("ad = %q", got)
	}
}

// The class of a failure comes from the types the code already has; the text of
// an error is never read.
func TestExploreFailureClassesComeFromTypes(t *testing.T) {
	typed := func(status int, class string, wait time.Duration) error {
		return fmt.Errorf("turn: %w", &harness.ProviderError{Class: class, Status: status, RetryAfter: wait, Err: errors.New("provider said no")})
	}
	for name, tc := range map[string]struct {
		err  error
		want tools.ExploreFailure
		ok   bool
	}{
		"429 with a hint": {typed(429, "http_429", 7*time.Minute), tools.ExploreFailure{Class: harness.FailoverRateLimited, RetryAfter: 7 * time.Minute}, true},
		"spent quota":     {typed(429, harness.FailoverQuotaExhausted, 0), tools.ExploreFailure{Class: harness.FailoverQuotaExhausted}, true},
		"402":             {typed(402, "http_402", 0), tools.ExploreFailure{Class: harness.FailoverPaymentRequired}, true},
		"401":             {typed(401, "http_401", 0), tools.ExploreFailure{Class: harness.FailoverAuth}, true},
		"403":             {typed(403, "http_403", 0), tools.ExploreFailure{Class: harness.FailoverAuth}, true},
		"account refused": {fmt.Errorf("resolve: %w", engine.ErrExploreAccount), tools.ExploreFailure{Class: tools.ExploreFailAccountGone}, true},
		"5xx":             {typed(503, "http_503", 0), tools.ExploreFailure{}, false},
		"400":             {typed(400, "http_400", 0), tools.ExploreFailure{}, false},
		"network":         {&harness.ProviderError{Class: "network", Err: errors.New("dial tcp: connection refused")}, tools.ExploreFailure{}, false},
		// Words that look like a limit or a refusal, with no type behind them.
		"plain text": {errors.New("429 usage limit reached, 403 permission denied, quota"), tools.ExploreFailure{}, false},
		"nil":        {nil, tools.ExploreFailure{}, false},
	} {
		got, ok := exploreFailureFromError(tc.err)
		if ok != tc.ok || got != tc.want {
			t.Errorf("%s: %+v %v, beklenen %+v %v", name, got, ok, tc.want, tc.ok)
		}
	}
	reset := time.Now().Add(40 * time.Minute)
	got, ok := exploreFailureFromEvent(router.StreamEvent{Type: "error", Code: router.CodeUsageLimit, ErrorClass: harness.FailoverQuotaExhausted, RetryAt: reset, RetrySource: router.RetrySourceProvider})
	if !ok || got.Class != harness.FailoverQuotaExhausted || got.RetryAfter < 39*time.Minute || got.RetryAfter > 40*time.Minute {
		t.Errorf("sınır olayı: %+v %v", got, ok)
	}
	if got, _ := exploreFailureFromEvent(router.StreamEvent{Type: "error", Code: router.CodeUsageLimit, RetryAt: reset, RetrySource: router.RetrySourceEstimate}); got.RetryAfter != 0 || got.Class != harness.FailoverRateLimited {
		t.Errorf("tahmini süre sunucu ipucu sayıldı: %+v", got)
	}
	if got, ok := exploreFailureFromEvent(router.StreamEvent{Type: "error", Code: "authentication_failed"}); !ok || got.Class != harness.FailoverAuth {
		t.Errorf("kimlik olayı: %+v %v", got, ok)
	}
	for _, ev := range []router.StreamEvent{
		{Type: "error", Message: "usage limit reached 429 403"},
		{Type: "text", Code: router.CodeUsageLimit},
		{Type: "error", Code: "boom"},
	} {
		if got, ok := exploreFailureFromEvent(ev); ok {
			t.Errorf("sınıflanmamalıydı: %+v -> %+v", ev, got)
		}
	}
}

// The cooldown an Explore failure puts on an account is the rule a native chat's
// account failure has: the server's hint (capped), else the class's.
func TestExploreCooldownFollowsTheNativeRule(t *testing.T) {
	f := newRoomHarnessFixture(t, "http://unused.test", "http://unused.test")
	f.deps.Router = prefixRouter(t, &goalBridgeCLI{})
	f.deps.EnableExplore()
	failed := f.deps.Engine.Explore.AccountFailed
	until := func(id string) time.Duration {
		at, ok := f.deps.Router.AccountCooldown(id)
		if !ok {
			return 0
		}
		return time.Until(at)
	}
	failed("claude-1", tools.ExploreFailure{Class: tools.ExploreFailQuotaExhausted, RetryAfter: 90 * time.Minute})
	if d := until("claude-1"); d < 89*time.Minute || d > 90*time.Minute {
		t.Errorf("sunucu ipucuna saygı yok: %v", d)
	}
	failed("codex-1", tools.ExploreFailure{Class: tools.ExploreFailAuth})
	if d := until("codex-1"); d < 29*time.Minute || d > 30*time.Minute {
		t.Errorf("kimlik hatası sert soğutma almadı: %v", d)
	}
	failed("gemini-1", tools.ExploreFailure{Class: tools.ExploreFailAccountGone})
	if d := until("gemini-1"); d != 0 {
		t.Errorf("hesabı kalmayan soğutuldu: %v", d)
	}
}

// A real agent called explore-<something> is an ordinary agent in the gateway too.
func TestExploreRealAgentIsOrdinaryInTheGateway(t *testing.T) {
	f := newRoomHarnessFixture(t, "http://unused.test", "http://unused.test")
	ctx := context.Background()
	if err := f.deps.Engine.Agents.Add(agents.Agent{ID: "explore-real", Name: "Gezgin", Brand: "ollama", Engine: agents.EngineNative, AccountID: "ollama-coder"}); err != nil {
		t.Fatal(err)
	}
	f.deps.EnableExplore()
	if err := rejectExploreAgentID(f.deps, "explore-real"); err != nil {
		t.Fatalf("gerçek ajan reddedildi: %v", err)
	}
	if err := rejectExploreAgentID(f.deps, "explore-0123456789"); err == nil {
		t.Fatal("uydurma kimlik kabul edildi")
	}
	if stale, _ := f.deps.abandonStaleExplore(ctx, unmarkedRoomCmd("explore-real", "x"), "x"); stale {
		t.Fatal("gerçek ajanın turu bayat arama sayıldı")
	}
	if got := f.deps.deliveryName("explore-real"); got != "Gezgin" {
		t.Fatalf("ad = %q", got)
	}
	// Its result wakes the chat like any sub-agent's, and it gets a reminder turn.
	roomID, session := seatedExploreWorker(t, f, "explore-real")
	if _, err := f.deps.Engine.Room.CompleteResult(ctx, roomID, "explore-real", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if pend, err := f.deps.Engine.Room.UncollectedResults(ctx); err != nil || len(pend) != 1 || pend[0].Result.AgentID != "explore-real" {
		t.Fatalf("gerçek ajanın sonucu uyandırmalıydı: %v %v", pend, err)
	}
	_ = session
	// The bridge's mediation skip follows the turn's mark (TestExploreMediationSkipFollowsTheMark).
	deps := &engine.Deps{Agents: f.deps.Engine.Agents, Skills: skills.New(), MediationCanaryAgentIDs: map[string]bool{"*": true}}
	if !canaryListed(deps, "explore-real", "claude") {
		t.Fatal("gerçek ajanın aracılık denetimi atlandı")
	}
}

// A Claude search worker's turn: the process gets the isolation arguments and the
// variable that stops CLAUDE.md loading, a normal Claude participant neither; a
// limit and a refused credential are classified from the CLI's own typed signals
// (the router's structured usage limit, authentication_failed).
func TestExploreClaudeWorkerTurnIsIsolatedAndItsFailureClassified(t *testing.T) {
	for _, tc := range []struct{ end, class string }{{"limit", tools.ExploreFailRateLimited}, {"auth", tools.ExploreFailAuth}} {
		t.Run(tc.end, func(t *testing.T) {
			f := newDeliveryFixture(t)
			f.deps.EnableExplore()
			ctx := context.Background()
			workerID, roomID := "explore-1a2b3c4d5e", "rm-explore"
			if _, err := f.rooms.CreateRoomFrom(ctx, room.OriginChat, roomID, "pilot", "chat-explore", f.workDir, 10, 5); err != nil {
				t.Fatal(err)
			}
			session := room.SessionIDFor(roomID, workerID)
			if _, err := f.rooms.Invite(ctx, roomID, workerID, session, "Arama: x"); err != nil {
				t.Fatal(err)
			}
			schema, _ := tools.ExploreResultSchema()
			if err := f.rooms.DeclareResultFor(ctx, roomID, workerID, schema, "h", "ref"); err != nil {
				t.Fatal(err)
			}
			gate := f.deps.exploreGate()
			gate.MarkLive(session)
			f.cli.queue(goalBridgeTurn{end: tc.end})
			body := harnessStreamRequest{AgentID: workerID, AccountID: "claude-1", Model: "claude-haiku-5-5", SessionID: session,
				CommandID: "cmd-x", TurnID: "turn-x", Prompt: "find", WorkDir: f.workDir, MaxTurns: 10}
			cmd := markedExploreCmd(workerID, session)
			cmd.ID, cmd.Payload = "cmd-x", mustJSON(body)
			<-f.attempt(t, cmd, 1, 1)
			got, ok := gate.Failure(session)
			if !ok || got.Class != tc.class {
				t.Fatalf("sınıf %+v (%v), beklenen %s", got, ok, tc.class)
			}
			args := f.cli.runArgs()
			envs := f.cli.runEnvs()
			if len(args) != 1 || len(envs) != 1 {
				t.Fatalf("CLI %d kez çalıştı", len(args))
			}
			if !slicesContainsPair(args[0], "--setting-sources", "") || !slices.Contains(args[0], "--disable-slash-commands") {
				t.Fatalf("yalıtım argümanları yok: %q", args[0])
			}
			if !slices.Contains(envs[0], "CLAUDE_CODE_DISABLE_CLAUDE_MDS=1") {
				t.Fatalf("CLAUDE.md yüklemesi kapatılmadı: %q", envs[0])
			}
		})
	}
	// A normal Claude participant gets neither.
	f := newDeliveryFixture(t)
	f.deps.EnableExplore()
	f.cli.queue(goalBridgeTurn{})
	f.run(t, "brand:claude", "t-normal")
	args, envs := f.cli.runArgs(), f.cli.runEnvs()
	if len(args) != 1 || slices.Contains(args[0], "--setting-sources") || slices.Contains(envs[0], "CLAUDE_CODE_DISABLE_CLAUDE_MDS=1") {
		t.Fatalf("normal Claude turuna yalıtım verildi: %q %q", args, envs)
	}
}

// A native (local) worker whose provider refuses its credential ends on a typed
// ProviderError; the class reaches the Explore call, a plain 400 does not.
func TestExploreNativeWorkerFailureClassReachesTheGate(t *testing.T) {
	for _, tc := range []struct {
		status int
		class  string
	}{{http.StatusUnauthorized, tools.ExploreFailAuth}, {http.StatusBadRequest, ""}} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "refused", tc.status)
		}))
		f := newRoomHarnessFixture(t, server.URL, server.URL)
		f.deps.EnableExplore()
		workerID := "explore-7788990011"
		_, session := seatedExploreWorker(t, f, workerID)
		gate := f.deps.exploreGate()
		gate.MarkLive(session)
		body := harnessStreamRequest{AgentID: workerID, AccountID: "ollama-coder", Model: "qwen3:8b", SessionID: session,
			CommandID: "cmd-n", TurnID: "turn-n", Prompt: "find", WorkDir: f.workDir, MaxTurns: 10}
		cmd := markedExploreCmd(workerID, session)
		cmd.ID, cmd.Payload = "cmd-n", mustJSON(body)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		err := f.deps.executeQueuedTurn(ctx, cmd, sessionworker.Attempt{Number: 1, Max: 1})
		cancel()
		server.Close()
		if err == nil {
			t.Fatalf("%d: tur hatasız bitti", tc.status)
		}
		got, ok := gate.Failure(session)
		if tc.class == "" {
			if ok {
				t.Fatalf("%d sınıflandı: %+v", tc.status, got)
			}
			continue
		}
		if !ok || got.Class != tc.class {
			t.Fatalf("%d: sınıf %+v (%v), beklenen %s", tc.status, got, ok, tc.class)
		}
	}
}

func slicesContainsPair(args []string, flag, value string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag && args[i+1] == value {
			return true
		}
	}
	return false
}

var _ = sessionlog.NewID
