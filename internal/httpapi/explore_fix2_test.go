package httpapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/sessionworker"
	"amadeus/internal/harness/tools"
	"amadeus/internal/skills"
)

// H6.3a review round 2: whether a queued turn is a search worker's comes from the
// mark the gateway wrote on the command, never from the agent table, so it is the
// same at every point of the turn, and an HTTP caller cannot write it.

// markedExploreCmd is a queued worker turn as exploreDispatcher writes it.
func markedExploreCmd(agentID, session string) sessionlog.Command {
	return sessionlog.Command{
		SessionID: session, Type: "turn.start", ActorKind: sessionlog.ActorServer, ActorID: agentID,
		Origin: exploreOrigin(),
	}
}

// unmarkedRoomCmd is an ordinary room delivery to an agent.
func unmarkedRoomCmd(agentID, session string) sessionlog.Command {
	return sessionlog.Command{
		SessionID: session, Type: "turn.start", ActorKind: sessionlog.ActorServer, ActorID: agentID,
		Origin: mustJSON(map[string]any{"transport": "room"}),
	}
}

// Only exploreDispatcher writes the mark. The same worker-shaped command from an
// HTTP origin, from a client actor, or with the mark smuggled into the payload,
// is not a worker's.
func TestExploreMarkIsWrittenByTheDispatcherOnly(t *testing.T) {
	f := newRoomHarnessFixture(t, "http://unused.test", "http://unused.test")
	f.deps.EnableExplore()
	ctx := context.Background()
	workerID := "explore-aabbccdd01"
	roomID, session := seatedExploreWorker(t, f, workerID)
	disp := exploreDispatcher{events: f.deps.Events, deps: f.deps}
	if err := disp.DispatchExplore(ctx, tools.ExploreDispatch{
		Key: "explore:" + roomID + ":" + workerID, AgentID: workerID, SessionID: session, WorkDir: f.workDir,
		Prompt: "find", AccountID: "ollama-coder", Model: "qwen3:8b", MaxTurns: 10,
	}); err != nil {
		t.Fatal(err)
	}
	queued, err := f.deps.Events.QueuedTurnCommands(ctx, session)
	if err != nil || len(queued) != 1 {
		t.Fatalf("kuyruk: %v %v", queued, err)
	}
	if !isExploreCommand(queued[0].Command) {
		t.Fatalf("dağıtıcının yazdığı tur işaretli değil: %s", queued[0].Command.Origin)
	}

	forged := markedExploreCmd(workerID, session)
	forged.ActorKind = sessionlog.ActorClient
	if isExploreCommand(forged) {
		t.Fatal("istemci aktörlü komut işaretli sayıldı")
	}
	httpOrigin := markedExploreCmd(workerID, session)
	httpOrigin.Origin = mustJSON(map[string]any{"transport": "http"})
	if isExploreCommand(httpOrigin) {
		t.Fatal("http kökenli komut işaretli sayıldı")
	}
	smuggled := httpOrigin
	smuggled.Payload = mustJSON(map[string]any{"explore": true, "origin": map[string]any{"explore": true}, "agent_id": workerID})
	if isExploreCommand(smuggled) {
		t.Fatal("yüke konan işaret sayıldı")
	}
	if isExploreCommand(sessionlog.Command{}) || isExploreCommand(unmarkedRoomCmd("coder", "s")) {
		t.Fatal("işaretsiz komut işaretli sayıldı")
	}
}

