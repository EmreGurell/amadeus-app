package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"amadeus/internal/harness/room"
)

// H3.2d fix 3: an id a rebind left stale (the chat moved from S1/A to S2/B and
// the S1 alias stayed) is that chat's request. acquire redirects it to the
// record the chat is bound to now; the turn resumes S2 on B and S1 goes
// nowhere: not into a record, not into an alias, not to the CLI.

// requireOnlyChatRecords: every record file in dir is chat id's own.
func requireOnlyChatRecords(t *testing.T, dir, id string) {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var meta chatMetadata
		if err := json.Unmarshal(data, &meta); err != nil {
			t.Fatal(err)
		}
		if meta.ID != id {
			t.Fatalf("another record %s: %+v", filepath.Base(path), meta)
		}
	}
}

// staleIDFixture: a new chat moved from S1/A to S2/B (A hit a limit) and the
// old alias could not be removed, so it is still on disk.
func staleIDFixture(t *testing.T) (f *bridgeFailoverFixture, chatID, first, second string) {
	t.Helper()
	f = newBridgeFailoverFixtureCooldown(t, time.Minute, "claude-a", "claude-b")
	first, second = fakeSessionID(1), fakeSessionID(2)
	f.sessions.mu.Lock()
	f.sessions.failRebindStep = func(step string) error {
		if step == "remove" {
			return errors.New("disk full")
		}
		return nil
	}
	f.sessions.mu.Unlock()
	f.modes("claude-a", "limit")
	status, events := f.post(map[string]any{"prompt": "merhaba"})
	t.Logf("first turn: status %d %s", status, eventFlow(events))
	if status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	requireNoError(t, events)
	if lastSessionID(events) != second {
		t.Fatalf("last session = %s", lastSessionID(events))
	}
	f.sessions.mu.Lock()
	f.sessions.failRebindStep = nil
	f.sessions.mu.Unlock()
	stale, ok := f.record(first)
	if !ok || stale.ProviderID != first || stale.AccountID != "claude-a" {
		t.Fatalf("the stale alias is not on disk: %+v (%t)", stale, ok)
	}
	return f, stale.ID, first, second
}

// Test 1: the stale id's turn is the chat's: one record, B resumes S2, A's CLI
// never runs, the client is told S2, and S1 is bound to nothing. Every time.
func TestBridgeFailoverStaleIDRedirectsToTheChat(t *testing.T) {
	f, chatID, first, second := staleIDFixture(t)
	before := f.records()
	staleName := chatAlias(first, "claude") + ".json"
	for turn := 1; turn <= 2; turn++ {
		status, events := f.post(map[string]any{"prompt": "devam", "cli_session_id": first})
		t.Logf("stale id turn %d: status %d %s", turn, status, eventFlow(events))
		if status != http.StatusOK {
			t.Fatalf("status %d", status)
		}
		requireNoError(t, events)
		calls := f.accounts()
		n := len(calls)
		if n != 2+turn || calls[n-1] != "claude-b" {
			t.Fatalf("calls ran on %v", calls)
		}
		if args := f.args(n); !strings.Contains(args, "--resume\n"+second+"\n") || strings.Contains(args, first) {
			t.Fatalf("call %d argv %s", n, args)
		}
		sessions := 0
		for _, e := range events {
			if e.CLISessionID != "" && e.CLISessionID != second {
				t.Fatalf("the client was told %s: %s", e.CLISessionID, eventFlow(events))
			}
			if e.Type == "session" && e.CLISessionID == second {
				sessions++
			}
		}
		if done, ok := eventOf(events, "done"); !ok || done.CLISessionID != second || sessions == 0 {
			t.Fatalf("session/done: %s", eventFlow(events))
		}
		f.requireBoundTo(second, "claude-b")
		requireOnlyChatRecords(t, f.sessions.dir, chatID)
		after := f.records()
		if len(after) != len(before) {
			t.Fatalf("records %v, were %v", after, before)
		}
		for name := range before {
			if _, ok := after[name]; !ok {
				t.Fatalf("record %s is gone: %v", name, after)
			}
		}
		if !reflect.DeepEqual(after[staleName], before[staleName]) {
			t.Fatalf("the stale alias was rewritten: %+v", after[staleName])
		}
		if meta, err := f.sessions.chatMetadataForCLI(first); err != nil || meta.ID != "" {
			t.Fatalf("%s names %+v (%v)", first, meta, err)
		}
	}
}

