package cliexec

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/router"
)

// Live result lines of one Claude session (claude 2.1.317, haiku, 2026-11-10),
// trimmed to the fields the gateway reads: a new session and two --resume
// turns. total_cost_usd and modelUsage grow across processes; usage and
// model_usage_since_last_result are the turn's own.
var liveClaudeSessionResults = []string{
	`{"type":"result","subtype":"success","is_error":false,"num_turns":1,"result":"ok","session_id":"e58a","total_cost_usd":0.00150856,"usage":{"input_tokens":2,"cache_creation_input_tokens":7078,"cache_read_input_tokens":9076,"output_tokens":4},"modelUsage":{"claude-haiku-5-5":{"inputTokens":2,"outputTokens":4,"cacheReadInputTokens":9076,"cacheCreationInputTokens":7078,"costUSD":0.00150856,"contextWindow":1000000}},"model_usage_since_last_result":{"claude-haiku-5-5":{"inputTokens":2,"outputTokens":4,"cacheReadInputTokens":9076,"cacheCreationInputTokens":7078,"costUSD":0.00150856,"contextWindow":1000000}}}`,
	`{"type":"result","subtype":"success","is_error":false,"num_turns":1,"result":"two","session_id":"e58a","total_cost_usd":0.00244395,"usage":{"input_tokens":2,"cache_creation_input_tokens":4062,"cache_read_input_tokens":12129,"output_tokens":3},"modelUsage":{"claude-haiku-5-5":{"inputTokens":4,"outputTokens":7,"cacheReadInputTokens":21205,"cacheCreationInputTokens":11140,"costUSD":0.00244395,"contextWindow":1000000}},"model_usage_since_last_result":{"claude-haiku-5-5":{"inputTokens":2,"outputTokens":3,"cacheReadInputTokens":12129,"cacheCreationInputTokens":4062,"costUSD":0.00093539,"contextWindow":1000000}}}`,
	`{"type":"result","subtype":"success","is_error":false,"num_turns":1,"result":"three","session_id":"e58a","total_cost_usd":0.00261951,"usage":{"input_tokens":2,"cache_creation_input_tokens":61,"cache_read_input_tokens":16166,"output_tokens":3},"modelUsage":{"claude-haiku-5-5":{"inputTokens":6,"outputTokens":10,"cacheReadInputTokens":37371,"cacheCreationInputTokens":11201,"costUSD":0.00261951,"contextWindow":1000000}},"model_usage_since_last_result":{"claude-haiku-5-5":{"inputTokens":2,"outputTokens":3,"cacheReadInputTokens":16166,"cacheCreationInputTokens":61,"costUSD":0.00017556,"contextWindow":1000000}}}`,
}

