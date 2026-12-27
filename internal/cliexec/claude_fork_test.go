package cliexec

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/router"
)

// H2.8c: branching a chat from a turn of another one. Line shapes follow the
// live captures in .context/h2-8c-probe2-*.jsonl (claude 2.1.325), trimmed.

func parseAll(p *ClaudeStreamParser, lines ...string) []router.StreamEvent {
	var events []router.StreamEvent
	for _, line := range lines {
		events = append(events, p.Parse(line)...)
	}
	return events
}

func doneEvents(events []router.StreamEvent) []router.StreamEvent {
	var out []router.StreamEvent
	for _, e := range events {
		if e.Type == "done" {
			out = append(out, e)
		}
	}
	return out
}

const forkResultLine = `{"type":"result","subtype":"success","is_error":false,"session_id":"s1","result":"ok","uuid":"r-1","usage":{"input_tokens":1,"output_tokens":1}}`

func TestClaudeStreamParserForkAnchor(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lines []string
		want  string
	}{
		{"one message", []string{
			`{"type":"system","subtype":"init","session_id":"s1","uuid":"init-1"}`,
			`{"type":"assistant","uuid":"a-1","parent_tool_use_id":null,"message":{"role":"assistant","content":[{"type":"text","text":"OK"}]},"session_id":"s1"}`,
			forkResultLine,
		}, "a-1"},
		{"tool call then reply", []string{
			`{"type":"assistant","uuid":"a-1","parent_tool_use_id":null,"message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"echo PINEAPPLE"}}]},"session_id":"s1"}`,
			`{"type":"rate_limit_event","uuid":"rl-1","rate_limit_info":null}`,
			`{"type":"user","uuid":"u-1","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"PINEAPPLE"}]},"session_id":"s1"}`,
			`{"type":"assistant","uuid":"a-2","parent_tool_use_id":null,"message":{"role":"assistant","content":[{"type":"text","text":"PINEAPPLE"}]},"session_id":"s1"}`,
			forkResultLine,
		}, "a-2"},
		{"thinking then text on separate lines", []string{
			`{"type":"system","subtype":"thinking_tokens","uuid":"tt-1"}`,
			`{"type":"assistant","uuid":"a-1","parent_tool_use_id":null,"message":{"role":"assistant","content":[{"type":"thinking","thinking":"hmm"}]},"session_id":"s1"}`,
			`{"type":"assistant","uuid":"a-2","parent_tool_use_id":null,"message":{"role":"assistant","content":[{"type":"text","text":"done"}]},"session_id":"s1"}`,
			forkResultLine,
		}, "a-2"},
		{"subagent lines are not the chat's context", []string{
			`{"type":"assistant","uuid":"a-1","parent_tool_use_id":null,"message":{"role":"assistant","content":[{"type":"tool_use","id":"task1","name":"Task","input":{}}]},"session_id":"s1"}`,
			`{"type":"assistant","uuid":"sub-1","parent_tool_use_id":"task1","message":{"role":"assistant","content":[{"type":"text","text":"inner"}]},"session_id":"s1"}`,
			`{"type":"user","uuid":"u-1","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"task1","content":"x"}]},"session_id":"s1"}`,
			`{"type":"assistant","uuid":"a-2","parent_tool_use_id":null,"message":{"role":"assistant","content":[{"type":"text","text":"outer"}]},"session_id":"s1"}`,
			`{"type":"assistant","uuid":"sub-2","parent_tool_use_id":"task1","message":{"role":"assistant","content":[{"type":"text","text":"late inner"}]},"session_id":"s1"}`,
			forkResultLine,
		}, "a-2"},
		{"a result's own uuid is never the anchor", []string{
			`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"no uuid"}]},"session_id":"s1"}`,
			forkResultLine,
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			done := doneEvents(parseAll(NewClaudeStreamParser(), tc.lines...))
			if len(done) != 1 || done[0].ForkAnchor != tc.want {
				t.Fatalf("done = %+v, want anchor %q", done, tc.want)
			}
		})
	}
}