// What the HTTP routes enqueue never carries the mark, whatever the body says.
func TestExploreHTTPEnqueueNeverCarriesTheMark(t *testing.T) {
	f := newRoomHarnessFixture(t, "http://unused.test", "http://unused.test")
	f.deps.EnableExplore()
	body := `{"prompt":"x","session_id":"s-http","agent_id":"ollama-coder-agent","workdir":"` + f.workDir + `","explore":true,"explore_worker":true,"origin":{"transport":"room","explore":true}}`
	_ = f.do(t, http.MethodPost, "/v1/harness/turns", body)
	items, _ := f.deps.Events.QueuedTurnCommands(context.Background(), "s-http")
	for _, it := range items {
		if isExploreCommand(it.Command) {
			t.Fatalf("HTTP ile kuyruğa giren komut işaretli: %s", it.Command.Origin)
		}
	}
	// And an explore- id is refused at the door when no agent record has it.
	w := f.do(t, http.MethodPost, "/v1/harness/turns", `{"prompt":"x","session_id":"s-http2","agent_id":"explore-1234567890","workdir":"`+f.workDir+`","explore":true}`)
	if w.Code < 400 || w.Code >= 500 {
		t.Fatalf("explore kimliği HTTP'den kabul edildi: %d %s", w.Code, w.Body.String())
	}
}

// The restart cleanup closes only marked turns: a real agent that happens to be
// called explore-x and has an open job is not mistaken for a leftover when its
// record is gone, and a marked worker is still closed when a real agent with its
// id showed up meanwhile.
func TestExploreRestartCleanupClosesMarkedTurnsOnly(t *testing.T) {
	f := newRoomHarnessFixture(t, "http://unused.test", "http://unused.test")
	f.deps.EnableExplore()
	ctx := context.Background()

	// A real agent explore-real has an open result; its record is deleted.
	if err := f.deps.Engine.Agents.Add(agents.Agent{ID: "explore-real9", Name: "Gezgin", Brand: "ollama", Engine: agents.EngineNative, AccountID: "ollama-coder"}); err != nil {
		t.Fatal(err)
	}
	realRoom, realSession := seatedExploreWorker(t, f, "explore-real9")
	if err := f.deps.Engine.Agents.Remove("explore-real9"); err != nil {
		t.Fatal(err)
	}
	if stale, err := f.deps.abandonStaleExplore(ctx, unmarkedRoomCmd("explore-real9", realSession), realSession); stale || err != nil {
		t.Fatalf("gerçek ajanın açık işi Explore artığı sanıldı: %v %v", stale, err)
	}
	if row, _, _ := f.deps.Engine.Room.ResultFor(ctx, realRoom, "explore-real9"); row.Status != room.ResultPending {
		t.Fatalf("gerçek ajanın sonucu kapatıldı: %+v", row)
	}

	// A marked worker; a real agent with the same id is added after it was queued.
	workerID := "explore-late77aa88"
	roomID, session := seatedExploreWorker(t, f, workerID)
	if err := f.deps.Engine.Agents.Add(agents.Agent{ID: workerID, Name: "Sonradan", Brand: "ollama", Engine: agents.EngineNative, AccountID: "ollama-coder"}); err != nil {
		t.Fatal(err)
	}
	stale, err := f.deps.abandonStaleExplore(ctx, markedExploreCmd(workerID, session), session)
	if !stale || err == nil || !sessionworker.IsPermanent(err) {
		t.Fatalf("işaretli bayat işçi kapatılmadı: %v %v", stale, err)
	}
	if row, _, _ := f.deps.Engine.Room.ResultFor(ctx, roomID, workerID); row.Status == room.ResultPending {
		t.Fatalf("işaretli işçinin sonucu açık kaldı: %+v", row)
	}
}

