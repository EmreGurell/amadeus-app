package httpapi

// H8.5b: moving a limited Claude CLI chat to another account with its history.
// The fake claude of chat_stream_failover_test.go runs the turns; fixtures are
// written here, no real session file or account directory is read.

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/claudesessions"
	"amadeus/internal/cliexec"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

type moveFixture struct {
	*bridgeFailoverFixture
	base    string // accounts config base dir
	state   string // the chats' store folder (its parent)
	router  *router.Router
	pool    *accounts.Table
	logs    *bytes.Buffer
	handler http.Handler
}

// writeMoveWrapper wraps the failover fake claude: before each real call it
// records the account's config dir and whether the resumed session's file is
// in it (the encoded folder name is read from <dir>/enc).
func writeMoveWrapper(t *testing.T, dir, account, real string) string {
	t.Helper()
	body := `#!/bin/sh
if [ "$7" = '--setting-sources' ]; then exec @REAL@ "$@"; fi
resume=""; prev=""
for a in "$@"; do [ "$prev" = "--resume" ] && resume="$a"; prev="$a"; done
enc=$(cat @DIR@/enc 2>/dev/null)
if [ -n "$resume" ] && [ -f "$CLAUDE_CONFIG_DIR/projects/$enc/$resume.jsonl" ]; then e=yes; else e=no; fi
printf '%s %s resume=%s file=%s\n' @ACCT@ "$CLAUDE_CONFIG_DIR" "$resume" "$e" >> @DIR@/cfg.log
exec @REAL@ "$@"
`
	body = strings.NewReplacer("@REAL@", shellQuoteTest(real), "@DIR@", shellQuoteTest(dir), "@ACCT@", shellQuoteTest(account)).Replace(body)
	path := filepath.Join(t.TempDir(), "wrap-"+account)
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func newMoveFixture(t *testing.T, accountIDs ...string) *moveFixture {
	t.Helper()
	f := &moveFixture{logs: &bytes.Buffer{}}
	log.SetOutput(f.logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	dir := t.TempDir()
	auth := testAccountAuthDeps(t)
	f.base = auth.ConfigBaseDir
	pool := accounts.New()
	for _, id := range accountIDs {
		real := writeFailoverClaude(t, dir, id)
		if err := pool.Add(accounts.Account{ID: id, Brand: "claude", Command: writeMoveWrapper(t, dir, id, real),
			ConfigEnv: "CLAUDE_CONFIG_DIR", Active: true}); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(f.base, id), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	f.pool = pool
	// Accounts a move must refuse.
	for _, a := range []accounts.Account{
		{ID: "claude-off", Brand: "claude", Command: "claude", Active: false},
		{ID: "codex-1", Brand: "codex", Command: "codex", Active: true},
		{ID: "claude-nologin", Brand: "claude", Command: "claude", Active: true},
	} {
		if err := pool.Add(a); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"claude-off", "codex-1"} {
		if err := os.MkdirAll(filepath.Join(f.base, id), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	agentTable := agents.New()
	for _, a := range []agents.Agent{
		{ID: "free", Name: "Free", Task: "t", Persona: "p", Brand: "claude"},
		{ID: "pinned", Name: "Pinned", Task: "t", Persona: "p", Brand: "claude", AccountID: accountIDs[0]},
	} {
		if err := agentTable.Add(a); err != nil {
			t.Fatal(err)
		}
	}
	f.router = router.New(pool, cliexec.New(f.base), receipt.NewWriter(t.TempDir()), router.WithAgents(agentTable),
		router.WithCooldown(failoverCooldown), router.WithAccountWaitPollInterval(5*time.Millisecond),
		router.WithAccountsConfigBaseDir(f.base))
	hf := newHarnessFixture(t, "http://127.0.0.1:1")
	t.Cleanup(func() { _ = hf.events.Close() })
	f.state = t.TempDir()
	sessions, err := NewChatStreamSessions(f.state)
	if err != nil {
		t.Fatal(err)
	}
	f.handler = NewHandler(f.router, testVaultStore(t), "", testMemDeps(t), agentTable, testRoomsDeps(t), testSkillsDeps(t), pool, auth, hf.deps,
		WithChatStreamSessions(sessions), WithClaudeImport(claudesessions.New(t.TempDir())))
	f.bridgeFailoverFixture = &bridgeFailoverFixture{t: t, dir: dir, h: f.handler, sessions: sessions}
	return f
}

type moveChat struct {
	sid, workdir, enc string
}

// startChat runs a first turn on the first account, in its own folder, and
// puts a session file for it in that account's config directory.
func (f *moveFixture) startChat(extra map[string]any) moveChat {
	f.t.Helper()
	work := f.t.TempDir()
	body := map[string]any{"prompt": "ilk", "workdir": work}
	for k, v := range extra {
		body[k] = v
	}
	status, events := f.post(body)
	if status != http.StatusOK {
		f.t.Fatalf("first turn: %d", status)
	}
	requireNoError(f.t, events)
	sid := lastSessionID(events)
	meta, ok := f.record(sid)
	if !ok {
		f.t.Fatalf("no record for %s", sid)
	}
	enc, err := claudesessions.EncodeWorkdir(meta.WorkDir)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.dir, "enc"), []byte(enc), 0o600); err != nil {
		f.t.Fatal(err)
	}
	c := moveChat{sid: sid, workdir: meta.WorkDir, enc: enc}
	f.writeSession(meta.AccountID, c, "{\"type\":\"user\",\"uuid\":\"u1\",\"message\":{\"role\":\"user\",\"content\":\"gizli istem\"}}\n")
	return c
}

func (f *moveFixture) sessionPath(account string, c moveChat) string {
	return filepath.Join(f.base, account, "projects", c.enc, c.sid+".jsonl")
}

func (f *moveFixture) writeSession(account string, c moveChat, data string) {
	f.t.Helper()
	p := f.sessionPath(account, c)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *moveFixture) readSession(account string, c moveChat) (string, bool) {
	f.t.Helper()
	data, err := os.ReadFile(f.sessionPath(account, c))
	if errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	if err != nil {
		f.t.Fatal(err)
	}
	return string(data), true
}

func (f *moveFixture) move(c moveChat, to string, headers map[string]string, extra map[string]any) (int, map[string]any) {
	f.t.Helper()
	body := map[string]any{"cli_session_id": c.sid, "account_id": to}
	for k, v := range extra {
		body[k] = v
	}
	raw, _ := json.Marshal(body)
	rec := doRequest(f.t, f.handler, http.MethodPost, "/v1/chat/account-move", string(raw), headers)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func (f *moveFixture) targets(c moveChat, query string) (int, accountMoveView) {
	f.t.Helper()
	rec := doRequest(f.t, f.handler, http.MethodGet, "/v1/chat/account-move?cli_session_id="+c.sid+query, "", nil)
	var out accountMoveView
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// cfgLog is what the wrapper recorded per call.
func (f *moveFixture) cfgLog() []string {
	data, _ := os.ReadFile(filepath.Join(f.dir, "cfg.log"))
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// limited ends a turn of the chat on a usage limit.
func (f *moveFixture) limited(c moveChat, account string) {
	f.t.Helper()
	f.modes(account, "limit")
	status, events := f.post(map[string]any{"prompt": "devam", "cli_session_id": c.sid})
	limit, ok := eventOf(events, "error")
	if status != http.StatusOK || !ok || limit.Code != router.CodeUsageLimit {
		f.t.Fatalf("no limit: %d %s", status, eventFlow(events))
	}
}

func (f *moveFixture) requireRecordOn(c moveChat, account string) {
	f.t.Helper()
	meta, ok := f.record(c.sid)
	if !ok || meta.AccountID != account {
		f.t.Fatalf("alias record = %+v, want account %s", meta, account)
	}
	for name, m := range f.records() {
		if m.ProviderID == c.sid && m.AccountID != account && m.AccountID != "" {
			f.t.Fatalf("record %s names %s, want %s", name, m.AccountID, account)
		}
	}
}

func TestAccountMoveContinuesTheChatOnTheOtherAccount(t *testing.T) {
	f := newMoveFixture(t, "claude-a", "claude-b")
	c := f.startChat(nil)
	f.limited(c, "claude-a")
	before, _ := f.readSession("claude-a", c)
	stateBefore := f.records()

	if code, view := f.targets(c, ""); code != 200 || view.AccountID != "claude-a" || strings.Join(view.Targets, ",") != "claude-b" {
		t.Fatalf("targets: %d %+v", code, view)
	}
	// Nothing moves by itself: the chat is still on A.
	f.requireRecordOn(c, "claude-a")
	if len(stateBefore) == 0 {
		t.Fatal("no records")
	}

	code, out := f.move(c, "claude-b", nil, nil)
	if code != 200 || out["account_id"] != "claude-b" {
		t.Fatalf("move: %d %v", code, out)
	}
	if got, ok := f.readSession("claude-b", c); !ok || got != before {
		t.Fatalf("copy in B = %q (%v), want %q", got, ok, before)
	}
	if after, _ := f.readSession("claude-a", c); after != before {
		t.Fatal("the source file changed")
	}
	if info, err := os.Stat(f.sessionPath("claude-b", c)); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("copy mode: %v %v", info, err)
	}
	f.requireRecordOn(c, "claude-b")

	// The next turn resumes the same id, on B, with the file there.
	time.Sleep(2 * failoverCooldown)
	status, events := f.post(map[string]any{"prompt": "devam", "cli_session_id": c.sid})
	requireNoError(t, events)
	if status != 200 || lastSessionID(events) != c.sid {
		t.Fatalf("next turn: %d %s", status, eventFlow(events))
	}
	calls := f.accounts()
	if calls[len(calls)-1] != "claude-b" {
		t.Fatalf("calls ran on %v", calls)
	}
	logLines := f.cfgLog()
	last := logLines[len(logLines)-1]
	if !strings.Contains(last, "claude-b "+filepath.Join(f.base, "claude-b")+" resume="+c.sid+" file=yes") {
		t.Fatalf("last call = %q", last)
	}
	if !strings.Contains(f.args(len(calls)), "--resume\n"+c.sid+"\n") {
		t.Fatalf("args = %q", f.args(len(calls)))
	}
	f.requireRecordOn(c, "claude-b")

	// The binding survives a restart of the gateway.
	reopened, err := NewChatStreamSessions(f.state)
	if err != nil {
		t.Fatal(err)
	}
	if meta, err := reopened.chatMetadataForCLI(c.sid); err != nil || meta.AccountID != "claude-b" {
		t.Fatalf("after restart: %+v %v", meta, err)
	}

	// No id, path or content in the logs.
	for _, secret := range []string{c.sid, c.enc, c.workdir, "gizli istem", "claude-b"} {
		for _, line := range strings.Split(f.logs.String(), "\n") {
			if strings.Contains(line, "claude-sessions:") && strings.Contains(line, secret) {
				t.Fatalf("log line leaks %q: %s", secret, line)
			}
		}
	}
	if !strings.Contains(f.logs.String(), "claude-sessions: move ok") {
		t.Fatalf("no move log: %s", f.logs)
	}
}

func TestAccountMoveBackReplacesTheOldCopy(t *testing.T) {
	f := newMoveFixture(t, "claude-a", "claude-b")
	c := f.startChat(nil)
	if code, out := f.move(c, "claude-b", nil, nil); code != 200 {
		t.Fatalf("move: %d %v", code, out)
	}
	// The chat went on in B.
	grown := "{\"type\":\"user\",\"uuid\":\"u1\",\"message\":{\"role\":\"user\",\"content\":\"gizli istem\"}}\n{\"type\":\"assistant\",\"uuid\":\"a1\"}\n"
	f.writeSession("claude-b", c, grown)
	time.Sleep(2 * failoverCooldown)
	if code, out := f.move(c, "claude-a", nil, nil); code != 200 {
		t.Fatalf("move back: %d %v", code, out)
	}
	if got, _ := f.readSession("claude-a", c); got != grown {
		t.Fatalf("A holds %q, want the grown copy", got)
	}
	f.requireRecordOn(c, "claude-a")
	if entries, _ := os.ReadDir(filepath.Dir(f.sessionPath("claude-a", c))); len(entries) != 1 {
		t.Fatalf("temp files left: %v", entries)
	}
}

func TestAccountMoveSameAccountIsANoOp(t *testing.T) {
	f := newMoveFixture(t, "claude-a", "claude-b")
	c := f.startChat(nil)
	if code, out := f.move(c, "claude-a", nil, nil); code != 200 || out["account_id"] != "claude-a" {
		t.Fatalf("%d %v", code, out)
	}
	if _, ok := f.readSession("claude-b", c); ok {
		t.Fatal("a no-op copied")
	}
}

func TestAccountMoveRunningChatAnswers409(t *testing.T) {
	f := newMoveFixture(t, "claude-a", "claude-b")
	c := f.startChat(nil)
	f.modes("claude-a", "gatedok")
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.post(map[string]any{"prompt": "uzun", "cli_session_id": c.sid})
	}()
	gated := filepath.Join(f.dir, "claude-a.gated")
	for i := 0; i < 400; i++ {
		if _, err := os.Stat(gated); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	code, out := f.move(c, "claude-b", nil, nil)
	if code != http.StatusConflict || out["code"] != "chat_busy" {
		t.Fatalf("running: %d %v", code, out)
	}
	if _, ok := f.readSession("claude-b", c); ok {
		t.Fatal("a refused move copied")
	}
	if err := os.WriteFile(filepath.Join(f.dir, "claude-a.go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	<-done
	f.requireRecordOn(c, "claude-a")
	// The refused move did not leave the chat held.
	if code, out := f.move(c, "claude-b", nil, nil); code != 200 {
		t.Fatalf("after the turn: %d %v", code, out)
	}
}

func TestAccountMoveHoldsTheChatAgainstTurns(t *testing.T) {
	f := newMoveFixture(t, "claude-a", "claude-b")
	c := f.startChat(nil)
	rec, _, err := f.sessions.holdForMove(c.sid)
	if err != nil {
		t.Fatal(err)
	}
	status, events := f.post(map[string]any{"prompt": "araya", "cli_session_id": c.sid})
	if status == http.StatusOK && len(events) > 0 && countEvents(events, "error") == 0 {
		t.Fatalf("a turn ran while the chat was held: %s", eventFlow(events))
	}
	if _, _, err := f.sessions.holdForMove(c.sid); !errors.Is(err, errChatConflict) {
		t.Fatalf("second hold: %v", err)
	}
	f.sessions.release(rec)
	if code, out := f.move(c, "claude-b", nil, nil); code != 200 {
		t.Fatalf("after release: %d %v", code, out)
	}
}

func TestAccountMoveIsOwnerOnly(t *testing.T) {
	f := newMoveFixture(t, "claude-a", "claude-b")
	c := f.startChat(nil)
	h := map[string]string{deviceIDHeader: "phone-1"}
	if code, out := f.move(c, "claude-b", h, nil); code != http.StatusForbidden || out["code"] != "owner_only" {
		t.Fatalf("POST by a device: %d %v", code, out)
	}
	if rec := doRequest(t, f.handler, http.MethodGet, "/v1/chat/account-move?cli_session_id="+c.sid, "", h); rec.Code != http.StatusForbidden {
		t.Fatalf("GET by a device: %d", rec.Code)
	}
	if _, ok := f.readSession("claude-b", c); ok {
		t.Fatal("a refused move copied")
	}
	if rec := doRequest(t, f.handler, http.MethodPut, "/v1/chat/account-move", "{}", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("PUT: %d", rec.Code)
	}
}

func TestAccountMoveRefusesAccountsThatCannotTakeIt(t *testing.T) {
	f := newMoveFixture(t, "claude-a", "claude-b")
	c := f.startChat(nil)
	for _, tc := range []struct{ to, code string }{
		{"codex-1", "account_invalid"},
		{"claude-off", "account_invalid"},
		{"claude-nologin", "account_not_logged_in"},
		{"nope", "account_invalid"},
		{"", "account_invalid"},
		{"../x", "account_invalid"},
	} {
		code, out := f.move(c, tc.to, nil, nil)
		if code != http.StatusUnprocessableEntity || out["code"] != tc.code {
			t.Errorf("to %q: %d %v, want %s", tc.to, code, out, tc.code)
		}
	}
	if code, out := f.move(moveChat{sid: "not-an-id"}, "claude-b", nil, nil); code != 400 || out["code"] != "invalid_id" {
		t.Errorf("bad id: %d %v", code, out)
	}
	if code, out := f.move(moveChat{sid: fakeSessionID(99)}, "claude-b", nil, nil); code != 422 || out["code"] != "workdir_required" {
		t.Errorf("unknown chat: %d %v", code, out)
	}
	big := strings.Repeat("a", maxAccountMoveBody)
	if code, out := f.move(c, big, nil, nil); code != http.StatusRequestEntityTooLarge || out["code"] != "body_too_large" {
		t.Errorf("big body: %d %v", code, out)
	}
	f.requireRecordOn(c, "claude-a")
	if _, ok := f.readSession("claude-b", c); ok {
		t.Fatal("a refused move copied")
	}
}

func TestAccountMoveRefusesAnAccountInCooldown(t *testing.T) {
	f := newMoveFixture(t, "claude-a", "claude-b")
	c := f.startChat(nil)
	f.router.MarkAccountCooldown("claude-b", time.Minute)
	if code, view := f.targets(c, ""); code != 200 || len(view.Targets) != 0 {
		t.Fatalf("targets: %d %+v", code, view)
	}
	if code, out := f.move(c, "claude-b", nil, nil); code != http.StatusConflict || out["code"] != "account_unavailable" {
		t.Fatalf("%d %v", code, out)
	}
}

func TestAccountMoveSeveralTargetsAreListed(t *testing.T) {
	f := newMoveFixture(t, "claude-a", "claude-b", "claude-c")
	c := f.startChat(nil)
	_, view := f.targets(c, "")
	if strings.Join(view.Targets, ",") != "claude-b,claude-c" {
		t.Fatalf("%+v", view)
	}
	if code, view := f.targets(moveChat{sid: fakeSessionID(77)}, ""); code != 200 || len(view.Targets) != 0 || view.AccountID != "" {
		t.Fatalf("unknown chat: %d %+v", code, view)
	}
	if rec := doRequest(t, f.handler, http.MethodGet, "/v1/chat/account-move?cli_session_id=x", "", nil); rec.Code != 400 {
		t.Fatalf("bad id: %d", rec.Code)
	}
}

func TestAccountMoveSourceProblemsLeaveTheChatOnItsAccount(t *testing.T) {
	f := newMoveFixture(t, "claude-a", "claude-b")
	c := f.startChat(nil)
	src := f.sessionPath("claude-a", c)
	original, _ := f.readSession("claude-a", c)

	// Missing.
	_ = os.Remove(src)
	if code, out := f.move(c, "claude-b", nil, nil); code != 404 || out["code"] != "session_file_missing" {
		t.Fatalf("missing: %d %v", code, out)
	}
	// A symlinked file, even to a real file in the same account.
	secret := filepath.Join(t.TempDir(), "elsewhere.jsonl")
	if err := os.WriteFile(secret, []byte("{\"x\":1}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, src); err != nil {
		t.Fatal(err)
	}
	if code, out := f.move(c, "claude-b", nil, nil); code != 422 || out["code"] != "source_unsafe" {
		t.Fatalf("symlinked file: %d %v", code, out)
	}
	_ = os.Remove(src)
	// A symlinked folder on the way.
	dir := filepath.Dir(src)
	moved := filepath.Join(t.TempDir(), "real")
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, dir); err != nil {
		t.Fatal(err)
	}
	if code, out := f.move(c, "claude-b", nil, nil); code != 422 || out["code"] != "source_unsafe" {
		t.Fatalf("symlinked folder: %d %v", code, out)
	}
	_ = os.Remove(dir)
	if err := os.Rename(moved, dir); err != nil {
		t.Fatal(err)
	}
	// Nothing but a half line.
	f.writeSession("claude-a", c, "{\"half\":")
	if code, out := f.move(c, "claude-b", nil, nil); code != 422 || out["code"] != "session_empty" {
		t.Fatalf("half line: %d %v", code, out)
	}
	if _, ok := f.readSession("claude-b", c); ok {
		t.Fatal("a failed move left a file in B")
	}
	f.requireRecordOn(c, "claude-a")
	f.writeSession("claude-a", c, original)
	if code, out := f.move(c, "claude-b", nil, nil); code != 200 {
		t.Fatalf("after repair: %d %v", code, out)
	}
}

func TestAccountMoveNeverFollowsOrReplacesALinkInTheTarget(t *testing.T) {
	f := newMoveFixture(t, "claude-a", "claude-b")
	c := f.startChat(nil)
	outside := t.TempDir()
	victim := filepath.Join(outside, "victim.jsonl")
	if err := os.WriteFile(victim, []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The final name in B is a link.
	dst := f.sessionPath("claude-b", c)
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, dst); err != nil {
		t.Fatal(err)
	}
	if code, out := f.move(c, "claude-b", nil, nil); code != 409 || out["code"] != "target_unsafe" {
		t.Fatalf("link as file: %d %v", code, out)
	}
	if data, _ := os.ReadFile(victim); string(data) != "keep\n" {
		t.Fatalf("the link's target was written: %q", data)
	}
	_ = os.Remove(dst)
	// The project folder in B is a link.
	if err := os.Remove(filepath.Dir(dst)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Dir(dst)); err != nil {
		t.Fatal(err)
	}
	if code, out := f.move(c, "claude-b", nil, nil); code != 409 || out["code"] != "target_unsafe" {
		t.Fatalf("link as folder: %d %v", code, out)
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 1 {
		t.Fatalf("something was written through the link: %v", entries)
	}
	f.requireRecordOn(c, "claude-a")
}

func TestAccountMoveCrashBetweenCopyAndRecordLeavesTheChatOnA(t *testing.T) {
	f := newMoveFixture(t, "claude-a", "claude-b")
	c := f.startChat(nil)
	f.sessions.failRebindStep = func(step string) error {
		if step == "canonical" {
			return errors.New("disk full")
		}
		return nil
	}
	if code, out := f.move(c, "claude-b", nil, nil); code != 500 || out["code"] != "move_failed" {
		t.Fatalf("%d %v", code, out)
	}
	f.sessions.failRebindStep = nil
	f.requireRecordOn(c, "claude-a")
	// A restart sees the same.
	reopened, err := NewChatStreamSessions(f.state)
	if err != nil {
		t.Fatal(err)
	}
	if meta, _ := reopened.chatMetadataForCLI(c.sid); meta.AccountID != "claude-a" {
		t.Fatalf("after restart: %+v", meta)
	}
	// The next turn still runs on A; and a new move works (the copy is replaced).
	status, events := f.post(map[string]any{"prompt": "devam", "cli_session_id": c.sid})
	requireNoError(t, events)
	if calls := f.accounts(); status != 200 || calls[len(calls)-1] != "claude-a" {
		t.Fatalf("turn after the failed move ran on %v", calls)
	}
	if code, out := f.move(c, "claude-b", nil, nil); code != 200 {
		t.Fatalf("retry: %d %v", code, out)
	}
}

func TestAccountMoveCrashBetweenCanonicalAndAliasStillMoves(t *testing.T) {
	f := newMoveFixture(t, "claude-a", "claude-b")
	c := f.startChat(nil)
	f.sessions.failRebindStep = func(step string) error {
		if step == "alias" {
			return errors.New("crash")
		}
		return nil
	}
	if code, out := f.move(c, "claude-b", nil, nil); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	f.sessions.failRebindStep = nil
	// On disk: the canonical record names B, the alias still A.
	alias, _ := f.record(c.sid)
	if alias.AccountID != "claude-a" {
		t.Fatalf("the alias should be the half-written one: %+v", alias)
	}
	// Whatever reads the alias sees the committed account...
	if meta, _ := f.sessions.chatMetadataForCLI(c.sid); meta.AccountID != "claude-b" {
		t.Fatalf("live: %+v", meta)
	}
	// ...a cold store too, and opening it writes the alias again.
	reopened, err := NewChatStreamSessions(f.state)
	if err != nil {
		t.Fatal(err)
	}
	if meta, _ := reopened.chatMetadataForCLI(c.sid); meta.AccountID != "claude-b" {
		t.Fatalf("after restart: %+v", meta)
	}
	f.requireRecordOn(c, "claude-b")
	if got, ok := f.readSession("claude-b", c); !ok || got == "" {
		t.Fatal("no copy in B")
	}
}

func TestAccountMoveOfAChatWhoseRecordNamesNoAccount(t *testing.T) {
	f := newMoveFixture(t, "claude-a", "claude-b")
	c := f.startChat(nil)
	// A chat imported from the terminal whose first turn never ran: a record
	// without an account (as acquire saved it before the turn named one).
	f.sessions.mu.Lock()
	for key, rec := range f.sessions.records {
		meta := rec.chatMetadata
		meta.AccountID = ""
		if err := f.sessions.save(key, meta); err != nil {
			t.Fatal(err)
		}
		if err := f.sessions.save(meta.ID, meta); err != nil {
			t.Fatal(err)
		}
	}
	f.sessions.records = map[string]*chatSession{}
	f.sessions.mu.Unlock()

	if code, out := f.move(c, "claude-b", nil, nil); code != 422 || out["code"] != "account_invalid" {
		t.Fatalf("without a source: %d %v", code, out)
	}
	if code, out := f.move(c, "claude-b", nil, map[string]any{"from_account_id": "claude-off"}); code != 422 {
		t.Fatalf("disabled source: %d %v", code, out)
	}
	if _, view := f.targets(c, "&from_account_id=claude-a"); strings.Join(view.Targets, ",") != "claude-b" {
		t.Fatalf("targets with a hint: %+v", view)
	}
	if code, out := f.move(c, "claude-b", nil, map[string]any{"from_account_id": "claude-a"}); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	f.requireRecordOn(c, "claude-b")
}

func TestAccountMoveAgentChats(t *testing.T) {
	f := newMoveFixture(t, "claude-a", "claude-b")
	free := f.startChat(map[string]any{"agent_id": "free"})
	if code, view := f.targets(free, ""); code != 200 || strings.Join(view.Targets, ",") != "claude-b" {
		t.Fatalf("free agent: %d %+v", code, view)
	}
	if code, out := f.move(free, "claude-b", nil, nil); code != 200 {
		t.Fatalf("free agent: %d %v", code, out)
	}
	// The next turn of an agent's chat runs on the record's account.
	time.Sleep(2 * failoverCooldown)
	status, events := f.post(map[string]any{"prompt": "devam", "cli_session_id": free.sid, "agent_id": "free"})
	requireNoError(t, events)
	if calls := f.accounts(); status != 200 || calls[len(calls)-1] != "claude-b" {
		t.Fatalf("agent turn ran on %v", calls)
	}

	// An agent pinned to A: its chat does not move to another account.
	pinned := f.startChat(map[string]any{"agent_id": "pinned"})
	if code, view := f.targets(pinned, ""); code != 200 || len(view.Targets) != 0 {
		t.Fatalf("pinned agent targets: %d %+v", code, view)
	}
	if code, out := f.move(pinned, "claude-b", nil, nil); code != 409 || out["code"] != "agent_pinned" {
		t.Fatalf("pinned agent: %d %v", code, out)
	}
	if _, ok := f.readSession("claude-b", pinned); ok {
		t.Fatal("a refused move copied")
	}
}

func TestAccountMoveOffMeansNoRouteAndNoCapability(t *testing.T) {
	h := cliUpdatesHandler(t, "")
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		if rec := doRequest(t, h, method, "/v1/chat/account-move?cli_session_id="+csID1, `{}`, nil); rec.Code != http.StatusNotFound {
			t.Fatalf("%s: %d, want 404", method, rec.Code)
		}
	}
	// On, but without the chats' store: no route either, no capability.
	f := newCSFixture(t)
	if rec := doRequest(t, f.h, http.MethodGet, "/v1/chat/account-move?cli_session_id="+csID1, "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("without the store: %d", rec.Code)
	}
	if rec := doRequest(t, f.h, http.MethodGet, "/v1/meta", "", nil); strings.Contains(rec.Body.String(), accountMoveCapability) {
		t.Fatalf("capability offered without the store: %s", rec.Body)
	}
	m := newMoveFixture(t, "claude-a", "claude-b")
	rec := doRequest(t, m.handler, http.MethodGet, "/v1/meta", "", nil)
	if !strings.Contains(rec.Body.String(), `"chat.account_move"`) {
		t.Fatalf("capability missing while on: %s", rec.Body)
	}
}

// Concurrent moves of one chat: one wins, the other is refused as busy or
// finds the chat already there, and the record is one consistent binding.
func TestAccountMoveConcurrentMovesLeaveOneBinding(t *testing.T) {
	f := newMoveFixture(t, "claude-a", "claude-b", "claude-c")
	c := f.startChat(nil)
	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i, to := range []string{"claude-b", "claude-c"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i], _ = f.move(c, to, nil, nil)
		}()
	}
	wg.Wait()
	meta, _ := f.sessions.chatMetadataForCLI(c.sid)
	if meta.AccountID == "claude-a" && codes[0] == 200 && codes[1] == 200 {
		t.Fatalf("both succeeded but the chat is on %s", meta.AccountID)
	}
	if meta.AccountID != "claude-a" {
		if _, ok := f.readSession(meta.AccountID, c); !ok {
			t.Fatalf("chat bound to %s, which has no file (codes %v)", meta.AccountID, codes)
		}
	}
}
