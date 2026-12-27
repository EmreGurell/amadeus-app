package cliexec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/router"
)

// codexForkScript is a fake codex. Every call records argv as callN.args.
// `app-server` records each line it reads as callN.in, answers initialize,
// and runs onFork for thread/fork. exec records its prompt (argv's last) as
// callN.prompt and runs onExec with $resume set to the thread "resume" names
// (empty for a new thread).
func codexForkScript(t *testing.T, dir, onFork, onExec string) string {
	t.Helper()
	return writeScript(t, fmt.Sprintf(`d=%[1]s
n=$(ls "$d" | grep -c '^call.*args$'); n=$((n+1))
printf '%%s\n' "$@" > "$d/call$n.args"
if [ "$1" = app-server ]; then
  while IFS= read -r line; do
    printf '%%s\n' "$line" >> "$d/call$n.in"
    case "$line" in
    *'"method":"initialize"'*) echo '{"id":1,"result":{"userAgent":"codex/0.160"}}' ;;
    *'"method":"thread/fork"'*) %[2]s ;;
    esac
  done
  exit 0
fi
for a; do prompt="$a"; done
printf '%%s\n' "$prompt" > "$d/call$n.prompt"
resume=""; after=""
for a; do
  if [ -n "$after" ] && [ -z "$resume" ]; then case "$a" in -*) ;; *) resume="$a" ;; esac; fi
  [ "$a" = resume ] && after=1
done
%[3]s
`, shellQuote(dir), onFork, onExec))
}

const (
	codexForkOpened = `echo '{"method":"thread/started","params":{"thread":{"id":"branch-1"}}}'; echo '{"id":2,"result":{"thread":{"id":"branch-1","forkedFromId":"parent-1"}}}'`
	codexForkTurn   = `echo '{"type":"thread.started","thread_id":"'"${resume:-new-1}"'"}'
echo '{"type":"item.completed","item":{"id":"i0","type":"agent_message","text":"ok"}}'
echo '{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}'`
)

var testCodexFork = router.StreamFork{ParentCLISessionID: "parent-1", Anchor: "anchor-1", Prompt: "düz istem"}

func runCodexFork(t *testing.T, ctx context.Context, script string, fork router.StreamFork, args []string, workDir string) ([]router.StreamEvent, router.Result, int, error) {
	t.Helper()
	var got lockedEvents
	starts := 0
	result, err := New(t.TempDir()).RunForkStream(ctx, streamAccount("codex", script), fork,
		"yeniden kurulmuş bağlam", args, workDir, nil, nil, func() error { starts++; return nil }, got.add)
	return got.all(), result, starts, err
}

func TestRunForkStreamCodexOpensTheBranch(t *testing.T) {
	dir, workDir := t.TempDir(), t.TempDir()
	fork := testCodexFork
	fork.Attachments = []router.StreamAttachment{{Name: "yeni.png", Kind: "image", Path: "/att/yeni.png"}}
	args := []string{"-m", "gpt-x", "-c", "model_reasoning_effort=low", "-c", "service_tier=priority", "--sandbox", "read-only", "-i", "/att/eski.png"}
	events, result, starts, err := runCodexFork(t, context.Background(), codexForkScript(t, dir, codexForkOpened, codexForkTurn), fork, args, workDir)
	if err != nil || result.ExitCode != 0 || starts != 1 {
		t.Fatalf("result = %+v, err = %v, starts = %d", result, err, starts)
	}
	if n := callCount(t, dir); n != 2 {
		t.Fatalf("codex ran %d times, want app-server + the branch turn", n)
	}
	if got := callFile(t, dir, 1, "args"); !equalSlices(got, []string{"app-server"}) {
		t.Fatalf("first call argv = %q: exec flags must not reach app-server", got)
	}
	params, _ := json.Marshal(map[string]any{
		"approvalPolicy": "never", "config": map[string]any{"model_reasoning_effort": "low"}, "cwd": workDir,
		"excludeTurns": true, "lastTurnId": "anchor-1", "model": "gpt-x", "sandbox": "read-only",
		"serviceTier": "priority", "threadId": "parent-1",
	})
	want := []string{
		`{"id":1,"method":"initialize","params":{"clientInfo":{"name":"amadeus","title":"Amadeus","version":"1.0.0"}}}`,
		`{"method":"initialized"}`,
		`{"id":2,"method":"thread/fork","params":` + string(params) + `}`,
	}
	if in := callFile(t, dir, 1, "in"); !equalSlices(in, want) {
		t.Fatalf("protocol =\n%s\nwant\n%s", strings.Join(in, "\n"), strings.Join(want, "\n"))
	}
	// The branch turn is the chat's own exec resume on the new thread, with
	// only the branch message's image.
	wantArgs := []string{"exec", "--json", "-c", "model_reasoning_summary=detailed", "-m", "gpt-x", "-c", "model_reasoning_effort=low",
		"-c", "service_tier=priority", "--sandbox", "read-only", "resume", "--image=/att/yeni.png", "branch-1", "--", "düz istem"}
	if got := callFile(t, dir, 2, "args"); !equalSlices(got, wantArgs) {
		t.Fatalf("branch argv = %q\nwant %q", got, wantArgs)
	}
	sessions := sessionEvents(events)
	if len(sessions) != 1 || sessions[0].CLISessionID != "branch-1" || sessions[0].ForkMode != router.ForkModeSession {
		t.Fatalf("session events = %+v", sessions)
	}
	if done := lastDone(t, events); done.CLISessionID != "branch-1" {
		t.Fatalf("done = %+v", done)
	}
}

