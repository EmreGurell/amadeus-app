package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/harness/approval"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
	"amadeus/internal/turnregistry"
)

func durableTestHandler(t *testing.T, run func(context.Context, func(router.StreamEvent)) (router.Result, error), store *AttachmentStore) (http.Handler, *turnregistry.Registry) {
	t.Helper()
	pool := accounts.New()
	if err := pool.Add(accounts.Account{ID: "fake", Brand: "gemini", Command: "fake", Active: true}); err != nil {
		t.Fatal(err)
	}
	r := router.New(pool, &chatBudgetExecutor{run: run}, receipt.NewWriter(t.TempDir()))
	registry := turnregistry.New()
	t.Cleanup(registry.Shutdown)
	return NewHandler(r, nil, "", nil, nil, nil, nil, pool, nil, nil, WithTurnRegistry(registry), WithAttachmentStore(store)), registry
}
func turnRequest(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	return w
}

type detachWriter struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
}

func (w *detachWriter) Flush() { w.ResponseRecorder.Flush(); w.cancel() }
func waitTurn(t *testing.T, r *turnregistry.Registry) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		all := r.List()
		if len(all) > 0 && all[0].State != "running" {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("turn did not finish")
}
func TestDurableDisconnectReplayAndLegacyNDJSON(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	executorCtx := make(chan context.Context, 1)
	h, r := durableTestHandler(t, func(ctx context.Context, emit func(router.StreamEvent)) (router.Result, error) {
		executorCtx <- ctx
		emit(router.StreamEvent{Type: "text", Delta: "first"})
		select {
		case <-release:
		case <-ctx.Done():
			return router.Result{}, ctx.Err()
		}
		emit(router.StreamEvent{Type: "text", Delta: "second"})
		emit(router.StreamEvent{Type: "done", CLISessionID: "provider"})
		return router.Result{}, nil
	}, nil)
	reqCtx, detach := context.WithCancel(context.Background())
	w := &detachWriter{httptest.NewRecorder(), detach}
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/stream", strings.NewReader(`{"brand":"gemini","session_id":"chat","prompt":"test"}`)).WithContext(reqCtx)
	h.ServeHTTP(w, req)
	ctx := <-executorCtx
	if ctx.Err() != nil {
		t.Fatal("disconnect cancelled execution")
	}
	id := w.Header().Get("X-Amadeus-Turn-Id")
	if id == "" {
		t.Fatal("missing turn identity")
	}
	// Old clients still decode exactly the same text event; seq is additive.
	legacy := decodeNDJSON(t, w.Body.Bytes())
	if len(legacy) != 1 || legacy[0].Type != "text" || legacy[0].Delta != "first" {
		t.Fatal(legacy)
	}
	var line map[string]any
	if json.Unmarshal(w.Body.Bytes(), &line) != nil || line["seq"] != float64(1) {
		t.Fatal("missing monotonic seq")
	}
	list := turnRequest(h, "GET", "/v1/chat/turns?active=1", "")
	if !strings.Contains(list.Body.String(), `"state":"running"`) {
		t.Fatal(list.Body.String())
	}
	replayDone := make(chan *httptest.ResponseRecorder, 1)
	go func() { replayDone <- turnRequest(h, "GET", "/v1/chat/turns/"+id+"/events?after=1", "") }()
	// Finish after the initial client has detached; replay must follow live too.
	release <- struct{}{}
	replay := <-replayDone
	events := decodeNDJSON(t, replay.Body.Bytes())
	if len(events) != 2 || events[0].Delta != "second" || events[1].Type != "done" {
		t.Fatal(events)
	}
	var numbered []turnregistry.Event
	for _, raw := range strings.Split(strings.TrimSpace(replay.Body.String()), "\n") {
		var e turnregistry.Event
		if err := json.Unmarshal([]byte(raw), &e); err != nil {
			t.Fatal(err)
		}
		numbered = append(numbered, e)
	}
	if numbered[0].Seq != 2 || numbered[1].Seq != 3 {
		t.Fatal(numbered)
	}
	waitTurn(t, r)
	if r.List()[0].CLISessionID != "provider" {
		t.Fatal("provider identity missing")
	}
	if got := turnRequest(h, "POST", "/v1/chat/turns/"+id+"/ack", ""); got.Code != 204 {
		t.Fatal(got.Code)
	}
	if got := turnRequest(h, "GET", "/v1/chat/turns/"+id+"/events", ""); got.Code != 404 {
		t.Fatal(got.Code)
	}
}
func TestDurableWriteFailureCancelAndShutdown(t *testing.T) {
	for _, stop := range []string{"cancel", "shutdown"} {
		t.Run(stop, func(t *testing.T) {
			var processGroupKilled atomic.Bool
			executorCtx := make(chan context.Context, 1)
			h, r := durableTestHandler(t, func(ctx context.Context, emit func(router.StreamEvent)) (router.Result, error) {
				executorCtx <- ctx
				emit(router.StreamEvent{Type: "text", Delta: "alive"})
				<-ctx.Done()
				processGroupKilled.Store(true)
				return router.Result{}, ctx.Err()
			}, nil)
			w := &failingChatStreamResponseWriter{}
			h.ServeHTTP(w, httptest.NewRequest("POST", "/v1/chat/stream", strings.NewReader(`{"brand":"gemini","prompt":"test"}`)))
			ctx := <-executorCtx
			if ctx.Err() != nil || processGroupKilled.Load() {
				t.Fatal("write failure killed process group")
			}
			id := w.Header().Get("X-Amadeus-Turn-Id")
			if stop == "cancel" {
				for i := 0; i < 2; i++ {
					if w := turnRequest(h, "POST", "/v1/chat/turns/"+id+"/cancel", ""); w.Code != 204 {
						t.Fatal(w.Code)
					}
				}
				waitTurn(t, r)
			} else {
				r.Shutdown()
			}
			if !processGroupKilled.Load() {
				t.Fatal("stop left fake process group running")
			}
			if stop == "shutdown" {
				// Shutdown retires logs after execution ends; cancel retains them
				// for replay until ack/expiry.
				if len(r.List()) != 0 {
					t.Fatal("shutdown retained turn records")
				}
				if replay := turnRequest(h, "GET", "/v1/chat/turns/"+id+"/events", ""); replay.Code != http.StatusNotFound {
					t.Fatalf("shutdown replay returned %d", replay.Code)
				}
			} else {
				last := r.List()[0].LastSeq
				replay := turnRequest(h, "GET", "/v1/chat/turns/"+id+"/events?after="+strconv.FormatUint(last, 10), "")
				if replay.Code != 200 || replay.Body.Len() != 0 {
					t.Fatalf("terminal cursor returned %d %s", replay.Code, replay.Body.String())
				}
			}

		})
	}
}
func TestDurableEndpointValidationAndErrors(t *testing.T) {
	h, _ := durableTestHandler(t, func(context.Context, func(router.StreamEvent)) (router.Result, error) {
		return router.Result{}, errors.New("startup failed")
	}, nil)
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{"POST", "/v1/chat/turns", 405}, {"GET", "/v1/chat/turns/missing/events?after=-1", 400},
		{"GET", "/v1/chat/turns/missing/events", 404}, {"POST", "/v1/chat/turns/missing/cancel", 404},
		{"POST", "/v1/chat/turns/missing/ack", 404}, {"GET", "/v1/chat/turns/missing/cancel", 405},
	} {
		if got := turnRequest(h, tc.method, tc.path, ""); got.Code != tc.status {
			t.Fatalf("%s %s = %d", tc.method, tc.path, got.Code)
		}
	}
	w := turnRequest(h, "POST", "/v1/chat/stream", `{"brand":"gemini","prompt":"test"}`)
	if w.Code != 500 || !strings.Contains(w.Body.String(), "startup failed") {
		t.Fatal(w.Code, w.Body.String())
	}
}
func TestDurableGeneratedImageRetainedUntilAckAndReplay(t *testing.T) {
	for _, replay := range []bool{false, true} {
		t.Run(map[bool]string{false: "never-received", true: "reattached"}[replay], func(t *testing.T) {
			store, err := NewAttachmentStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			image := filepath.Join(t.TempDir(), "image.png")
			writeAttachmentTestPNG(t, image)
			h, r := durableTestHandler(t, func(_ context.Context, emit func(router.StreamEvent)) (router.Result, error) {
				emit(router.StreamEvent{Type: "image_generation", Status: "completed", ImagePath: image})
				return router.Result{}, nil
			}, store)
			w := &failingChatStreamResponseWriter{}
			h.ServeHTTP(w, httptest.NewRequest("POST", "/v1/chat/stream", strings.NewReader(`{"brand":"gemini","prompt":"draw"}`)))
			waitTurn(t, r)
			id := w.Header().Get("X-Amadeus-Turn-Id")
			s, ok := r.Subscribe(id)
			if !ok {
				t.Fatal("missing turn")
			}
			events, _, _, _ := s.Read(0)
			s.Close()
			if len(events) != 1 || events[0].Attachment == nil {
				t.Fatal(events)
			}
			attachmentID := events[0].Attachment.ID
			if _, err := store.Resolve([]string{attachmentID}); err != nil {
				t.Fatal("disconnect released replay image", err)
			}
			if replay {
				res := turnRequest(h, "GET", "/v1/chat/turns/"+id+"/events", "")
				if res.Code != 200 || !strings.Contains(res.Body.String(), attachmentID) {
					t.Fatal("image missing from replay")
				}
			}
			turnRequest(h, "POST", "/v1/chat/turns/"+id+"/ack", "")
			_, err = store.Resolve([]string{attachmentID})
			if replay && err != nil {
				t.Fatal("received image released on ack")
			}
			if !replay && err == nil {
				t.Fatal("unreceived image leaked after ack")
			}
		})
	}
}

