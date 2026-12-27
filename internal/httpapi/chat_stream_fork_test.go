package httpapi

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/cliexec"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

// H2.8c: a chat's first turn branches from the parent chat's real CLI session
// when it can, and runs on the client's rebuilt context when it cannot - in the
// same request, never twice once the branch has started.

const (
	forkParentID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	forkBranchID = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	forkNewID    = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	forkAnchor   = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
)

// writeForkClaude is a fake claude for chat turns. Flag probes succeed. Every
// real call records argv and its stdin message as callN.args / callN.prompt.
// A branch (argv with --resume-session-at) does what the file "mode" says:
// "open" answers as session forkBranchID, "refuse" fails the way the CLI
// refuses an unknown anchor (no init), "late" fails after init. A resume
// answers as the session it resumes; a new session is forkParentID the first
// time and forkNewID after.
func writeForkClaude(t *testing.T, dir string) string {
	t.Helper()
	turn := func(session string) string {
		return fmt.Sprintf(`cat <<'EOF'
{"type":"system","subtype":"init","session_id":"%[1]s"}
{"type":"assistant","uuid":"%[2]s","parent_tool_use_id":null,"message":{"role":"assistant","content":[{"type":"text","text":"ok"}]},"session_id":"%[1]s"}
{"type":"result","subtype":"success","is_error":false,"session_id":"%[1]s","result":"ok","usage":{"input_tokens":1,"output_tokens":1}}
EOF
IFS= read -r request
printf '%%s\n' '{"type":"control_response","response":{"subtype":"error","request_id":"amadeus_context_usage","error":"yok"}}'
cat > /dev/null`, session, forkAnchor)
	}
	body := fmt.Sprintf(`#!/bin/sh
if [ "$7" = '--setting-sources' ]; then exit 0; fi
d=%[1]s
n=$(ls "$d" | grep -c '^call.*args$'); n=$((n+1))
printf '%%s\n' "$@" > "$d/call$n.args"
IFS= read -r prompt; printf '%%s\n' "$prompt" > "$d/call$n.prompt"
resume=""; prev=""
for a in "$@"; do [ "$prev" = "--resume" ] && resume="$a"; prev="$a"; done
case " $* " in
*" --resume-session-at "*)
  case "$(cat "$d/mode" 2>/dev/null)" in
  refuse)
    echo '{"type":"result","subtype":"error_during_execution","is_error":true,"num_turns":0,"session_id":"x"}'
    echo 'No message found with message.uuid of: x' >&2
    exit 1;;
  late)
    echo '{"type":"system","subtype":"init","session_id":"%[3]s"}'
    echo '{"type":"result","subtype":"error_during_execution","is_error":true,"num_turns":1,"session_id":"%[3]s","result":"API Error"}'
    exit 1;;
  esac
  %[4]s
  exit 0;;
esac
if [ -n "$resume" ]; then
  if [ "$resume" = %[2]s ]; then
    %[5]s
  else
    %[4]s
  fi
  exit 0
fi
if [ ! -e "$d/parent" ]; then : > "$d/parent"; %[5]s; else %[6]s; fi
`, shellQuoteTest(dir), shellQuoteTest(forkParentID), forkBranchID, turn(forkBranchID), turn(forkParentID), turn(forkNewID))
	path := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

type forkFixture struct {
	t   *testing.T
	dir string
	h   http.Handler
}

func newForkFixture(t *testing.T) *forkFixture {
	return newForkFixtureWithStore(t, nil)
}

func newForkFixtureWithStore(t *testing.T, store *AttachmentStore) *forkFixture {
	t.Helper()
	dir := t.TempDir()
	script := writeForkClaude(t, dir)
	pool := accounts.New()
	for _, a := range []accounts.Account{
		{ID: "claude-1", Brand: "claude", Command: script, Active: true},
		{ID: "claude-2", Brand: "claude", Command: script, Active: true},
	} {
		if err := pool.Add(a); err != nil {
			t.Fatal(err)
		}
	}
	r := router.New(pool, cliexec.New(t.TempDir()), receipt.NewWriter(t.TempDir()))
	return &forkFixture{t: t, dir: dir, h: testChatStreamHandlerWithAttachmentStore(t, r, store)}
}

func (f *forkFixture) mode(mode string) {
	if err := os.WriteFile(filepath.Join(f.dir, "mode"), []byte(mode), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

// post sends one chat request and returns its events.
func (f *forkFixture) post(body map[string]any) []router.StreamEvent {
	f.t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		f.t.Fatal(err)
	}
	response := httptest.NewRecorder()
	f.h.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/chat/stream", strings.NewReader(string(data))))
	if response.Code != http.StatusOK {
		f.t.Fatalf("status = %d body = %s", response.Code, response.Body.String())
	}
	var events []router.StreamEvent
	sc := bufio.NewScanner(strings.NewReader(response.Body.String()))
	for sc.Scan() {
		var e router.StreamEvent
		if json.Unmarshal(sc.Bytes(), &e) == nil && e.Type != "" {
			events = append(events, e)
		}
	}
	return events
}

func (f *forkFixture) calls() int {
	matches, _ := filepath.Glob(filepath.Join(f.dir, "call*.args"))
	return len(matches)
}

func (f *forkFixture) call(n int, kind string) string {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.dir, fmt.Sprintf("call%d.%s", n, kind)))
	if err != nil {
		f.t.Fatal(err)
	}
	return string(data)
}

