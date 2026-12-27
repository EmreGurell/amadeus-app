package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/room"
	"amadeus/internal/router"
	"amadeus/internal/systemresources"
)

type resourceFixture struct{ err error }

func (f resourceFixture) Read(ctx context.Context) (systemresources.Host, []systemresources.Sample, error) {
	if _, ok := ctx.Deadline(); !ok {
		return systemresources.Host{}, nil, errors.New("deadline required")
	}
	return systemresources.Host{MemoryTotalBytes: 65536, MemoryUsedBytes: 40960, LoadAverage: [3]float64{1, 2, 3}}, []systemresources.Sample{
		{PID: 10, PPID: 1, PGID: 10, Command: "Amadeus", RSSBytes: 100},
		{PID: 20, PPID: 10, PGID: 20, Command: "node", RSSBytes: 200},
		{PID: 30, PPID: 10, PGID: 30, Command: "gateway", RSSBytes: 300},
		{PID: 40, PPID: 30, PGID: 40, Command: "cli", RSSBytes: 400},
		{PID: 41, PPID: 40, PGID: 40, Command: "child", RSSBytes: 500},
	}, f.err
}
func resourcesHandler(t *testing.T, s *systemresources.Service) http.Handler {
	t.Helper()
	return NewHandler(nil, testVaultStore(t), "fixture-access", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), nil, testAccountAuthDeps(t), nil, WithSystemResources(s))
}
func TestSystemResourcesEndpointAndStopGuard(t *testing.T) {
	registry := systemresources.NewRegistry()
	var stops atomic.Int32
	release := registry.Register(40, systemresources.Owner{SessionID: "session-fixture", RoomID: "room-fixture", TurnID: "turn-fixture"}, func() bool { stops.Add(1); return true })
	h := resourcesHandler(t, systemresources.NewService(resourceFixture{}, registry, 30))
	auth := map[string]string{"Authorization": "Bearer fixture-access"}
	for _, path := range []string{"/v1/system/resources", "/v1/system/resources/40/stop"} {
		method := http.MethodGet
		if strings.HasSuffix(path, "stop") {
			method = http.MethodPost
		}
		if doRequest(t, h, method, path, "", nil).Code != 401 {
			t.Fatal("resources are not authenticated")
		}
	}
	if stops.Load() != 0 {
		t.Fatal("unauthorized stop executed")
	}
	rec := doRequest(t, h, http.MethodGet, "/v1/system/resources", "", auth)
	var got systemresources.Snapshot
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || len(got.Processes) != 5 || got.TotalRSSBytes != 1500 {
		t.Fatal("resource response mismatch")
	}
	for _, test := range []struct {
		pid  string
		code int
	}{{"0", 400}, {"-1", 400}, {"x", 400}, {"1.5", 400}, {"99999999999999999999999", 400}, {"1", 404}, {"10", 404}, {"20", 404}, {"30", 404}, {"41", 404}, {"999", 404}} {
		if doRequest(t, h, http.MethodPost, "/v1/system/resources/"+test.pid+"/stop", "", auth).Code != test.code {
			t.Fatal("invalid or unowned process accepted")
		}
	}
	if doRequest(t, h, http.MethodGet, "/v1/system/resources/40/stop", "", auth).Code != 405 || doRequest(t, h, http.MethodPost, "/v1/system/resources", "", auth).Code != 405 {
		t.Fatal("method guard failed")
	}
	if stops.Load() != 0 {
		t.Fatal("guard invoked cancellation")
	}
	if doRequest(t, h, http.MethodPost, "/v1/system/resources/40/stop", "", auth).Code != 200 || stops.Load() != 1 {
		t.Fatal("owned turn was not cancelled")
	}
	release()
	if doRequest(t, h, http.MethodPost, "/v1/system/resources/40/stop", "", auth).Code != 404 || stops.Load() != 1 {
		t.Fatal("exited group retained stop authority")
	}
}
func TestSystemResourcesFailureDoesNotExposePrivateErrors(t *testing.T) {
	private := "fixture" + string(rune(64)) + "example.invalid"
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)
	h := resourcesHandler(t, systemresources.NewService(resourceFixture{err: errors.New(private)}, systemresources.NewRegistry(), 30))
	rec := doRequest(t, h, http.MethodGet, "/v1/system/resources", "", map[string]string{"Authorization": "Bearer fixture-access"})
	if rec.Code != 503 || strings.Contains(rec.Body.String(), private) || strings.Contains(logs.String(), private) {
		t.Fatal("private error escaped resource collection")
	}
}