// thread/fork could not open the branch: nothing reached the model, so the
// same call runs the turn on a new thread with the rebuilt context, and the
// failure is never shown.
func TestRunForkStreamCodexFallsBackWhenTheBranchCannotOpen(t *testing.T) {
	old := codexForkTimeout
	codexForkTimeout = 500 * time.Millisecond
	t.Cleanup(func() { codexForkTimeout = old })
	for name, onFork := range map[string]string{
		"no rollout":       `echo '{"id":2,"error":{"code":-32600,"message":"no rollout found for thread id parent-1"}}'`,
		"unknown anchor":   `echo '{"id":2,"error":{"code":-32600,"message":"turn not found: anchor-1"}}'`,
		"turn in progress": `echo '{"id":2,"error":{"code":-32600,"message":"turn anchor-1 is in progress"}}'`,
		"unknown method":   `echo '{"id":2,"error":{"code":-32601,"message":"Method not found"}}'`,
		"no thread id":     `echo '{"id":2,"result":{}}'`,
		"flag-like id":     `echo '{"id":2,"result":{"thread":{"id":"--last"}}}'`,
		"server exits":     `echo 'error: unexpected argument' >&2; exit 2`,
		"timeout":          `sleep 30`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			started := time.Now()
			events, result, starts, err := runCodexFork(t, context.Background(), codexForkScript(t, dir, onFork, codexForkTurn), testCodexFork, []string{"-i", "/att/eski.png"}, "")
			if err != nil || result.ExitCode != 0 || starts != 1 {
				t.Fatalf("result = %+v, err = %v, starts = %d", result, err, starts)
			}
			if elapsed := time.Since(started); elapsed > 10*time.Second {
				t.Fatalf("took %v", elapsed)
			}
			if n := callCount(t, dir); n != 2 {
				t.Fatalf("codex ran %d times, want the attempt and the fallback", n)
			}
			fallback := callFile(t, dir, 2, "args")
			if containsArg(fallback, "resume") || !containsArg(fallback, "--image=/att/eski.png") {
				t.Fatalf("fallback argv = %q", fallback)
			}
			if prompt := callFile(t, dir, 2, "prompt"); !equalSlices(prompt, []string{"yeniden kurulmuş bağlam"}) {
				t.Fatalf("fallback prompt = %q", prompt)
			}
			for _, e := range events {
				if e.Type == "error" {
					t.Fatalf("the failed branch leaked an error: %+v", events)
				}
			}
			sessions := sessionEvents(events)
			if len(sessions) != 1 || sessions[0].CLISessionID != "new-1" || sessions[0].ForkMode != router.ForkModeRebuilt {
				t.Fatalf("session events = %+v", sessions)
			}
		})
	}
}

// Once thread/fork has opened the branch, the turn is the branch's: a failure
// of `exec resume` is reported, never run a second time.
func TestRunForkStreamCodexNeverRunsTwiceAfterTheBranchOpened(t *testing.T) {
	dir := t.TempDir()
	failing := `echo '{"type":"thread.started","thread_id":"'"$resume"'"}'
echo '{"type":"turn.failed","error":{"message":"API Error"}}'
exit 1`
	events, result, _, err := runCodexFork(t, context.Background(), codexForkScript(t, dir, codexForkOpened, failing), testCodexFork, nil, "")
	if err != nil || result.ExitCode != 1 {
		t.Fatalf("result = %+v, err = %v", result, err)
	}
	if n := callCount(t, dir); n != 2 {
		t.Fatalf("codex ran %d times after the branch had opened", n)
	}
	if sessions := sessionEvents(events); len(sessions) != 1 || sessions[0].ForkMode != router.ForkModeSession {
		t.Fatalf("session events = %+v", sessions)
	}
}

