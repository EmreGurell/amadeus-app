//go:build !windows

package httpapi

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"amadeus/internal/harness/tools"
)

func mcpToolCall(t *testing.T, id int, name string, args map[string]any) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": "tools/call",
		"params": map[string]any{"name": name, "arguments": args}})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// TestMCPBackgroundJobThroughTheBridge: Claude Code / Codex reach the same
// background jobs through mcp__amadeus__Bash / Monitor / TaskStop. Starting
// a job asks like any Bash call (and the card says it runs in the
// background); Monitor and TaskStop never ask; another bridge session cannot
// see the job.
func TestMCPBackgroundJobThroughTheBridge(t *testing.T) {
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))
	root, err := tools.OpenSpillRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	jobs := tools.NewJobManagerWithLimits(tools.JobLimits{StopGrace: 200 * time.Millisecond})
	t.Cleanup(jobs.Close)
	f.deps.Engine.Spill = root
	f.deps.Engine.Jobs = jobs

	list := f.rpc(t, "kopru-1", f.workDir, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`).Body.String()
	for _, want := range []string{`"name":"Monitor"`, `"name":"TaskStop"`, `run_in_background`} {
		if !strings.Contains(list, want) {
			t.Fatalf("tools/list lacks %s", want)
		}
	}

	done := make(chan []byte)
	go func() {
		done <- f.rpc(t, "kopru-1", f.workDir, mcpToolCall(t, 2, "Bash", map[string]any{
			"command": "echo hazir; exec sleep 600", "run_in_background": true})).Body.Bytes()
	}()
	p := waitForBrokerPending(t, f)
	if p.Tool != tools.ToolBash || p.Summary != "[arka planda] echo hazir; exec sleep 600" {
		t.Fatalf("onay isteği = %+v", p)
	}
	if err := f.broker.Decide(p.ID, "once"); err != nil {
		t.Fatal(err)
	}
	text, isError := rpcText(t, <-done)
	id := regexp.MustCompile(`\bbg-[0-9a-f]{6}\b`).FindString(text)
	if isError || id == "" || !strings.HasPrefix(text, "arka plan işi başladı: "+id) {
		t.Fatalf("Bash = %q", text)
	}

	// Monitor: no approval card (the call would block on the broker), and it
	// waits for the line through the bridge.
	text, isError = rpcText(t, f.rpc(t, "kopru-1", f.workDir,
		mcpToolCall(t, 3, "Monitor", map[string]any{"job_id": id, "wait_ms": 600000, "pattern": "^hazir$"})).Body.Bytes())
	if isError || !strings.HasPrefix(text, id+": çalışıyor") || !strings.HasSuffix(text, "yeni çıktı:\nhazir") {
		t.Fatalf("Monitor = %q", text)
	}

	text, isError = rpcText(t, f.rpc(t, "kopru-2", f.workDir,
		mcpToolCall(t, 4, "TaskStop", map[string]any{"job_id": id})).Body.Bytes())
	if !isError || !strings.HasPrefix(text, tools.ClassNotFound) {
		t.Fatalf("another bridge session's TaskStop = %q", text)
	}

	text, isError = rpcText(t, f.rpc(t, "kopru-1", f.workDir,
		mcpToolCall(t, 5, "TaskStop", map[string]any{"job_id": id})).Body.Bytes())
	if isError || !strings.Contains(text, "durduruldu (TaskStop") {
		t.Fatalf("TaskStop = %q", text)
	}
	if jobs.Running() != 0 {
		t.Fatalf("%d jobs still running", jobs.Running())
	}
}
