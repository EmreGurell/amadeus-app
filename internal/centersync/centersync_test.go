package centersync

import (
	"context"
	"errors"
	"fmt"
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
	"amadeus/internal/skills"
)

type fixture struct {
	srv          *httptest.Server
	version      atomic.Value // string
	stateCalls   atomic.Int32
	agentsResp   *agents.Table
	skillsResp   *skills.Table
	accResp      *accounts.Table
	accErr       error
	tables       Tables
	dir          string
	syncer       *Syncer
	materialized []string
	events       chan string
	logsMu       sync.Mutex
	logs         []string
}

func (f *fixture) log(format string, _ ...any) {
	// The stream goroutine logs too, so this is the one shared field.
	f.logsMu.Lock()
	defer f.logsMu.Unlock()
	f.logs = append(f.logs, format)
}

func (f *fixture) logLines() []string {
	f.logsMu.Lock()
	defer f.logsMu.Unlock()
	return append([]string(nil), f.logs...)
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{dir: t.TempDir()}
	f.version.Store("v1")
	f.events = make(chan string)
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/events/stream" {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			for {
				select {
				case frame := <-f.events:
					_, _ = w.Write([]byte(frame))
					w.(http.Flusher).Flush()
				case <-r.Context().Done():
					return
				}
			}
		}
		if r.URL.Path != "/sync/state" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.stateCalls.Add(1)
		_, _ = w.Write([]byte(`{"version":"` + f.version.Load().(string) + `","agents":{"count":1},"skills":{},"accounts":{},"agent_skills":{}}`))
	}))
	t.Cleanup(f.srv.Close)

	f.tables = Tables{Agents: agents.New(), Skills: skills.New(), Accounts: accounts.New()}
	f.agentsResp, f.skillsResp, f.accResp = agents.New(), skills.New(), accounts.New()
	fetch := Fetchers{
		Agents:   func(context.Context, string, string) (*agents.Table, error) { return f.agentsResp, nil },
		Skills:   func(context.Context, string, string) (*skills.Table, error) { return f.skillsResp, nil },
		Accounts: func(context.Context, string, string) (*accounts.Table, error) { return f.accResp, f.accErr },
	}
	paths := Paths{
		AgentsCache: filepath.Join(f.dir, "agents.cache.yaml"), SkillsCache: filepath.Join(f.dir, "skills.cache.yaml"),
		AccountsCache: filepath.Join(f.dir, "accounts.cache.yaml"), SkillsBaseDir: filepath.Join(f.dir, "skills"),
	}
	s, err := New(f.srv.URL+"/", "tok", f.tables, paths, fetch, f.log)
	if err != nil {
		t.Fatal(err)
	}
	s.materialize = func(_ context.Context, sk skills.Skill, _ string) (string, error) {
		f.materialized = append(f.materialized, sk.ID)
		return "", nil
	}
	f.syncer = s
	return f
}

