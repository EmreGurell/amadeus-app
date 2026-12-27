package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/chatjournal"
	"amadeus/internal/chatresume"
	"amadeus/internal/cliexec"
	"amadeus/internal/harness/room"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
	"amadeus/internal/turnregistry"
)

// resumeClock is the scheduler's wall time, set by the test. Its timers are
// only wake-up hints to the scheduler (which reads the clock again when it
// wakes), so every Set wakes every timer: a timer the loop made from a time
// read a moment before a Set cannot be left behind. made is told of every
// timer the loop makes: the loop has finished a pass.
type resumeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []chan time.Time
	made   chan struct{}
}

func newResumeClock(now time.Time) *resumeClock {
	return &resumeClock{now: now.Round(0).UTC(), made: make(chan struct{}, 1)}
}

func (c *resumeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *resumeClock) NewTimer(d time.Duration) chatresume.Timer {
	ch := make(chan time.Time, 1)
	c.mu.Lock()
	if d <= 0 {
		ch <- c.now
	} else {
		c.timers = append(c.timers, ch)
	}
	c.mu.Unlock()
	select {
	case c.made <- struct{}{}:
	default:
	}
	return resumeTimer{ch}
}

type resumeTimer struct{ c chan time.Time }

func (t resumeTimer) C() <-chan time.Time { return t.c }
func (t resumeTimer) Stop() bool          { return true }

func (c *resumeClock) Set(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if now.After(c.now) {
		c.now = now.UTC()
	}
	for _, ch := range c.timers {
		select {
		case ch <- c.now:
		default:
		}
	}
	c.timers = nil
}

// until sets the clock to at and wakes the scheduler's loop, pass after pass,
// until cond holds.
func (c *resumeClock) until(t *testing.T, at time.Time, cond func() bool) {
	t.Helper()
	deadline := time.NewTimer(20 * time.Second)
	defer deadline.Stop()
	for !cond() {
		c.Set(at)
		select {
		case <-c.made:
		case <-deadline.C:
			t.Fatal("the resume clock did not get there")
		}
	}
}

// passes lets the loop run n more passes at at (nothing more is expected to
// happen).
func (c *resumeClock) passes(t *testing.T, at time.Time, n int) {
	t.Helper()
	i := 0
	c.until(t, at, func() bool { i++; return i > n })
}

type resumeLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *resumeLog) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func openResumeScheduler(t *testing.T, dir string, clock *resumeClock) *chatresume.Scheduler {
	t.Helper()
	l := &resumeLog{}
	s, err := chatresume.Open(dir, chatresume.Options{Clock: clock, Logf: l.logf})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func intentOf(t *testing.T, s *chatresume.Scheduler, limitTurnID string) (chatresume.Intent, bool) {
	t.Helper()
	list, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range list {
		if in.LimitTurnID == limitTurnID {
			return in, true
		}
	}
	return chatresume.Intent{}, false
}

func mustIntent(t *testing.T, s *chatresume.Scheduler, limitTurnID string) chatresume.Intent {
	t.Helper()
	in, ok := intentOf(t, s, limitTurnID)
	if !ok {
		t.Fatalf("no intent for %s", limitTurnID)
	}
	return in
}

// statusIs is a condition for resumeClock.until.
func statusIs(t *testing.T, s *chatresume.Scheduler, limitTurnID string, want chatresume.Status) func() bool {
	return func() bool {
		in, ok := intentOf(t, s, limitTurnID)
		return ok && in.Status == want
	}
}

// resumeBodies records the bodies the resume sends (chatResumeBodySeen).
type resumeBodies struct {
	mu     sync.Mutex
	bodies []chatStreamRequest
}

func watchResumeBodies(t *testing.T) *resumeBodies {
	t.Helper()
	b := &resumeBodies{}
	chatResumeBodySeen = func(body chatStreamRequest) {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.bodies = append(b.bodies, body)
	}
	t.Cleanup(func() { chatResumeBodySeen = nil })
	return b
}

func (b *resumeBodies) list() []chatStreamRequest {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]chatStreamRequest(nil), b.bodies...)
}

// readTurn reads a turn from its first event to its end.
func readTurn(t *testing.T, url, turnID string) []turnregistry.Event {
	t.Helper()
	return replayTurn(t, url, turnID)
}