func TestSystemResourcesChatMapsTurnAndCancelsIt(t *testing.T) {
	processes := systemresources.NewRegistry()
	h, turns := durableTestHandler(t, func(ctx context.Context, emit func(router.StreamEvent)) (router.Result, error) {
		release := processes.Track(ctx, 40, func() { t.Error("must cancel the owning turn") })
		defer release()
		emit(router.StreamEvent{Type: "text", Delta: "fixture"})
		<-ctx.Done()
		return router.Result{}, ctx.Err()
	}, nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		turnRequest(h, http.MethodPost, "/v1/chat/stream", `{"brand":"gemini","session_id":"session-fixture","prompt":"fixture"}`)
	}()
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for len(processes.List()) == 0 {
		select {
		case <-deadline.C:
			t.Fatal("chat process not registered")
		case <-ticker.C:
		}
	}
	p := processes.List()[0]
	infos := turns.List()
	if len(infos) != 1 || p.TurnID != infos[0].TurnID || p.SessionID != "session-fixture" {
		t.Fatal("chat turn mapping missing")
	}
	stopHandler := resourcesHandler(t, systemresources.NewService(resourceFixture{}, processes, 30))
	rec := doRequest(t, stopHandler, http.MethodPost, "/v1/system/resources/40/stop", "", map[string]string{"Authorization": "Bearer fixture-access"})
	if rec.Code != 200 {
		t.Fatal("chat process stop failed")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("owning turn did not finish")
	}
	if len(processes.List()) != 0 || turns.List()[0].State != "cancelled" {
		t.Fatal("chat cancellation did not complete")
	}
}

func TestSystemResourcesHarnessMapsRoomAndUsesInterrupt(t *testing.T) {
	deps := &HarnessDeps{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	deps.registerTurn("turn-fixture", cancel)
	defer deps.unregisterTurn("turn-fixture")
	processes := systemresources.NewRegistry()
	release := processes.Track(deps.resourceContext(ctx, "session-fixture", "turn-fixture"), 40, func() { t.Error("must interrupt the owning turn") })
	defer release()
	p := processes.List()[0]
	if p.SessionID != "session-fixture" || p.TurnID != "turn-fixture" || p.RoomID != "" {
		t.Fatal("harness owner mapping missing")
	}
	if !processes.Stop(40) || ctx.Err() != context.Canceled || !deps.takeInterrupted("turn-fixture") {
		t.Fatal("harness stop did not use interrupt path")
	}
}

func TestSystemResourcesRoomAttribution(t *testing.T) {
	store, err := room.OpenMemory()
	if err != nil {
		t.Fatal("room store failed")
	}
	defer store.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := store.CreateRoom(ctx, "room-fixture", "agent-fixture", "session-fixture", t.TempDir(), 0, 0); err != nil {
		t.Fatal("room fixture failed")
	}
	owner := resourceOwner(ctx, store, "session-fixture", "turn-fixture")
	if owner.RoomID != "room-fixture" {
		t.Fatal("chat room was not resolved")
	}
	deps := &HarnessDeps{Engine: &engine.Deps{Room: store}}
	deps.registerTurn("turn-fixture", cancel)
	defer deps.unregisterTurn("turn-fixture")
	processes := systemresources.NewRegistry()
	release := processes.Track(deps.resourceContext(ctx, "session-fixture", "turn-fixture"), 40, func() {})
	defer release()
	if processes.List()[0].RoomID != "room-fixture" {
		t.Fatal("harness room was not resolved")
	}
}
