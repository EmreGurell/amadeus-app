package cliexec

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/router"
)

const testCallThread = "01a20eca-707b-7600-b884-f8030a609f7f"

// callLog records what a watch was told, as "ended <call>" / "cell <item>" / "unordered".
type callLog struct {
	mu      sync.Mutex
	lines   []string
	waiting bool
}

func (l *callLog) watch() *router.CodexCallWatch {
	add := func(kind string) func(string, string) {
		return func(thread, id string) {
			l.mu.Lock()
			defer l.mu.Unlock()
			if thread != testCallThread {
				kind += "@" + thread
			}
			l.lines = append(l.lines, kind+" "+id)
		}
	}
	return &router.CodexCallWatch{
		Awaiting: func() bool {
			l.mu.Lock()
			defer l.mu.Unlock()
			return l.waiting
		},
		CallEnded: add("ended"), CellEnded: add("cell"),
		Unordered: func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.lines = append(l.lines, "unordered")
		},
	}
}

func (l *callLog) got() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.lines...)
}

func testCallRollout(l *callLog) *codexCallRollout {
	calls := newCodexCallRollout(l.watch())
	calls.reader = &codexRolloutReader{threadID: testCallThread}
	return calls
}

func feedLines(calls *codexCallRollout, lines ...string) {
	for _, line := range lines {
		calls.processLine([]byte(line))
	}
}

