package router

import (
	"context"
	"strings"
	"testing"
	"time"

	"amadeus/internal/receipt"
)

func TestDefaultRateLimitDetectorL1(t *testing.T) {
	for name, tc := range map[string]struct {
		r    Result
		want bool
	}{
		// Unstructured results are read as before.
		"blocking session limit":    {Result{ExitCode: 1, Stdout: "You've hit your session limit · resets 1am (Europe/Istanbul)"}, true},
		"blocking exit 0":           {Result{ExitCode: 0, Stdout: "rate limit"}, false},
		"blocking stderr 429":       {Result{ExitCode: 1, Stderr: "HTTP 429"}, true},
		"blocking new words":        {Result{ExitCode: 1, Stdout: "You've hit your weekly limit"}, true},
		"structured reply 429":      {Result{StructuredErrors: true, ExitCode: 1, Stdout: "429 quota", TerminalCLIError: "boom", CLIErrorText: "boom"}, false},
		"structured cli error":      {Result{StructuredErrors: true, ExitCode: 1, CLIErrorText: "You've reached your usage limit."}, true},
		"structured stderr":         {Result{StructuredErrors: true, ExitCode: 1, Stderr: "too many requests"}, true},
		"structured signal":         {Result{StructuredErrors: true, ExitCode: 1, LimitSignal: true}, true},
		"structured exit 0 limit":   {Result{StructuredErrors: true, ExitCode: 0, TerminalCLIError: "usage limit reached", CLIErrorText: "usage limit reached"}, true},
		"structured exit 0 warning": {Result{StructuredErrors: true, ExitCode: 0, CLIErrorText: "quota warning"}, false},
		"structured exit 0 signal":  {Result{StructuredErrors: true, ExitCode: 0, LimitSignal: true}, false},
	} {
		if got := DefaultRateLimitDetector(tc.r); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

func TestProviderResetParsing(t *testing.T) {
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	if got := providerEpochReset("Claude AI usage limit reached|1793000000"); !got.Equal(time.Unix(1793000000, 0)) {
		t.Fatalf("epoch %v", got)
	}
	if got := providerEpochReset("Claude AI usage limit reached|1793000000123"); !got.Equal(time.UnixMilli(1793000000123)) {
		t.Fatalf("epoch ms %v", got)
	}
	for text, want := range map[string]string{
		"You've hit your session limit · resets 1am (Europe/Istanbul)":        "2026-10-28T22:00:00Z",
		"limit reached ∙ resets 3pm (UTC)":                                    "2026-10-28T15:00:00Z",
		"rate limit, resets 2:30pm (UTC)":                                     "2026-10-28T14:30:00Z",
		"resets 11am (UTC)":                                                   "2026-10-29T11:00:00Z",
		"You've hit your weekly limit · resets Oct 30, 2pm (Europe/Istanbul)": "2026-10-30T11:00:00Z",
		"resets 1am":                 "",
		"resets 1am (Nowhere/Land)":  "",
		"rate limit, resets 5 (UTC)": "",
		"resets 13pm (UTC)":          "",
	} {
		got := providerWallClockReset(text, now)
		if (want == "" && !got.IsZero()) || (want != "" && got.Format(time.RFC3339) != want) {
			t.Errorf("%q: %v, want %q", text, got, want)
		}
	}
}

// A non-limit CLI terminal error is held only until the next event: the order
// the client sees never changes.
func TestHeldTerminalErrorKeepsOrder(t *testing.T) {
	exec := newFakeStreamExecutor()
	exec.eventsByAccount["claude-1"] = []StreamEvent{
		{Type: "text", Delta: "a"},
		{Type: "error", Terminal: true, Message: "first failure"},
		{Type: "text", Delta: "b"},
	}
	exec.byAccount["claude-1"] = Result{ExitCode: 0}
	r := New(testPool(t), exec, receipt.NewWriter(t.TempDir()))
	onEvent, events := collectEvents()
	if err := r.RouteStream(context.Background(), StreamRequest{Brand: "claude", AccountID: "claude-1", Prompt: "x"}, onEvent); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range *events {
		got = append(got, e.Type+e.Delta+e.Message)
	}
	if len(got) != 3 || got[0] != "texta" || got[1] != "errorfirst failure" || got[2] != "textb" {
		t.Fatalf("events %v", got)
	}
}

// A limit after the CLI's report went out (more events came) is still one
// coded error, in the router's words (the CLI's would be a repeat).
func TestUsageLimitAfterFlushedReport(t *testing.T) {
	exec := newFakeStreamExecutor()
	exec.eventsByAccount["claude-1"] = []StreamEvent{
		{Type: "error", Terminal: true, Message: "You've hit your usage limit"},
		{Type: "text", Delta: "late"},
	}
	exec.byAccount["claude-1"] = Result{ExitCode: 1, Stdout: "You've hit your usage limit"}
	r := New(testPool(t), exec, receipt.NewWriter(t.TempDir()))
	r.MarkAccountCooldown("claude-2", time.Hour)
	onEvent, events := collectEvents()
	if err := r.RouteStream(context.Background(), StreamRequest{Brand: "claude", AccountID: "claude-1", Prompt: "x"}, onEvent); err != nil {
		t.Fatal(err)
	}
	last := (*events)[len(*events)-1]
	if last.Code != CodeUsageLimit || last.Message != "rate limit hit mid-stream" || last.HasFallback == nil || *last.HasFallback {
		t.Fatalf("last %+v", last)
	}
	// The report that already went out stays as it was; the limit error is
	// the only coded one and the turn's last item (the client's card reads it).
	var got []string
	coded := 0
	for _, e := range *events {
		got = append(got, e.Type+":"+e.Message+e.Delta+":"+e.Code)
		if e.Code != "" {
			coded++
		}
	}
	want := "error:You've hit your usage limit:|text:late:|error:rate limit hit mid-stream:usage_limit"
	if strings.Join(got, "|") != want || coded != 1 {
		t.Fatalf("events %q", got)
	}
}

// Two held CLI reports (no event between them) and a limit outcome: one
// terminal error, coded, carrying the report that names the limit.
func TestUsageLimitFoldsEveryHeldReport(t *testing.T) {
	exec := newFakeStreamExecutor()
	exec.eventsByAccount["claude-1"] = []StreamEvent{
		{Type: "text", Delta: "a"},
		{Type: "error", Terminal: true, Message: "Turn failed"},
		{Type: "error", Terminal: true, Message: "You've hit your usage limit"},
	}
	exec.byAccount["claude-1"] = Result{ExitCode: 1, Stdout: "You've hit your usage limit"}
	r := New(testPool(t), exec, receipt.NewWriter(t.TempDir()))
	onEvent, events := collectEvents()
	if err := r.RouteStream(context.Background(), StreamRequest{Brand: "claude", AccountID: "claude-1", Prompt: "x"}, onEvent); err != nil {
		t.Fatal(err)
	}
	var errs []StreamEvent
	for _, e := range *events {
		if e.Type == "error" {
			errs = append(errs, e)
		}
	}
	if len(errs) != 1 || errs[0].Code != CodeUsageLimit || errs[0].Message != "You've hit your usage limit" {
		t.Fatalf("errors %+v", errs)
	}
}