// A turn cancelled while thread/fork runs fails as cancelled; it does not
// start over on a new thread.
func TestRunForkStreamCodexCancelDuringTheForkIsTheTurnsFailure(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	_, _, _, err := runCodexFork(t, ctx, codexForkScript(t, dir, `sleep 30`, codexForkTurn), testCodexFork, nil, "")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want cancellation", err)
	}
	if n := callCount(t, dir); n != 1 {
		t.Fatalf("codex ran %d times", n)
	}
}

// Codex takes images only, as flags: a branch message with another kind of
// file is not tried as a branch, so the file is not silently left out.
func TestRunForkStreamCodexSkipsTheBranchForANonImageAttachment(t *testing.T) {
	dir := t.TempDir()
	fork := testCodexFork
	fork.Attachments = []router.StreamAttachment{{Name: "not.txt", Kind: "text", Path: "/att/not.txt"}}
	events, _, starts, err := runCodexFork(t, context.Background(), codexForkScript(t, dir, codexForkOpened, codexForkTurn), fork, nil, "")
	if err != nil || starts != 1 {
		t.Fatalf("err = %v, starts = %d", err, starts)
	}
	if n := callCount(t, dir); n != 1 || callFile(t, dir, 1, "args")[0] != "exec" {
		t.Fatalf("calls = %d", n)
	}
	if sessions := sessionEvents(events); len(sessions) != 1 || sessions[0].ForkMode != router.ForkModeRebuilt {
		t.Fatalf("session events = %+v", sessions)
	}
}

