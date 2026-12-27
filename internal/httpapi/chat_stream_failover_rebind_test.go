package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/router"
)

// H3.2d fix 1: a new chat's record stays bound to the limited attempt's
// session until the retry names its own, which then replaces it at once
// (ChatStreamSessions.bind). In between, that first session still finds the
// running chat; a retry that names nothing leaves the chat on it.

// waitFile waits until path exists.
func waitFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s never appeared", filepath.Base(path))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// open lets an account's gated call go on.
func (f *bridgeFailoverFixture) open(account string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, account+".go"), nil, 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *bridgeFailoverFixture) scratchFolders() int {
	f.t.Helper()
	dirs, err := filepath.Glob(filepath.Join(f.sessions.workspace, "*"))
	if err != nil {
		f.t.Fatal(err)
	}
	return len(dirs)
}

// requireBoundTo: the record under provider's alias is the chat's, bound to
// provider on account, and no other record names a session or an account.
func (f *bridgeFailoverFixture) requireBoundTo(provider, account string) chatMetadata {
	f.t.Helper()
	meta, ok := f.record(provider)
	if !ok || meta.ProviderID != provider || meta.AccountID != account {
		f.t.Fatalf("record of %s = %+v (found %t), want it on %s", provider, meta, ok, account)
	}
	bound := 0
	records := f.records()
	for name, m := range records {
		if canonical, ok := records[m.ID+".json"]; ok && name != m.ID+".json" &&
			canonical.ProviderID != "" && canonical.ProviderID != m.ProviderID {
			// A stale alias a rebind left behind (staleAliasLocked): kept as
			// the old id's pointer to its chat, it binds nothing (fix 3).
			continue
		}
		if name == m.ID+".json" {
			// The chat's canonical record (bind): it names no session, or
			// this one.
			if m.ProviderID != "" && (m.ProviderID != provider || m.AccountID != account) {
				f.t.Fatalf("canonical record %s = %+v, want it on %s / %s", name, m, provider, account)
			}
			continue
		}
		if m.ProviderID != "" || m.AccountID != "" {
			bound++
		}
	}
	if bound != 1 {
		f.t.Fatalf("records = %+v", f.records())
	}
	return meta
}

// Test 1: after the first account named its session and hit the limit, and
// before the second account's attempt names its own, that first session is
// still the running chat's: another request on it is refused and opens
// nothing. The second session then takes the chat over at once.
func TestBridgeFailoverRebindGapRefusesTheFirstSession(t *testing.T) {
	f := newBridgeFailoverFixtureCooldown(t, time.Minute, "claude-a", "claude-b")
	f.modes("claude-a", "limit")
	f.modes("claude-b", "gated")
	type answer struct {
		code int
		body []byte
	}
	done := make(chan answer, 1)
	go func() {
		response := httptest.NewRecorder()
		f.h.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/chat/stream", strings.NewReader(`{"brand":"claude","prompt":"merhaba"}`)))
		done <- answer{response.Code, response.Body.Bytes()}
	}()
	defer f.open("claude-b")
	waitFile(t, filepath.Join(f.dir, "claude-b.gated"))

	first, second := fakeSessionID(1), fakeSessionID(2)
	// The gap: the retry runs and has named nothing yet.
	if meta, ok := f.record(first); !ok || meta.AccountID != "claude-a" {
		t.Fatalf("during the retry the record of %s = %+v (found %t)", first, meta, ok)
	}
	files, folders := len(f.records()), f.scratchFolders()
	status, _ := f.post(map[string]any{"prompt": "araya", "cli_session_id": first})
	if status != http.StatusConflict {
		t.Fatalf("resume of the first session during the retry: status %d", status)
	}
	if len(f.records()) != files || f.scratchFolders() != folders {
		t.Fatalf("the refused request opened something: records %d→%d, folders %d→%d",
			files, len(f.records()), folders, f.scratchFolders())
	}
	if calls := strings.Join(f.accounts(), " "); calls != "claude-a claude-b" {
		t.Fatalf("calls ran on %s", calls)
	}

	f.open("claude-b")
	got := <-done
	if got.code != http.StatusOK {
		t.Fatalf("status %d", got.code)
	}
	events := decodeNDJSON(t, got.body)
	t.Logf("flow: %s", eventFlow(events))
	requireNoError(t, events)
	if lastSessionID(events) != second {
		t.Fatalf("last session = %s", lastSessionID(events))
	}
	f.requireBoundTo(second, "claude-b")
	f.requireNoAlias(first)
}

