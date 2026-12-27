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

// The post-compaction token_count codex 0.160 writes (live 2026-11-09): the
// record carries only the new total.
func codexCompactedTokenCount(at time.Time, total, window int) string {
	return fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":0,"cached_input_tokens":0,"output_tokens":0,"reasoning_output_tokens":0,"total_tokens":%d},"model_context_window":%d}}}`,
		at.UTC().Format(time.RFC3339Nano), total, window)
}

// fakeCodexAppServer answers the handshake like codex app-server (stdio
// JSON-RPC, one message per line) and plays onCompact after
// thread/compact/start. It records argv, CODEX_HOME and every line it read.
func fakeCodexAppServer(t *testing.T, dir, onResume, onCompact string) string {
	t.Helper()
	return writeScript(t, fmt.Sprintf(`printf '%%s\n' "$@" > %[1]s/args
printf '%%s\n' "$CODEX_HOME" > %[1]s/home
while IFS= read -r line; do
  printf '%%s\n' "$line" >> %[1]s/in
  case "$line" in
    *'"method":"initialize"'*) echo '{"id":1,"result":{"userAgent":"codex/0.160"}}' ;;
    *'"method":"thread/resume"'*) %[2]s ;;
    *'"method":"thread/compact/start"'*) %[3]s ;;
  esac
done
printf closed > %[1]s/closed
`, shellQuote(dir), onResume, onCompact))
}

const (
	codexResumeOK      = `echo '{"method":"mcpServer/startupStatus/updated","params":{"name":"x"}}'; echo '{"id":2,"result":{"thread":{"id":"t"}}}'`
	codexCompactPrefix = `echo '{"id":3,"result":{}}'; echo '{"method":"turn/started","params":{"threadId":"` + codexContextThread + `","turn":{"id":"u1","status":"inProgress"}}}'; ` +
		`echo '{"method":"item/started","params":{"threadId":"` + codexContextThread + `","turnId":"u1","item":{"type":"contextCompaction","id":"i1"}}}'; ` +
		`echo '{"method":"item/completed","params":{"threadId":"` + codexContextThread + `","turnId":"u1","item":{"type":"contextCompaction","id":"i1"}}}'`
	codexTurnCompleted = `echo '{"method":"turn/completed","params":{"threadId":"` + codexContextThread + `","turn":{"id":"u1","status":"completed","items":[]}}}'`
)

func codexCompactAccount(command, home string) accounts.Account {
	return accounts.Account{ID: "codex-test", Brand: "codex", Command: command, Active: true, ConfigEnv: "CODEX_HOME", ConfigPath: home}
}

func TestRunCompactStream_CodexAppServerFlow(t *testing.T) {
	dir := t.TempDir()
	past := time.Now().Add(-time.Hour)
	home := writeCodexRollout(t, codexTokenCount(past, 15301, 258400), codexTaskComplete(past))
	rollout, _ := findCodexRollout(home, codexContextThread)
	// The server writes the post-compaction record to the rollout, as codex does.
	post := codexCompactedTokenCount(time.Now().Add(time.Hour), 4621, 258400)
	onCompact := codexCompactPrefix + "; printf '%s\\n' " + shellQuote(post) + " >> " + shellQuote(rollout) + "; " + codexTurnCompleted
	script := fakeCodexAppServer(t, dir, codexResumeOK, onCompact)
	onEvent, got := collectStreamEvents()
	result, err := New(t.TempDir()).RunCompactStream(context.Background(), codexCompactAccount(script, home),
		[]string{"--sandbox", "read-only", "-m", "gpt-5.5-codex", "-c", "model_reasoning_effort=high", "-c", "service_tier=priority"}, "", codexContextThread, nil, onEvent)
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("RunCompactStream = %+v, %v", result, err)
	}
	if types := strings.Join(eventTypes(*got), ","); types != "compacting,compact,done" {
		t.Fatalf("events = %s", types)
	}
	if c := (*got)[1]; c.CompactTrigger != "manual" || c.PreTokens != 15301 || c.PostTokens != 4621 {
		t.Fatalf("compact = %+v", c)
	}
	done := (*got)[2]
	if done.CLISessionID != codexContextThread || done.ContextTokens != 4621 || done.ContextWindow != 258400 {
		t.Fatalf("done = %+v", done)
	}
	// After compaction codex reports only the total: the used split is left out.
	if b := done.ContextBreakdown; b == nil || b.Source != "codex" || len(b.Categories) != 1 ||
		b.Categories[0] != (router.ContextCategory{ID: "free_space", Kind: "free", Tokens: 258400 - 4621}) {
		t.Fatalf("breakdown = %+v", done.ContextBreakdown)
	}
	if args := readLines(t, filepath.Join(dir, "args")); !equalSlices(args, []string{"app-server"}) {
		t.Fatalf("argv = %q: exec flags must not reach app-server", args)
	}
	if got := readLines(t, filepath.Join(dir, "home"))[0]; got != home {
		t.Fatalf("CODEX_HOME = %q, want the account's", got)
	}
	in := readLines(t, filepath.Join(dir, "in"))
	want := []string{
		`{"id":1,"method":"initialize","params":{"clientInfo":{"name":"amadeus","title":"Amadeus","version":"1.0.0"}}}`,
		`{"method":"initialized"}`,
		`{"id":2,"method":"thread/resume","params":{"config":{"model_reasoning_effort":"high"},"excludeTurns":true,"model":"gpt-5.5-codex","serviceTier":"priority","threadId":"` + codexContextThread + `"}}`,
		`{"id":3,"method":"thread/compact/start","params":{"threadId":"` + codexContextThread + `"}}`,
	}
	if !equalSlices(in, want) {
		t.Fatalf("protocol =\n%s\nwant\n%s", strings.Join(in, "\n"), strings.Join(want, "\n"))
	}
	if _, err := os.Stat(filepath.Join(dir, "closed")); err != nil {
		t.Fatal("stdin must be closed so the server exits")
	}
}

