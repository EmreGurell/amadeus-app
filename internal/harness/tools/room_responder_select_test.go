package tools

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/room"
)

func TestOllamaResponderSelectorSelectsOnlyActiveCandidates(t *testing.T) {
	store, pool, table := responderSelectorFixture(t)
	if _, err := store.Leave(context.Background(), "r1", "qa", "bitti"); err != nil {
		t.Fatal(err)
	}
	client := responderHTTPClient(t, func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/api/tags":
			return responderHTTPResponse(http.StatusOK, ""), nil
		case "/api/chat":
			var request ollamaResponderRequest
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				return nil, err
			}
			if request.Model != "qwen3:8b" || request.Stream || request.Think || request.Format != "json" || request.Options.NumPredict != ollamaResponderMaxTokens {
				t.Errorf("request = %+v", request)
			}
			return responderHTTPResponse(http.StatusOK, `{"message":{"role":"assistant","content":"[\"coder\",\"ghost\",\"coder\",\"qa\"]"}}`), nil
		default:
			return responderHTTPResponse(http.StatusNotFound, ""), nil
		}
	})

	selector := NewOllamaResponderSelector(store, pool, table,
		WithOllamaResponderBaseURL("http://ollama.test"), WithOllamaResponderHTTPClient(client))
	if got := selector.Select(context.Background(), "r1", "pilot", "yardım eder misin?"); len(got) != 1 || got[0] != "coder" {
		t.Fatalf("Select = %v, want [coder]", got)
	}
}

func TestOllamaResponderSelectorUsesConfiguredAccountBaseURL(t *testing.T) {
	store, pool, table := responderSelectorFixture(t)
	account, ok := pool.Resolve("ollama")
	if !ok {
		t.Fatal("ollama account not found")
	}
	account.BaseURL = "http://configured.test/custom/"
	if err := pool.Update("ollama", account); err != nil {
		t.Fatal(err)
	}
	var paths []string
	client := responderHTTPClient(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "configured.test" {
			t.Fatalf("host = %q, want configured.test", r.URL.Host)
		}
		paths = append(paths, r.URL.Path)
		if r.URL.Path == "/custom/api/tags" {
			return responderHTTPResponse(http.StatusOK, ""), nil
		}
		return responderHTTPResponse(http.StatusOK, `{"message":{"content":"[\"coder\"]"}}`), nil
	})

	selector := NewOllamaResponderSelector(store, pool, table, WithOllamaResponderHTTPClient(client))
	if got := selector.Select(context.Background(), "r1", "pilot", "yardım eder misin?"); len(got) != 1 || got[0] != "coder" {
		t.Fatalf("Select = %v, want [coder]", got)
	}
	if len(paths) != 2 || paths[0] != "/custom/api/tags" || paths[1] != "/custom/api/chat" {
		t.Fatalf("paths = %v", paths)
	}
}

func TestOllamaResponderSelectorFailsClosed(t *testing.T) {
	for _, response := range []string{"", "not-json", "{\"message\":{\"content\":\"{\"}}"} {
		t.Run(response, func(t *testing.T) {
			store, pool, table := responderSelectorFixture(t)
			client := responderHTTPClient(t, func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/api/tags" {
					return responderHTTPResponse(http.StatusOK, ""), nil
				}
				return responderHTTPResponse(http.StatusOK, response), nil
			})
			selector := NewOllamaResponderSelector(store, pool, table,
				WithOllamaResponderBaseURL("http://ollama.test"), WithOllamaResponderHTTPClient(client))
			if got := selector.Select(context.Background(), "r1", "pilot", "merhaba"); len(got) != 0 {
				t.Fatalf("Select = %v, want empty", got)
			}
		})
	}
}

func TestOllamaResponderSelectorIsDisabledWithoutLocalModelOrDaemon(t *testing.T) {
	store, pool, table := responderSelectorFixture(t)
	unreachable := responderHTTPClient(t, func(*http.Request) (*http.Response, error) {
		return nil, errors.New("ollama kapalı")
	})
	selector := NewOllamaResponderSelector(store, pool, table,
		WithOllamaResponderBaseURL("http://ollama.test"), WithOllamaResponderHTTPClient(unreachable))
	if got := selector.Select(context.Background(), "r1", "pilot", "merhaba"); len(got) != 0 {
		t.Fatalf("unreachable selector = %v, want empty", got)
	}
	if err := pool.ReplaceAll(nil); err != nil {
		t.Fatal(err)
	}
	chatCalls := 0
	available := responderHTTPClient(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/api/chat" {
			chatCalls++
		}
		return responderHTTPResponse(http.StatusOK, ""), nil
	})
	selector = NewOllamaResponderSelector(store, pool, table,
		WithOllamaResponderBaseURL("http://ollama.test"), WithOllamaResponderHTTPClient(available))
	if got := selector.Select(context.Background(), "r1", "pilot", "merhaba"); len(got) != 0 {
		t.Fatalf("unconfigured selector = %v, want empty", got)
	}
	if chatCalls != 0 {
		t.Fatalf("chat calls = %d, want none without a configured local model", chatCalls)
	}
}