func TestTickAppliesOnlyWhenVersionMoves(t *testing.T) {
	f := newFixture(t)
	_ = f.agentsResp.Add(agents.Agent{ID: "hera", Name: "Hera", Brand: "claude"})
	_ = f.skillsResp.Add(skills.Skill{ID: "sk", Name: "Sk", Type: "prompt"})
	_ = f.accResp.Add(accounts.Account{ID: "claude-1", Brand: "claude", Command: "claude", Active: true})

	f.syncer.tick(context.Background())
	if f.tables.Agents.Len() != 1 || f.tables.Skills.Len() != 1 || f.tables.Accounts.Len() != 1 {
		t.Fatalf("tables not applied: %d/%d/%d", f.tables.Agents.Len(), f.tables.Skills.Len(), f.tables.Accounts.Len())
	}
	if len(f.materialized) != 1 || f.materialized[0] != "sk" {
		t.Fatalf("materialized = %v, want [sk]", f.materialized)
	}
	for _, name := range []string{"agents.cache.yaml", "skills.cache.yaml", "accounts.cache.yaml"} {
		if _, err := os.Stat(filepath.Join(f.dir, name)); err != nil {
			t.Fatalf("cache %s not written: %v", name, err)
		}
	}

	// Same version: nothing refetched, nothing re-materialized.
	_ = f.agentsResp.Add(agents.Agent{ID: "hades", Name: "Hades", Brand: "codex"})
	f.syncer.tick(context.Background())
	if f.tables.Agents.Len() != 1 || len(f.materialized) != 1 {
		t.Fatalf("unchanged version must not apply: agents=%d materialized=%v", f.tables.Agents.Len(), f.materialized)
	}

	// Version moves: the new agent lands, the unchanged skill is not re-materialized.
	f.version.Store("v2")
	f.syncer.tick(context.Background())
	if f.tables.Agents.Len() != 2 {
		t.Fatalf("agents after v2 = %d, want 2", f.tables.Agents.Len())
	}
	if len(f.materialized) != 1 {
		t.Fatalf("unchanged skill re-materialized: %v", f.materialized)
	}

	// A changed skill is re-materialized; a removed one leaves the table.
	f.version.Store("v3")
	f.skillsResp = skills.New()
	_ = f.skillsResp.Add(skills.Skill{ID: "sk", Name: "Sk renamed", Type: "prompt"})
	f.syncer.tick(context.Background())
	if len(f.materialized) != 2 || f.materialized[1] != "sk" {
		t.Fatalf("changed skill not re-materialized: %v", f.materialized)
	}
	f.version.Store("v4")
	f.skillsResp = skills.New()
	f.syncer.tick(context.Background())
	if f.tables.Skills.Len() != 0 {
		t.Fatalf("removed skill still present: %v", f.tables.Skills.List())
	}
}

func TestApplyIsAllOrNothing(t *testing.T) {
	f := newFixture(t)
	_ = f.tables.Agents.Add(agents.Agent{ID: "old", Name: "Old", Brand: "claude"})
	_ = f.tables.Skills.Add(skills.Skill{ID: "old-sk", Name: "Old", Type: "prompt"})
	_ = f.agentsResp.Add(agents.Agent{ID: "hera", Name: "Hera", Brand: "claude"})
	_ = f.skillsResp.Add(skills.Skill{ID: "sk", Name: "Sk", Type: "prompt"})
	f.accErr = errors.New("accounts down")

	f.syncer.tick(context.Background())
	if _, ok := f.tables.Agents.Resolve("old"); !ok || f.tables.Skills.Len() != 1 {
		t.Fatalf("a failed fetch must leave every table untouched: agents=%v skills=%v", f.tables.Agents.List(), f.tables.Skills.List())
	}
	if len(f.materialized) != 0 {
		t.Fatalf("nothing may be materialized on a failed apply: %v", f.materialized)
	}
	if f.syncer.lastVersion != "" {
		t.Fatal("lastVersion must not advance on failure")
	}
	// Recovery on the next tick, same version.
	f.accErr = nil
	f.syncer.tick(context.Background())
	if _, ok := f.tables.Agents.Resolve("hera"); !ok || f.syncer.lastVersion != "v1" {
		t.Fatalf("retry did not apply: agents=%v lastVersion=%q", f.tables.Agents.List(), f.syncer.lastVersion)
	}
}

func TestStateErrorsAreLoggedNotApplied(t *testing.T) {
	f := newFixture(t)
	f.syncer.token = "wrong"
	f.syncer.tick(context.Background())
	if f.syncer.lastVersion != "" || len(f.logLines()) == 0 {
		t.Fatalf("401 must be logged and not applied: lastVersion=%q logs=%v", f.syncer.lastVersion, f.logLines())
	}
}

func TestApplyRefusesEmptyAccountRosterAndLogsDiffs(t *testing.T) {
	f := newFixture(t)
	_ = f.tables.Accounts.Add(accounts.Account{ID: "local-only", Brand: "claude", Command: "claude", Active: true})
	// Centre knows nothing: refuse, keep polling.
	f.syncer.tick(context.Background())
	if f.tables.Accounts.Len() != 1 || f.syncer.lastVersion != "" {
		t.Fatalf("empty centre roster must not wipe accounts: len=%d lastVersion=%q", f.tables.Accounts.Len(), f.syncer.lastVersion)
	}
	// Centre has a different roster: applied, and the diff is logged by id.
	_ = f.accResp.Add(accounts.Account{ID: "claude-1", Brand: "claude", Command: "claude", Active: true})
	f.syncer.tick(context.Background())
	if _, ok := f.tables.Accounts.Resolve("local-only"); ok {
		t.Fatal("centre-unknown account must be removed (centre is the authority)")
	}
	found := false
	for _, l := range f.logLines() {
		if strings.Contains(l, "hesap roster") {
			found = true
		}
	}
	if !found {
		t.Fatalf("account diff must be logged: %v", f.logLines())
	}
}