func readFixture(t *testing.T, name string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func TestCodexCallRolloutFixtures(t *testing.T) {
	for name, want := range map[string][]string{
		"codex_rollout_timeout.jsonl":   {"ended exec-a150f5b0-7600-41e2-8898-cb75f47de7f4", "cell ctc_hold"},
		"codex_rollout_terminate.jsonl": {"cell ctc_list", "cell ctc_hold"},
		// Same tool, same arguments, finished in the other order: each under its own id.
		"codex_rollout_parallel.jsonl": {"ended exec-fc0e27e1-4d0d-4a6a-8b02-3e4d36ed52bc", "ended exec-b6549280-9b85-40cf-b94b-c7b1c3373474", "cell ctc_both"},
	} {
		t.Run(name, func(t *testing.T) {
			var l callLog
			feedLines(testCallRollout(&l), readFixture(t, name)...)
			if got := l.got(); !reflect.DeepEqual(got, want) {
				t.Fatalf("got %v, want %v", got, want)
			}
		})
	}
}

func rolloutLine(typ string, payload map[string]any) string {
	out, _ := json.Marshal(map[string]any{"timestamp": "2026-11-24T18:21:00.000Z", "type": typ, "payload": payload})
	return string(out)
}

func execLine(item, call string) string {
	return rolloutLine("response_item", map[string]any{"type": "custom_tool_call", "id": item, "call_id": call, "name": "exec", "input": "code"})
}

func execOutLine(call, text string) string {
	return rolloutLine("response_item", map[string]any{"type": "custom_tool_call_output", "call_id": call, "output": text})
}

func waitLine(call, cell string, terminate bool) string {
	return rolloutLine("response_item", map[string]any{"type": "function_call", "call_id": call, "name": "wait",
		"arguments": fmt.Sprintf(`{"cell_id":%q,"terminate":%t}`, cell, terminate)})
}

func waitOutLine(call, text string) string {
	return rolloutLine("response_item", map[string]any{"type": "function_call_output", "call_id": call, "output": text})
}

func mcpDoneLine(thread, id, status string) string {
	return rolloutLine("event_msg", map[string]any{"type": "item_completed", "thread_id": thread,
		"item": map[string]any{"type": "McpToolCall", "id": id, "status": status}})
}

func notifyLine(call, text string) string {
	return rolloutLine("response_item", map[string]any{"type": "custom_tool_call_output", "name": "exec", "call_id": call, "output": text})
}

// failedOutLine is a wait's output for a script that threw (or an unknown cell).
func failedOutLine(call, message string) string {
	return rolloutLine("response_item", map[string]any{"type": "function_call_output", "call_id": call, "output": []map[string]any{
		{"type": "input_text", "text": failedText}, {"type": "input_text", "text": "Script error:\n" + message}}})
}

func runningText(cell string) string {
	return "Script running with cell ID " + cell + "\nWall time 1.0 seconds\nOutput:\n"
}

const (
	terminatedText = "Script terminated\nWall time 0.0 seconds\nOutput:\n"
	completedText  = "Script completed\nWall time 0.0 seconds\nOutput:\n"
	failedText     = "Script failed\nWall time 0.0 seconds\nOutput:\n"
)

// Only a certain end counts: everything here leaves the call waiting.
func TestCodexCallRolloutIgnoresWhatEndsNothing(t *testing.T) {
	yield := []string{execLine("ctc_1", "c1"), execOutLine("c1", runningText("3"))}
	for name, lines := range map[string][]string{
		"yield":                            yield,
		"wait that yields again":           append(yield[:2:2], waitLine("w1", "3", false), waitOutLine("w1", runningText("3"))),
		"terminate asked, not answered":    append(yield[:2:2], waitLine("w1", "3", true)),
		"unknown cell":                     append(yield[:2:2], waitLine("w1", "3", true), failedOutLine("w1", "exec cell 3 not found")),
		"another cell terminated":          append(yield[:2:2], waitLine("w1", "4", true), waitOutLine("w1", terminatedText)),
		"terminated text without asking":   append(yield[:2:2], waitLine("w1", "3", false), waitOutLine("w1", terminatedText)),
		"another tool says terminated":     append(yield[:2:2], waitOutLine("other", terminatedText)),
		"wait of another namespace":        append(yield[:2:2], rolloutLine("response_item", map[string]any{"type": "function_call", "namespace": "agents", "call_id": "w1", "name": "wait", "arguments": `{"cell_id":"3","terminate":true}`}), waitOutLine("w1", terminatedText)),
		"script printed an end":            {execLine("ctc_1", "c1"), execOutLine("c1", runningText("3")+completedText), waitLine("w1", "3", false), waitOutLine("w1", runningText("3")+terminatedText)},
		"notify sent the running text":     {execLine("ctc_1", "c1"), notifyLine("c1", runningText("3")), waitLine("w1", "3", true), waitOutLine("w1", terminatedText)},
		"notify sent an end":               {execLine("ctc_1", "c1"), notifyLine("c1", completedText)},
		"output without its call":          {execOutLine("c1", completedText), waitOutLine("w1", failedText)},
		"changed wording":                  append(yield[:2:2], waitLine("w1", "3", true), waitOutLine("w1", "Cell stopped\n")),
		"other thread's call":              {mcpDoneLine("another-thread", "exec-1", "completed")},
		"call without a thread":            {rolloutLine("event_msg", map[string]any{"type": "item_completed", "item": map[string]any{"type": "McpToolCall", "id": "exec-1", "status": "completed"}})},
		"call still running":               {mcpDoneLine(testCallThread, "exec-1", "inProgress")},
		"unknown status":                   {mcpDoneLine(testCallThread, "exec-1", "paused")},
		"not an id":                        {mcpDoneLine(testCallThread, "../x", "completed"), mcpDoneLine(testCallThread, strings.Repeat("a", maxCodexCallIDLen+1), "completed")},
		"other item":                       {rolloutLine("event_msg", map[string]any{"type": "item_completed", "thread_id": testCallThread, "item": map[string]any{"type": "AgentMessage", "id": "McpToolCall", "status": "completed"}})},
		"broken line":                      {`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"McpToolCall"`, `"McpToolCall"`, `null`},
		"output shapes nobody writes here": append(yield[:2:2], waitLine("w1", "3", true), rolloutLine("response_item", map[string]any{"type": "function_call_output", "call_id": "w1", "output": map[string]any{"text": terminatedText}})),
	} {
		t.Run(name, func(t *testing.T) {
			var l callLog
			feedLines(testCallRollout(&l), lines...)
			if got := l.got(); len(got) != 0 {
				t.Fatalf("ended %v, want nothing", got)
			}
		})
	}
}

func TestCodexCallRolloutTerminatesTheRightCell(t *testing.T) {
	var l callLog
	calls := testCallRollout(&l)
	feedLines(calls,
		execLine("ctc_1", "c1"), execLine("ctc_2", "c2"),
		execOutLine("c2", runningText("5")), execOutLine("c1", runningText("4")),
		waitLine("w0", "4", false), waitOutLine("w0", runningText("4")),
		// A list output and the longer header codex can write.
		waitLine("w1", "5", true),
		rolloutLine("response_item", map[string]any{"type": "function_call_output", "call_id": "w1", "output": []map[string]any{
			{"type": "input_text", "text": "Script terminated\nWall time 0.001 seconds (code-mode 0.000 seconds; overhead 0.001 seconds)\nOutput:\n"},
			{"type": "input_text", "text": "partial"}}}))
	if got := l.got(); !reflect.DeepEqual(got, []string{"cell ctc_2"}) {
		t.Fatalf("got %v", got)
	}
	// A broken line in between changes nothing for the next ones.
	feedLines(calls, `{"type":"response_item","payload":{"type":"function_call"`, waitLine("w2", "4", true), waitOutLine("w2", terminatedText))
	if got := l.got(); !reflect.DeepEqual(got, []string{"cell ctc_2", "cell ctc_1"}) {
		t.Fatalf("got %v", got)
	}
}

// A cell that runs out drops the calls it never awaited, whether exec itself or
// a later wait reports it.
func TestCodexCallRolloutCellsThatRunOut(t *testing.T) {
	yield := []string{execLine("ctc_1", "c1"), execOutLine("c1", runningText("3"))}
	for name, lines := range map[string][]string{
		"exec completed":           {execLine("ctc_1", "c1"), execOutLine("c1", completedText)},
		"exec failed":              {execLine("ctc_1", "c1"), execOutLine("c1", failedText)},
		"script printed a running": {execLine("ctc_1", "c1"), execOutLine("c1", completedText+runningText("3")), waitLine("w1", "3", true), waitOutLine("w1", terminatedText)},
		"wait completed":           append(yield[:2:2], waitLine("w1", "3", false), waitOutLine("w1", completedText)),
		"wait failed":              append(yield[:2:2], waitLine("w1", "3", false), failedOutLine("w1", "boom")),
		"terminate met the end":    append(yield[:2:2], waitLine("w1", "3", true), waitOutLine("w1", completedText)),
		"told once":                append(yield[:2:2], waitLine("w0", "3", false), waitOutLine("w0", completedText), waitLine("w1", "3", true), waitOutLine("w1", terminatedText)),
		"another script's error":   append(yield[:2:2], waitLine("w1", "3", false), failedOutLine("w1", "exec cell 4 not found")),
	} {
		t.Run(name, func(t *testing.T) {
			var l callLog
			feedLines(testCallRollout(&l), lines...)
			if got := l.got(); !reflect.DeepEqual(got, []string{"cell ctc_1"}) {
				t.Fatalf("got %v", got)
			}
		})
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out: %s", what)
}

func appendFile(t *testing.T, path, text string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

func captureLog(t *testing.T) func() string {
	t.Helper()
	var mu sync.Mutex
	var buf bytes.Buffer
	log.SetOutput(writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return buf.Write(p)
	}))
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		return buf.String()
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func startCallWatcher(t *testing.T, home, thread string, l *callLog) *codexRolloutWatcher {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	w := startCodexRolloutWatcher(ctx, home, thread, nil, newCodexCallRollout(l.watch()))
	t.Cleanup(w.Finish)
	return w
}

func TestCodexCallWatcherFollowsTheFile(t *testing.T) {
	home := t.TempDir()
	path := testCodexRolloutPath(t, home, testCallThread)
	// A resumed thread: what is already there belongs to earlier turns.
	appendFile(t, path, mcpDoneLine(testCallThread, "exec-old", "completed")+"\n")
	var l callLog
	w := startCallWatcher(t, home, testCallThread, &l)
	line := mcpDoneLine(testCallThread, "exec-new", "failed") + "\n"
	appendFile(t, path, "not json\n"+line[:40])
	time.Sleep(3 * codexRolloutPollInterval)
	if got := l.got(); len(got) != 0 {
		t.Fatalf("half a line ended %v", got)
	}
	appendFile(t, path, line[40:])
	eventually(t, "the completed line", func() bool { return reflect.DeepEqual(l.got(), []string{"ended exec-new"}) })
	w.Finish()
	appendFile(t, path, mcpDoneLine(testCallThread, "exec-late", "completed")+"\n")
	time.Sleep(2 * codexRolloutPollInterval)
	if got := l.got(); len(got) != 1 {
		t.Fatalf("watcher still reads after the turn: %v", got)
	}
	select {
	case <-w.done:
	default:
		t.Fatal("watcher goroutine still running after Finish")
	}
	w.MCPCallCompleted() // returns on a finished watcher
}

func TestCodexCallWatcherStopsWithTheTurnContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	w := startCodexRolloutWatcher(ctx, t.TempDir(), "", nil, newCodexCallRollout((&callLog{}).watch()))
	cancel()
	select {
	case <-w.done:
	case <-time.After(time.Second):
		t.Fatal("watcher did not stop")
	}
	w.MCPCallCompleted()
	w.Finish()
}

// A turn watches one file for both: the images keep their events.
func TestCodexRolloutWatcherServesImagesAndCalls(t *testing.T) {
	home := t.TempDir()
	path := testCodexRolloutPath(t, home, testCallThread)
	appendFile(t, path, "")
	var l callLog
	images := make(chan codexImageGenerationEvent, 4)
	image := newCodexImageGenRollout(home, testCallThread, time.Now(), func(e codexImageGenerationEvent) { images <- e })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := startCodexRolloutWatcher(ctx, home, testCallThread, image, newCodexCallRollout(l.watch()))
	appendFile(t, path, testImageGenStartOne+"\n"+mcpDoneLine(testCallThread, "exec-1", "completed")+"\n")
	select {
	case e := <-images:
		if e.status != "in_progress" || e.callID != "call-one" {
			t.Fatalf("image event = %+v", e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no image event")
	}
	eventually(t, "the call", func() bool { return reflect.DeepEqual(l.got(), []string{"ended exec-1"}) })
	cancel()
	<-w.done
}

// Through the executor: the call's end is heard before its tool_result event.
// Without a watch on the context the rollout is not followed at all.
func TestRunStreamHearsCodexCallEndBeforeItsResult(t *testing.T) {
	for _, watched := range []bool{true, false} {
		t.Run(fmt.Sprintf("watched=%t", watched), func(t *testing.T) {
			home := t.TempDir()
			script := filepath.Join(t.TempDir(), "codex")
			body := fmt.Sprintf(`#!/bin/sh
d="$CODEX_HOME/sessions/2026/11/24"; mkdir -p "$d"; f="$d/rollout-x-%[1]s.jsonl"; : > "$f"
echo '{"type":"thread.started","thread_id":"%[1]s"}'
echo '{"type":"item.started","item":{"id":"item_0","type":"mcp_tool_call","server":"amadeus","tool":"Write","arguments":{}}}'
(sleep 0.05; printf '%%s\n' '%[2]s' >> "$f") &
echo '{"type":"item.completed","item":{"id":"item_0","type":"mcp_tool_call","server":"amadeus","tool":"Write","error":{"message":"timed out"}}}'
wait
echo '{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}'
`, testCallThread, mcpDoneLine(testCallThread, "exec-1", "failed"))
			if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
				t.Fatal(err)
			}
			l := callLog{waiting: true}
			ctx := context.Background()
			if watched {
				ctx = router.WithCodexCallWatch(ctx, l.watch())
			}
			var atResult []string
			account := accounts.Account{ID: "codex-1", Brand: "codex", Command: script, ConfigEnv: "CODEX_HOME", ConfigPath: home, Active: true}
			_, err := New(t.TempDir()).RunStream(ctx, account, "x", nil, t.TempDir(), "", nil, func(e router.StreamEvent) {
				if e.Type == "tool_result" {
					atResult = l.got()
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			var want []string
			if watched {
				want = []string{"ended exec-1"}
			}
			if !reflect.DeepEqual(atResult, want) || !reflect.DeepEqual(l.got(), want) {
				t.Fatalf("at tool_result %v, in the end %v, want %v", atResult, l.got(), want)
			}
		})
	}
}