func TestClaudeStreamParserNoAnchorWithoutASuccessfulResult(t *testing.T) {
	p := NewClaudeStreamParser()
	events := parseAll(p,
		`{"type":"assistant","uuid":"a-1","parent_tool_use_id":null,"message":{"role":"assistant","content":[{"type":"text","text":"half"}]},"session_id":"s1"}`,
		`{"type":"result","subtype":"error_during_execution","is_error":true,"num_turns":1,"session_id":"s1","uuid":"r-1"}`,
	)
	if len(doneEvents(events)) != 0 {
		t.Fatalf("an error turn produced done: %+v", events)
	}
	// The error turn's anchor does not leak into the next result.
	if done := doneEvents(parseAll(p, forkResultLine)); len(done) != 1 || done[0].ForkAnchor != "" {
		t.Fatalf("done after an error turn = %+v", done)
	}
}

// A process that runs a second CLI turn (H2.8b): each result reports only the
// assistant lines since the previous one.
func TestClaudeStreamParserAnchorResetsAtEveryResult(t *testing.T) {
	p := NewClaudeStreamParser()
	first := doneEvents(parseAll(p,
		`{"type":"assistant","uuid":"a-1","parent_tool_use_id":null,"message":{"role":"assistant","content":[{"type":"text","text":"ALPHA"}]},"session_id":"s1"}`,
		forkResultLine))
	second := doneEvents(parseAll(p,
		`{"type":"user","isReplay":true,"uuid":"m-1","message":{"role":"user","content":[{"type":"text","text":"ek"}]},"session_id":"s1"}`,
		forkResultLine))
	if len(first) != 1 || first[0].ForkAnchor != "a-1" || len(second) != 1 || second[0].ForkAnchor != "" {
		t.Fatalf("first = %+v, second = %+v", first, second)
	}
}

// When one gateway turn sums two CLI results, the later result's anchor is the
// turn's: the earlier one lacks the message the later turn took.
func TestMergeClaudeDoneKeepsTheLaterAnchor(t *testing.T) {
	if got := mergeClaudeDone(router.StreamEvent{ForkAnchor: "a-1"}, router.StreamEvent{ForkAnchor: "a-2"}); got.ForkAnchor != "a-2" {
		t.Fatalf("anchor = %q", got.ForkAnchor)
	}
	if got := mergeClaudeDone(router.StreamEvent{ForkAnchor: "a-1"}, router.StreamEvent{}); got.ForkAnchor != "" {
		t.Fatalf("anchor fell back to the earlier result's: %q", got.ForkAnchor)
	}
}

// H7.1d-1: the cache writes of two results of one gateway turn add up, as
// input and output do.
func TestMergeClaudeDoneSumsTheCacheWrites(t *testing.T) {
	got := mergeClaudeDone(router.StreamEvent{InputTokens: 1, OutputTokens: 2, CacheCreationInputTokens: 300},
		router.StreamEvent{InputTokens: 3, OutputTokens: 4, CacheCreationInputTokens: 50})
	if got.InputTokens != 4 || got.OutputTokens != 6 || got.CacheCreationInputTokens != 350 {
		t.Fatalf("merged %+v", got)
	}
}

// The H2.8b path end to end: the late message's turn carries its own anchor.
func TestRunStreamWithInputMergedDoneCarriesTheLaterAnchor(t *testing.T) {
	dir := t.TempDir()
	script := writeInputScript(t, inputScriptPrelude(dir)+`cat <<'EOF'
{"type":"system","subtype":"init","session_id":"s1"}
{"type":"assistant","uuid":"a-1","message":{"role":"assistant","content":[{"type":"text","text":"ALPHA"}]},"session_id":"s1"}
EOF
read_steer
cat <<EOF
{"type":"result","subtype":"success","is_error":false,"session_id":"s1","result":"ALPHA","usage":{"input_tokens":2,"output_tokens":1},"model_usage_since_last_result":{"m":{"costUSD":0.001}}}
{"type":"command_lifecycle","command_uuid":"$uuid","state":"started"}
{"type":"system","subtype":"init","session_id":"s1"}
{"type":"user","isReplay":true,"uuid":"$uuid","message":{"role":"user","content":[{"type":"text","text":"ek"}]},"session_id":"s1"}
{"type":"assistant","uuid":"a-2","message":{"role":"assistant","content":[{"type":"text","text":"BANANA"}]},"session_id":"s1"}
{"type":"result","subtype":"success","is_error":false,"session_id":"s1","result":"BANANA","usage":{"input_tokens":2,"output_tokens":1},"model_usage_since_last_result":{"m":{"costUSD":0.002}},"user_message_uuids":["$uuid"]}
EOF
`+usageReplyTail(dir))
	input, delivered := deliverOnOpen(router.TurnInputMessage{ID: "m1", Text: "ek"})
	var got lockedEvents
	if _, err := New(t.TempDir()).RunStreamWithInput(context.Background(), streamAccount("claude", script), "ilk", nil, "", "", nil, input, got.add); err != nil {
		t.Fatal(err)
	}
	if err := <-delivered; err != nil {
		t.Fatal(err)
	}
	done := doneEvents(got.all())
	if len(done) != 1 || done[0].ForkAnchor != "a-2" || done[0].InputTokens != 4 {
		t.Fatalf("done = %+v", done)
	}
}