func eventOf(events []router.StreamEvent, kind string) (router.StreamEvent, bool) {
	for _, e := range events {
		if e.Type == kind {
			return e, true
		}
	}
	return router.StreamEvent{}, false
}

func requireNoError(t *testing.T, events []router.StreamEvent) {
	t.Helper()
	if e, ok := eventOf(events, "error"); ok {
		t.Fatalf("error event: %+v", e)
	}
}

// startParent runs the parent chat's first turn and returns its done.
func (f *forkFixture) startParent(extra map[string]any) router.StreamEvent {
	f.t.Helper()
	body := map[string]any{"brand": "claude", "account_id": "claude-1", "prompt": "ilk"}
	for k, v := range extra {
		body[k] = v
	}
	events := f.post(body)
	requireNoError(f.t, events)
	done, ok := eventOf(events, "done")
	if !ok || done.CLISessionID != forkParentID || done.ForkAnchor != forkAnchor {
		f.t.Fatalf("parent done = %+v (events %+v)", done, events)
	}
	return done
}

func forkBody(extra map[string]any) map[string]any {
	body := map[string]any{"brand": "claude", "account_id": "claude-1",
		"prompt": "yeniden kurulmuş bağlam\n\ndüz istem", "display_prompt": "düz istem",
		"fork": map[string]any{"cli_session_id": forkParentID, "anchor": forkAnchor, "prompt": "düz istem"}}
	for k, v := range extra {
		body[k] = v
	}
	return body
}

// withoutVolatileArgs drops the bridge's per-turn MCP config (a fresh local
// address every turn, the same tools) so two turns' argv can be compared.
func withoutVolatileArgs(args string) []string {
	lines := strings.Split(strings.TrimSuffix(args, "\n"), "\n")
	out := make([]string, 0, len(lines))
	for i := 0; i < len(lines); i++ {
		if lines[i] == "--mcp-config" || lines[i] == "--settings" {
			out = append(out, lines[i], "<volatile>")
			i++
			continue
		}
		out = append(out, lines[i])
	}
	return out
}