func nearly(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func claudeTurnDone(t *testing.T, line string, resumed bool) router.StreamEvent {
	t.Helper()
	p := NewClaudeStreamParser()
	p.resumed = resumed
	events := p.Parse(line)
	if len(events) != 1 || events[0].Type != "done" {
		t.Fatalf("events = %+v, want one done", events)
	}
	return events[0]
}

func TestClaudeDoneCostIsTheTurnsOwnShare(t *testing.T) {
	want := []float64{0.00150856, 0.00093539, 0.00017556}
	wantTokens := [][2]int{{2, 4}, {2, 3}, {2, 3}}
	for i, line := range liveClaudeSessionResults {
		done := claudeTurnDone(t, line, i > 0)
		if done.CostUSD == nil || !nearly(*done.CostUSD, want[i]) {
			t.Fatalf("turn %d cost = %v, want %v", i+1, done.CostUSD, want[i])
		}
		if done.InputTokens != wantTokens[i][0] || done.OutputTokens != wantTokens[i][1] {
			t.Fatalf("turn %d tokens = %d/%d, want %v (result.usage is per turn)", i+1, done.InputTokens, done.OutputTokens, wantTokens[i])
		}
	}
}

func TestClaudeTurnCostSumsEveryModelOfTheTurn(t *testing.T) {
	line := `{"type":"result","subtype":"success","session_id":"s","total_cost_usd":9,"model_usage_since_last_result":{"claude-sonnet-5":{"costUSD":0.25},"claude-haiku-5-5":{"costUSD":0.0125}}}`
	if done := claudeTurnDone(t, line, true); done.CostUSD == nil || !nearly(*done.CostUSD, 0.2625) {
		t.Fatalf("cost = %v, want 0.2625 (main model plus the CLI's side model)", done.CostUSD)
	}
	// A turn without a model call (an empty result) costs nothing, whatever the session total.
	empty := `{"type":"result","subtype":"success","session_id":"s","num_turns":0,"total_cost_usd":0.0011,"model_usage_since_last_result":{}}`
	if done := claudeTurnDone(t, empty, true); done.CostUSD == nil || *done.CostUSD != 0 {
		t.Fatalf("cost = %v, want 0", done.CostUSD)
	}
}

// A CLI without model_usage_since_last_result: a new session's total is its
// own; a resumed one's total includes turns already reported, so it is unknown.
func TestClaudeTurnCostWithoutTheTurnShare(t *testing.T) {
	line := `{"type":"result","subtype":"success","session_id":"s","total_cost_usd":0.0026,"usage":{"input_tokens":2,"output_tokens":3}}`
	if done := claudeTurnDone(t, line, false); done.CostUSD == nil || *done.CostUSD != 0.0026 {
		t.Fatalf("new session cost = %v, want the total", done.CostUSD)
	}
	if done := claudeTurnDone(t, line, true); done.CostUSD != nil {
		t.Fatalf("resumed cost = %v, want unknown (nil), never the session total", *done.CostUSD)
	}
}

func TestParseClaudeJSONPrefersTheTurnShare(t *testing.T) {
	out := parseClaudeJSON(liveClaudeSessionResults[1])
	if out.costUSD == nil || !nearly(*out.costUSD, 0.00093539) {
		t.Fatalf("blocking cost = %v, want the turn's share", out.costUSD)
	}
}

func claudeResultScript(t *testing.T, result string) string {
	t.Helper()
	return writeScript(t, "IFS= read -r input\ncat <<'EOF'\n"+
		`{"type":"system","subtype":"init","session_id":"e58a"}`+"\n"+result+"\nEOF\n")
}

// What receipts and room budgets add up: every turn's done.cost_usd. Over a
// resumed session it must equal the CLI's final session total, not the sum of
// running totals (0.00150856 + 0.00244395 + 0.00261951). Each turn runs on its
// own Executor, as after a gateway restart: nothing is remembered between
// turns.
func TestRunStream_ClaudeResumedTurnsSumToTheSessionTotal(t *testing.T) {
	shortenContextUsageWait(t, 10e6)
	var sum float64
	for i, line := range liveClaudeSessionResults {
		session := ""
		if i > 0 {
			session = "e58a"
		}
		onEvent, got := collectStreamEvents()
		result, err := New(t.TempDir()).RunStream(context.Background(), streamAccount("claude", claudeResultScript(t, line)), "hi", nil, "", session, nil, onEvent)
		if err != nil || result.CostUSD == nil {
			t.Fatalf("turn %d: result = %+v, %v", i+1, result, err)
		}
		done := lastDone(t, *got)
		if done.CostUSD == nil || *done.CostUSD != *result.CostUSD {
			t.Fatalf("turn %d: done cost %v != result cost %v", i+1, done.CostUSD, *result.CostUSD)
		}
		sum += *result.CostUSD
	}
	if !nearly(sum, 0.00261951) {
		t.Fatalf("sum of turn costs = %v, want the session total 0.00261951", sum)
	}
}

// Attachment turns resume through their own command builder.
func TestRunStreamWithAttachments_ClaudeResumedCostIsUnknownWithoutTheTurnShare(t *testing.T) {
	shortenContextUsageWait(t, 10e6)
	dir := t.TempDir()
	image := filepath.Join(dir, "a.png")
	writeCodexTestPNG(t, image)
	old := `{"type":"result","subtype":"success","is_error":false,"session_id":"e58a","result":"ok","total_cost_usd":0.0026,"usage":{"input_tokens":2,"output_tokens":3}}`
	onEvent, got := collectStreamEvents()
	_, err := New(t.TempDir()).RunStreamWithAttachments(context.Background(), streamAccount("claude", claudeResultScript(t, old)), "look", nil, "", "e58a", nil,
		[]router.StreamAttachment{{Name: "a.png", Kind: "image", MIME: "image/png", Path: image}}, nil, onEvent)
	if err != nil {
		t.Fatal(err)
	}
	if done := lastDone(t, *got); done.CostUSD != nil {
		t.Fatalf("cost = %v, want unknown on a resumed attachment turn", *done.CostUSD)
	}
}

// The compaction turn always resumes: its cost is the summary call's share,
// or unknown when the CLI does not report one.
func TestRunCompactStream_ClaudeCostIsTheCompactionsShare(t *testing.T) {
	shortenContextUsageWait(t, 10e6)
	withShare := strings.Replace(fixtureClaudeCompactTurn, `"total_cost_usd":0.0011,`,
		`"total_cost_usd":0.0011,"model_usage_since_last_result":{"claude-haiku-5-5":{"costUSD":0.0004}},`, 1)
	for _, tc := range []struct {
		turn string
		want *float64
	}{{fixtureClaudeCompactTurn, nil}, {withShare, ptrFloat(0.0004)}} {
		script := claudeStdinScript(t, t.TempDir(), tc.turn, "")
		onEvent, got := collectStreamEvents()
		if _, err := New(t.TempDir()).RunCompactStream(context.Background(), streamAccount("claude", script), nil, "", "s1", nil, onEvent); err != nil {
			t.Fatal(err)
		}
		done := lastDone(t, *got)
		if (done.CostUSD == nil) != (tc.want == nil) || (tc.want != nil && !nearly(*done.CostUSD, *tc.want)) {
			t.Fatalf("compaction cost = %v, want %v", done.CostUSD, tc.want)
		}
	}
}

func ptrFloat(v float64) *float64 { return &v }

// --- Codex ---

// Live numbers (codex-cli 0.160.1, 2026-11-10): a thread's first turn, a
// compaction (total unchanged, last zero) and one resumed turn.
func codexTotalTokenCount(totalIn, totalOut, lastIn, lastOut int) string {
	return fmt.Sprintf(`{"timestamp":"2026-11-10T00:00:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":%d,"cached_input_tokens":0,"output_tokens":%d},"last_token_usage":{"input_tokens":%d,"cached_input_tokens":0,"output_tokens":%d},"model_context_window":258400}}}`,
		totalIn, totalOut, lastIn, lastOut)
}

func TestCodexUsageBaseTurnTokens(t *testing.T) {
	cases := []struct {
		name          string
		base          codexUsageBase
		in, out       int
		wantIn, wantO int
	}{
		{"new thread", codexUsageBase{}, 15294, 7, 15294, 7},
		{"resumed", codexUsageBase{Resumed: true, Known: true, Totals: codexTokenTotals{15294, 7}}, 30153, 12, 14859, 5},
		{"resumed, base unknown", codexUsageBase{Resumed: true}, 30153, 12, 0, 0},
		{"resumed, empty rollout", codexUsageBase{Resumed: true, Known: true}, 30153, 12, 30153, 12},
		{"total below base", codexUsageBase{Resumed: true, Known: true, Totals: codexTokenTotals{15294, 7}}, 14859, 5, 14859, 5},
	}
	for _, tc := range cases {
		in, out := tc.base.turnTokens(tc.in, tc.out)
		if in != tc.wantIn || out != tc.wantO {
			t.Errorf("%s: %d/%d, want %d/%d", tc.name, in, out, tc.wantIn, tc.wantO)
		}
	}
}

func TestCodexThreadTotalsReadsTheNewestTotal(t *testing.T) {
	home := writeCodexRollout(t,
		codexTotalTokenCount(15294, 7, 15294, 7),
		`{"timestamp":"2026-11-10T00:00:01Z","type":"compacted","payload":{"message":""}}`,
		codexTotalTokenCount(15294, 7, 0, 0),
		`{"timestamp":"2026-11-10T00:00:02Z","type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":{}}}`,
		`{"timestamp":"2026-11-10T00:00:03Z","type":"event_msg","payload":{"type":"task_complete"}}`)
	got, ok := codexThreadTotals(home, codexContextThread)
	if !ok || got != (codexTokenTotals{15294, 7}) {
		t.Fatalf("totals = %+v, %v", got, ok)
	}
	if _, ok := codexThreadTotals(t.TempDir(), codexContextThread); ok {
		t.Fatal("a missing rollout must read as unknown")
	}
	empty := writeCodexRollout(t, `{"timestamp":"2026-11-10T00:00:00Z","type":"session_meta","payload":{}}`)
	if got, ok := codexThreadTotals(empty, codexContextThread); !ok || got != (codexTokenTotals{}) {
		t.Fatalf("rollout without usage = %+v, %v, want a known zero", got, ok)
	}
}

// A tail without any token_count (one huge later line) falls back to the whole file.
func TestCodexThreadTotalsFallsBackToTheWholeFile(t *testing.T) {
	huge := `{"type":"response_item","payload":{"output":"` + strings.Repeat("x", codexContextTailBytes+1024) + `"}}`
	home := writeCodexRollout(t, codexTotalTokenCount(100, 1, 100, 1), codexTotalTokenCount(250, 3, 150, 2), huge)
	if got, ok := codexThreadTotals(home, codexContextThread); !ok || got != (codexTokenTotals{250, 3}) {
		t.Fatalf("totals = %+v, %v", got, ok)
	}
}

func codexResumeTurn(t *testing.T, base, threadID string, totalIn, totalOut int) router.StreamEvent {
	t.Helper()
	account := accounts.Account{ID: "codex-usage", Brand: "codex", ConfigEnv: "CODEX_HOME", Active: true}
	account.Command = writeScript(t, fmt.Sprintf(`cat <<'EOF'
{"type":"thread.started","thread_id":"%s"}
{"type":"turn.completed","usage":{"input_tokens":%d,"cached_input_tokens":0,"output_tokens":%d}}
EOF`, threadID, totalIn, totalOut))
	onEvent, got := collectStreamEvents()
	result, err := New(base).RunStream(context.Background(), account, "hi", nil, "", threadID, nil, onEvent)
	if err != nil {
		t.Fatal(err)
	}
	done := lastDone(t, *got)
	if result.InputTokens != done.InputTokens || result.OutputTokens != done.OutputTokens {
		t.Fatalf("result %d/%d != done %d/%d", result.InputTokens, result.OutputTokens, done.InputTokens, done.OutputTokens)
	}
	return done
}

// The base is read from the rollout before codex starts, so a fresh Executor
// (gateway restart) gets it right, and two chats resuming the same thread one
// after the other (a forked conversation) each get their own share.
func TestRunStream_CodexResumedTurnReportsItsOwnTokens(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "codex-usage")
	dir := filepath.Join(home, "sessions", "2026", "11", "09")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	rollout := filepath.Join(dir, "rollout-2026-11-09T13-13-20-"+codexContextThread+".jsonl")
	if err := os.WriteFile(rollout, []byte(codexTotalTokenCount(15294, 7, 15294, 7)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if done := codexResumeTurn(t, base, codexContextThread, 30153, 12); done.InputTokens != 14859 || done.OutputTokens != 5 {
		t.Fatalf("resumed turn = %d/%d, want 14859/5", done.InputTokens, done.OutputTokens)
	}
	// The other branch's turn landed in the rollout; this branch resumes on top of it.
	appendRollout(t, home, codexTotalTokenCount(30153, 12, 14859, 5))
	if done := codexResumeTurn(t, base, codexContextThread, 45100, 20); done.InputTokens != 14947 || done.OutputTokens != 8 {
		t.Fatalf("second branch = %d/%d, want 14947/8", done.InputTokens, done.OutputTokens)
	}
	// Rollout gone (another CODEX_HOME, deleted): unknown, never the running total.
	other := t.TempDir()
	if err := os.MkdirAll(filepath.Join(other, "codex-usage"), 0o700); err != nil {
		t.Fatal(err)
	}
	if done := codexResumeTurn(t, other, codexContextThread, 45100, 20); done.InputTokens != 0 || done.OutputTokens != 0 {
		t.Fatalf("unknown base = %d/%d, want 0/0", done.InputTokens, done.OutputTokens)
	}
}