// probeOKScript answers every flag probe like a CLI that knows the flag.
func probeOKScript(t *testing.T) string {
	return writeScript(t, `exit 0`)
}

// A branch's argv is the resume argv plus the fork flags right after it:
// identity, tools and every other argument stay byte-identical, so the
// branch's first request reuses the parent's cached prompt prefix.
func TestClaudeForkArgsOnlyAddTheForkFlags(t *testing.T) {
	command := probeOKScript(t)
	extra := []string{"--append-system-prompt", "identity", "--mcp-config", "{}", "--strict-mcp-config", "--tools", "", "--model", "m"}
	resume := claudeStreamArgs(context.Background(), command, append([]string(nil), extra...), "parent-1", false)
	fork := claudeStreamArgs(withClaudeFork(context.Background(), "anchor-1"), command, append([]string(nil), extra...), "parent-1", false)
	at := -1
	for i, arg := range resume {
		if arg == "parent-1" {
			at = i + 1
		}
	}
	if at < 0 {
		t.Fatalf("resume argv = %q", resume)
	}
	want := append(append(append([]string(nil), resume[:at]...), "--fork-session", "--resume-session-at", "anchor-1"), resume[at:]...)
	if strings.Join(fork, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("fork argv = %q\nwant      %q", fork, want)
	}
	// Without a session to resume there is nothing to branch.
	fresh := claudeStreamArgs(withClaudeFork(context.Background(), "anchor-1"), command, extra, "", false)
	if containsArg(fresh, "--fork-session") || containsArg(fresh, "--resume-session-at") {
		t.Fatalf("fork flags on a new session: %q", fresh)
	}
}

func TestClaudeResumeAtSupportedReadsTheRequiresResumeAnswer(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       bool
	}{
		{"known flag", `echo 'Error: --resume-session-at requires --resume' >&2; exit 1`, true},
		{"unknown flag", `echo "error: unknown option '--resume-session-at'" >&2; exit 1`, false},
		{"other failure", `echo 'boom' >&2; exit 1`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := writeScript(t, `if [ "${11}" = '--resume-session-at' ]; then `+tc.body+`; fi
exit 0`)
			if got := claudeResumeAtSupported(context.Background(), script); got != tc.want {
				t.Fatalf("supported = %v, want %v", got, tc.want)
			}
		})
	}
}

// forkScript is a fake claude: flag probes answer per resumeAt (shell run for
// the --resume-session-at probe), every real call records its argv and stdin
// message as callN.args / callN.prompt, and runs onFork when the argv branches
// a session, onNew otherwise.
func forkScript(t *testing.T, dir, resumeAt, onFork, onNew string) string {
	t.Helper()
	return writeScript(t, fmt.Sprintf(`if [ "$7" = '--setting-sources' ]; then
  if [ "${11}" = '--resume-session-at' ]; then %[2]s; fi
  exit 0
fi
n=$(ls %[1]s | grep -c '^call.*args$'); n=$((n+1))
printf '%%s\n' "$@" > %[1]s/call$n.args
IFS= read -r prompt; printf '%%s\n' "$prompt" > %[1]s/call$n.prompt
case " $* " in
*" --resume-session-at "*)
%[3]s
;;
*)
%[4]s
;;
esac
`, shellQuote(dir), resumeAt, onFork, onNew))
}