// writeResumeClaude is a fake claude for one account, like
// writeFailoverClaude, that also keeps the first stdin line (the user
// message) of every call as callN.prompt. Modes, one line each in
// <account>.modes (default ok):
//
//	ok     a whole turn
//	limit  init, then a rate limit on stderr (no reset time: an estimate)
//	epoch  init, then the CLI's own limit result with the reset time of the
//	       file "reset" (unix seconds): a time the provider stated
func writeResumeClaude(t *testing.T, dir, account string) string {
	t.Helper()
	body := `#!/bin/sh
if [ "$7" = '--setting-sources' ]; then exit 0; fi
d=@DIR@; acct=@ACCT@
n=$(ls "$d" | grep -c '^call.*args$'); n=$((n+1))
printf '%s\n' "$@" > "$d/call$n.args"
printf '%s\n' "$acct" > "$d/call$n.account"
IFS= read -r prompt
printf '%s\n' "$prompt" > "$d/call$n.prompt"
resume=""; prev=""
for a in "$@"; do [ "$prev" = "--resume" ] && resume="$a"; prev="$a"; done
mode=ok
if [ -s "$d/$acct.modes" ]; then
  mode=$(head -n 1 "$d/$acct.modes")
  tail -n +2 "$d/$acct.modes" > "$d/$acct.tmp"; mv "$d/$acct.tmp" "$d/$acct.modes"
fi
if [ -n "$resume" ]; then s="$resume"; else s=$(printf '%08d-0000-4000-8000-000000000000' "$n"); fi
echo "{\"type\":\"system\",\"subtype\":\"init\",\"session_id\":\"$s\"}"
case "$mode" in
limit) echo 'API Error: rate limit exceeded' >&2; exit 1;;
epoch) r=$(cat "$d/reset"); echo "{\"type\":\"result\",\"subtype\":\"error_during_execution\",\"is_error\":true,\"session_id\":\"$s\",\"result\":\"Claude AI usage limit reached|$r\"}"; exit 1;;
esac
cat <<EOF
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"devam $acct"}]},"session_id":"$s"}
{"type":"result","subtype":"success","is_error":false,"session_id":"$s","result":"ok","usage":{"input_tokens":1,"output_tokens":1}}
EOF
IFS= read -r request
printf '%s\n' '{"type":"control_response","response":{"subtype":"error","request_id":"amadeus_context_usage","error":"yok"}}'
cat > /dev/null
`
	body = strings.NewReplacer("@DIR@", shellQuoteTest(dir), "@ACCT@", shellQuoteTest(account)).Replace(body)
	path := filepath.Join(t.TempDir(), "claude-"+account)
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// resumeBridge is a gateway with the switch on (when sched is set), a real
// executor and a fake claude per account, the journal on, and a room store
// for the chat's approval mode.
type resumeBridge struct {
	t        *testing.T
	dir      string
	clock    *resumeClock
	schedDir string
	r        *router.Router
	hf       *harnessFixture
	sessions *ChatStreamSessions
	registry *turnregistry.Registry
	cj       *ChatJournal
	rooms    *room.Store

	sched   *chatresume.Scheduler
	h       http.Handler
	server  *httptest.Server
	starter *chatTurnStarter
}

func newResumeBridge(t *testing.T, on bool, cooldown time.Duration, accountIDs ...string) *resumeBridge {
	t.Helper()
	f := &resumeBridge{t: t, dir: t.TempDir(), clock: newResumeClock(time.Now()), schedDir: filepath.Join(t.TempDir(), "chat-resume")}
	pool := accounts.New()
	for _, id := range accountIDs {
		if err := pool.Add(accounts.Account{ID: id, Brand: "claude", Command: writeResumeClaude(t, f.dir, id), Active: true}); err != nil {
			t.Fatal(err)
		}
	}
	f.r = router.New(pool, cliexec.New(t.TempDir()), receipt.NewWriter(t.TempDir()),
		router.WithCooldown(cooldown), router.WithAccountWaitPollInterval(5*time.Millisecond))
	f.hf = newHarnessFixture(t, "http://127.0.0.1:1")
	t.Cleanup(func() { _ = f.hf.events.Close() })
	rooms, err := room.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rooms.Close() })
	f.rooms = rooms
	f.hf.deps.Engine.Room = rooms
	if f.sessions, err = NewChatStreamSessions(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	f.registry = turnregistry.New()
	t.Cleanup(f.registry.Shutdown)
	f.cj, _ = openTestChatJournal(t, chatjournal.Options{})
	f.build(on)
	return f
}

// build makes the handler (again: a gateway restart over the same chats,
// journal and intents' directory).
func (f *resumeBridge) build(on bool) {
	t := f.t
	opts := []HandlerOption{WithChatStreamSessions(f.sessions), WithTurnRegistry(f.registry), WithChatJournal(f.cj),
		WithAttachmentStore(nil), captureChatStarter(&f.starter)}
	if on {
		f.sched = openResumeScheduler(t, f.schedDir, f.clock)
		opts = append(opts, WithChatAutoResume(f.sched))
	}
	f.h = NewHandler(f.r, testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t),
		testAccountAuthDeps(t), f.hf.deps, opts...)
	f.server = httptest.NewServer(f.h)
	server, sched := f.server, f.sched
	t.Cleanup(server.Close)
	if sched != nil {
		t.Cleanup(func() { _ = sched.Close() })
	}
}