func TestPostToRoomDispatchesSystemSelectedResponder(t *testing.T) {
	store := newRoomStore(t)
	ctx := context.Background()
	if _, err := store.CreateRoom(ctx, "r1", "pilot", "sess-pilot", "wd", 40, 3); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Invite(ctx, "r1", "coder", room.SessionIDFor("r1", "coder"), "iş"); err != nil {
		t.Fatal(err)
	}
	dispatcher := &fakeDispatcher{}
	selector := fixedResponderSelector{selected: []string{"coder"}}
	result, err := PostToRoomAndDispatch(ctx, store, dispatcher, selector, "r1", "pilot", "wd", "yardım eder misin?")
	if err != nil {
		t.Fatal(err)
	}
	if result.NoMentions || len(result.SystemSelected) != 1 || result.SystemSelected[0] != "coder" {
		t.Fatalf("result = %+v, want coder selected without no_mentions", result)
	}
	if len(dispatcher.calls) != 1 || dispatcher.calls[0].agentID != "coder" {
		t.Fatalf("dispatches = %+v, want one coder dispatch", dispatcher.calls)
	}
}

func TestPostToRoomUserRecordsSystemSelectedRootForDelivery(t *testing.T) {
	store := newRoomStore(t)
	ctx := context.Background()
	rootSessionID := room.NewChatBridgeSessionID("root")
	if _, err := store.CreateRoom(ctx, "r1", "pilot", rootSessionID, "wd", 40, 3); err != nil {
		t.Fatal(err)
	}
	result, err := PostToRoomAndDispatch(ctx, store, &fakeDispatcher{},
		fixedResponderSelector{selected: []string{"pilot"}}, "r1", room.CallerUser, "wd", "yardım eder misin?")
	if err != nil {
		t.Fatal(err)
	}
	if len(result.SystemSelected) != 1 || result.SystemSelected[0] != "pilot" ||
		len(result.DeliveredToChat) != 1 || result.DeliveredToChat[0] != "pilot" {
		t.Fatalf("result = %+v, want root selected and handed to the chat bridge", result)
	}
	messages, err := store.Messages(ctx, "r1", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 || len(messages[0].Mentions) != 1 || messages[0].Mentions[0] != "pilot" {
		t.Fatalf("stored messages = %+v, want selected root recorded as a delivery target", messages)
	}
}

func TestPostToRoomPersistsBeforeResponderSelection(t *testing.T) {
	store := newRoomStore(t)
	ctx := context.Background()
	if _, err := store.CreateRoom(ctx, "r1", "pilot", "sess-pilot", "wd", 40, 3); err != nil {
		t.Fatal(err)
	}
	selector := &persistedMessageSelector{store: store, want: "önce beni kaydet"}
	result, err := PostToRoomAndDispatch(ctx, store, &fakeDispatcher{}, selector, "r1", "pilot", "wd", selector.want)
	if err != nil {
		t.Fatal(err)
	}
	if !selector.sawMessage || !result.NoMentions {
		t.Fatalf("selector saw message = %v, result = %+v", selector.sawMessage, result)
	}
}

func TestPostToRoomBoundsResponderSelection(t *testing.T) {
	store := newRoomStore(t)
	ctx := context.Background()
	if _, err := store.CreateRoom(ctx, "r1", "pilot", "sess-pilot", "wd", 40, 3); err != nil {
		t.Fatal(err)
	}
	selector := &deadlineResponderSelector{}
	result, err := PostToRoomAndDispatch(ctx, store, &fakeDispatcher{}, selector, "r1", "pilot", "wd", "kim ilgilenmeli?")
	if err != nil {
		t.Fatal(err)
	}
	if !selector.bounded || !result.NoMentions {
		t.Fatalf("selector bounded = %v, result = %+v", selector.bounded, result)
	}
}

func TestPostToRoomDoesNotReviveResponderThatLeftDuringSelection(t *testing.T) {
	store := newRoomStore(t)
	ctx := context.Background()
	if _, err := store.CreateRoom(ctx, "r1", "pilot", "sess-pilot", "wd", 40, 3); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Invite(ctx, "r1", "coder", room.SessionIDFor("r1", "coder"), "iş"); err != nil {
		t.Fatal(err)
	}
	selector := mutatingResponderSelector{selected: []string{"coder"}, mutate: func() {
		_, _ = store.Leave(ctx, "r1", "coder", "ayrıldı")
	}}
	dispatcher := &fakeDispatcher{}
	result, err := PostToRoomAndDispatch(ctx, store, dispatcher, selector, "r1", "pilot", "wd", "kim ilgilenmeli?")
	if err != nil {
		t.Fatal(err)
	}
	if len(result.SystemSelected) != 0 || len(dispatcher.calls) != 0 || !result.NoMentions {
		t.Fatalf("result = %+v, dispatches = %+v", result, dispatcher.calls)
	}
}

func TestPostToRoomDoesNotDispatchSelectionAfterRoomCloses(t *testing.T) {
	store := newRoomStore(t)
	ctx := context.Background()
	if _, err := store.CreateRoom(ctx, "r1", "pilot", "sess-pilot", "wd", 40, 3); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Invite(ctx, "r1", "coder", room.SessionIDFor("r1", "coder"), "iş"); err != nil {
		t.Fatal(err)
	}
	selector := mutatingResponderSelector{selected: []string{"coder"}, mutate: func() {
		_ = store.CloseRoom(ctx, "r1", "pilot", "bitti")
	}}
	dispatcher := &fakeDispatcher{}
	result, err := PostToRoomAndDispatch(ctx, store, dispatcher, selector, "r1", "pilot", "wd", "kim ilgilenmeli?")
	if err != nil {
		t.Fatal(err)
	}
	if len(result.SystemSelected) != 0 || len(dispatcher.calls) != 0 || !result.NoMentions {
		t.Fatalf("result = %+v, dispatches = %+v", result, dispatcher.calls)
	}
}

func responderSelectorFixture(t *testing.T) (*room.Store, *accounts.Table, *agents.Table) {
	t.Helper()
	store := newRoomStore(t)
	ctx := context.Background()
	if _, err := store.CreateRoom(ctx, "r1", "pilot", "sess-pilot", "wd", 40, 3); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"coder", "qa"} {
		if _, err := store.Invite(ctx, "r1", id, room.SessionIDFor("r1", id), "iş"); err != nil {
			t.Fatal(err)
		}
	}
	pool := accounts.New()
	if err := pool.Add(accounts.Account{ID: "ollama", Brand: "ollama", Command: "ollama", Model: "qwen3:8b", Local: true, Active: true}); err != nil {
		t.Fatal(err)
	}
	table := agents.New()
	for _, agent := range []agents.Agent{
		{ID: "pilot", Name: "Pilot", Brand: "ollama"},
		{ID: "coder", Name: "Coder", Persona: "Go backend specialist.", Brand: "ollama"},
		{ID: "qa", Name: "QA", Persona: "Tests failures carefully.", Brand: "ollama"},
	} {
		if err := table.Add(agent); err != nil {
			t.Fatal(err)
		}
	}
	return store, pool, table
}