// A marked worker turn runs as a worker even when a real agent record with its id
// appeared after it was queued: the model is offered the worker's tools and no
// others.
func TestExploreMarkedTurnKeepsWorkerToolsWhenARealAgentAppearsLater(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		mu.Unlock()
		http.Error(w, "stop here", http.StatusBadRequest)
	}))
	defer server.Close()
	f := newRoomHarnessFixture(t, server.URL, server.URL)
	f.deps.EnableExplore()
	workerID := "explore-9988776655"
	_, session := seatedExploreWorker(t, f, workerID)
	f.deps.exploreGate().MarkLive(session)
	if err := f.deps.Engine.Agents.Add(agents.Agent{ID: workerID, Name: "Gerçek", Brand: "ollama", Engine: agents.EngineNative, AccountID: "ollama-coder"}); err != nil {
		t.Fatal(err)
	}
	body := harnessStreamRequest{AgentID: workerID, AccountID: "ollama-coder", Model: "qwen3:8b", SessionID: session,
		CommandID: "cmd-late", TurnID: "turn-late", Prompt: "find", WorkDir: f.workDir, MaxTurns: 10}
	cmd := markedExploreCmd(workerID, session)
	cmd.ID, cmd.Payload = "cmd-late", mustJSON(body)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_ = f.deps.executeQueuedTurn(ctx, cmd, sessionworker.Attempt{Number: 1, Max: 1})
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) == 0 {
		t.Fatal("sağlayıcıya istek gitmedi: tur işçi olarak kurulmadı")
	}
	// The first request may be a model probe: judge every body the provider got.
	all := strings.Join(bodies, "\n")
	for _, name := range []string{tools.ToolBash, tools.ToolWrite, tools.ToolEdit, "SendMessage", "InviteAgent", "WebFetch", "TodoWrite"} {
		if strings.Contains(all, `"`+name+`"`) {
			t.Fatalf("işçiye %s araç verildi: %s", name, all)
		}
	}
	if !strings.Contains(all, `"`+tools.ToolReturnResult+`"`) {
		t.Fatalf("işçi ReturnResult almadı: %s", all)
	}
}

// StopSession answers (true, nil) when its wait ran out with the turn still
// running; SessionIdle is the live state that tells the two apart.
func TestExploreSessionIdleSeesATurnThatOutlivedTheStopWait(t *testing.T) {
	f := newDeliveryFixture(t)
	session := f.session("coder")
	if !f.deps.SessionIdle(context.Background(), session) {
		t.Fatal("hiçbir şey çalışmazken oturum boşta görünmüyor")
	}
	// A turn that does not end when asked to: the session stays in the running set.
	f.deps.runningMu.Lock()
	if f.deps.running == nil {
		f.deps.running = map[string]struct{}{}
	}
	f.deps.running[session] = struct{}{}
	f.deps.runningMu.Unlock()
	f.queueTurn(t, "coder", "next job") // something for StopSession to cancel
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	stopped, err := f.deps.StopSession(ctx, session)
	if err != nil || !stopped {
		t.Fatalf("StopSession = %v, %v: bekleme dolunca (true, nil) bekleniyordu", stopped, err)
	}
	if f.deps.SessionIdle(context.Background(), session) {
		t.Fatal("durdurma beklemesi dolup tur sürerken oturum boşta göründü")
	}
	f.deps.runningMu.Lock()
	delete(f.deps.running, session)
	f.deps.runningMu.Unlock()
	if !f.deps.SessionIdle(context.Background(), session) {
		t.Fatal("tur bitti ama oturum boşta görünmüyor")
	}
}

// The mediation skip for a worker follows the turn's mark, not the agent table.
func TestExploreMediationSkipFollowsTheMark(t *testing.T) {
	f := newRoomHarnessFixture(t, "http://unused.test", "http://unused.test")
	f.deps.EnableExplore()
	id := "explore-5544332211"
	if err := f.deps.Engine.Agents.Add(agents.Agent{ID: id, Name: "Sonradan", Brand: "claude", Engine: agents.EngineCLI}); err != nil {
		t.Fatal(err)
	}
	deps := &engine.Deps{Agents: f.deps.Engine.Agents, Skills: skills.New(), MediationCanaryAgentIDs: map[string]bool{"*": true}, MediationAuditPath: ""}
	// A marked worker: no mediation, though the table now has a record for the id.
	if m, _, err := prepareMediation(context.Background(), deps, engine.Request{AgentID: id, ExploreWorker: true}, "claude"); m != nil || err != nil {
		t.Fatalf("işaretli işçi için aracılık kuruldu: %v %v", m, err)
	}
	// Unmarked, the same id is a real agent and gets its mediation (and the
	// missing audit path is the loud error the canary rule gives).
	if _, _, err := prepareMediation(context.Background(), deps, engine.Request{AgentID: id}, "claude"); err == nil {
		t.Fatal("gerçek ajanın aracılığı atlandı")
	}
}
