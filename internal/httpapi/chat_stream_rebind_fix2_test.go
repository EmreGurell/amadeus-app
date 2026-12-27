package httpapi

import (
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"amadeus/internal/harness/room"
	"amadeus/internal/router"
)

// H3.2d fix 2. 1: the leave to rebind is only the limit retry's own
// candidate's (chatTurn.prepareSession). 2: a rebind leaves one binding on
// disk wherever it stops (ChatStreamSessions.bind).

func accountSwitches(events []router.StreamEvent) string {
	var out []string
	for _, e := range events {
		if e.Type == "account_switch" {
			out = append(out, e.FromAccount+"→"+e.ToAccount)
		}
	}
	return strings.Join(out, " ")
}

// A limit (S1), then B fails before it names a session with something that is
// not a limit: C gets no leave. It is refused as before H3.2d (another
// account, conflict) and the chat stays on S1 and A.
func TestBridgeFailoverNoRebindAfterANonLimitFailure(t *testing.T) {
	f := newBridgeFailoverFixtureCooldown(t, time.Minute, "claude-a", "claude-b", "claude-c")
	f.modes("claude-a", "limit")
	f.modes("claude-b", "precrash")
	status, events := f.post(map[string]any{"prompt": "merhaba"})
	t.Logf("flow: status %d %s", status, eventFlow(events))
	if status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	e, ok := eventOf(events, "error")
	if !ok || e.Message != errChatConflict.Error() || countEvents(events, "done") != 0 {
		t.Fatalf("flow: %s", eventFlow(events))
	}
	if calls := strings.Join(f.accounts(), " "); calls != "claude-a claude-b" {
		t.Fatalf("calls ran on %s", calls)
	}
	if got := accountSwitches(events); got != "claude-a→claude-b" {
		t.Fatalf("account_switch %q", got)
	}
	f.requireBoundTo(fakeSessionID(1), "claude-a")
}

// The chain rule: A limit (S1), B limit before it names a session, C. Every
// attempt was a limit and the record is still on S1 and A, bound by the first
// of them: C may take the chat over. Each move is told from the account shown
// last.
func TestBridgeFailoverRebindAcrossALimitChain(t *testing.T) {
	f := newBridgeFailoverFixtureCooldown(t, time.Minute, "claude-a", "claude-b", "claude-c")
	f.modes("claude-a", "limit")
	f.modes("claude-b", "prelimit")
	status, events := f.post(map[string]any{"prompt": "merhaba"})
	t.Logf("flow: status %d %s", status, eventFlow(events))
	if status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	requireNoError(t, events)
	if calls := strings.Join(f.accounts(), " "); calls != "claude-a claude-b claude-c" {
		t.Fatalf("calls ran on %s", calls)
	}
	third := fakeSessionID(3)
	if lastSessionID(events) != third {
		t.Fatalf("last session = %s", lastSessionID(events))
	}
	if got := accountSwitches(events); got != "claude-a→claude-b claude-b→claude-c" {
		t.Fatalf("account_switch %q", got)
	}
	f.requireBoundTo(third, "claude-c")
	f.requireNoAlias(fakeSessionID(1))
}

// A limit (S1), B limit after it named S2 (the chat moved to S2 and B), C:
// the chat ends on C, as before.
func TestBridgeFailoverRebindTwiceAcrossLimits(t *testing.T) {
	f := newBridgeFailoverFixtureCooldown(t, time.Minute, "claude-a", "claude-b", "claude-c")
	f.modes("claude-a", "limit")
	f.modes("claude-b", "limit")
	status, events := f.post(map[string]any{"prompt": "merhaba"})
	t.Logf("flow: status %d %s", status, eventFlow(events))
	if status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	requireNoError(t, events)
	third := fakeSessionID(3)
	if lastSessionID(events) != third {
		t.Fatalf("last session = %s", lastSessionID(events))
	}
	if got := accountSwitches(events); got != "claude-a→claude-b claude-b→claude-c" {
		t.Fatalf("account_switch %q", got)
	}
	f.requireBoundTo(third, "claude-c")
	f.requireNoAlias(fakeSessionID(1))
	f.requireNoAlias(fakeSessionID(2))
}

// After the commit the old alias cannot be removed: the turn goes on on the
// second session, and the old alias, left on disk, names nothing.
func TestBridgeFailoverRebindOldAliasLeftBehind(t *testing.T) {
	f := newBridgeFailoverFixtureCooldown(t, time.Minute, "claude-a", "claude-b")
	first, second := fakeSessionID(1), fakeSessionID(2)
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
	t.Logf("flow: status %d %s", status, eventFlow(events))
	if status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	requireNoError(t, events)
	if lastSessionID(events) != second {
		t.Fatalf("last session = %s", lastSessionID(events))
	}
	if meta, err := f.sessions.chatMetadataForCLI(first); err != nil || meta.ID != "" {
		t.Fatalf("the old alias names %+v (%v)", meta, err)
	}
	if meta, err := f.sessions.chatMetadataForCLI(second); err != nil || meta.AccountID != "claude-b" {
		t.Fatalf("second session names %+v (%v)", meta, err)
	}
	f.requireBoundTo(second, "claude-b")
}