type responderRoundTripper func(*http.Request) (*http.Response, error)

func (f responderRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func responderHTTPClient(t *testing.T, roundTrip responderRoundTripper) *http.Client {
	t.Helper()
	return &http.Client{Transport: roundTrip}
}

func responderHTTPResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}

type fixedResponderSelector struct {
	selected []string
}

type mutatingResponderSelector struct {
	selected []string
	mutate   func()
}

func (s mutatingResponderSelector) Select(context.Context, string, string, string) []string {
	s.mutate()
	return append([]string(nil), s.selected...)
}

func (s fixedResponderSelector) Select(context.Context, string, string, string) []string {
	return append([]string(nil), s.selected...)
}

type persistedMessageSelector struct {
	store      *room.Store
	want       string
	sawMessage bool
}

type deadlineResponderSelector struct {
	bounded bool
}

func (s *deadlineResponderSelector) Select(ctx context.Context, _, _, _ string) []string {
	deadline, ok := ctx.Deadline()
	s.bounded = ok && time.Until(deadline) <= roomResponderSelectionTimeout
	return nil
}

func (s *persistedMessageSelector) Select(ctx context.Context, roomID, _ string, _ string) []string {
	messages, err := s.store.Messages(ctx, roomID, 0, 0)
	if err == nil && len(messages) == 1 && messages[0].Content == s.want {
		s.sawMessage = true
	}
	return nil
}