// Test 2: the retry ends before it names a session. The chat stays bound to
// the first account's session, the id the client holds, and the next turn
// resumes it there on the same record.
func TestBridgeFailoverRetryWithoutSessionKeepsTheFirst(t *testing.T) {
	resumeNext := func(t *testing.T, f *bridgeFailoverFixture, calls int) {
		t.Helper()
		first := fakeSessionID(1)
		before := f.requireBoundTo(first, "claude-a")
		files := len(f.records())
		// The first account's cooldown (failoverCooldown) is over.
		time.Sleep(3 * failoverCooldown)
		status, next := f.post(map[string]any{"prompt": "devam", "cli_session_id": first})
		t.Logf("next turn flow: %s", eventFlow(next))
		if status != http.StatusOK {
			t.Fatalf("next status = %d", status)
		}
		requireNoError(t, next)
		got := f.accounts()
		if len(got) != calls+1 || got[calls] != "claude-a" || !strings.Contains(f.args(calls+1), "--resume\n"+first+"\n") {
			t.Fatalf("next turn ran on %v with argv %s", got, f.args(calls+1))
		}
		if after := f.requireBoundTo(first, "claude-a"); after.ID != before.ID {
			t.Fatalf("the next turn opened another record: %+v → %+v", before, after)
		}
		if len(f.records()) != files {
			t.Fatalf("records %d → %d", files, len(f.records()))
		}
	}

	t.Run("the retry fails", func(t *testing.T) {
		f := newBridgeFailoverFixture(t, "claude-a", "claude-b")
		f.modes("claude-a", "limit")
		f.modes("claude-b", "precrash")
		status, events := f.post(map[string]any{"prompt": "merhaba"})
		t.Logf("flow: status %d %s", status, eventFlow(events))
		if status != http.StatusOK {
			t.Fatalf("status = %d", status)
		}
		if _, ok := eventOf(events, "error"); !ok || countEvents(events, "done") != 0 {
			t.Fatalf("flow: %s", eventFlow(events))
		}
		if calls := strings.Join(f.accounts(), " "); calls != "claude-a claude-b" {
			t.Fatalf("calls ran on %s", calls)
		}
		if lastSessionID(events) != fakeSessionID(1) {
			t.Fatalf("last session = %s", lastSessionID(events))
		}
		resumeNext(t, f, 2)
	})

	t.Run("the turn is stopped", func(t *testing.T) {
		f := newBridgeFailoverFixture(t, "claude-a", "claude-b")
		f.modes("claude-a", "limit")
		f.modes("claude-b", "gated")
		defer f.open("claude-b")
		server := httptest.NewServer(f.h)
		defer server.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/chat/stream", strings.NewReader(`{"brand":"claude","prompt":"merhaba"}`))
		if err != nil {
			t.Fatal(err)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		turnID := res.Header.Get("X-Amadeus-Turn-Id")
		if res.StatusCode != http.StatusOK || turnID == "" {
			t.Fatalf("status %d turn %q", res.StatusCode, turnID)
		}
		waitFile(t, filepath.Join(f.dir, "claude-b.gated"))
		if rec := doRequest(t, f.h, http.MethodPost, "/v1/chat/turns/"+turnID+"/cancel", "", nil); rec.Code != http.StatusNoContent {
			t.Fatalf("cancel status %d", rec.Code)
		}
		decoder := json.NewDecoder(res.Body)
		var events []router.StreamEvent
		for {
			var e router.StreamEvent
			if err := decoder.Decode(&e); err != nil {
				break
			}
			events = append(events, e)
		}
		t.Logf("flow: %s", eventFlow(events))
		if countEvents(events, "done") != 0 || lastSessionID(events) != fakeSessionID(1) {
			t.Fatalf("flow: %s", eventFlow(events))
		}
		waitReleased(t, f, fakeSessionID(1))
		resumeNext(t, f, 2)
	})
}

// waitReleased waits until the chat named by provider is no longer running.
func waitReleased(t *testing.T, f *bridgeFailoverFixture, provider string) {
	t.Helper()
	key := chatAlias(provider, "claude")
	deadline := time.Now().Add(5 * time.Second)
	for {
		f.sessions.mu.Lock()
		rec := f.sessions.records[key]
		running := rec != nil && rec.active
		f.sessions.mu.Unlock()
		if !running {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the stopped turn never released its chat")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Test 4: the mark lives only in the limit retry of a new chat's turn. A
// resumed chat whose CLI names another session is refused as before, after a
// failover turn too, and with or without a limit before it.
func TestBridgeFailoverRebindDoesNotLeak(t *testing.T) {
	f := newBridgeFailoverFixture(t, "claude-a", "claude-b")
	f.modes("claude-a", "limit")
	status, events := f.post(map[string]any{"prompt": "merhaba"})
	if status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	requireNoError(t, events)
	serving := fakeSessionID(2)
	f.requireBoundTo(serving, "claude-b")

	t.Run("another session on the next turn", func(t *testing.T) {
		f.modes("claude-b", "newsession")
		status, next := f.post(map[string]any{"prompt": "devam", "cli_session_id": serving})
		t.Logf("flow: status %d %s", status, eventFlow(next))
		e, ok := eventOf(next, "error")
		if status != http.StatusOK || !ok || e.Message != errChatConflict.Error() {
			t.Fatalf("flow: %s", eventFlow(next))
		}
		f.requireBoundTo(serving, "claude-b")
	})
	t.Run("another session after a limit on a resumed chat", func(t *testing.T) {
		f.modes("claude-b", "limit", "newsession")
		status, next := f.post(map[string]any{"prompt": "devam", "cli_session_id": serving, "wait_for_account": true})
		t.Logf("flow: status %d %s", status, eventFlow(next))
		e, ok := eventOf(next, "error")
		if status != http.StatusOK || !ok || e.Message != errChatConflict.Error() {
			t.Fatalf("flow: %s", eventFlow(next))
		}
		f.requireBoundTo(serving, "claude-b")
	})
}

// Test 4, on the store: a mark needs the limited attempt's account and ends
// with the turn; without it, another session or account is refused.
func TestChatSessionsRebindMark(t *testing.T) {
	s, err := NewChatStreamSessions(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rec, err := s.acquire(chatStreamRequest{Brand: "claude", Prompt: "x"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.bind(rec, "s1", "a"); err != nil {
		t.Fatal(err)
	}
	s.markRebind(rec, "b", false) // not the account the chat is bound to
	if s.accountAllowed(rec, "b") || s.bind(rec, "s2", "b") != errChatConflict {
		t.Fatal("a mark for another account let the chat move")
	}
	s.markRebind(rec, "a", false)
	if !s.accountAllowed(rec, "b") {
		t.Fatal("a marked chat refused the retry's account")
	}
	// The next candidate, after a failure that was not a limit: the mark is
	// gone again.
	s.markRebind(rec, "", false)
	if s.accountAllowed(rec, "b") || s.bind(rec, "s2", "b") != errChatConflict {
		t.Fatal("the mark outlived its candidate")
	}
	// A limit chain lets a record bound to an earlier limited account move.
	s.markRebind(rec, "c", true)
	if !s.accountAllowed(rec, "b") {
		t.Fatal("a limit chain refused the retry's account")
	}
	s.release(rec)
	if s.accountAllowed(rec, "b") || s.bind(rec, "s2", "b") != errChatConflict {
		t.Fatal("the mark outlived the turn")
	}
	if rec.ProviderID != "s1" || rec.AccountID != "a" {
		t.Fatalf("record = %+v", rec.chatMetadata)
	}

	// Taken once: after the rebind, a third session is refused.
	rec, err = s.acquire(chatStreamRequest{Brand: "claude", Prompt: "x", CLISessionID: "s1"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.markRebind(rec, "a", false)
	if err := s.bind(rec, "s2", "b"); err != nil {
		t.Fatal(err)
	}
	if err := s.bind(rec, "s3", "b"); err != errChatConflict {
		t.Fatalf("bind after the rebind: %v", err)
	}
	if meta, err := s.chatMetadataForCLI("s1"); err != nil || meta.ID != "" {
		t.Fatalf("s1 still names %+v (%v)", meta, err)
	}
	if meta, err := s.chatMetadataForCLI("s2"); err != nil || meta.ID != rec.ID || meta.AccountID != "b" {
		t.Fatalf("s2 names %+v (%v)", meta, err)
	}
}

// Test 6: the rebind's writes fail. The chat stays bound to the first
// session alone and the turn ends with the error.
func TestBridgeFailoverRebindWriteFailure(t *testing.T) {
	failure := errors.New("disk full")
	// Fix 2: the commit is the canonical record's write (bind); a failure
	// after it is the next test's.
	for _, step := range []string{"commit (any write naming the new session)", "commit (the canonical record)"} {
		t.Run(step, func(t *testing.T) {
			f := newBridgeFailoverFixtureCooldown(t, time.Minute, "claude-a", "claude-b")
			second := fakeSessionID(2)
			f.sessions.mu.Lock()
			if strings.HasPrefix(step, "commit (any") {
				f.sessions.failSave = func(meta chatMetadata) error {
					if meta.ProviderID == second {
						return failure
					}
					return nil
				}
			} else {
				f.sessions.failRebindStep = func(step string) error {
					if step == "canonical" {
						return failure
					}
					return nil
				}
			}
			f.sessions.mu.Unlock()
			f.modes("claude-a", "limit")
			status, events := f.post(map[string]any{"prompt": "merhaba"})
			t.Logf("flow: status %d %s", status, eventFlow(events))
			if status != http.StatusOK {
				t.Fatalf("status %d", status)
			}
			e, ok := eventOf(events, "error")
			if !ok || !strings.Contains(e.Message, failure.Error()) || countEvents(events, "done") != 0 {
				t.Fatalf("flow: %s", eventFlow(events))
			}
			f.requireBoundTo(fakeSessionID(1), "claude-a")
			if _, ok := f.record(second); ok {
				t.Fatalf("the failed rebind left %s a record", second)
			}
			// In memory too: the first session's id is the chat's, the second's
			// names nothing.
			if meta, err := f.sessions.chatMetadataForCLI(fakeSessionID(1)); err != nil || meta.AccountID != "claude-a" {
				t.Fatalf("first session names %+v (%v)", meta, err)
			}
			if meta, err := f.sessions.chatMetadataForCLI(second); err != nil || meta.ID != "" {
				t.Fatalf("second session names %+v (%v)", meta, err)
			}
		})
	}
}
