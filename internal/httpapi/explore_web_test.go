package httpapi

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/gwtemp"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
	"amadeus/internal/knowledgegraph"
)

// H3.5a: the gateway's side of Explore's internet search: the mark on the queued
// command, the Claude worker's argv and directory, the restart cleanup and the
// graph refresh a web worker must not trigger.

const exploreWebResult = `{"summary":"Go 1.24 shipped.","sources":[{"url":"https://go.dev/doc/go1.24","title":"Go 1.24","quote":"Go 1.24 is released","note":"official"}],"not_found":[],"searched":"go 1.24"}`

func markedExploreWebCmd(agentID, session string) sessionlog.Command {
	return sessionlog.Command{
		SessionID: session, Type: "turn.start", ActorKind: sessionlog.ActorServer, ActorID: agentID,
		Origin: exploreWebOrigin(),
	}
}

// webTempDir makes the kind of directory the Explore tool gives a web worker.
func webTempDir(t *testing.T) string {
	t.Helper()
	t.Setenv("TMPDIR", t.TempDir())
	parent, err := gwtemp.Dir()
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(parent, "explore-web-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

type webWorkerRun struct {
	f         *deliveryFixture
	roomID    string
	session   string
	workerID  string
	dir       string
	args      []string
	workDirs  []string
	envs      [][]string
	toolsSeen []string
}

// runClaudeWebWorker runs one marked web worker turn on the fake Claude CLI, which
// hands in result through ReturnResult over the real bridge.
func runClaudeWebWorker(t *testing.T, result string) *webWorkerRun {
	t.Helper()
	f := newDeliveryFixture(t)
	f.deps.EnableExplore()
	f.deps.EnableExploreWeb()
	dir := webTempDir(t)
	ctx := context.Background()
	workerID, roomID := "explore-9f8e7d6c5b", "rm-explore-web"
	if _, err := f.rooms.CreateRoomFrom(ctx, room.OriginChat, roomID, "pilot", "chat-explore-web", f.workDir, 10, 5); err != nil {
		t.Fatal(err)
	}
	session := room.SessionIDFor(roomID, workerID)
	if _, err := f.rooms.Invite(ctx, roomID, workerID, session, "Arama: x"); err != nil {
		t.Fatal(err)
	}
	schema, err := tools.ExploreWebResultSchema()
	if err != nil {
		t.Fatal(err)
	}
	if err := f.rooms.DeclareResultFor(ctx, roomID, workerID, schema, "h", "ref"); err != nil {
		t.Fatal(err)
	}
	f.deps.exploreGate().MarkLive(session)
	turn := goalBridgeTurn{input: 100, output: 40}
	if result != "" {
		turn.calls = []goalBridgeCall{{name: "ReturnResult", input: result}}
	}
	f.cli.queue(turn)
	body := harnessStreamRequest{AgentID: workerID, AccountID: "claude-1", Model: "claude-haiku-5-5", SessionID: session,
		CommandID: "cmd-w", TurnID: "turn-w", Prompt: "find", WorkDir: dir, MaxTurns: 10}
	cmd := markedExploreWebCmd(workerID, session)
	cmd.ID, cmd.Payload = "cmd-w", mustJSON(body)
	<-f.attempt(t, cmd, 1, 1)
	runs := f.cli.runArgs()
	if len(runs) != 1 {
		t.Fatalf("CLI %d kez çalıştı", len(runs))
	}
	lists, _ := f.cli.offered()
	run := &webWorkerRun{f: f, roomID: roomID, session: session, workerID: workerID, dir: dir, args: maskConfigPath(runs[0]),
		workDirs: f.cli.runWorkDirs(), envs: f.cli.runEnvs()}
	if len(lists) == 1 {
		run.toolsSeen = lists[0]
	}
	return run
}

func TestExploreWebWorkerClaudeArgsAreExact(t *testing.T) {
	run := runClaudeWebWorker(t, exploreWebResult)
	got := run.args
	flags := map[string][]string{}
	var cur string
	for _, a := range got {
		if strings.HasPrefix(a, "--") {
			cur = a
			if _, ok := flags[cur]; !ok {
				flags[cur] = nil
			}
			continue
		}
		flags[cur] = append(flags[cur], a)
	}
	if !reflect.DeepEqual(flags["--tools"], []string{"WebSearch"}) {
		t.Fatalf("--tools %q: yalnız WebSearch olmalı\n%q", flags["--tools"], got)
	}
	if !reflect.DeepEqual(flags["--allowedTools"], []string{"WebSearch", "mcp__amadeus__WebFetch", "mcp__amadeus__ReturnResult"}) {
		t.Fatalf("--allowedTools %q", flags["--allowedTools"])
	}
	if slices.Contains(flags["--disallowedTools"], "WebSearch") {
		t.Fatal("ret listesi WebSearch'i kapatıyor")
	}
	for _, must := range []string{"WebFetch", "Read", "Bash", "Write", "Edit", "Glob", "Grep"} {
		if !slices.Contains(flags["--disallowedTools"], must) {
			t.Fatalf("CLI'nin %s aracı kapalı değil", must)
		}
	}
	if _, ok := flags["--add-dir"]; ok {
		t.Fatal("--add-dir var")
	}
	// The same isolation the project worker has, and the same model.
	if !reflect.DeepEqual(flags["--setting-sources"], []string{""}) || flags["--no-chrome"] != nil || !slices.Contains(got, "--no-chrome") ||
		!slices.Contains(got, "--disable-slash-commands") {
		t.Fatalf("yalıtım argümanları: %q", got)
	}
	if !reflect.DeepEqual(flags["--model"], []string{"claude-haiku-5-5"}) {
		t.Fatalf("model %q", flags["--model"])
	}
	// The exact set of flags: nothing the project worker does not also have, but the two tool lists.
	var names []string
	for f := range flags {
		names = append(names, f)
	}
	slices.Sort(names)
	want := []string{"--allowedTools", "--disable-slash-commands", "--disallowedTools", "--mcp-config", "--model", "--no-chrome", "--no-session-persistence", "--setting-sources", "--settings", "--strict-mcp-config", "--tools"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("bayraklar %v, beklenen %v", names, want)
	}
	// The project worker's own list (the golden) differs from it only in the two
	// tool lists: the deny-list loses WebSearch, --tools and --allowedTools change.
	golden, err := os.ReadFile(exploreArgsGoldenPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(golden), "--tools\nWebSearch") {
		t.Fatal("proje işçisi WebSearch aldı")
	}
}

func TestExploreWebWorkerRunsInItsEmptyDirAndSeesOnlyItsTools(t *testing.T) {
	run := runClaudeWebWorker(t, exploreWebResult)
	if len(run.workDirs) != 1 || run.workDirs[0] != run.dir {
		t.Fatalf("çalışma dizini %v, beklenen %s", run.workDirs, run.dir)
	}
	if strings.HasPrefix(run.dir, run.f.workDir) {
		t.Fatal("çalışma dizini proje içinde")
	}
	want := tools.ExploreWebWorkerToolNames()
	got := slices.Clone(run.toolsSeen)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("köprünün sunduğu araçlar %v, beklenen %v", got, want)
	}
	if !slices.Contains(run.envs[0], "CLAUDE_CODE_DISABLE_CLAUDE_MDS=1") {
		t.Fatalf("CLAUDE.md yüklemesi kapatılmadı: %q", run.envs[0])
	}
	ctx := context.Background()
	row, found, err := run.f.rooms.ResultFor(ctx, run.roomID, run.workerID)
	if err != nil || !found || row.Status != room.ResultOK {
		t.Fatalf("sonuç satırı: %v %v %+v", err, found, row)
	}
	var res struct {
		Sources []struct {
			URL string `json:"url"`
		} `json:"sources"`
	}
	if err := json.Unmarshal(row.Value, &res); err != nil || len(res.Sources) != 1 {
		t.Fatalf("sonuç: %v %s", err, row.Value)
	}
}

// The worker has no way to read the project: the bridge refuses a Read call.
func TestExploreWebWorkerBridgeRefusesProjectTools(t *testing.T) {
	f := newDeliveryFixture(t)
	f.deps.EnableExplore()
	f.deps.EnableExploreWeb()
	dir := webTempDir(t)
	ctx := context.Background()
	workerID, roomID := "explore-0a1b2c3d4e", "rm-explore-web2"
	if _, err := f.rooms.CreateRoomFrom(ctx, room.OriginChat, roomID, "pilot", "chat-explore-web2", f.workDir, 10, 5); err != nil {
		t.Fatal(err)
	}
	session := room.SessionIDFor(roomID, workerID)
	if _, err := f.rooms.Invite(ctx, roomID, workerID, session, "Arama: x"); err != nil {
		t.Fatal(err)
	}
	schema, _ := tools.ExploreWebResultSchema()
	if err := f.rooms.DeclareResultFor(ctx, roomID, workerID, schema, "h", "ref"); err != nil {
		t.Fatal(err)
	}
	f.deps.exploreGate().MarkLive(session)
	results := &callResults{}
	f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{
		{name: "Read", input: `{"path":"` + filepath.Join(f.workDir, "a.txt") + `"}`},
		{name: "Bash", input: `{"command":"ls"}`},
	}, afterCall: results.record})
	body := harnessStreamRequest{AgentID: workerID, AccountID: "claude-1", Model: "claude-haiku-5-5", SessionID: session,
		CommandID: "cmd-w2", TurnID: "turn-w2", Prompt: "find", WorkDir: dir, MaxTurns: 10}
	cmd := markedExploreWebCmd(workerID, session)
	cmd.ID, cmd.Payload = "cmd-w2", mustJSON(body)
	<-f.attempt(t, cmd, 1, 1)
	if results.count() != 2 {
		t.Fatalf("%d çağrı yapıldı", results.count())
	}
	events, err := f.deps.Events.After(ctx, session, 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	completed := 0
	for _, e := range events {
		if e.Type != sessionlog.ToolCompleted {
			continue
		}
		completed++
		var p struct {
			IsError bool   `json:"is_error"`
			Output  string `json:"output"`
		}
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			t.Fatal(err)
		}
		if !p.IsError || strings.Contains(p.Output, "alpha") {
			t.Fatalf("proje aracı çağrısı reddedilmedi: %s", e.Payload)
		}
	}
	if completed != 2 {
		t.Fatalf("%d tool.completed olayı", completed)
	}
}