// Without a fresh rollout record the server's own usage notification gives
// the post size.
func TestRunCompactStream_CodexFallsBackToTheUsageNotification(t *testing.T) {
	codexContextHoldForTest(t, 200*time.Millisecond)
	dir := t.TempDir()
	home := writeCodexRollout(t, codexTokenCount(time.Now().Add(-time.Hour), 15301, 258400))
	usage := `echo '{"method":"thread/tokenUsage/updated","params":{"threadId":"` + codexContextThread + `","turnId":"u1","tokenUsage":{"last":{"inputTokens":4000,"cachedInputTokens":1000,"outputTokens":600,"reasoningOutputTokens":0,"totalTokens":4600},"total":{"inputTokens":1,"cachedInputTokens":0,"outputTokens":1,"reasoningOutputTokens":0,"totalTokens":2},"modelContextWindow":258400}}}'`
	script := fakeCodexAppServer(t, dir, codexResumeOK, codexCompactPrefix+"; "+usage+"; "+codexTurnCompleted)
	onEvent, got := collectStreamEvents()
	if _, err := New(t.TempDir()).RunCompactStream(context.Background(), codexCompactAccount(script, home), nil, "", codexContextThread, nil, onEvent); err != nil {
		t.Fatal(err)
	}
	done := lastDone(t, *got)
	if done.ContextTokens != 4600 || (*got)[1].PostTokens != 4600 || (*got)[1].PreTokens != 15301 {
		t.Fatalf("events = %+v", *got)
	}
	cats, _ := json.Marshal(done.ContextBreakdown.Categories)
	if string(cats) != `[{"id":"cached_input","kind":"used","tokens":1000},{"id":"new_input","kind":"used","tokens":3000},{"id":"output","kind":"used","tokens":600},{"id":"free_space","kind":"free","tokens":253800}]` {
		t.Fatalf("categories = %s", cats)
	}
}

func codexContextHoldForTest(t *testing.T, d time.Duration) {
	t.Helper()
	old := codexPostCompactWait
	codexPostCompactWait = d
	t.Cleanup(func() { codexPostCompactWait = old })
}