func TestRemovedSkillDirectoryIsCleanedUp(t *testing.T) {
	f := newFixture(t)
	dir := skills.MaterializedDir(f.syncer.paths.SkillsBaseDir, "gone")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = f.tables.Skills.Add(skills.Skill{ID: "gone", Name: "Gone", Type: "prompt"})
	_ = f.accResp.Add(accounts.Account{ID: "claude-1", Brand: "claude", Command: "claude", Active: true})
	f.syncer.tick(context.Background())
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("materialized dir of a removed skill must be deleted: %v", err)
	}
}

// --- Amadeus#27 6a-4: the centre's change stream ---

// streamServer serves one canned SSE body per connection and records the
// cursor each connection asked to resume from.
func streamServer(t *testing.T, bodies ...string) (*httptest.Server, *[]string) {
	t.Helper()
	var cursors []string
	conn := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/events/stream" {
			http.NotFound(w, r)
			return
		}
		cursors = append(cursors, r.URL.Query().Get("cursor"))
		body := bodies[len(bodies)-1]
		if conn < len(bodies) {
			body = bodies[conn]
		}
		conn++
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, &cursors
}

func streamSyncer(t *testing.T, url string) *Syncer {
	t.Helper()
	s, err := New(url, "tok",
		Tables{Agents: agents.New(), Skills: skills.New(), Accounts: accounts.New()},
		Paths{}, DefaultFetchers(), func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestStreamWakesOnlyForRosterCollections(t *testing.T) {
	const taskEvent = "event: ready\ndata: {\"cursor\":5}\n\n" +
		"id: 6\nevent: change\ndata: {\"id\":6,\"collection\":\"tasks\",\"entity_id\":\"1\",\"kind\":\"created\"}\n\n"
	const agentEvent = ": ping\n\n" +
		"id: 7\nevent: change\ndata: {\"id\":7,\"collection\":\"agents\",\"entity_id\":\"hera\",\"kind\":\"updated\"}\n\n"

	srv, cursors := streamServer(t, taskEvent, agentEvent)
	s := streamSyncer(t, srv.URL)

	cursor, frames, err := s.stream(context.Background(), "")
	if err == nil {
		t.Fatal("a closed stream must be reported as an error so watch reconnects")
	}
	if cursor != "6" {
		t.Fatalf("cursor = %q, want 6 (a task event still advances it)", cursor)
	}
	if len(s.wake) != 0 {
		t.Fatal("a task change must not wake a gateway's roster sync")
	}

	if frames != 2 {
		t.Fatalf("frames = %d, want 2 (ready + the task change)", frames)
	}
	if cursor, _, _ = s.stream(context.Background(), cursor); cursor != "7" {
		t.Fatalf("cursor = %q, want 7", cursor)
	}
	if len(s.wake) != 1 {
		t.Fatal("an agent change must wake the poll loop")
	}
	if (*cursors)[1] != "6" {
		t.Fatalf("reconnect resumed from %q, want 6", (*cursors)[1])
	}
}

func TestRunAppliesAChangeFromTheStreamWithoutWaitingForThePoll(t *testing.T) {
	f := newFixture(t)
	_ = f.agentsResp.Add(agents.Agent{ID: "hera", Name: "Hera", Brand: "claude"})
	_ = f.accResp.Add(accounts.Account{ID: "claude-1", Brand: "claude", Command: "claude", Active: true})

	// Agents.ReplaceAll precedes cache writes and lastVersion. Seeing a row
	// count alone is not a completed tick; synchronize on the final log.
	applied := make(chan struct{}, 2)
	f.syncer.logf = func(format string, args ...any) {
		f.log(format, args...)
		if strings.HasPrefix(format, "centersync: merkez sürümü %s uygulandı") {
			applied <- struct{}{}
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		f.syncer.Run(ctx)
	}()
	// Registered after fixture cleanup: cancel and join before its server
	// and TempDir go away, including when an assertion fails.
	t.Cleanup(func() {
		cancel()
		select {
		case <-runDone:
		case <-time.After(5 * time.Second):
			t.Error("sync loop did not stop after cancellation")
		}
	})
	waitApplied := func(what string) {
		t.Helper()
		select {
		case <-applied:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for %s", what)
		}
	}
	waitApplied("initial tick")
	if f.tables.Agents.Len() != 1 {
		t.Fatal("initial tick did not apply the first agent")
	}
	// The centre gains an agent. PollInterval is 30 s, so anything that
	// arrives within the 5 s deadline came from the stream.
	f.version.Store("v2")
	_ = f.agentsResp.Add(agents.Agent{ID: "hades", Name: "Hades", Brand: "codex"})
	select {
	case f.events <- "id: 1\nevent: change\ndata: {\"id\":1,\"collection\":\"agents\",\"entity_id\":\"hades\",\"kind\":\"created\"}\n\n":
	case <-time.After(5 * time.Second):
		t.Fatal("the gateway never opened the event stream")
	}
	waitApplied("the streamed change to be applied")
	if f.tables.Agents.Len() != 2 {
		t.Fatal("streamed tick did not apply the second agent")
	}
	cached, err := agents.Load(f.syncer.paths.AgentsCache)
	if err != nil {
		t.Fatalf("streamed change must be persisted before the test exits: %v", err)
	}
	if cached.Len() != 2 {
		t.Fatalf("cached agents = %d, want 2", cached.Len())
	}
}

func TestStreamResetForcesASync(t *testing.T) {
	srv, _ := streamServer(t, "event: reset\ndata: {\"cursor\":42}\n\n")
	s := streamSyncer(t, srv.URL)

	cursor, _, _ := s.stream(context.Background(), "7")
	if cursor != "42" {
		t.Fatalf("cursor = %q, want 42 (the reset hands over a fresh one)", cursor)
	}
	if len(s.wake) != 1 {
		t.Fatal("a reset means unknown missed changes and must force a sync")
	}
}

func TestStreamRejectsAnUnauthorizedResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("missing or invalid bearer token"))
	}))
	t.Cleanup(srv.Close)
	s := streamSyncer(t, srv.URL)

	if _, _, err := s.stream(context.Background(), ""); err == nil ||
		!strings.Contains(err.Error(), "401") {
		t.Fatalf("err = %v, want a 401", err)
	}
	if len(s.wake) != 0 {
		t.Fatal("a refused stream must not claim anything changed")
	}
}