type callResults struct {
	mu sync.Mutex
	n  int
}

func (c *callResults) record(int) { c.mu.Lock(); c.n++; c.mu.Unlock() }
func (c *callResults) count() int { c.mu.Lock(); defer c.mu.Unlock(); return c.n }

func TestExploreWebMarkIsTheDispatchersOnly(t *testing.T) {
	f := newRoomHarnessFixture(t, "http://unused.test", "http://unused.test")
	f.deps.EnableExplore()
	f.deps.EnableExploreWeb()
	ctx := context.Background()
	workerID := "explore-aabbccdd02"
	roomID, session := seatedExploreWorker(t, f, workerID)
	disp := exploreDispatcher{events: f.deps.Events, deps: f.deps}
	if err := disp.DispatchExplore(ctx, tools.ExploreDispatch{
		Key: "explore:" + roomID + ":" + workerID, AgentID: workerID, SessionID: session, WorkDir: f.workDir,
		Prompt: "find", AccountID: "claude-1", Model: "claude-haiku-5-5", MaxTurns: 10, Where: tools.ExploreWhereWeb,
	}); err != nil {
		t.Fatal(err)
	}
	queued, err := f.deps.Events.QueuedTurnCommands(ctx, session)
	if err != nil || len(queued) != 1 {
		t.Fatalf("kuyruk: %v %v", queued, err)
	}
	if !isExploreCommand(queued[0].Command) || !isExploreWebCommand(queued[0].Command) {
		t.Fatalf("web işareti yazılmadı: %s", queued[0].Command.Origin)
	}
	// A project worker's command is a worker's but not a web worker's.
	if isExploreWebCommand(markedExploreCmd(workerID, session)) {
		t.Fatal("proje işçisi web sayıldı")
	}
	// The mark alone is not enough, and an origin or payload a caller shaped is no mark.
	for name, cmd := range map[string]sessionlog.Command{
		"client actor": {SessionID: session, Type: "turn.start", ActorKind: sessionlog.ActorClient, ActorID: workerID, Origin: exploreWebOrigin()},
		"http origin":  {SessionID: session, Type: "turn.start", ActorKind: sessionlog.ActorServer, ActorID: workerID, Origin: mustJSON(map[string]any{"transport": "http", "explore": true, "where": "web"})},
		"no explore":   {SessionID: session, Type: "turn.start", ActorKind: sessionlog.ActorServer, ActorID: workerID, Origin: mustJSON(map[string]any{"transport": "room", "where": "web"})},
		"in payload":   {SessionID: session, Type: "turn.start", ActorKind: sessionlog.ActorServer, ActorID: workerID, Origin: exploreOrigin(), Payload: mustJSON(map[string]any{"where": "web", "explore_web": true})},
	} {
		if isExploreWebCommand(cmd) {
			t.Fatalf("%s: web işareti kabul edildi", name)
		}
	}
}