func forkTurn(session, anchor string) string {
	return fmt.Sprintf(`cat <<'EOF'
{"type":"system","subtype":"init","session_id":"%[1]s"}
{"type":"assistant","uuid":"%[2]s","parent_tool_use_id":null,"message":{"role":"assistant","content":[{"type":"text","text":"ok"}]},"session_id":"%[1]s"}
{"type":"result","subtype":"success","is_error":false,"session_id":"%[1]s","result":"ok","usage":{"input_tokens":1,"output_tokens":1}}
EOF
IFS= read -r request
printf '%%s\n' '{"type":"control_response","response":{"subtype":"error","request_id":"amadeus_context_usage","error":"yok"}}'
cat > /dev/null`, session, anchor)
}

// What the CLI printed when it could not open a branch (live, 2.1.325).
const forkRefused = `echo '{"type":"result","subtype":"error_during_execution","is_error":true,"num_turns":0,"session_id":"x","uuid":"r-x"}'
echo 'No message found with message.uuid of: anchor-1' >&2
exit 1`

const resumeAtKnown = `echo 'Error: --resume-session-at requires --resume' >&2; exit 1`

func callCount(t *testing.T, dir string) int {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, "call*.args"))
	if err != nil {
		t.Fatal(err)
	}
	return len(matches)
}

func callFile(t *testing.T, dir string, n int, kind string) []string {
	return readLines(t, filepath.Join(dir, fmt.Sprintf("call%d.%s", n, kind)))
}

func sessionEvents(events []router.StreamEvent) []router.StreamEvent {
	var out []router.StreamEvent
	for _, e := range events {
		if e.Type == "session" {
			out = append(out, e)
		}
	}
	return out
}

var testFork = router.StreamFork{ParentCLISessionID: "parent-1", Anchor: "anchor-1", Prompt: "düz istem"}

func runFork(t *testing.T, script string) ([]router.StreamEvent, router.Result, int, error) {
	t.Helper()
	var got lockedEvents
	starts := 0
	result, err := New(t.TempDir()).RunForkStream(context.Background(), streamAccount("claude", script), testFork,
		"yeniden kurulmuş bağlam", nil, "", nil, nil, func() error { starts++; return nil }, got.add)
	return got.all(), result, starts, err
}

func TestRunForkStreamOpensTheBranch(t *testing.T) {
	dir := t.TempDir()
	events, result, starts, err := runFork(t, forkScript(t, dir, resumeAtKnown, forkTurn("fork-1", "fa-1"), forkTurn("new-1", "na-1")))
	if err != nil || result.ExitCode != 0 || starts != 1 {
		t.Fatalf("result = %+v, err = %v, starts = %d", result, err, starts)
	}
	if n := callCount(t, dir); n != 1 {
		t.Fatalf("CLI ran %d times", n)
	}
	args := strings.Join(callFile(t, dir, 1, "args"), " ")
	if !strings.Contains(args, "--resume parent-1 --fork-session --resume-session-at anchor-1") {
		t.Fatalf("argv = %s", args)
	}
	if prompt := strings.Join(callFile(t, dir, 1, "prompt"), "\n"); !strings.Contains(prompt, "düz istem") || strings.Contains(prompt, "yeniden kurulmuş") {
		t.Fatalf("stdin = %s", prompt)
	}
	sessions := sessionEvents(events)
	if len(sessions) != 1 || sessions[0].CLISessionID != "fork-1" || sessions[0].ForkMode != router.ForkModeSession {
		t.Fatalf("session events = %+v", sessions)
	}
	if done := lastDone(t, events); done.CLISessionID != "fork-1" || done.ForkAnchor != "fa-1" {
		t.Fatalf("done = %+v", done)
	}
}