// rebindOnStore opens a store in stateDir, binds a new chat to s1 on a, and
// rebinds it to s2 on b with the given seams. It returns the chat's id and
// bind's error.
func rebindOnStore(t *testing.T, stateDir string, fail func(string) error, after func(string)) (string, error) {
	t.Helper()
	s, err := NewChatStreamSessions(stateDir)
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
	s.markRebind(rec, "a", false)
	s.failRebindStep, s.afterRebindStep = fail, after
	err = s.bind(rec, "s2", "b")
	s.release(rec)
	return rec.ID, err
}

// requireOneBinding opens a new store in stateDir: the chat is found by
// valid alone, on account. A request with stale: when the old id's alias is
// still on disk (staleKnown), it is the chat's request and runs on valid and
// account (fix 3: redirected, every time, and refused while the chat is
// busy); when it is not, stale is an unknown id and gets a new record of its
// own. Either way the chat goes on with valid and nothing binds stale.
func requireOneBinding(t *testing.T, stateDir, chatID, valid, account, stale string, staleKnown bool) {
	t.Helper()
	s, err := NewChatStreamSessions(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if meta, err := s.chatMetadataForCLI(valid); err != nil || meta.ID != chatID || meta.AccountID != account {
		t.Fatalf("%s names %+v (%v), want the chat on %s", valid, meta, err, account)
	}
	if meta, err := s.chatMetadataForCLI(stale); err != nil || meta.ID != "" {
		t.Fatalf("stale %s names %+v (%v)", stale, meta, err)
	}
	stalePath := filepath.Join(s.dir, chatAlias(stale, "claude")+".json")
	staleBefore, staleErr := os.ReadFile(stalePath)
	if (staleErr == nil) != staleKnown {
		t.Fatalf("stale alias on disk: %t, want %t", staleErr == nil, staleKnown)
	}
	if staleKnown {
		for range 2 {
			rec, err := s.acquire(chatStreamRequest{Brand: "claude", Prompt: "x", CLISessionID: stale}, nil)
			if err != nil {
				t.Fatalf("stale id: %v", err)
			}
			if rec.ID != chatID || rec.ProviderID != valid || rec.AccountID != account {
				t.Fatalf("stale id acquired %+v, want the chat on %s / %s", rec.chatMetadata, valid, account)
			}
			for _, id := range []string{stale, valid} {
				if _, err := s.acquire(chatStreamRequest{Brand: "claude", Prompt: "x", CLISessionID: id}, nil); !errors.Is(err, errChatConflict) {
					t.Fatalf("%s while the chat is busy: %v", id, err)
				}
			}
			if err := s.bind(rec, valid, account); err != nil {
				t.Fatalf("the chat cannot go on: %v", err)
			}
			s.release(rec)
		}
		if data, err := os.ReadFile(stalePath); err != nil || string(data) != string(staleBefore) {
			t.Fatalf("the stale alias changed: %q (%v)", data, err)
		}
	} else {
		other, err := s.acquire(chatStreamRequest{Brand: "claude", Prompt: "x", CLISessionID: stale}, nil)
		if err != nil {
			t.Fatalf("stale id: %v", err)
		}
		if other.ID == chatID {
			t.Fatalf("the unknown id %s made a second record of the chat", stale)
		}
		// The chat is not taken by it: the valid id still finds it, idle.
		rec, err := s.acquire(chatStreamRequest{Brand: "claude", Prompt: "x", CLISessionID: valid}, nil)
		if err != nil {
			t.Fatalf("valid id: %v", err)
		}
		if rec.ID != chatID || rec.ProviderID != valid || rec.AccountID != account {
			t.Fatalf("valid id acquired %+v", rec.chatMetadata)
		}
		if err := s.bind(rec, valid, account); err != nil {
			t.Fatalf("the chat cannot go on: %v", err)
		}
		s.release(rec)
		s.release(other)
	}
	if staleKnown {
		requireOnlyChatRecords(t, s.dir, chatID)
	}
	if meta, err := s.chatMetadataForCLI(stale); err != nil || meta.ID == chatID {
		t.Fatalf("stale %s names the chat: %+v (%v)", stale, meta, err)
	}
	// One more open: still the same one binding.
	again, err := NewChatStreamSessions(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if meta, err := again.chatMetadataForCLI(valid); err != nil || meta.ID != chatID {
		t.Fatalf("reopened: %s names %+v (%v)", valid, meta, err)
	}
}

func TestChatSessionsRebindLeavesOneBinding(t *testing.T) {
	failure := errors.New("disk full")
	failOn := func(steps ...string) func(string) error {
		return func(step string) error {
			for _, s := range steps {
				if s == step {
					return failure
				}
			}
			return nil
		}
	}
	t.Run("the commit fails", func(t *testing.T) {
		dir := t.TempDir()
		id, err := rebindOnStore(t, dir, failOn("canonical"), nil)
		if !errors.Is(err, failure) {
			t.Fatalf("bind = %v", err)
		}
		requireOneBinding(t, dir, id, "s1", "a", "s2", false)
	})
	for name, c := range map[string]struct {
		steps      []string
		staleKnown bool
	}{
		"(a) the new alias is not written":                   {[]string{"alias"}, false},
		"(b) the old alias is not removed":                   {[]string{"remove"}, true},
		"(c) neither: no new alias, the old one left behind": {[]string{"alias", "remove"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			id, err := rebindOnStore(t, dir, failOn(c.steps...), nil)
			if err != nil {
				t.Fatalf("bind after the commit = %v", err)
			}
			requireOneBinding(t, dir, id, "s2", "b", "s1", c.staleKnown)
		})
	}
}

// (d) The process stops after each step: the store's directory as it was
// then is opened again.
func TestChatSessionsRebindInterrupted(t *testing.T) {
	dir := t.TempDir()
	snapshots := map[string]string{}
	snap := func(name string) {
		to := t.TempDir()
		copyTree(t, dir, to)
		snapshots[name] = to
	}
	id, err := rebindOnStore(t, dir, func(step string) error {
		if step == "canonical" {
			snap("before")
		}
		return nil
	}, snap)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for name := range snapshots {
		names = append(names, name)
	}
	sort.Strings(names)
	if strings.Join(names, " ") != "alias before canonical remove" {
		t.Fatalf("snapshots %v", names)
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			if name == "before" {
				requireOneBinding(t, snapshots[name], id, "s1", "a", "s2", false)
				return
			}
			// Until the old alias is removed, the old id is redirected.
			requireOneBinding(t, snapshots[name], id, "s2", "b", "s1", name != "remove")
		})
	}
}