func TestChatStreamForkBranchesTheParentSession(t *testing.T) {
	f := newForkFixture(t)
	f.startParent(nil)
	// A normal resume of the parent, for its argv.
	resumed := f.post(map[string]any{"brand": "claude", "account_id": "claude-1", "prompt": "ikinci", "cli_session_id": forkParentID})
	requireNoError(t, resumed)

	f.mode("open")
	events := f.post(forkBody(nil))
	requireNoError(t, events)
	if f.calls() != 3 {
		t.Fatalf("CLI ran %d times", f.calls())
	}
	session, _ := eventOf(events, "session")
	if session.ForkMode != router.ForkModeSession || session.CLISessionID != forkBranchID {
		t.Fatalf("session event = %+v", session)
	}
	if done, _ := eventOf(events, "done"); done.CLISessionID != forkBranchID {
		t.Fatalf("done = %+v", done)
	}
	prompt := f.call(3, "prompt")
	if !strings.Contains(prompt, "düz istem") || strings.Contains(prompt, "yeniden kurulmuş") {
		t.Fatalf("branch stdin = %s", prompt)
	}
	// The branch's argv is the parent's resume argv plus the fork flags: same
	// identity, tools and settings, so the cached prefix is reused.
	resumeArgs := withoutVolatileArgs(f.call(2, "args"))
	forkArgs := withoutVolatileArgs(f.call(3, "args"))
	var want []string
	for _, arg := range resumeArgs {
		if arg == "--replay-user-messages" {
			// A plain turn takes input while it runs (N41) and asks the CLI
			// to echo stdin messages; a branch's first turn takes none. An
			// output flag only: the model request is the same.
			continue
		}
		want = append(want, arg)
		if arg == forkParentID {
			want = append(want, "--fork-session", "--resume-session-at", forkAnchor)
		}
	}
	if strings.Join(forkArgs, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("branch argv = %q\nwant         %q", forkArgs, want)
	}

	// The branch goes on as a chat of its own, with its own session id.
	next := f.post(map[string]any{"brand": "claude", "account_id": "claude-1", "prompt": "devam", "cli_session_id": forkBranchID})
	requireNoError(t, next)
	nextArgs := f.call(4, "args")
	if !strings.Contains(nextArgs, "--resume\n"+forkBranchID+"\n") || strings.Contains(nextArgs, "--resume-session-at") {
		t.Fatalf("branch follow-up argv = %s", nextArgs)
	}
	if session, _ := eventOf(next, "session"); session.ForkMode != "" {
		t.Fatalf("a normal turn carried fork_mode: %+v", session)
	}
	// And the parent is still the parent's.
	again := f.post(map[string]any{"brand": "claude", "account_id": "claude-1", "prompt": "ana", "cli_session_id": forkParentID})
	requireNoError(t, again)
}

func TestChatStreamForkFallsBackInTheSameRequest(t *testing.T) {
	f := newForkFixture(t)
	f.startParent(nil)
	f.mode("refuse")
	events := f.post(forkBody(nil))
	requireNoError(t, events)
	if f.calls() != 3 {
		t.Fatalf("CLI ran %d times, want parent + branch attempt + fallback", f.calls())
	}
	if !strings.Contains(f.call(2, "args"), "--resume-session-at") {
		t.Fatalf("second call was not the branch attempt: %s", f.call(2, "args"))
	}
	fallback := f.call(3, "args")
	if strings.Contains(fallback, "--resume\n") || strings.Contains(fallback, "--fork-session") {
		t.Fatalf("fallback argv = %s", fallback)
	}
	if prompt := f.call(3, "prompt"); !strings.Contains(prompt, "yeniden kurulmuş bağlam") {
		t.Fatalf("fallback stdin = %s", prompt)
	}
	session, _ := eventOf(events, "session")
	if session.ForkMode != router.ForkModeRebuilt || session.CLISessionID != forkNewID {
		t.Fatalf("session event = %+v", session)
	}
}

func TestChatStreamForkNeverRunsTwiceAfterTheBranchStarted(t *testing.T) {
	f := newForkFixture(t)
	f.startParent(nil)
	f.mode("late")
	events := f.post(forkBody(nil))
	if f.calls() != 2 {
		t.Fatalf("CLI ran %d times", f.calls())
	}
	if _, ok := eventOf(events, "error"); !ok {
		t.Fatalf("no error event: %+v", events)
	}
	if session, _ := eventOf(events, "session"); session.ForkMode != router.ForkModeSession {
		t.Fatalf("session event = %+v", session)
	}
}

// Requests the gateway may not or cannot branch: they run the rebuilt prompt
// on a new session, as before H2.8c, and never try the branch.
func TestChatStreamForkIsNotTriedWhenConditionsFail(t *testing.T) {
	for _, tc := range []struct {
		name     string
		body     func(f *forkFixture) map[string]any
		wantMode string
	}{
		{"another account", func(*forkFixture) map[string]any { return forkBody(map[string]any{"account_id": "claude-2"}) }, router.ForkModeRebuilt},
		{"another folder", func(*forkFixture) map[string]any { return forkBody(map[string]any{"workdir": t.TempDir()}) }, router.ForkModeRebuilt},
		{"a session this gateway's chats do not own", func(*forkFixture) map[string]any {
			body := forkBody(nil)
			body["fork"] = map[string]any{"cli_session_id": "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee", "anchor": forkAnchor, "prompt": "düz istem"}
			return body
		}, router.ForkModeRebuilt},
		{"an anchor that is not a uuid", func(*forkFixture) map[string]any {
			body := forkBody(nil)
			body["fork"] = map[string]any{"cli_session_id": forkParentID, "anchor": "--dangerously-skip-permissions", "prompt": "düz istem"}
			return body
		}, ""},
		{"a turn that already resumes a session", func(*forkFixture) map[string]any {
			return forkBody(map[string]any{"cli_session_id": forkParentID})
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newForkFixture(t)
			f.startParent(nil)
			f.mode("open")
			events := f.post(tc.body(f))
			requireNoError(t, events)
			if f.calls() != 2 {
				t.Fatalf("CLI ran %d times", f.calls())
			}
			args := f.call(2, "args")
			if strings.Contains(args, "--resume-session-at") || strings.Contains(args, "--fork-session") {
				t.Fatalf("branch tried: %s", args)
			}
			if session, _ := eventOf(events, "session"); session.ForkMode != tc.wantMode {
				t.Fatalf("session event = %+v, want fork_mode %q", session, tc.wantMode)
			}
		})
	}
}