// Test 2: the redirect skips no check. The chat busy: 409. Another folder: the
// conflict it always was. Nothing runs and nothing is written.
func TestBridgeFailoverStaleIDRefusals(t *testing.T) {
	f, chatID, first, second := staleIDFixture(t)
	before := f.records()
	f.modes("claude-b", "gated")
	running := make(chan int, 1)
	go func() {
		response := httptest.NewRecorder()
		f.h.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/chat/stream",
			strings.NewReader(`{"brand":"claude","prompt":"uzun","cli_session_id":"`+second+`"}`)))
		running <- response.Code
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(f.dir, "claude-b.gated")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the running turn never started")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if status, _ := f.post(map[string]any{"prompt": "araya", "cli_session_id": first}); status != http.StatusConflict {
		t.Fatalf("stale id while the chat is busy: status %d", status)
	}
	if err := os.WriteFile(filepath.Join(f.dir, "claude-b.go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if code := <-running; code != http.StatusOK {
		t.Fatalf("running turn status %d", code)
	}
	calls := len(f.accounts())
	if status, _ := f.post(map[string]any{"prompt": "başka klasör", "cli_session_id": first, "workdir": t.TempDir()}); status != http.StatusConflict {
		t.Fatalf("stale id with another folder: status %d", status)
	}
	if got := len(f.accounts()); got != calls {
		t.Fatalf("a refused turn ran: %v", f.accounts())
	}
	if after := f.records(); len(after) != len(before) {
		t.Fatalf("records %v, were %v", after, before)
	}
	requireOnlyChatRecords(t, f.sessions.dir, chatID)
	f.requireBoundTo(second, "claude-b")
}

// staleStore: a chat moved from s1/a to s2/b with the old alias left behind.
func staleStore(t *testing.T) (dir, id string) {
	t.Helper()
	dir = t.TempDir()
	id, err := rebindOnStore(t, dir, func(step string) error {
		if step == "remove" {
			return errors.New("disk full")
		}
		return nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return dir, id
}

// Test 2 (store): another target is refused on the stale id as on the chat's
// own; so is an alias at the chat's session that is not the chat's. Without
// the new alias the canonical record is the one the stale id gets.
func TestChatSessionsStaleIDRedirect(t *testing.T) {
	dir, id := staleStore(t)
	s, err := NewChatStreamSessions(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.acquire(chatStreamRequest{Brand: "claude", AgentID: "other", Prompt: "x", CLISessionID: "s1"}, nil); !errors.Is(err, errChatConflict) {
		t.Fatalf("another agent: %v", err)
	}
	if _, err := s.acquire(chatStreamRequest{Brand: "claude", Prompt: "x", CLISessionID: "s1", WorkDir: t.TempDir()}, nil); !errors.Is(err, errChatConflict) {
		t.Fatalf("another folder: %v", err)
	}

	// The new alias is gone (a rebind recovery could not write it): the
	// canonical record answers, and the turn writes the alias.
	newAlias := filepath.Join(s.dir, chatAlias("s2", "claude")+".json")
	if err := os.Remove(newAlias); err != nil {
		t.Fatal(err)
	}
	rec, err := s.acquire(chatStreamRequest{Brand: "claude", Prompt: "x", CLISessionID: "s1"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if rec.ID != id || rec.ProviderID != "s2" || rec.AccountID != "b" {
		t.Fatalf("stale id acquired %+v", rec.chatMetadata)
	}
	s.release(rec)
	if _, err := os.Stat(newAlias); err != nil {
		t.Fatalf("the alias was not written again: %v", err)
	}

	// An alias at s2 that another chat holds: nothing safe to redirect to.
	stateDir := filepath.Dir(s.dir)
	data, err := os.ReadFile(newAlias)
	if err != nil {
		t.Fatal(err)
	}
	var foreign chatMetadata
	if err := json.Unmarshal(data, &foreign); err != nil {
		t.Fatal(err)
	}
	foreign.ID = room.NewChatBridgeSessionID("foreign")
	data, _ = json.Marshal(foreign)
	if err := os.WriteFile(newAlias, data, 0o600); err != nil {
		t.Fatal(err)
	}
	fresh, err := NewChatStreamSessions(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	names := func() []string {
		paths, _ := filepath.Glob(filepath.Join(s.dir, "*.json"))
		return paths
	}
	was := len(names())
	if _, err := fresh.acquire(chatStreamRequest{Brand: "claude", Prompt: "x", CLISessionID: "s1"}, nil); !errors.Is(err, errChatConflict) {
		t.Fatalf("alias of another chat: %v", err)
	}
	if got := len(names()); got != was {
		t.Fatalf("a refused stale id wrote a record: %d files, were %d", got, was)
	}
}

// Test 3: the rules from before fix 3. A stale alias whose chat has no
// canonical record any more is not stale: it is taken as it is, as before
// H3.2d. An id nothing knows opens a new record of its own.
func TestChatSessionsStaleIDWithoutItsChat(t *testing.T) {
	dir, id := staleStore(t)
	if err := os.Remove(filepath.Join(dir, "chat-stream", id+".json")); err != nil {
		t.Fatal(err)
	}
	s, err := NewChatStreamSessions(dir)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := s.acquire(chatStreamRequest{Brand: "claude", Prompt: "x", CLISessionID: "s1"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if rec.ID != id || rec.ProviderID != "s1" || rec.AccountID != "a" {
		t.Fatalf("alias without its canonical record acquired %+v", rec.chatMetadata)
	}
	s.release(rec)

	unknown, err := s.acquire(chatStreamRequest{Brand: "claude", Prompt: "x", CLISessionID: "nobody"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if unknown.ID == id || unknown.ProviderID != "nobody" || unknown.AccountID != "" {
		t.Fatalf("unknown id acquired %+v", unknown.chatMetadata)
	}
	s.release(unknown)
}