// restart closes the scheduler and builds a new handler and scheduler over
// the same directory.
func (f *resumeBridge) restart() {
	if f.sched != nil {
		_ = f.sched.Close()
	}
	f.build(true)
}

func (f *resumeBridge) modes(account string, modes ...string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, account+".modes"), []byte(strings.Join(modes, "\n")+"\n"), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

// resetIn writes the reset time the next "epoch" limit states: d after the
// scheduler's clock, in whole seconds.
func (f *resumeBridge) resetIn(d time.Duration) time.Time {
	f.t.Helper()
	at := f.clock.Now().Add(d).Truncate(time.Second)
	if err := os.WriteFile(filepath.Join(f.dir, "reset"), []byte(fmt.Sprint(at.Unix())), 0o600); err != nil {
		f.t.Fatal(err)
	}
	return at
}

// calls is the number of real CLI calls so far.
func (f *resumeBridge) calls() int {
	f.t.Helper()
	n := 0
	for ; ; n++ {
		if _, err := os.Stat(filepath.Join(f.dir, fmt.Sprintf("call%d.args", n+1))); err != nil {
			return n
		}
	}
}

func (f *resumeBridge) file(name string) string {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.dir, name))
	if err != nil {
		f.t.Fatal(err)
	}
	return string(data)
}

// post sends one chat turn and reads it to its end: its id and events.
func (f *resumeBridge) post(body map[string]any, headers map[string]string) (string, []router.StreamEvent) {
	f.t.Helper()
	if _, ok := body["brand"]; !ok {
		body["brand"] = "claude"
	}
	return postChatTurn(f.t, f.server.URL, body, headers)
}

func postChatTurn(t *testing.T, url string, body map[string]any, headers map[string]string) (string, []router.StreamEvent) {
	t.Helper()
	data, _ := json.Marshal(body)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url+"/v1/chat/stream", strings.NewReader(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		out, _ := io.ReadAll(res.Body)
		t.Fatalf("chat status %d: %s", res.StatusCode, out)
	}
	var events []router.StreamEvent
	sc := bufio.NewScanner(res.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var ev router.StreamEvent
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			t.Fatal(err)
		}
		events = append(events, ev)
	}
	return res.Header.Get("X-Amadeus-Turn-Id"), events
}

// usageLimitOf is a turn's usage limit error, failing the test without one.
func usageLimitOf(t *testing.T, events []router.StreamEvent) router.StreamEvent {
	t.Helper()
	for _, ev := range events {
		if ev.Type == "error" && ev.Code == router.CodeUsageLimit {
			return ev
		}
	}
	t.Fatalf("no usage limit in %s", eventFlow(events))
	return router.StreamEvent{}
}

// resumeNative is a native main chat fixture with the switch on: agent kirke
// on oc-1 alone (oc-2 off, so a limit ends the turn), the journal on and a
// room store for the chat's approval mode.
type resumeNative struct {
	*nativeChatFixture
	clock   *resumeClock
	sched   *chatresume.Scheduler
	starter *chatTurnStarter
	cj      *ChatJournal
	rooms   *room.Store
	dir     string
}

func newResumeNative(t *testing.T) *resumeNative {
	t.Helper()
	n := &resumeNative{clock: newResumeClock(time.Now()), dir: filepath.Join(t.TempDir(), "chat-resume")}
	n.sched = openResumeScheduler(t, n.dir, n.clock)
	n.cj, _ = openTestChatJournal(t, chatjournal.Options{})
	n.nativeChatFixture = newNativeChatFixture(t, WithChatAutoResume(n.sched), WithChatJournal(n.cj), captureChatStarter(&n.starter))
	sched := n.sched
	t.Cleanup(func() { _ = sched.Close() })
	setAccountsActive(t, n.nativeChatFixture, false, "oc-2")
	rooms, err := room.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rooms.Close() })
	n.rooms = rooms
	n.deps.Engine.Room = rooms
	return n
}

// limit runs a client turn that ends on a usage limit with a Retry-After of
// an hour: its turn id and events.
func (n *resumeNative) limit(t *testing.T, extra map[string]any) (string, []turnregistry.Event) {
	t.Helper()
	n.llm.queue(retryAfterReply("3600"))
	body := map[string]any{"prompt": "orijinal istek", "conversation_id": "c1", "client_message_id": "m1"}
	for k, v := range extra {
		body[k] = v
	}
	s := n.start(t, body)
	events := s.rest(t)
	return s.turnID, events
}
