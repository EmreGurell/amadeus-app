package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/cliexec"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

// H3.2d: a bridged main chat's turn that hits a usage limit before any
// response content moves to another account of the brand (a new chat), or
// waits and tries the same account again (any chat), end to end: the chat
// stream handler, the router, the real executor and a fake claude per account.

// writeFailoverClaude is a fake claude for one account. Flag probes succeed.
// Every real call records argv as callN.args and the account as
// callN.account, then does what the next line of <account>.modes says
// (default "ok"):
//
//	ok       a whole turn: init, a text reply, result
//	limit    init, then exit 1 with a rate limit on stderr (no event)
//	slowlimit the same, half a second after init
//	held     init, then the CLI's own error result with a session limit
//	content  init, a text reply, then exit 1 with a rate limit on stderr
//	crash    init, then exit 1 with another failure on stderr
//	auth     init, then Claude's typed authentication failure
//	precrash exit 1 with another failure on stderr, before init
//	prelimit exit 1 with a rate limit on stderr, before init (no session)
//	newsession a whole turn on a new session, even on a resume
//	gated<m> before anything, <account>.gated is written and the call waits
//	         for <account>.go (10 s at most), then does <m> (default ok)
//
// A resume answers as the session it resumes; a new session (a branch
// included) is named after the call number, so every call has its own.
func writeFailoverClaude(t *testing.T, dir, account string) string {
	t.Helper()
	body := `#!/bin/sh
if [ "$7" = '--setting-sources' ]; then exit 0; fi
d=@DIR@; acct=@ACCT@
n=$(ls "$d" | grep -c '^call.*args$'); n=$((n+1))
printf '%s\n' "$@" > "$d/call$n.args"
printf '%s\n' "$acct" > "$d/call$n.account"
IFS= read -r prompt
resume=""; prev=""
for a in "$@"; do [ "$prev" = "--resume" ] && resume="$a"; prev="$a"; done
case " $* " in *" --resume-session-at "*) resume="";; esac
mode=ok
if [ -s "$d/$acct.modes" ]; then
  mode=$(head -n 1 "$d/$acct.modes")
  tail -n +2 "$d/$acct.modes" > "$d/$acct.tmp"; mv "$d/$acct.tmp" "$d/$acct.modes"
fi
case "$mode" in gated*)
  : > "$d/$acct.gated"; i=0
  while [ ! -e "$d/$acct.go" ] && [ $i -lt 500 ]; do sleep 0.02; i=$((i+1)); done
  mode=${mode#gated}; [ -n "$mode" ] || mode=ok;;
esac
case "$mode" in
precrash) echo 'boom: the CLI fell over before it started' >&2; exit 1;;
prelimit) echo 'API Error: rate limit exceeded' >&2; exit 1;;
newsession) resume=""; mode=ok;;
esac
if [ -n "$resume" ]; then s="$resume"; else s=$(printf '%08d-0000-4000-8000-000000000000' "$n"); fi
echo "{\"type\":\"system\",\"subtype\":\"init\",\"session_id\":\"$s\"}"
case "$mode" in
limit) echo 'API Error: rate limit exceeded' >&2; exit 1;;
slowlimit) sleep 0.5; echo 'API Error: rate limit exceeded' >&2; exit 1;;
held) echo "{\"type\":\"result\",\"subtype\":\"error_during_execution\",\"is_error\":true,\"session_id\":\"$s\",\"result\":\"You've hit your session limit · resets 1am (Europe/Istanbul)\"}"; exit 1;;
content)
  echo "{\"type\":\"assistant\",\"message\":{\"role\":\"assistant\",\"content\":[{\"type\":\"text\",\"text\":\"yarım\"}]},\"session_id\":\"$s\"}"
  echo 'API Error: rate limit exceeded' >&2; exit 1;;
crash) echo 'boom: the CLI fell over' >&2; exit 1;;
auth)
  echo "{\"type\":\"assistant\",\"error\":\"authentication_failed\",\"message\":{\"role\":\"assistant\",\"content\":[{\"type\":\"text\",\"text\":\"Invalid API key\"}]},\"session_id\":\"$s\"}"
  echo "{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":true,\"session_id\":\"$s\",\"result\":\"Invalid API key\"}"
  exit 1;;
esac
cat <<EOF
{"type":"assistant","uuid":"@ANCHOR@","parent_tool_use_id":null,"message":{"role":"assistant","content":[{"type":"text","text":"ok $acct"}]},"session_id":"$s"}
{"type":"result","subtype":"success","is_error":false,"session_id":"$s","result":"ok","usage":{"input_tokens":1,"output_tokens":1}}
EOF
IFS= read -r request
printf '%s\n' '{"type":"control_response","response":{"subtype":"error","request_id":"amadeus_context_usage","error":"yok"}}'
cat > /dev/null
`
	body = strings.NewReplacer("@DIR@", shellQuoteTest(dir), "@ACCT@", shellQuoteTest(account), "@ANCHOR@", forkAnchor).Replace(body)
	path := filepath.Join(t.TempDir(), "claude-"+account)
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

type bridgeFailoverFixture struct {
	t        *testing.T
	dir      string
	h        http.Handler
	sessions *ChatStreamSessions
	receipts string
}

// failoverCooldown is short so a wait ends quickly; a test that needs a
// cooldown to outlast a CLI run uses newBridgeFailoverFixtureCooldown.
const failoverCooldown = 40 * time.Millisecond

func newBridgeFailoverFixture(t *testing.T, accountIDs ...string) *bridgeFailoverFixture {
	return newBridgeFailoverFixtureCooldown(t, failoverCooldown, accountIDs...)
}

func newBridgeFailoverFixtureCooldown(t *testing.T, cooldown time.Duration, accountIDs ...string) *bridgeFailoverFixture {
	t.Helper()
	dir := t.TempDir()
	pool := accounts.New()
	for _, id := range accountIDs {
		if err := pool.Add(accounts.Account{ID: id, Brand: "claude", Command: writeFailoverClaude(t, dir, id), Active: true}); err != nil {
			t.Fatal(err)
		}
	}
	receipts := t.TempDir()
	r := router.New(pool, cliexec.New(t.TempDir()), receipt.NewWriter(receipts),
		router.WithCooldown(cooldown), router.WithAccountWaitPollInterval(5*time.Millisecond))
	hf := newHarnessFixture(t, "http://127.0.0.1:1")
	t.Cleanup(func() {
		if err := hf.events.Close(); err != nil {
			t.Errorf("close event store: %v", err)
		}
	})
	sessions, err := NewChatStreamSessions(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := NewHandler(r, testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), hf.deps,
		WithChatStreamSessions(sessions))
	return &bridgeFailoverFixture{t: t, dir: dir, h: h, sessions: sessions, receipts: receipts}
}

// modes queues what the account's next calls do.
func (f *bridgeFailoverFixture) modes(account string, modes ...string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, account+".modes"), []byte(strings.Join(modes, "\n")+"\n"), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

// post sends one chat request; it returns the status and the events.
func (f *bridgeFailoverFixture) post(body map[string]any) (int, []router.StreamEvent) {
	f.t.Helper()
	if _, ok := body["brand"]; !ok {
		body["brand"] = "claude"
	}
	data, err := json.Marshal(body)
	if err != nil {
		f.t.Fatal(err)
	}
	response := httptest.NewRecorder()
	f.h.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/chat/stream", strings.NewReader(string(data))))
	if response.Code != http.StatusOK {
		f.t.Logf("status %d body %s", response.Code, strings.TrimSpace(response.Body.String()))
		return response.Code, nil
	}
	return response.Code, decodeNDJSON(f.t, response.Body.Bytes())
}

// accounts lists the account every CLI call ran on, in order.
func (f *bridgeFailoverFixture) accounts() []string {
	var out []string
	for n := 1; ; n++ {
		data, err := os.ReadFile(filepath.Join(f.dir, fmt.Sprintf("call%d.account", n)))
		if errors.Is(err, os.ErrNotExist) {
			return out
		}
		if err != nil {
			f.t.Fatal(err)
		}
		out = append(out, strings.TrimSpace(string(data)))
	}
}

func (f *bridgeFailoverFixture) args(n int) string {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.dir, fmt.Sprintf("call%d.args", n)))
	if err != nil {
		f.t.Fatal(err)
	}
	return string(data)
}