// Another target (an agent chat naming a brand chat's session) or brand never
// gets the parent; the parent lookup is the ownership check.
func TestChatForkParentOwnership(t *testing.T) {
	sessions, err := NewChatStreamSessions(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	parent, err := sessions.acquire(chatStreamRequest{Brand: "claude"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := sessions.bind(parent, forkParentID, "claude-1"); err != nil {
		t.Fatal(err)
	}
	sessions.release(parent)
	fork := &chatStreamFork{CLISessionID: forkParentID, Anchor: forkAnchor, Prompt: "x"}
	if got := sessions.forkParent(chatStreamRequest{Brand: "claude", Fork: fork}); got == nil || got.WorkDir != parent.WorkDir {
		t.Fatalf("own parent = %+v", got)
	}
	if !sessions.isScratchWorkdir(parent.WorkDir) {
		t.Fatalf("parent folder %q is not a scratch folder", parent.WorkDir)
	}
	for name, b := range map[string]chatStreamRequest{
		"agent target": {Brand: "claude", AgentID: "a1", Fork: fork},
		"codex":        {Brand: "codex", Fork: fork},
		"unknown id":   {Brand: "claude", Fork: &chatStreamFork{CLISessionID: forkNewID, Anchor: forkAnchor, Prompt: "x"}},
	} {
		if got := sessions.forkParent(b); got != nil {
			t.Fatalf("%s: parent = %+v", name, got)
		}
	}
}

// The branch gets only this message's attachments; the fallback gets every
// one the rebuilt context names. A branch attachment the request does not
// carry drops the branch request.
func TestChatStreamForkSendsOnlyTheMessagesOwnAttachments(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := newForkFixtureWithStore(t, store)
	upload := func(name, content string) string {
		rec := requestAttachmentUpload(t, f.h, name, "text/plain", []byte(content))
		var attachment struct {
			ID string `json:"id"`
		}
		if rec.Code != http.StatusCreated && rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &attachment) != nil || attachment.ID == "" {
			t.Fatalf("upload %s: %d %s", name, rec.Code, rec.Body.String())
		}
		return attachment.ID
	}
	f.startParent(nil)
	older, own := upload("eski.txt", "ESKI-ICERIK"), upload("yeni.txt", "YENI-ICERIK")
	withAttachments := func(forkIDs ...string) map[string]any {
		body := forkBody(map[string]any{"attachments": []string{older, own}})
		body["fork"].(map[string]any)["attachments"] = forkIDs
		return body
	}

	f.mode("open")
	requireNoError(t, f.post(withAttachments(own)))
	branch := f.call(2, "prompt")
	if !strings.Contains(branch, "YENI-ICERIK") || strings.Contains(branch, "ESKI-ICERIK") {
		t.Fatalf("branch stdin = %s", branch)
	}

	f.mode("refuse")
	requireNoError(t, f.post(withAttachments(own)))
	if fallback := f.call(4, "prompt"); !strings.Contains(fallback, "YENI-ICERIK") || !strings.Contains(fallback, "ESKI-ICERIK") {
		t.Fatalf("fallback stdin = %s", fallback)
	}

	// argv is written before any output; the turn's own outcome does not
	// matter here (the fake hands out the same session ids again).
	other := upload("baska.txt", "BASKA")
	f.post(withAttachments(other))
	if strings.Contains(f.call(5, "args"), "--resume-session-at") {
		t.Fatalf("a branch attachment outside the request was accepted: %s", f.call(5, "args"))
	}
}
