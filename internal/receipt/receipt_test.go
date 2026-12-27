package receipt

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWriteAndRotation(t *testing.T) {
	dir := t.TempDir()
	w := NewWriter(dir)

	day1 := time.Date(2026, 8, 20, 10, 0, 0, 0, time.UTC)
	day2 := time.Date(2026, 8, 21, 9, 0, 0, 0, time.UTC)

	receipts := []Receipt{
		{Timestamp: day1, AccountID: "claude-1", Brand: "claude", Result: ResultSuccess, ExitCode: 0, DurationMs: 1200},
		{Timestamp: day1, AccountID: "claude-1", Brand: "claude", Result: ResultRateLimited, ExitCode: 1, ErrorMessage: "rate limited", DurationMs: 300},
		{Timestamp: day2, AccountID: "codex-1", Brand: "codex", Result: ResultSuccess, ExitCode: 0, DurationMs: 800},
	}

	for _, r := range receipts {
		if err := w.Write(r); err != nil {
			t.Fatalf("Write: %v", err)
		}
	}

	day1Lines := readLines(t, filepath.Join(dir, "receipts-2026-08-20.jsonl"))
	if got, want := len(day1Lines), 2; got != want {
		t.Fatalf("day1 file has %d lines, want %d", got, want)
	}

	day2Lines := readLines(t, filepath.Join(dir, "receipts-2026-08-21.jsonl"))
	if got, want := len(day2Lines), 1; got != want {
		t.Fatalf("day2 file has %d lines, want %d", got, want)
	}

	var got Receipt
	if err := json.Unmarshal([]byte(day1Lines[1]), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Result != ResultRateLimited || got.ErrorMessage != "rate limited" {
		t.Fatalf("day1 line 2 = %+v, want rate_limited receipt", got)
	}
}

func TestWriteDefaultsTimestamp(t *testing.T) {
	dir := t.TempDir()
	w := NewWriter(dir)

	before := time.Now()
	if err := w.Write(Receipt{AccountID: "claude-1", Brand: "claude", Result: ResultSuccess}); err != nil {
		t.Fatalf("Write: %v", err)
	}
	after := time.Now()

	name := "receipts-" + before.Format("2006-01-02") + ".jsonl"
	lines := readLines(t, filepath.Join(dir, name))
	if len(lines) != 1 {
		t.Fatalf("expected 1 line in %s, got %d", name, len(lines))
	}

	var got Receipt
	if err := json.Unmarshal([]byte(lines[0]), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Timestamp.Before(before.Add(-time.Second)) || got.Timestamp.After(after.Add(time.Second)) {
		t.Fatalf("Timestamp %v not defaulted to now (between %v and %v)", got.Timestamp, before, after)
	}
}

// TASKS.md item 7: a receipt line is the one place every caller's output
// passes through, so it is the backstop even when the caller forgot to mask
// (or, as here, is the native harness's ToolInput, which had no masking of
// its own until this test was added).
func TestWriteMasksErrorMessageAndToolInput(t *testing.T) {
	dir := t.TempDir()
	w := NewWriter(dir)

	if err := w.Write(Receipt{
		AccountID:    "claude-1",
		Brand:        "claude",
		Result:       ResultError,
		ErrorMessage: `login failed: AMADEUS_GATEWAY_TOKEN=abcDEF1234567890xyz`,
		ToolName:     "Bash",
		ToolInput:    `{"command":"env | grep AMADEUS_TASKS_TOKEN=zyxWVU0987654321abc"}`,
	}); err != nil {
		t.Fatalf("Write: %v", err)
	}

	name := "receipts-" + time.Now().Format("2006-01-02") + ".jsonl"
	lines := readLines(t, filepath.Join(dir, name))
	if len(lines) != 1 {
		t.Fatalf("expected 1 line, got %d", len(lines))
	}

	var got Receipt
	if err := json.Unmarshal([]byte(lines[0]), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	for _, leak := range []string{"abcDEF1234567890xyz", "zyxWVU0987654321abc"} {
		if strings.Contains(got.ErrorMessage, leak) || strings.Contains(got.ToolInput, leak) {
			t.Fatalf("receipt = %+v, leaked %q", got, leak)
		}
	}
	if !strings.Contains(got.ErrorMessage, "AMADEUS_GATEWAY_TOKEN") || !strings.Contains(got.ToolInput, "AMADEUS_TASKS_TOKEN") {
		t.Fatalf("receipt = %+v, want the field name kept for diagnosis", got)
	}
}

func TestTodaySummaryNoFileYet(t *testing.T) {
	dir := t.TempDir()
	w := NewWriter(dir)

	summary, err := w.TodaySummary()
	if err != nil {
		t.Fatalf("TodaySummary: %v", err)
	}
	if summary.AttemptCount != 0 || summary.TotalCostUSD != 0 {
		t.Fatalf("summary = %+v, want zero-value (no file yet)", summary)
	}
	if summary.Date != time.Now().Format("2006-01-02") {
		t.Fatalf("summary.Date = %q, want today", summary.Date)
	}
}

func TestTodaySummarySumsCostAcrossAccountsSkippingNil(t *testing.T) {
	dir := t.TempDir()
	w := NewWriter(dir)

	now := time.Now()
	claudeCost := 0.05
	codexCost := 0.12
	receipts := []Receipt{
		{Timestamp: now, AccountID: "claude-1", Brand: "claude", Result: ResultSuccess, CostUSD: &claudeCost},
		{Timestamp: now, AccountID: "codex-1", Brand: "codex", Result: ResultSuccess, CostUSD: &codexCost},
		{Timestamp: now, AccountID: "claude-2", Brand: "claude", Result: ResultRateLimited, CostUSD: nil}, // no cost reported
	}
	for _, r := range receipts {
		if err := w.Write(r); err != nil {
			t.Fatalf("Write: %v", err)
		}
	}

	summary, err := w.TodaySummary()
	if err != nil {
		t.Fatalf("TodaySummary: %v", err)
	}
	if summary.AttemptCount != 3 {
		t.Fatalf("AttemptCount = %d, want 3 (counts every attempt, not just cost-reporting ones)", summary.AttemptCount)
	}
	const want = 0.17
	if diff := summary.TotalCostUSD - want; diff > 1e-9 || diff < -1e-9 {
		t.Fatalf("TotalCostUSD = %v, want %v", summary.TotalCostUSD, want)
	}
}

func TestTodaySummaryOnlyCountsToday(t *testing.T) {
	dir := t.TempDir()
	w := NewWriter(dir)

	yesterday := time.Now().AddDate(0, 0, -1)
	yesterdayCost := 9.99
	if err := w.Write(Receipt{Timestamp: yesterday, AccountID: "claude-1", Brand: "claude", Result: ResultSuccess, CostUSD: &yesterdayCost}); err != nil {
		t.Fatalf("Write: %v", err)
	}

	summary, err := w.TodaySummary()
	if err != nil {
		t.Fatalf("TodaySummary: %v", err)
	}
	if summary.AttemptCount != 0 || summary.TotalCostUSD != 0 {
		t.Fatalf("summary = %+v, want zero (yesterday's receipt shouldn't count)", summary)
	}
}

func TestTodaySummarySkipsMalformedLines(t *testing.T) {
	dir := t.TempDir()
	name := "receipts-" + time.Now().Format("2006-01-02") + ".jsonl"
	cost := 1.5
	good, err := json.Marshal(Receipt{AccountID: "claude-1", Brand: "claude", Result: ResultSuccess, CostUSD: &cost})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	content := string(good) + "\n" + "{not valid json" + "\n"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	w := NewWriter(dir)
	summary, err := w.TodaySummary()
	if err != nil {
		t.Fatalf("TodaySummary: %v", err)
	}
	if summary.AttemptCount != 1 || summary.TotalCostUSD != 1.5 {
		t.Fatalf("summary = %+v, want {AttemptCount:1 TotalCostUSD:1.5} (malformed line skipped)", summary)
	}
}

func TestTodayByAccountGroupsAndDoesNotInventZeroCost(t *testing.T) {
	dir := t.TempDir()
	w := NewWriter(dir)
	now := time.Now()
	claudeCost := 0.05
	receipts := []Receipt{
		{Timestamp: now, AccountID: "claude-1", Brand: "claude", Result: ResultSuccess, CostUSD: &claudeCost, InputTokens: 10, OutputTokens: 4},
		{Timestamp: now.Add(time.Minute), AccountID: "claude-1", Brand: "claude", Result: ResultSuccess, CostUSD: &claudeCost, InputTokens: 2, OutputTokens: 1},
		{Timestamp: now, AccountID: "codex-1", Brand: "codex", Result: ResultSuccess, InputTokens: 8},
		{Timestamp: now, AccountID: "claude-1", Brand: "claude", Result: ResultToolCall, CostUSD: &claudeCost},
	}
	for _, r := range receipts {
		if err := w.Write(r); err != nil {
			t.Fatalf("Write: %v", err)
		}
	}

	_, accounts, err := w.TodayByAccount()
	if err != nil {
		t.Fatalf("TodayByAccount: %v", err)
	}
	if len(accounts) != 2 {
		t.Fatalf("len(accounts) = %d, want 2 (tool_call excluded, two account ids)", len(accounts))
	}
	claude := accounts[0]
	if claude.AccountID != "claude-1" || claude.AttemptCount != 2 || claude.InputTokens != 12 || claude.OutputTokens != 5 {
		t.Fatalf("claude = %+v", claude)
	}
	if claude.CostUSD == nil || *claude.CostUSD < 0.099 || *claude.CostUSD > 0.101 {
		t.Fatalf("claude.CostUSD = %v, want ~0.10", claude.CostUSD)
	}
	if !claude.CostComplete {
		t.Fatal("claude.CostComplete = false, want true")
	}
	codex := accounts[1]
	if codex.AccountID != "codex-1" || codex.AttemptCount != 1 {
		t.Fatalf("codex = %+v", codex)
	}
	if codex.CostUSD != nil {
		t.Fatalf("codex.CostUSD = %v, want nil (missing cost must not become 0)", *codex.CostUSD)
	}
	if codex.CostComplete {
		t.Fatal("codex.CostComplete = true, want false")
	}
}

func TestTodayByAccountEmptyWhenNoFile(t *testing.T) {
	dir := t.TempDir()
	w := NewWriter(dir)
	date, accounts, err := w.TodayByAccount()
	if err != nil {
		t.Fatalf("TodayByAccount: %v", err)
	}
	if date != time.Now().Format("2006-01-02") {
		t.Fatalf("date = %q, want today", date)
	}
	if len(accounts) != 0 {
		t.Fatalf("accounts = %+v, want empty", accounts)
	}
}

func readLines(t *testing.T, path string) []string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()

	var lines []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan %s: %v", path, err)
	}
	return lines
}