// record is the chat record the store keeps under a provider session's
// alias, if any.
func (f *bridgeFailoverFixture) record(provider string) (chatMetadata, bool) {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.sessions.dir, chatAlias(provider, "claude")+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return chatMetadata{}, false
	}
	if err != nil {
		f.t.Fatal(err)
	}
	var meta chatMetadata
	if err := json.Unmarshal(data, &meta); err != nil {
		f.t.Fatal(err)
	}
	return meta, true
}

// records are every record file the store holds, by file name.
func (f *bridgeFailoverFixture) records() map[string]chatMetadata {
	f.t.Helper()
	paths, err := filepath.Glob(filepath.Join(f.sessions.dir, "*.json"))
	if err != nil {
		f.t.Fatal(err)
	}
	out := make(map[string]chatMetadata, len(paths))
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			f.t.Fatal(err)
		}
		var meta chatMetadata
		if err := json.Unmarshal(data, &meta); err != nil {
			f.t.Fatal(err)
		}
		out[filepath.Base(path)] = meta
	}
	return out
}

// sessionID is the session a fake claude call names on a new session.
func fakeSessionID(call int) string { return fmt.Sprintf("%08d-0000-4000-8000-000000000000", call) }

// flow is the events' types, with the session ids and the accounts of an
// account_switch, for logs and the report.
func eventFlow(events []router.StreamEvent) string {
	parts := make([]string, 0, len(events))
	for _, e := range events {
		part := e.Type
		switch e.Type {
		case "session", "done":
			part += "(" + e.CLISessionID + ")"
		case "account_switch":
			part += "(" + e.FromAccount + "→" + e.ToAccount + "," + e.ErrorClass + ")"
		case "error":
			part += fmt.Sprintf("(%q code=%s terminal=%t)", e.Message, e.Code, e.Terminal)
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, " ")
}

func lastSessionID(events []router.StreamEvent) string {
	last := ""
	for _, e := range events {
		if e.CLISessionID != "" {
			last = e.CLISessionID
		}
	}
	return last
}

func countEvents(events []router.StreamEvent, kind string) int {
	n := 0
	for _, e := range events {
		if e.Type == kind {
			n++
		}
	}
	return n
}

// requireNoStaleAlias: no record names the first attempt's session.
func (f *bridgeFailoverFixture) requireNoAlias(provider string) {
	f.t.Helper()
	if meta, ok := f.record(provider); ok {
		f.t.Fatalf("the abandoned session %s still has a record: %+v", provider, meta)
	}
	for name, meta := range f.records() {
		if meta.ProviderID == provider {
			f.t.Fatalf("record %s still names the abandoned session: %+v", name, meta)
		}
	}
}

// İ1 + test 2: a new chat whose first account hits a usage limit before any
// content moves to the second account; the chat is that account's and its
// session's, and the next turn resumes it there.
func TestBridgeFailoverNewChatMovesToTheNextAccount(t *testing.T) {
	f := newBridgeFailoverFixture(t, "claude-a", "claude-b")
	f.modes("claude-a", "limit")
	status, events := f.post(map[string]any{"prompt": "merhaba"})
	t.Logf("İ1 flow: %s", eventFlow(events))
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	requireNoError(t, events)
	if got := strings.Join(f.accounts(), " "); got != "claude-a claude-b" {
		t.Fatalf("calls ran on %s", got)
	}
	first, second := fakeSessionID(1), fakeSessionID(2)
	if countEvents(events, "account_switch") != 1 {
		t.Fatalf("account_switch events: %s", eventFlow(events))
	}
	sw, _ := eventOf(events, "account_switch")
	if sw.FromAccount != "claude-a" || sw.ToAccount != "claude-b" || sw.ErrorClass != "rate_limited" || sw.Message == "" {
		t.Fatalf("account_switch = %+v", sw)
	}
	if done, _ := eventOf(events, "done"); done.CLISessionID != second {
		t.Fatalf("done = %+v", done)
	}
	if got := lastSessionID(events); got != second {
		t.Fatalf("last session id the client saw = %s, want %s", got, second)
	}
	meta, ok := f.record(second)
	if !ok || meta.AccountID != "claude-b" || meta.ProviderID != second {
		t.Fatalf("record of the serving session = %+v (found %t)", meta, ok)
	}
	f.requireNoAlias(first)

	// The next turn resumes the second account's session there.
	status, next := f.post(map[string]any{"prompt": "devam", "cli_session_id": second})
	t.Logf("İ1 next turn flow: %s", eventFlow(next))
	if status != http.StatusOK {
		t.Fatalf("next status = %d", status)
	}
	requireNoError(t, next)
	if got := f.accounts(); len(got) != 3 || got[2] != "claude-b" || !strings.Contains(f.args(3), "--resume\n"+second+"\n") {
		t.Fatalf("next turn ran on %v with argv %s", got, f.args(3))
	}
	// The abandoned session names no chat: a client that kept it gets a new
	// record of its own, never this chat.
	if _, ok := f.record(first); ok {
		t.Fatal("abandoned session found a record")
	}
}

// İ2: a new chat whose only account is limited waits, and the same account's
// new CLI session (the retry's) is the chat's.
func TestBridgeFailoverNewChatAfterWaitTakesTheRetrysSession(t *testing.T) {
	f := newBridgeFailoverFixture(t, "claude-a")
	f.modes("claude-a", "limit")
	status, events := f.post(map[string]any{"prompt": "merhaba", "wait_for_account": true})
	t.Logf("İ2 flow: %s", eventFlow(events))
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	requireNoError(t, events)
	if got := strings.Join(f.accounts(), " "); got != "claude-a claude-a" {
		t.Fatalf("calls ran on %s", got)
	}
	if countEvents(events, "waiting_account") != 1 || countEvents(events, "account_switch") != 0 {
		t.Fatalf("flow: %s", eventFlow(events))
	}
	second := fakeSessionID(2)
	if lastSessionID(events) != second {
		t.Fatalf("last session = %s", lastSessionID(events))
	}
	if meta, ok := f.record(second); !ok || meta.AccountID != "claude-a" {
		t.Fatalf("record = %+v (found %t)", meta, ok)
	}
	f.requireNoAlias(fakeSessionID(1))
}

// İ3: a resumed chat waits through its account's limit and resumes on the
// same account again.
func TestBridgeFailoverResumedChatRetriesTheSameAccount(t *testing.T) {
	f := newBridgeFailoverFixture(t, "claude-a")
	if status, events := f.post(map[string]any{"prompt": "ilk"}); status != http.StatusOK || lastSessionID(events) != fakeSessionID(1) {
		t.Fatalf("first turn: %d %s", status, eventFlow(events))
	}
	first := fakeSessionID(1)
	f.modes("claude-a", "limit")
	status, events := f.post(map[string]any{"prompt": "devam", "cli_session_id": first, "wait_for_account": true})
	t.Logf("İ3 flow: %s", eventFlow(events))
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	requireNoError(t, events)
	if got := strings.Join(f.accounts(), " "); got != "claude-a claude-a claude-a" {
		t.Fatalf("calls ran on %s", got)
	}
	for n := 2; n <= 3; n++ {
		if !strings.Contains(f.args(n), "--resume\n"+first+"\n") {
			t.Fatalf("call %d did not resume: %s", n, f.args(n))
		}
	}
	if meta, ok := f.record(first); !ok || meta.AccountID != "claude-a" {
		t.Fatalf("record = %+v", meta)
	}
}

// İ4: a resumed chat stays on its account: no other account is tried, with
// or without a wait.
func TestBridgeFailoverResumedChatStaysOnItsAccount(t *testing.T) {
	f := newBridgeFailoverFixture(t, "claude-a", "claude-b")
	if status, events := f.post(map[string]any{"prompt": "ilk"}); status != http.StatusOK || lastSessionID(events) != fakeSessionID(1) {
		t.Fatalf("first turn: %d %s", status, eventFlow(events))
	}
	first := fakeSessionID(1)
	f.modes("claude-a", "limit")
	status, events := f.post(map[string]any{"prompt": "devam", "cli_session_id": first})
	t.Logf("İ4 flow (no wait): status %d %s", status, eventFlow(events))
	if got := strings.Join(f.accounts(), " "); got != "claude-a claude-a" {
		t.Fatalf("calls ran on %s", got)
	}
	limit, ok := eventOf(events, "error")
	if status != http.StatusOK || !ok || limit.Code != router.CodeUsageLimit || countEvents(events, "account_switch") != 0 {
		t.Fatalf("status %d flow %s", status, eventFlow(events))
	}
	if limit.HasFallback == nil || !*limit.HasFallback {
		t.Fatalf("limit error says no other account: %+v", limit)
	}
	if meta, ok := f.record(first); !ok || meta.AccountID != "claude-a" {
		t.Fatalf("record = %+v", meta)
	}

	// With the wait: the same account, once its cooldown is over.
	f.modes("claude-a", "limit")
	status, events = f.post(map[string]any{"prompt": "devam", "cli_session_id": first, "wait_for_account": true})
	t.Logf("İ4 flow (wait): status %d %s", status, eventFlow(events))
	requireNoError(t, events)
	if got := strings.Join(f.accounts(), " "); got != "claude-a claude-a claude-a claude-a" {
		t.Fatalf("calls ran on %s", got)
	}
}

// İ5 + test 4: a limit after content went out ends the turn there, with no
// other account tried.
func TestBridgeFailoverNotAfterContent(t *testing.T) {
	f := newBridgeFailoverFixture(t, "claude-a", "claude-b")
	f.modes("claude-a", "content")
	status, events := f.post(map[string]any{"prompt": "merhaba", "wait_for_account": true})
	t.Logf("İ5 flow: %s", eventFlow(events))
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	if got := strings.Join(f.accounts(), " "); got != "claude-a" {
		t.Fatalf("calls ran on %s", got)
	}
	limit, ok := eventOf(events, "error")
	if !ok || limit.Code != router.CodeUsageLimit || countEvents(events, "error") != 1 || countEvents(events, "account_switch") != 0 {
		t.Fatalf("flow: %s", eventFlow(events))
	}
	// The chat is the first account's, as it was: its session is resumable.
	if meta, ok := f.record(fakeSessionID(1)); !ok || meta.AccountID != "claude-a" {
		t.Fatalf("record = %+v (found %t)", meta, ok)
	}
}

// Test 3: every account limited. Without a wait the turn ends with the one
// structured limit error and the store keeps nothing half bound; with a wait
// it waits and the retry's session is the chat's.
func TestBridgeFailoverEveryAccountLimited(t *testing.T) {
	t.Run("no wait", func(t *testing.T) {
		// Cooldowns that outlast the turn: both accounts are still limited
		// when the limit error is built.
		f := newBridgeFailoverFixtureCooldown(t, time.Minute, "claude-a", "claude-b")
		f.modes("claude-a", "limit")
		f.modes("claude-b", "limit")
		status, events := f.post(map[string]any{"prompt": "merhaba"})
		t.Logf("flow: status %d %s", status, eventFlow(events))
		if got := strings.Join(f.accounts(), " "); got != "claude-a claude-b" {
			t.Fatalf("calls ran on %s", got)
		}
		if status != http.StatusOK {
			t.Fatalf("status = %d", status)
		}
		if countEvents(events, "account_switch") != 1 {
			t.Fatalf("flow: %s", eventFlow(events))
		}
		// L1's one structured limit error, the last account's, and no
		// other error.
		limit, ok := eventOf(events, "error")
		if !ok || countEvents(events, "error") != 1 || limit.Code != router.CodeUsageLimit || !limit.Terminal ||
			limit.Account != "claude-b" || limit.HasFallback == nil || *limit.HasFallback {
			t.Fatalf("limit error = %+v", limit)
		}
		// The chat is bound once: to the last attempt's session, the one the
		// client saw last (a retry resumes it there); the first attempt's
		// names nothing.
		second := fakeSessionID(2)
		if lastSessionID(events) != second {
			t.Fatalf("last session = %s", lastSessionID(events))
		}
		f.requireNoAlias(fakeSessionID(1))
		// One alias bound (the chat's canonical record names the same one).
		f.requireBoundTo(second, "claude-b")
	})
	t.Run("wait", func(t *testing.T) {
		f := newBridgeFailoverFixture(t, "claude-a", "claude-b")
		f.modes("claude-a", "limit")
		f.modes("claude-b", "limit")
		status, events := f.post(map[string]any{"prompt": "merhaba", "wait_for_account": true})
		t.Logf("flow: %s", eventFlow(events))
		if status != http.StatusOK {
			t.Fatalf("status = %d", status)
		}
		requireNoError(t, events)
		calls := f.accounts()
		if len(calls) != 3 || countEvents(events, "waiting_account") != 1 {
			t.Fatalf("calls %v flow %s", calls, eventFlow(events))
		}
		serving := fakeSessionID(3)
		if lastSessionID(events) != serving {
			t.Fatalf("last session = %s", lastSessionID(events))
		}
		if meta, ok := f.record(serving); !ok || meta.AccountID != calls[2] {
			t.Fatalf("record = %+v", meta)
		}
		f.requireNoAlias(fakeSessionID(1))
		f.requireNoAlias(fakeSessionID(2))
	})
}

// Test 5: a failure before content that is not a usage limit is what it was
// before H3.2d.
func TestBridgeFailoverOtherFailuresUnchanged(t *testing.T) {
	t.Run("crash", func(t *testing.T) {
		// The router tries the next account (no cooldown), and the chat,
		// bound to the first account's session, refuses it: a conflict, as
		// before.
		f := newBridgeFailoverFixture(t, "claude-a", "claude-b")
		f.modes("claude-a", "crash")
		status, events := f.post(map[string]any{"prompt": "merhaba"})
		t.Logf("crash flow: status %d %s", status, eventFlow(events))
		if got := strings.Join(f.accounts(), " "); got != "claude-a" {
			t.Fatalf("calls ran on %s", got)
		}
		e, ok := eventOf(events, "error")
		if status != http.StatusOK || !ok || e.Message != errChatConflict.Error() || countEvents(events, "account_switch") != 0 {
			t.Fatalf("flow: %s", eventFlow(events))
		}
		if meta, ok := f.record(fakeSessionID(1)); !ok || meta.AccountID != "claude-a" {
			t.Fatalf("record = %+v", meta)
		}
	})
	t.Run("crash on the only account", func(t *testing.T) {
		f := newBridgeFailoverFixture(t, "claude-a")
		f.modes("claude-a", "crash")
		status, events := f.post(map[string]any{"prompt": "merhaba", "wait_for_account": true})
		t.Logf("crash (one account) flow: status %d %s", status, eventFlow(events))
		e, ok := eventOf(events, "error")
		if status != http.StatusOK || !ok || !strings.Contains(e.Message, "exit code 1") || len(f.accounts()) != 1 {
			t.Fatalf("flow: %s", eventFlow(events))
		}
	})
	t.Run("auth", func(t *testing.T) {
		f := newBridgeFailoverFixture(t, "claude-a", "claude-b")
		f.modes("claude-a", "auth")
		status, events := f.post(map[string]any{"prompt": "merhaba"})
		t.Logf("auth flow: status %d %s", status, eventFlow(events))
		e, ok := eventOf(events, "error")
		if status != http.StatusOK || !ok || e.Code != "authentication_failed" || len(f.accounts()) != 1 || countEvents(events, "account_switch") != 0 {
			t.Fatalf("calls %v flow: %s", f.accounts(), eventFlow(events))
		}
	})
	t.Run("the CLI's own limit report", func(t *testing.T) {
		// A limit the CLI reports on its own error line (Claude's result with
		// is_error) counts as answered (L1's held error): one limit error,
		// no other account.
		f := newBridgeFailoverFixture(t, "claude-a", "claude-b")
		f.modes("claude-a", "held")
		status, events := f.post(map[string]any{"prompt": "merhaba"})
		t.Logf("held flow: status %d %s", status, eventFlow(events))
		e, ok := eventOf(events, "error")
		if status != http.StatusOK || !ok || e.Code != router.CodeUsageLimit || countEvents(events, "error") != 1 || len(f.accounts()) != 1 {
			t.Fatalf("calls %v flow: %s", f.accounts(), eventFlow(events))
		}
	})
}

// Test 6: a branch request and a chat without a folder.
func TestBridgeFailoverBranchAndScratchFolder(t *testing.T) {
	t.Run("branch", func(t *testing.T) {
		f := newBridgeFailoverFixture(t, "claude-a", "claude-b")
		status, parent := f.post(map[string]any{"prompt": "ilk", "account_id": "claude-a"})
		done, _ := eventOf(parent, "done")
		if status != http.StatusOK || done.CLISessionID != fakeSessionID(1) || done.ForkAnchor != forkAnchor {
			t.Fatalf("parent: %d %s", status, eventFlow(parent))
		}
		parentMeta, _ := f.record(fakeSessionID(1))
		// The branch opens on the parent's account and hits the limit there:
		// the turn goes on, rebuilt, on the other account, in the parent's
		// scratch folder; the branch's session names nothing.
		f.modes("claude-a", "limit")
		status, events := f.post(map[string]any{
			"prompt": "yeniden kurulmuş bağlam\n\ndüz istem", "display_prompt": "düz istem",
			"fork": map[string]any{"cli_session_id": fakeSessionID(1), "anchor": forkAnchor, "prompt": "düz istem"}})
		t.Logf("branch flow: %s", eventFlow(events))
		if status != http.StatusOK {
			t.Fatalf("status %d", status)
		}
		requireNoError(t, events)
		if got := strings.Join(f.accounts(), " "); got != "claude-a claude-a claude-b" {
			t.Fatalf("calls ran on %s", got)
		}
		if !strings.Contains(f.args(2), "--resume-session-at") || strings.Contains(f.args(3), "--resume") {
			t.Fatalf("argv 2 %s\nargv 3 %s", f.args(2), f.args(3))
		}
		var sessions []router.StreamEvent
		for _, e := range events {
			if e.Type == "session" {
				sessions = append(sessions, e)
			}
		}
		if len(sessions) != 2 || sessions[0].ForkMode != router.ForkModeSession || sessions[1].ForkMode != router.ForkModeRebuilt ||
			sessions[1].CLISessionID != fakeSessionID(3) {
			t.Fatalf("session events = %+v", sessions)
		}
		branch, ok := f.record(fakeSessionID(3))
		if !ok || branch.AccountID != "claude-b" || branch.WorkDir != parentMeta.WorkDir || branch.ID == parentMeta.ID {
			t.Fatalf("branch record = %+v, parent %+v", branch, parentMeta)
		}
		f.requireNoAlias(fakeSessionID(2))
		// The parent is untouched.
		if again, _ := f.record(fakeSessionID(1)); !reflect.DeepEqual(again, parentMeta) {
			t.Fatalf("parent record changed: %+v → %+v", parentMeta, again)
		}
	})
	t.Run("scratch folder", func(t *testing.T) {
		f := newBridgeFailoverFixture(t, "claude-a", "claude-b")
		f.modes("claude-a", "limit")
		status, events := f.post(map[string]any{"prompt": "merhaba"})
		if status != http.StatusOK {
			t.Fatalf("status %d", status)
		}
		requireNoError(t, events)
		meta, ok := f.record(fakeSessionID(2))
		if !ok || !f.sessions.isScratchWorkdir(meta.WorkDir) {
			t.Fatalf("record = %+v", meta)
		}
		// Both attempts ran in the chat's one scratch folder.
		dirs, _ := filepath.Glob(filepath.Join(f.sessions.workspace, "*"))
		if len(dirs) != 1 {
			t.Fatalf("scratch folders = %v", dirs)
		}
	})
}

// Test 7: while the turn runs, the session its first attempt announced cannot
// be resumed by another request (the record is the running turn's), and once
// the turn moved on, that session names nothing: the two never share or split
// the chat's record.
func TestBridgeFailoverConcurrentResumeOfTheAbandonedSession(t *testing.T) {
	f := newBridgeFailoverFixtureCooldown(t, time.Minute, "claude-a", "claude-b")
	f.modes("claude-a", "slowlimit")
	type answer struct {
		code int
		body []byte
	}
	first := make(chan answer, 1)
	go func() {
		response := httptest.NewRecorder()
		f.h.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/chat/stream", strings.NewReader(`{"brand":"claude","prompt":"merhaba"}`)))
		first <- answer{response.Code, response.Body.Bytes()}
	}()
	abandoned := fakeSessionID(1)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, ok := f.record(abandoned); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the first attempt never bound its session")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// The running turn's record: another turn on it is refused.
	status, _ := f.post(map[string]any{"prompt": "araya", "cli_session_id": abandoned})
	if status != http.StatusConflict {
		t.Fatalf("resume of the running chat's session: status %d", status)
	}
	got := <-first
	if got.code != http.StatusOK {
		t.Fatalf("status %d", got.code)
	}
	events := decodeNDJSON(t, got.body)
	t.Logf("flow: %s", eventFlow(events))
	requireNoError(t, events)
	serving := fakeSessionID(2)
	meta, ok := f.record(serving)
	if !ok || meta.AccountID != "claude-b" || lastSessionID(events) != serving {
		t.Fatalf("record = %+v, flow %s", meta, eventFlow(events))
	}
	f.requireNoAlias(abandoned)
	if calls := strings.Join(f.accounts(), " "); calls != "claude-a claude-b" {
		t.Fatalf("calls ran on %s", calls)
	}
}
