package httpapi

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/cliexec"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

// N45: a Codex chat branches like a Claude one - app-server thread/fork, then
// the turn's usual `exec resume` on the new thread - and falls back to the
// rebuilt context in the same request when thread/fork fails.

// writeForkCodex is a fake codex for chat turns. Every call records argv and
// CODEX_HOME as callN.args / callN.home. `app-server` records what it reads
// as callN.in and answers thread/fork as the file "mode" says: "refuse" with
// the error codex gives for an unknown turn, anything else with thread
// forkBranchID. exec writes a finished turn (token_count, then task_complete
// carrying turn_id forkAnchor) to the thread's rollout under CODEX_HOME, as
// codex does, and streams it; it resumes the thread after "resume", and starts
// forkParentID the first time and forkNewID after. In mode "late" a resume of
// the branch fails after thread.started. Its prompt (argv's last) is
// callN.prompt.
func writeForkCodex(t *testing.T, dir string) string {
	t.Helper()
	body := fmt.Sprintf(`#!/bin/sh
d=%[1]s
# The gateway's one-off `+"`mcp get`"+` probe for the headers helper is not a turn.
case " $* " in *" mcp get "*) exit 0 ;; esac
n=$(ls "$d" | grep -c '^call.*args$'); n=$((n+1))
printf '%%s\n' "$@" > "$d/call$n.args"
printf '%%s\n' "$CODEX_HOME" > "$d/call$n.home"
sessions="$CODEX_HOME/sessions/2026/11/21"
mkdir -p "$sessions"
turn() {
  f="$sessions/rollout-2026-11-21T00-00-00-$1.jsonl"
  printf '%%s\n' '{"timestamp":"2099-01-01T00:00:00.000Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"output_tokens":10},"last_token_usage":{"input_tokens":90,"cached_input_tokens":0,"output_tokens":10,"total_tokens":100},"model_context_window":1000}}}' >> "$f"
  printf '%%s\n' '{"timestamp":"2099-01-01T00:00:01.000Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"%[4]s"}}' >> "$f"
  echo '{"type":"thread.started","thread_id":"'"$1"'"}'
  echo '{"type":"item.completed","item":{"id":"i0","type":"agent_message","text":"ok"}}'
  echo '{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}'
}
mode=$(cat "$d/mode" 2>/dev/null)
if [ "$1" = app-server ]; then
  while IFS= read -r line; do
    printf '%%s\n' "$line" >> "$d/call$n.in"
    case "$line" in
    *'"method":"initialize"'*) echo '{"id":1,"result":{}}' ;;
    *'"method":"thread/fork"'*)
      if [ "$mode" = refuse ]; then
        echo '{"id":2,"error":{"code":-32600,"message":"turn not found: x"}}'
      else
        printf '%%s\n' '{"timestamp":"2026-11-21T00:00:00.000Z","type":"session_meta","payload":{"id":"%[3]s"}}' > "$sessions/rollout-2026-11-21T00-00-01-%[3]s.jsonl"
        echo '{"id":2,"result":{"thread":{"id":"%[3]s"}}}'
      fi ;;
    esac
  done
  exit 0
fi
for a; do prompt="$a"; done
printf '%%s\n' "$prompt" > "$d/call$n.prompt"
resume=""; prev=""
for a; do [ "$prev" = resume ] && resume="$a"; prev="$a"; done
if [ -n "$resume" ]; then
  if [ "$resume" = %[3]s ] && [ "$mode" = late ]; then
    echo '{"type":"thread.started","thread_id":"%[3]s"}'
    echo '{"type":"turn.failed","error":{"message":"API Error"}}'
    exit 1
  fi
  turn "$resume"; exit 0
fi
if [ ! -e "$d/parent" ]; then : > "$d/parent"; turn %[2]s; else turn %[5]s; fi
`, shellQuoteTest(dir), forkParentID, forkBranchID, forkAnchor, forkNewID)
	path := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func newCodexForkFixture(t *testing.T) *forkFixture {
	t.Helper()
	dir := t.TempDir()
	script := writeForkCodex(t, dir)
	pool := accounts.New()
	for _, a := range []accounts.Account{
		{ID: "codex-1", Brand: "codex", Command: script, Active: true, ConfigEnv: "CODEX_HOME", ConfigPath: t.TempDir()},
		{ID: "codex-2", Brand: "codex", Command: script, Active: true, ConfigEnv: "CODEX_HOME", ConfigPath: t.TempDir()},
		{ID: "claude-1", Brand: "claude", Command: writeForkClaude(t, t.TempDir()), Active: true},
	} {
		if err := pool.Add(a); err != nil {
			t.Fatal(err)
		}
	}
	// A bridged Codex turn needs the account's CODEX_HOME to list its skills,
	// as the gateway's router always has; with a base dir the router offers
	// only accounts that have a directory.
	base := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "claude-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := router.New(pool, cliexec.New(base), receipt.NewWriter(t.TempDir()), router.WithAccountsConfigBaseDir(base))
	return &forkFixture{t: t, dir: dir, h: testChatStreamHandlerWithAttachmentStore(t, r, nil)}
}

func (f *forkFixture) startCodexParent() router.StreamEvent {
	f.t.Helper()
	events := f.post(map[string]any{"brand": "codex", "account_id": "codex-1", "prompt": "ilk"})
	requireNoError(f.t, events)
	done, ok := eventOf(events, "done")
	if !ok || done.CLISessionID != forkParentID || done.ForkAnchor != forkAnchor {
		f.t.Fatalf("parent done = %+v (events %+v)", done, events)
	}
	return done
}

func codexForkBody(extra map[string]any) map[string]any {
	body := forkBody(map[string]any{"brand": "codex", "account_id": "codex-1"})
	for k, v := range extra {
		body[k] = v
	}
	return body
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	return lines[len(lines)-1]
}

func TestChatStreamCodexForkBranchesTheParentThread(t *testing.T) {
	f := newCodexForkFixture(t)
	f.startCodexParent()
	f.mode("open")
	events := f.post(codexForkBody(nil))
	requireNoError(t, events)
	if f.calls() != 3 {
		t.Fatalf("codex ran %d times, want parent + app-server + branch turn", f.calls())
	}
	if args := f.call(2, "args"); args != "app-server\n" {
		t.Fatalf("second call argv = %q", args)
	}
	if f.call(2, "home") != f.call(1, "home") {
		t.Fatalf("thread/fork ran in another CODEX_HOME: %q vs %q", f.call(2, "home"), f.call(1, "home"))
	}
	in := f.call(2, "in")
	if !strings.Contains(in, `"method":"thread/fork"`) || !strings.Contains(in, `"threadId":"`+forkParentID+`"`) ||
		!strings.Contains(in, `"lastTurnId":"`+forkAnchor+`"`) {
		t.Fatalf("app-server input = %s", in)
	}
	args := strings.Split(strings.TrimSuffix(f.call(3, "args"), "\n"), "\n")
	if len(args) < 4 || args[len(args)-4] != "resume" || args[len(args)-3] != forkBranchID || args[len(args)-2] != "--" {
		t.Fatalf("branch turn argv = %q", args)
	}
	if prompt := lastLine(f.call(3, "prompt")); !strings.Contains(prompt, "düz istem") || strings.Contains(prompt, "yeniden kurulmuş") {
		t.Fatalf("branch prompt = %s", prompt)
	}
	session, _ := eventOf(events, "session")
	if session.ForkMode != router.ForkModeSession || session.CLISessionID != forkBranchID {
		t.Fatalf("session event = %+v", session)
	}
	if done, _ := eventOf(events, "done"); done.CLISessionID != forkBranchID || done.ForkAnchor != forkAnchor {
		t.Fatalf("done = %+v", done)
	}
	// The branch goes on as a chat of its own: a plain resume of its thread.
	next := f.post(map[string]any{"brand": "codex", "account_id": "codex-1", "prompt": "devam", "cli_session_id": forkBranchID})
	requireNoError(t, next)
	if f.calls() != 4 || !strings.Contains(f.call(4, "args"), "resume\n"+forkBranchID+"\n") {
		t.Fatalf("branch follow-up: %d calls, argv %s", f.calls(), f.call(4, "args"))
	}
	if session, _ := eventOf(next, "session"); session.ForkMode != "" {
		t.Fatalf("a normal turn carried fork_mode: %+v", session)
	}
}

func TestChatStreamCodexForkFallsBackInTheSameRequest(t *testing.T) {
	f := newCodexForkFixture(t)
	f.startCodexParent()
	f.mode("refuse")
	events := f.post(codexForkBody(nil))
	requireNoError(t, events)
	if f.calls() != 3 {
		t.Fatalf("codex ran %d times, want parent + app-server + fallback", f.calls())
	}
	fallback := f.call(3, "args")
	if strings.Contains(fallback, "resume\n") || strings.HasPrefix(fallback, "app-server") {
		t.Fatalf("fallback argv = %s", fallback)
	}
	if prompt := f.call(3, "prompt"); !strings.Contains(prompt, "yeniden kurulmuş bağlam") {
		t.Fatalf("fallback prompt = %s", prompt)
	}
	session, _ := eventOf(events, "session")
	if session.ForkMode != router.ForkModeRebuilt || session.CLISessionID != forkNewID {
		t.Fatalf("session event = %+v", session)
	}
}

func TestChatStreamCodexForkNeverRunsTwiceAfterTheBranchOpened(t *testing.T) {
	f := newCodexForkFixture(t)
	f.startCodexParent()
	f.mode("late")
	events := f.post(codexForkBody(nil))
	if f.calls() != 3 {
		t.Fatalf("codex ran %d times", f.calls())
	}
	if _, ok := eventOf(events, "error"); !ok {
		t.Fatalf("no error event: %+v", events)
	}
	if session, _ := eventOf(events, "session"); session.ForkMode != router.ForkModeSession {
		t.Fatalf("session event = %+v", session)
	}
}

// Another account (its own CODEX_HOME), folder or brand: the rebuilt prompt
// on a new thread, and thread/fork is never asked.
func TestChatStreamCodexForkIsNotTriedWhenConditionsFail(t *testing.T) {
	for _, tc := range []struct {
		name string
		body func() map[string]any
	}{
		{"another account", func() map[string]any { return codexForkBody(map[string]any{"account_id": "codex-2"}) }},
		{"another folder", func() map[string]any { return codexForkBody(map[string]any{"workdir": t.TempDir()}) }},
		{"another brand", func() map[string]any { return forkBody(nil) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCodexForkFixture(t)
			f.startCodexParent()
			f.mode("open")
			events := f.post(tc.body())
			requireNoError(t, events)
			for n := 2; n <= f.calls(); n++ {
				if strings.HasPrefix(f.call(n, "args"), "app-server") {
					t.Fatalf("thread/fork was tried: call %d", n)
				}
			}
			if session, _ := eventOf(events, "session"); session.ForkMode != router.ForkModeRebuilt {
				t.Fatalf("session event = %+v", session)
			}
		})
	}
}