// A restart leaves a half finished web turn's directory behind: closing the stale
// turn removes it, and only a directory of that kind.
func TestExploreWebRestartRemovesTheWorkersDirectory(t *testing.T) {
	f := newRoomHarnessFixture(t, "http://unused.test", "http://unused.test")
	f.deps.EnableExplore()
	f.deps.EnableExploreWeb()
	ctx := context.Background()
	dir := webTempDir(t)
	other := filepath.Join(t.TempDir(), "explore-web-looks-alike")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		workerID, work string
		removed        bool
	}{{"explore-aabbccdd03", dir, true}, {"explore-aabbccdd04", other, false}, {"explore-aabbccdd05", f.workDir, false}} {
		_, session := seatedExploreWorker(t, f, tc.workerID)
		cmd := markedExploreWebCmd(tc.workerID, session)
		cmd.Payload = mustJSON(harnessStreamRequest{AgentID: tc.workerID, SessionID: session, WorkDir: tc.work})
		if abandoned, _ := f.deps.abandonStaleExplore(ctx, cmd, session); !abandoned {
			t.Fatalf("%s: bayat tur kapatılmadı", tc.workerID)
		}
		_, err := os.Stat(tc.work)
		if gone := os.IsNotExist(err); gone != tc.removed {
			t.Fatalf("%s: dizin silindi=%v, beklenen %v", tc.work, gone, tc.removed)
		}
	}
}