func TestEarlySessionBindingSurvivesKilledFirstTurn(t *testing.T) {
	for _, brand := range []string{"claude", "codex"} {
		t.Run(brand, func(t *testing.T) {
			dir := t.TempDir()
			sessions, err := NewChatStreamSessions(dir)
			if err != nil {
				t.Fatal(err)
			}
			body := chatStreamRequest{Brand: brand, Prompt: "first"}
			rec, err := sessions.acquire(body, nil)
			if err != nil {
				t.Fatal(err)
			}
			ctx, kill := context.WithCancel(context.Background())
			turn := &chatTurn{deps: chatStreamDeps{sessions: sessions}, session: rec, cancel: kill}
			seen := false
			emit := turn.sessionEventHandler(rec, router.StreamCandidate{Account: accounts.Account{ID: "pinned"}, OnEvent: func(ev router.StreamEvent) { seen = ev.Type == "session" && ev.CLISessionID == "early-provider" }})
			emit(router.StreamEvent{Type: "session", CLISessionID: "early-provider"})
			kill()
			<-ctx.Done()
			turn.close() // no done event ever arrives
			if !seen {
				t.Fatal("provider ID not delivered before kill")
			}
			// Reopen metadata to prove the identity/account binding preceded completion.
			loaded, err := NewChatStreamSessions(dir)
			if err != nil {
				t.Fatal(err)
			}
			body.CLISessionID = "early-provider"
			resumed, err := loaded.acquire(body, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer loaded.release(resumed)
			if resumed.ID != rec.ID || resumed.AccountID != "pinned" {
				t.Fatal("abnormal end lost resume identity")
			}
		})
	}
}

type flushFailureWriter struct{ *httptest.ResponseRecorder }

func (*flushFailureWriter) FlushError() error { return errors.New("flush failed") }
func TestDurableFlushFailureOnlyDetaches(t *testing.T) {
	executorCtx := make(chan context.Context, 1)
	h, _ := durableTestHandler(t, func(ctx context.Context, emit func(router.StreamEvent)) (router.Result, error) {
		executorCtx <- ctx
		emit(router.StreamEvent{Type: "text", Delta: "working"})
		<-ctx.Done()
		return router.Result{}, ctx.Err()
	}, nil)
	h.ServeHTTP(&flushFailureWriter{httptest.NewRecorder()}, httptest.NewRequest("POST", "/v1/chat/stream", strings.NewReader(`{"brand":"gemini","prompt":"test"}`)))
	if ctx := <-executorCtx; ctx.Err() != nil {
		t.Fatal("flush failure cancelled turn")
	}
}

func TestChatTurnsListAwaitingApproval(t *testing.T) {
	registry := turnregistry.New()
	t.Cleanup(registry.Shutdown)
	release := make(chan struct{})
	defer close(release)
	start := func(session string) string {
		owned, err := registry.Start(turnregistry.Info{SessionID: session, Brand: "claude"}, func() {},
			func(func(router.StreamEvent)) error { <-release; return nil }, nil)
		if err != nil {
			t.Fatal(err)
		}
		return owned.ID()
	}
	waitTurn := start("s-wait")
	start("s-idle")
	broker := approval.NewBroker()
	// The turn's stream is attached and its requests are asked for it, as a
	// chat turn does (approval.AttachTurn, approval.WithTurn).
	t.Cleanup(broker.AttachTurn("s-wait", waitTurn, func(approval.Request) {}, nil))
	ask := func(req approval.Request) {
		go broker.Ask(approval.WithTurn(context.Background(), waitTurn), req)
	}
	secret := "rm -rf /home/someone/secret-project"
	ask(approval.Request{ID: "a1", SessionID: "s-wait", Tool: "Bash", Summary: secret})
	ask(approval.Request{ID: "a2", SessionID: "s-wait", Tool: "Bash", Summary: secret})
	ask(approval.Request{ID: "a3", SessionID: "s-wait", Tool: approval.ToolExitPlanMode, Summary: secret})
	ask(approval.Request{ID: "a4", SessionID: "s-wait", Tool: "mcp__Srv__Do", External: true})
	ask(approval.Request{ID: "a5", SessionID: "other-session", Tool: "Write"})
	deadline := time.Now().Add(3 * time.Second)
	for len(broker.Pending()) < 5 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}

	w := httptest.NewRecorder()
	handleChatTurns(w, httptest.NewRequest(http.MethodGet, "/v1/chat/turns", nil), registry, broker)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	if strings.Contains(w.Body.String(), "secret-project") || strings.Contains(w.Body.String(), "rm -rf") {
		t.Fatalf("listing leaks the request detail: %s", w.Body.String())
	}
	var turns []struct {
		SessionID        string `json:"session_id"`
		AwaitingApproval struct {
			Count int      `json:"count"`
			Kinds []string `json:"kinds"`
		} `json:"awaiting_approval"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &turns); err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	kinds := map[string]string{}
	for _, turn := range turns {
		got[turn.SessionID] = turn.AwaitingApproval.Count
		kinds[turn.SessionID] = strings.Join(turn.AwaitingApproval.Kinds, ",")
		if turn.AwaitingApproval.Kinds == nil {
			t.Fatalf("kinds must be [] not null for %s", turn.SessionID)
		}
	}
	if got["s-wait"] != 4 || got["s-idle"] != 0 || len(turns) != 2 {
		t.Fatalf("counts = %v", got)
	}
	if kinds["s-wait"] != "Bash,external,plan" {
		t.Fatalf("kinds = %q", kinds["s-wait"])
	}

	// No broker (a gateway without the harness) lists zero everywhere.
	w = httptest.NewRecorder()
	handleChatTurns(w, httptest.NewRequest(http.MethodGet, "/v1/chat/turns", nil), registry, nil)
	if !strings.Contains(w.Body.String(), `"awaiting_approval":{"count":0,"kinds":[]}`) {
		t.Fatalf("body = %s", w.Body.String())
	}
}

// Another client deleting a chat must be able to see that a turn is still running for it.
func TestChatTurnListingNamesTheConversationOfARunningTurn(t *testing.T) {
	cases := []struct {
		name, body, want string
	}{
		{"valid id is listed", `{"brand":"gemini","session_id":"chat","prompt":"test","conversation_id":"chat-42"}`, "chat-42"},
		{"no id stays empty", `{"brand":"gemini","session_id":"chat","prompt":"test"}`, ""},
		{"an id outside the journal pattern is not listed", `{"brand":"gemini","session_id":"chat","prompt":"test","conversation_id":"../etc passwd"}`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			release := make(chan struct{})
			defer close(release)
			started := make(chan struct{})
			h, r := durableTestHandler(t, func(ctx context.Context, emit func(router.StreamEvent)) (router.Result, error) {
				emit(router.StreamEvent{Type: "text", Delta: "x"})
				close(started)
				select {
				case <-release:
				case <-ctx.Done():
				}
				return router.Result{}, nil
			}, nil)
			reqCtx, detach := context.WithCancel(context.Background())
			w := &detachWriter{httptest.NewRecorder(), detach}
			h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/chat/stream", strings.NewReader(tc.body)).WithContext(reqCtx))
			<-started
			var listed []turnregistry.Info
			if err := json.Unmarshal(turnRequest(h, "GET", "/v1/chat/turns?active=1", "").Body.Bytes(), &listed); err != nil {
				t.Fatal(err)
			}
			if len(listed) != 1 || listed[0].State != "running" || listed[0].ConversationID != tc.want {
				t.Fatalf("listing = %+v, want one running turn with conversation_id %q", listed, tc.want)
			}
			_ = r
		})
	}
}