func TestRunCompactStream_CodexFailures(t *testing.T) {
	codexContextHoldForTest(t, 100*time.Millisecond)
	for name, tc := range map[string]struct {
		onResume, onCompact, want string
	}{
		"resume error": {
			onResume: `echo '{"id":2,"error":{"code":-32600,"message":"no rollout found for thread id"}}'`,
			want:     "Codex sıkıştırması oturumu açamadı: no rollout found for thread id",
		},
		"compact error": {
			onResume:  codexResumeOK,
			onCompact: `echo '{"id":3,"error":{"code":-32600,"message":"thread busy"}}'`,
			want:      "Codex sıkıştırması başlatılamadı: thread busy",
		},
		"turn failed": {
			onResume: codexResumeOK,
			onCompact: codexCompactPrefix + `; echo '{"method":"error","params":{"threadId":"` + codexContextThread + `","turnId":"u1","willRetry":true,"error":{"message":"retrying"}}}'` +
				`; echo '{"method":"turn/completed","params":{"threadId":"` + codexContextThread + `","turn":{"id":"u1","status":"failed","error":{"message":"usage limit reached"}}}}'`,
			want: "Codex sıkıştırması tamamlanamadı: usage limit reached",
		},
		"server exits early": {
			onResume:  codexResumeOK,
			onCompact: `echo '{"id":3,"result":{}}'; echo '{"method":"error","params":{"threadId":"` + codexContextThread + `","turnId":"u1","willRetry":false,"error":{"message":"stream disconnected"}}}'; exit 0`,
			want:      "Codex sıkıştırmayı bitirmeden kapandı: stream disconnected",
		},
		"completed without compacting": {
			onResume:  codexResumeOK,
			onCompact: `echo '{"id":3,"result":{}}'; ` + codexTurnCompleted,
			want:      "Codex sıkıştırması gerçekleşmedi: tur sıkıştırma yapmadan bitti",
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			script := fakeCodexAppServer(t, dir, tc.onResume, tc.onCompact)
			onEvent, got := collectStreamEvents()
			result, err := New(t.TempDir()).RunCompactStream(context.Background(), codexCompactAccount(script, t.TempDir()), nil, "", codexContextThread, nil, onEvent)
			if err != nil {
				t.Fatal(err)
			}
			// Exit code 0: the terminal error event is the only report, so
			// the router does not add a second, generic one.
			if result.ExitCode != 0 || result.Stdout != tc.want {
				t.Fatalf("result = %+v", result)
			}
			errorCount := 0
			for _, e := range *got {
				if e.Type == "error" {
					errorCount++
				}
			}
			last := (*got)[len(*got)-1]
			if errorCount != 1 || last.Type != "error" || !last.Terminal || last.Message != tc.want {
				t.Fatalf("events = %+v", *got)
			}
			for _, e := range *got {
				if e.Type == "done" || e.Type == "compact" {
					t.Fatalf("a failed compaction must not report %s", e.Type)
				}
			}
		})
	}
}

func TestCodexCompactResumeParams(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, `{"excludeTurns":true,"threadId":"t"}`},
		{[]string{"--model=gpt-5.5", "-c=model_reasoning_effort=low"}, `{"config":{"model_reasoning_effort":"low"},"excludeTurns":true,"model":"gpt-5.5","threadId":"t"}`},
		{[]string{"-c", `model="o9"`, "-c", "mcp_servers.x.command=y", "-c"}, `{"excludeTurns":true,"model":"o9","threadId":"t"}`},
		{[]string{"--sandbox", "read-only", "-m"}, `{"excludeTurns":true,"threadId":"t"}`},
	} {
		got, _ := json.Marshal(codexCompactResumeParams("t", tc.args))
		if string(got) != tc.want {
			t.Errorf("codexCompactResumeParams(%q) = %s, want %s", tc.args, got, tc.want)
		}
	}
}

// A server-to-client request is refused instead of left waiting.
func TestRunCompactStream_CodexRefusesServerRequests(t *testing.T) {
	codexContextHoldForTest(t, 50*time.Millisecond)
	dir := t.TempDir()
	request := `echo '{"id":"srv-1","method":"item/commandExecution/requestApproval","params":{"threadId":"` + codexContextThread + `"}}'`
	script := fakeCodexAppServer(t, dir, codexResumeOK, request+"; "+codexCompactPrefix+"; "+codexTurnCompleted)
	onEvent, got := collectStreamEvents()
	if _, err := New(t.TempDir()).RunCompactStream(context.Background(), codexCompactAccount(script, t.TempDir()), nil, "", codexContextThread, nil, onEvent); err != nil {
		t.Fatal(err)
	}
	if lastDone(t, *got).CLISessionID != codexContextThread {
		t.Fatalf("events = %+v", *got)
	}
	in := strings.Join(readLines(t, filepath.Join(dir, "in")), "\n")
	if !strings.Contains(in, `{"id":"srv-1","error":{"code":-32601,"message":"not supported by this client"}}`) {
		t.Fatalf("server request was not refused:\n%s", in)
	}
}