// The CLI refused the branch before it started a conversation: the same call
// runs the turn on a new session with the rebuilt context, and the refusal is
// never shown.
func TestRunForkStreamFallsBackWhenTheBranchCannotOpen(t *testing.T) {
	dir := t.TempDir()
	events, result, starts, err := runFork(t, forkScript(t, dir, resumeAtKnown, forkRefused, forkTurn("new-1", "na-1")))
	if err != nil || result.ExitCode != 0 || starts != 1 {
		t.Fatalf("result = %+v, err = %v, starts = %d", result, err, starts)
	}
	if n := callCount(t, dir); n != 2 {
		t.Fatalf("CLI ran %d times, want the branch attempt and the fallback", n)
	}
	if !containsArg(callFile(t, dir, 1, "args"), "--resume-session-at") {
		t.Fatalf("first call was not the branch: %q", callFile(t, dir, 1, "args"))
	}
	second := callFile(t, dir, 2, "args")
	if containsArg(second, "--resume") || containsArg(second, "--fork-session") || containsArg(second, "--resume-session-at") {
		t.Fatalf("fallback argv = %q", second)
	}
	if prompt := strings.Join(callFile(t, dir, 2, "prompt"), "\n"); !strings.Contains(prompt, "yeniden kurulmuş bağlam") {
		t.Fatalf("fallback stdin = %s", prompt)
	}
	for _, e := range events {
		if e.Type == "error" {
			t.Fatalf("the refused branch leaked an error: %+v", events)
		}
	}
	sessions := sessionEvents(events)
	if len(sessions) != 1 || sessions[0].CLISessionID != "new-1" || sessions[0].ForkMode != router.ForkModeRebuilt {
		t.Fatalf("session events = %+v", sessions)
	}
}

// Once the CLI has opened the branch, a failure is the turn's: no second run.
func TestRunForkStreamNeverRunsTwiceAfterTheBranchStarted(t *testing.T) {
	dir := t.TempDir()
	late := `echo '{"type":"system","subtype":"init","session_id":"fork-1"}'
echo '{"type":"result","subtype":"error_during_execution","is_error":true,"num_turns":1,"session_id":"fork-1","result":"API Error"}'
exit 1`
	events, result, _, err := runFork(t, forkScript(t, dir, resumeAtKnown, late, forkTurn("new-1", "na-1")))
	if err != nil || result.ExitCode != 1 {
		t.Fatalf("result = %+v, err = %v", result, err)
	}
	if n := callCount(t, dir); n != 1 {
		t.Fatalf("CLI ran %d times after the branch had started", n)
	}
	if got := strings.Join(eventTypes(events), ","); got != "session,error" {
		t.Fatalf("events = %s", got)
	}
}

// A CLI without --resume-session-at never gets a branch attempt.
func TestRunForkStreamSkipsTheBranchWithoutTheFlag(t *testing.T) {
	dir := t.TempDir()
	unknown := `echo "error: unknown option '--resume-session-at'" >&2; exit 1`
	events, result, starts, err := runFork(t, forkScript(t, dir, unknown, forkTurn("fork-1", "fa-1"), forkTurn("new-1", "na-1")))
	if err != nil || result.ExitCode != 0 || starts != 1 {
		t.Fatalf("result = %+v, err = %v, starts = %d", result, err, starts)
	}
	if n := callCount(t, dir); n != 1 || containsArg(callFile(t, dir, 1, "args"), "--resume") {
		t.Fatalf("calls = %d, argv = %q", n, callFile(t, dir, 1, "args"))
	}
	if sessions := sessionEvents(events); len(sessions) != 1 || sessions[0].ForkMode != router.ForkModeRebuilt {
		t.Fatalf("session events = %+v", sessions)
	}
}

// Only Claude and Codex branch; another brand runs the fallback as it is.
func TestRunForkStreamOtherBrandsRunTheFallback(t *testing.T) {
	dir := t.TempDir()
	script := writeScript(t, fmt.Sprintf(`printf '%%s\n' "$@" > %s/args
echo ok`, shellQuote(dir)))
	var got lockedEvents
	if _, err := New(t.TempDir()).RunForkStream(context.Background(), streamAccount("ollama", script), testFork,
		"yeniden kurulmuş bağlam", nil, "", nil, nil, nil, got.add); err != nil {
		t.Fatal(err)
	}
	args := strings.Join(readLines(t, filepath.Join(dir, "args")), " ")
	if strings.Contains(args, "parent-1") || !strings.Contains(args, "yeniden kurulmuş bağlam") {
		t.Fatalf("ollama argv = %s", args)
	}
}