type refreshCountingGraph struct {
	fakeHarnessKnowledgeGraph
	mu    sync.Mutex
	paths []string
}

func (g *refreshCountingGraph) Refresh(_ context.Context, workDir string) (knowledgegraph.Freshness, error) {
	g.mu.Lock()
	g.paths = append(g.paths, workDir)
	g.mu.Unlock()
	return knowledgegraph.Freshness{Mode: "incremental"}, nil
}

func (g *refreshCountingGraph) seen() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.paths...)
}

func TestExploreWebWorkerDoesNotRefreshTheKnowledgeGraph(t *testing.T) {
	f := newDeliveryFixture(t)
	graph := &refreshCountingGraph{}
	f.deps.Engine.KnowledgeGraph = graph
	f.deps.EnableExplore()
	f.deps.EnableExploreWeb()
	dir := webTempDir(t)
	ctx := context.Background()
	workerID, roomID := "explore-1f2e3d4c5b", "rm-explore-web3"
	if _, err := f.rooms.CreateRoomFrom(ctx, room.OriginChat, roomID, "pilot", "chat-explore-web3", f.workDir, 10, 5); err != nil {
		t.Fatal(err)
	}
	session := room.SessionIDFor(roomID, workerID)
	if _, err := f.rooms.Invite(ctx, roomID, workerID, session, "Arama: x"); err != nil {
		t.Fatal(err)
	}
	schema, _ := tools.ExploreWebResultSchema()
	if err := f.rooms.DeclareResultFor(ctx, roomID, workerID, schema, "h", "ref"); err != nil {
		t.Fatal(err)
	}
	f.deps.exploreGate().MarkLive(session)
	f.cli.queue(goalBridgeTurn{})
	body := harnessStreamRequest{AgentID: workerID, AccountID: "claude-1", Model: "claude-haiku-5-5", SessionID: session,
		CommandID: "cmd-w3", TurnID: "turn-w3", Prompt: "find", WorkDir: dir, MaxTurns: 10}
	cmd := markedExploreWebCmd(workerID, session)
	cmd.ID, cmd.Payload = "cmd-w3", mustJSON(body)
	<-f.attempt(t, cmd, 1, 1)
	if got := graph.seen(); len(got) != 0 {
		t.Fatalf("web işçisi bilgi grafiğini boş dizinde yeniledi: %v", got)
	}
}

func TestExploreWebFlagNeedsExplore(t *testing.T) {
	f := newDeliveryFixture(t)
	f.deps.EnableExploreWeb() // Explore not enabled: nothing to turn on
	if f.deps.Engine.Explore != nil {
		t.Fatal("-explore olmadan Explore açıldı")
	}
	f.deps.EnableExplore()
	if f.deps.Engine.Explore.Web {
		t.Fatal("web kendiliğinden açıldı")
	}
	f.deps.EnableExploreWeb()
	if !f.deps.Engine.Explore.Web {
		t.Fatal("web açılmadı")
	}
}