func TestRunCompactStream_CodexCancelStopsTheServer(t *testing.T) {
	dir := t.TempDir()
	script := fakeCodexAppServer(t, dir, codexResumeOK, `echo '{"id":3,"result":{}}'; sleep 30`)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	onEvent, got := collectStreamEvents()
	started := time.Now()
	_, err := New(t.TempDir()).RunCompactStream(ctx, codexCompactAccount(script, t.TempDir()), nil, "", codexContextThread, nil, onEvent)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want cancellation", err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("cancel took %v", elapsed)
	}
	for _, e := range *got {
		if e.Type == "done" || e.Type == "compact" {
			t.Fatalf("a cancelled compaction must not report %s", e.Type)
		}
	}
}

// A server that does not exit after stdin closes is killed after the grace.
func TestRunCompactStream_CodexLingeringServerIsKilled(t *testing.T) {
	codexContextHoldForTest(t, 50*time.Millisecond)
	script := writeScript(t, `while IFS= read -r line; do
  case "$line" in
    *'"method":"initialize"'*) echo '{"id":1,"result":{}}' ;;
    *'"method":"thread/resume"'*) echo '{"id":2,"result":{}}' ;;
    *'"method":"thread/compact/start"'*) `+codexCompactPrefix+`; `+codexTurnCompleted+`; exec sleep 30 ;;
  esac
done`)
	onEvent, got := collectStreamEvents()
	started := time.Now()
	result, err := New(t.TempDir()).RunCompactStream(context.Background(), codexCompactAccount(script, t.TempDir()), nil, "", codexContextThread, nil, onEvent)
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("RunCompactStream = %+v, %v", result, err)
	}
	if elapsed := time.Since(started); elapsed > codexAppServerExitGrace+5*time.Second {
		t.Fatalf("took %v", elapsed)
	}
	if lastDone(t, *got).CLISessionID != codexContextThread {
		t.Fatalf("events = %+v", *got)
	}
}

func TestCodexContextBreakdown(t *testing.T) {
	cases := []struct {
		usage codexContextUsage
		want  string
	}{
		{codexContextUsage{Tokens: 15301, Window: 258400, Input: 15296, Cached: 0, Output: 5},
			`[{"id":"cached_input","kind":"used","tokens":0},{"id":"new_input","kind":"used","tokens":15296},{"id":"output","kind":"used","tokens":5},{"id":"free_space","kind":"free","tokens":243099}]`},
		{codexContextUsage{Tokens: 100, Window: 1000, Input: 90, Cached: 95, Output: 10}, `[{"id":"free_space","kind":"free","tokens":900}]`},
		{codexContextUsage{Tokens: 100, Window: 1000, Input: 80, Cached: 10, Output: 10}, `[{"id":"free_space","kind":"free","tokens":900}]`},
	}
	for _, tc := range cases {
		b := codexContextBreakdown(tc.usage)
		got, _ := json.Marshal(b.Categories)
		if string(got) != tc.want || b.Source != "codex" || b.Messages != nil || b.MCPServers != nil {
			t.Errorf("codexContextBreakdown(%+v) = %s, want %s", tc.usage, got, tc.want)
		}
	}
	for _, bad := range []codexContextUsage{{}, {Tokens: 10, Window: 5}, {Tokens: 10}} {
		if b := codexContextBreakdown(bad); b != nil {
			t.Errorf("codexContextBreakdown(%+v) = %+v, want nil", bad, b)
		}
	}
}

// Ordinary Codex turns get the breakdown with their context numbers.
func TestCodexContextFillerAddsTheBreakdown(t *testing.T) {
	since := time.Now().Add(-time.Minute)
	home := writeCodexRollout(t, codexTokenCount(since.Add(time.Second), 32302, 258400), codexTaskComplete(since.Add(2*time.Second)))
	var got codexEvents
	filler := newCodexContextFiller(home, since, got.add)
	filler.Emit(router.StreamEvent{Type: "done", CLISessionID: codexContextThread})
	filler.Flush()
	events := got.list()
	if len(events) != 1 || events[0].ContextTokens != 32302 || events[0].ContextBreakdown == nil {
		t.Fatalf("events = %+v", events)
	}
	cats, _ := json.Marshal(events[0].ContextBreakdown.Categories)
	if string(cats) != `[{"id":"cached_input","kind":"used","tokens":28544},{"id":"new_input","kind":"used","tokens":3680},{"id":"output","kind":"used","tokens":78},{"id":"free_space","kind":"free","tokens":226098}]` {
		t.Fatalf("categories = %s", cats)
	}
}