func TestStreamCoalescesABurstIntoOneTick(t *testing.T) {
	body := ""
	for i := 1; i <= 5; i++ {
		body += fmt.Sprintf("id: %d\nevent: change\ndata: {\"id\":%d,\"collection\":\"skills\",\"entity_id\":\"sk\",\"kind\":\"updated\"}\n\n", i, i)
	}
	srv, _ := streamServer(t, body)
	s := streamSyncer(t, srv.URL)

	cursor, _, _ := s.stream(context.Background(), "")
	if cursor != "5" {
		t.Fatalf("cursor = %q, want 5", cursor)
	}
	// One pending tick, not five: the tick refetches the whole roster anyway.
	if len(s.wake) != 1 {
		t.Fatalf("pending ticks = %d, want 1", len(s.wake))
	}
}

func TestStreamEndsQuietlyWhenTheContextIsCancelled(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-release
	}))
	t.Cleanup(func() { close(release); srv.Close() })
	s := streamSyncer(t, srv.URL)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, _, err := s.stream(ctx, "")
		done <- err
	}()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("a cancelled stream is a shutdown, not a failure: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stream did not return after the context was cancelled")
	}
}

func TestFailuresAreThrottled(t *testing.T) {
	f := newFixture(t)
	f.syncer.token = "wrong"
	for i := 0; i < logEvery*2; i++ {
		f.syncer.tick(context.Background())
	}
	if len(f.logLines()) != 3 { // 1st, 20th, 40th
		t.Fatalf("failure logs = %d, want 3 (first, then every %d)", len(f.logLines()), logEvery)
	}
}