// writeRolloutFile writes threadID's rollout under home/sessions.
func writeRolloutFile(t *testing.T, home, threadID string, lines ...string) string {
	t.Helper()
	dir := filepath.Join(home, "sessions", "2026", "11", "21")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-2026-11-21T00-00-00-"+threadID+".jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func codexBranchMeta(threadID, parentID string, endByteOffset int) string {
	return fmt.Sprintf(`{"timestamp":"2026-11-21T00:00:00Z","type":"session_meta","payload":{"id":%q,"base_instructions":{"text":%q},"forked_from_id":%q,"history_mode":"paginated","history_base":{"thread_id":%q,"end_ordinal_exclusive":3,"end_byte_offset":%d}}}`,
		threadID, strings.Repeat("talimat ", 20000), parentID, parentID, endByteOffset)
}

// codex 0.160 done: the turn's id is read from its task_complete in the same
// rollout pass that fills the context numbers, and sent as done's fork anchor.
func TestRunStream_CodexDoneCarriesTheTurnIDAsForkAnchor(t *testing.T) {
	for name, tc := range map[string]struct {
		at   time.Time
		want string
	}{
		"this turn's task_complete": {time.Now().Add(time.Hour), "turn-2"},
		"only an earlier turn's":    {time.Now().Add(-time.Hour), ""},
	} {
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			home := filepath.Join(base, "codex-usage")
			at := tc.at.UTC().Format(time.RFC3339Nano)
			rollout := writeRolloutFile(t, home, codexContextThread, codexTokenCount(time.Now().Add(-2*time.Hour), 100, 1000))
			record := fmt.Sprintf(`printf '%%s\n' %s %s >> %s`,
				shellQuote(codexTokenCount(tc.at, 200, 1000)),
				shellQuote(fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"task_complete","turn_id":"turn-2","last_agent_message":"ok"}}`, at)),
				shellQuote(rollout))
			account := accounts.Account{ID: "codex-usage", Brand: "codex", ConfigEnv: "CODEX_HOME", Active: true}
			account.Command = writeScript(t, record+`
echo '{"type":"thread.started","thread_id":"`+codexContextThread+`"}'
echo '{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}'`)
			onEvent, got := collectStreamEvents()
			if _, err := New(base).RunStream(context.Background(), account, "hi", nil, "", codexContextThread, nil, onEvent); err != nil {
				t.Fatal(err)
			}
			if done := lastDone(t, *got); done.ForkAnchor != tc.want {
				t.Fatalf("fork anchor = %q, want %q", done.ForkAnchor, tc.want)
			}
		})
	}
}

// A branch's own rollout has no totals before its first turn; they start from
// the parent's at the fork point (history_base), not the parent's latest and
// not zero.
func TestCodexThreadTotalsFollowTheBranchHistory(t *testing.T) {
	home := t.TempDir()
	head := []string{
		`{"timestamp":"2026-11-21T00:00:00Z","type":"session_meta","payload":{"id":"parent-1"}}`,
		codexTotalTokenCount(1000, 10, 1000, 10),
		`{"timestamp":"2026-11-21T00:00:01Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"turn-1"}}`,
	}
	end := len(strings.Join(head, "\n")) + 1
	writeRolloutFile(t, home, "parent-1", append(head, codexTotalTokenCount(5000, 50, 4000, 40))...)
	writeRolloutFile(t, home, "branch-1", codexBranchMeta("branch-1", "parent-1", end))
	if got, ok := codexThreadTotals(home, "branch-1"); !ok || got != (codexTokenTotals{1000, 10}) {
		t.Fatalf("branch totals = %+v, %v, want the parent's at the fork point", got, ok)
	}
	// A branch of that branch, before either has a turn of its own.
	writeRolloutFile(t, home, "grand-1", codexBranchMeta("grand-1", "branch-1", 100))
	if got, ok := codexThreadTotals(home, "grand-1"); !ok || got != (codexTokenTotals{1000, 10}) {
		t.Fatalf("grandchild totals = %+v, %v", got, ok)
	}
	// After its first turn the branch's own record wins.
	writeRolloutFile(t, home, "branch-1", codexBranchMeta("branch-1", "parent-1", end), codexTotalTokenCount(1300, 14, 300, 4))
	if got, ok := codexThreadTotals(home, "branch-1"); !ok || got != (codexTokenTotals{1300, 14}) {
		t.Fatalf("branch totals after its turn = %+v, %v", got, ok)
	}
	// The parent is gone, or not the history the branch was cut from: unknown.
	writeRolloutFile(t, home, "orphan-1", codexBranchMeta("orphan-1", "missing-1", end))
	writeRolloutFile(t, home, "short-1", codexBranchMeta("short-1", "parent-1", 1<<20))
	for _, id := range []string{"orphan-1", "short-1"} {
		if _, ok := codexThreadTotals(home, id); ok {
			t.Fatalf("%s: totals must be unknown", id)
		}
	}
	// A rollout naming itself does not loop.
	writeRolloutFile(t, home, "loop-1", codexBranchMeta("loop-1", "loop-1", 10))
	if _, ok := codexThreadTotals(home, "loop-1"); ok {
		t.Fatal("a self-referencing rollout must read as unknown")
	}
}

// The branch's first turn reports the parent's total plus its own (live,
// 0.160.1); the receipt gets its own share.
func TestRunStream_CodexBranchFirstTurnReportsItsOwnTokens(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "codex-usage")
	head := []string{codexTotalTokenCount(1000, 10, 1000, 10)}
	writeRolloutFile(t, home, "parent-1", append(head, codexTotalTokenCount(5000, 50, 4000, 40))...)
	writeRolloutFile(t, home, codexContextThread, codexBranchMeta(codexContextThread, "parent-1", len(head[0])+1))
	if done := codexResumeTurn(t, base, codexContextThread, 1300, 14); done.InputTokens != 300 || done.OutputTokens != 4 {
		t.Fatalf("branch first turn = %d/%d, want 300/4", done.InputTokens, done.OutputTokens)
	}
}

// help, review, resume and fork are codex subcommands, and a prompt starting
// with "-" is a flag (seen live: `exec --json resume <id> --last` resumed the
// folder's last session): the prompt always comes last, after "--".
func TestBuildCodexArgsPutThePromptAfterTheSeparator(t *testing.T) {
	extra := []string{"-c", "model_reasoning_effort=low", "-i", "/att/a.png"}
	for _, prompt := range []string{"help", "review", "resume", "fork", "-V", "--last"} {
		for _, session := range []string{"", "thread-1"} {
			args := buildCodexStreamArgs(prompt, extra, session)
			if len(args) < 2 || args[len(args)-2] != "--" || args[len(args)-1] != prompt {
				t.Fatalf("stream args (session %q) = %q", session, args)
			}
			for i, arg := range args[:len(args)-2] {
				subcommand := session != "" && arg == "resume" && args[i+1] != "--"
				if arg == "--" || arg == prompt && !subcommand {
					t.Fatalf("stream args (session %q) = %q: prompt or separator before the end", session, args)
				}
			}
		}
		args := buildArgs(accounts.Account{Brand: "codex"}, prompt, extra)
		want := append(append([]string{"exec", "--json"}, extra...), "--", prompt)
		if !equalSlices(args, want) {
			t.Fatalf("blocking args = %q, want %q", args, want)
		}
	}
}