func copyTree(t *testing.T, from, to string) {
	t.Helper()
	err := filepath.WalkDir(from, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		target := filepath.Join(to, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Records an earlier version wrote, which no rebind ever moved, load as
// before: a canonical record that names no session, or none at all, leaves
// the alias as it is, and opening the store writes nothing.
func TestChatSessionsRecordsBeforeTheCanonicalRule(t *testing.T) {
	state := t.TempDir()
	dir := filepath.Join(state, "chat-stream")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	work, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	quoted := `"` + work + `"`
	first := room.NewChatBridgeSessionID("legacy1")
	second := room.NewChatBridgeSessionID("legacy2")
	files := map[string]string{
		// legacy1: its first save under its own id, then its alias (no brand:
		// written before brand-aware sessions).
		first + ".json": `{"id":"` + first + `","brand":"claude","target":"brand:claude","workdir":` + quoted + `,"first_heartbeat_id":"hb"}`,
		chatAlias("p-old", "claude") + ".json": `{"id":"` + first + `","target":"brand:claude","workdir":` + quoted +
			`,"account_id":"a","provider_id":"p-old"}`,
		// legacy2: an alias alone.
		chatAlias("p-codex", "codex") + ".json": `{"id":"` + second + `","brand":"codex","target":"brand:codex","workdir":` + quoted +
			`,"account_id":"c","provider_id":"p-codex"}`,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s, err := NewChatStreamSessions(state)
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(data) != body {
			t.Fatalf("opening the store changed %s: %q (%v)", name, data, err)
		}
	}
	if meta, err := s.chatMetadataForCLI("p-old"); err != nil || meta.ID != first || meta.AccountID != "a" || meta.Brand != "claude" {
		t.Fatalf("p-old names %+v (%v)", meta, err)
	}
	if meta, err := s.chatMetadataForCLI("p-codex"); err != nil || meta.ID != second || meta.AccountID != "c" {
		t.Fatalf("p-codex names %+v (%v)", meta, err)
	}
	for _, b := range []chatStreamRequest{
		{Brand: "claude", Prompt: "x", CLISessionID: "p-old"},
		{Brand: "codex", Prompt: "x", CLISessionID: "p-codex"},
	} {
		rec, err := s.acquire(b, nil)
		if err != nil {
			t.Fatalf("%s: %v", b.CLISessionID, err)
		}
		if rec.ProviderID != b.CLISessionID || rec.WorkDir == "" {
			t.Fatalf("%s acquired %+v", b.CLISessionID, rec.chatMetadata)
		}
		s.release(rec)
	}
}
