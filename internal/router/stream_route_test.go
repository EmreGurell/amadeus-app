package router

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/receipt"
)

// fakeStreamExecutor scripts, per account ID, the events RunStream emits
// before returning its canned Result/error - the streaming counterpart to
// fakeExecutor. Embeds *fakeExecutor (rather than duplicating byAccount/
// errs/calls) so one fake satisfies BOTH Executor (via the embedded Run)
// and StreamExecutor (via RunStream below) - RouteStream type-asserts
// r.exec to StreamExecutor at runtime, and the real production executor
// (a later step) will likewise implement both on one concrete type.
type fakeStreamExecutor struct {
	*fakeExecutor
	eventsByAccount map[string][]StreamEvent
	// Records the args passed on the LAST RunStream call - lets tests
	// assert the resolved --model override actually reached the executor.
	lastArgs []string
}

func newFakeStreamExecutor() *fakeStreamExecutor {
	return &fakeStreamExecutor{
		fakeExecutor:    &fakeExecutor{byAccount: map[string]Result{}, errs: map[string]error{}},
		eventsByAccount: map[string][]StreamEvent{},
	}
}

func (f *fakeStreamExecutor) RunStream(_ context.Context, a accounts.Account, _ string, args []string, _ string, _ string, agent *agents.Agent, onEvent func(StreamEvent)) (Result, error) {
	f.calls = append(f.calls, a.ID)
	f.lastArgs = args
	f.agentsSeen = append(f.agentsSeen, cloneAgent(agent))
	for _, e := range f.eventsByAccount[a.ID] {
		onEvent(e)
	}
	if err, ok := f.errs[a.ID]; ok {
		return Result{}, err
	}
	return f.byAccount[a.ID], nil
}

func collectEvents() (func(StreamEvent), *[]StreamEvent) {
	var got []StreamEvent
	return func(e StreamEvent) { got = append(got, e) }, &got
}

func TestRouteStream_SuccessForwardsEvents(t *testing.T) {
	pool := testPool(t)
	exec := newFakeStreamExecutor()
	exec.eventsByAccount["claude-1"] = []StreamEvent{{Type: "text", Delta: "hi"}, {Type: "done", CLISessionID: "sess-1"}}
	exec.byAccount["claude-1"] = Result{ExitCode: 0}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()))

	onEvent, got := collectEvents()
	err := r.RouteStream(context.Background(), StreamRequest{Brand: "claude", Prompt: "hi"}, onEvent)
	if err != nil {
		t.Fatalf("RouteStream: %v", err)
	}
	if len(*got) != 2 || (*got)[0].Type != "text" || (*got)[1].Type != "done" {
		t.Fatalf("unexpected events: %+v", *got)
	}
	if len(exec.calls) != 1 || exec.calls[0] != "claude-1" {
		t.Fatalf("unexpected calls: %v", exec.calls)
	}
}

func TestRouteStreamInjectsProfileIntoRawBrandChat(t *testing.T) {
	profiles := agents.NewUserProfileStore(filepath.Join(t.TempDir(), "user-profile.json"))
	if err := profiles.Save(agents.UserProfile{Nickname: "Ada", WorkDescription: "Research"}); err != nil {
		t.Fatalf("Save(profile): %v", err)
	}
	exec := newFakeStreamExecutor()
	exec.byAccount["claude-1"] = Result{ExitCode: 0}
	r := New(testPool(t), exec, receipt.NewWriter(t.TempDir()), WithUserProfileStore(profiles))

	err := r.RouteStream(context.Background(), StreamRequest{Brand: "claude", Prompt: "hello"}, func(StreamEvent) {})
	if err != nil {
		t.Fatalf("RouteStream: %v", err)
	}
	if len(exec.agentsSeen) != 1 || exec.agentsSeen[0] == nil || exec.agentsSeen[0].Name != "" {
		t.Fatalf("stream invocation agent = %+v, want profile-only synthetic context", exec.agentsSeen)
	}
	identity := agents.RuntimeContext(*exec.agentsSeen[0])
	if !strings.Contains(identity, "Address them as: Ada") || !strings.Contains(identity, "Their work: Research") {
		t.Fatalf("stream invocation identity = %q, want both profile fields", identity)
	}
}

func TestRouteStreamUnsupportedImageMonitoringFallsBackAndStartsOnce(t *testing.T) {
	exec := newFakeStreamExecutor()
	exec.byAccount["codex-1"] = Result{ExitCode: 0}
	exec.eventsByAccount["codex-1"] = []StreamEvent{{Type: "text", Delta: "hi"}, {Type: "done"}}
	r := New(testPool(t), exec, receipt.NewWriter(t.TempDir()), withTestCodexHome(t))

	startCalls := 0
	var events []StreamEvent
	err := r.RouteStream(context.Background(), StreamRequest{
		Brand: "codex",
		PrepareCandidate: func(_ context.Context, c StreamCandidate) (PreparedStream, error) {
			return PreparedStream{
				WatchCodexImageGen: true,
				OnStart: func() error {
					startCalls++
					return nil
				},
			}, nil
		},
	}, func(event StreamEvent) { events = append(events, event) })
	if err != nil {
		t.Fatalf("RouteStream: %v", err)
	}
	if startCalls != 1 {
		t.Fatalf("OnStart calls = %d, want 1", startCalls)
	}
	if len(exec.calls) != 1 || exec.calls[0] != "codex-1" {
		t.Fatalf("RunStream calls = %v, want one Codex call", exec.calls)
	}
	if len(events) != 2 || events[0].Type != "text" || events[1].Type != "done" {
		t.Fatalf("events = %+v, want normal text and done events", events)
	}
}

func TestRouteStreamExplicitAccountPinWins(t *testing.T) {
	pool := testPool(t)
	exec := newFakeStreamExecutor()
	exec.eventsByAccount["claude-2"] = []StreamEvent{{Type: "done"}}
	exec.byAccount["claude-2"] = Result{ExitCode: 0}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()))

	err := r.RouteStream(context.Background(), StreamRequest{
		Brand: "claude", AccountID: "claude-2", Prompt: "hi",
	}, func(StreamEvent) {})
	if err != nil {
		t.Fatal(err)
	}
	if len(exec.calls) != 1 || exec.calls[0] != "claude-2" {
		t.Fatalf("calls = %v, want explicit account only", exec.calls)
	}
}

func TestRouteStreamExplicitAccountPinDoesNotFailOverToAnotherModel(t *testing.T) {
	pool := accounts.New()
	for _, account := range []accounts.Account{
		{ID: "ollama-qwen", Brand: "ollama", Command: "ollama", Active: true, Local: true, Model: "qwen3:8b"},
		{ID: "ollama-mistral", Brand: "ollama", Command: "ollama", Active: true, Local: true, Model: "mistral:7b"},
	} {
		if err := pool.Add(account); err != nil {
			t.Fatalf("pool.Add: %v", err)
		}
	}
	exec := newFakeStreamExecutor()
	exec.byAccount["ollama-qwen"] = Result{ExitCode: 1, Stderr: "rate limit exceeded"}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()))

	err := r.RouteStream(context.Background(), StreamRequest{
		Brand: "ollama", AccountID: "ollama-qwen", Prompt: "hi",
	}, func(StreamEvent) {})
	if !errors.Is(err, ErrNoAvailableAccount) {
		t.Fatalf("RouteStream error = %v, want ErrNoAvailableAccount", err)
	}
	if len(exec.calls) != 1 || exec.calls[0] != "ollama-qwen" {
		t.Fatalf("calls = %v, want only selected account ollama-qwen", exec.calls)
	}
}

func TestRouteStreamRejectsInvalidExplicitAccount(t *testing.T) {
	tests := []struct {
		name      string
		brand     string
		accountID string
		inactive  bool
	}{
		{name: "brand mismatch", brand: "claude", accountID: "codex-1"},
		{name: "missing account", brand: "claude", accountID: "missing"},
		{name: "inactive account", brand: "claude", accountID: "claude-2", inactive: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pool := testPool(t)
			if tc.inactive {
				account, ok := pool.Resolve(tc.accountID)
				if !ok {
					t.Fatalf("test account %q is missing", tc.accountID)
				}
				account.Active = false
				if err := pool.Update(tc.accountID, account); err != nil {
					t.Fatalf("pool.Update: %v", err)
				}
			}
			exec := newFakeStreamExecutor()
			r := New(pool, exec, receipt.NewWriter(t.TempDir()))

			err := r.RouteStream(context.Background(), StreamRequest{
				Brand: tc.brand, AccountID: tc.accountID, Prompt: "hi",
			}, func(StreamEvent) {})
			if !errors.Is(err, ErrInvalidAccount) {
				t.Fatalf("RouteStream error = %v, want ErrInvalidAccount", err)
			}
			if len(exec.calls) != 0 {
				t.Fatalf("RunStream called for invalid account selection: %v", exec.calls)
			}
		})
	}
}

func TestRouteStream_PreFirstEventRateLimitFailsOverSilently(t *testing.T) {
	pool := testPool(t)
	exec := newFakeStreamExecutor()
	// claude-1 emits nothing before its rate-limited result - eligible for
	// silent failover.
	exec.byAccount["claude-1"] = Result{ExitCode: 1, Stderr: "rate limit exceeded"}
	exec.byAccount["claude-2"] = Result{ExitCode: 0}
	exec.eventsByAccount["claude-2"] = []StreamEvent{{Type: "text", Delta: "ok"}, {Type: "done"}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()))

	onEvent, got := collectEvents()
	err := r.RouteStream(context.Background(), StreamRequest{Brand: "claude", Prompt: "hi"}, onEvent)
	if err != nil {
		t.Fatalf("RouteStream: %v", err)
	}
	if len(exec.calls) != 2 || exec.calls[0] != "claude-1" || exec.calls[1] != "claude-2" {
		t.Fatalf("expected failover claude-1 -> claude-2, got %v", exec.calls)
	}
	// The caller only ever sees claude-2's events - no error event for the
	// silently-failed-over first attempt.
	if len(*got) != 2 || (*got)[0].Type != "text" || (*got)[0].Delta != "ok" {
		t.Fatalf("unexpected events (should be only claude-2's): %+v", *got)
	}
}

func TestRouteStream_SessionBeforeRateLimitStillFailsOver(t *testing.T) {
	for _, brand := range []string{"claude", "codex"} {
		t.Run(brand, func(t *testing.T) {
			pool := accounts.New()
			for _, id := range []string{"first", "second"} {
				if err := pool.Add(accounts.Account{ID: id, Brand: brand, Command: brand, ConfigPath: t.TempDir(), Active: true}); err != nil {
					t.Fatal(err)
				}
			}
			exec := newFakeStreamExecutor()
			exec.eventsByAccount["first"] = []StreamEvent{{Type: "session", CLISessionID: "first-provider"}}
			exec.byAccount["first"] = Result{ExitCode: 1, Stderr: "rate limit exceeded"}
			exec.eventsByAccount["second"] = []StreamEvent{
				{Type: "session", CLISessionID: "second-provider"},
				{Type: "text", Delta: "ok"},
				{Type: "done", CLISessionID: "second-provider"},
			}
			r := New(pool, exec, receipt.NewWriter(t.TempDir()))
			onEvent, got := collectEvents()
			if err := r.RouteStream(context.Background(), StreamRequest{Brand: brand, Prompt: "hi"}, onEvent); err != nil {
				t.Fatal(err)
			}
			if len(exec.calls) != 2 || exec.calls[0] != "first" || exec.calls[1] != "second" {
				t.Fatalf("session event blocked failover: calls=%v events=%+v", exec.calls, *got)
			}
			if len(*got) != 4 || (*got)[0].Type != "session" || (*got)[0].CLISessionID != "first-provider" ||
				(*got)[1].Type != "session" || (*got)[1].CLISessionID != "second-provider" ||
				(*got)[2].Type != "text" || (*got)[2].Delta != "ok" || (*got)[3].Type != "done" {
				t.Fatalf("startup and successful content were not forwarded: %+v", *got)
			}
		})
	}
}

func TestRouteStream_PostFirstEventRateLimitDoesNotFailOver(t *testing.T) {
	pool := testPool(t)
	exec := newFakeStreamExecutor()
	// claude-1 emits real content BEFORE its result turns out rate-limited -
	// Amadeus#18 AC#6: no silent failover past this point.
	exec.eventsByAccount["claude-1"] = []StreamEvent{{Type: "text", Delta: "partial answer"}}
	exec.byAccount["claude-1"] = Result{ExitCode: 1, Stderr: "rate limit exceeded"}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()))

	onEvent, got := collectEvents()
	err := r.RouteStream(context.Background(), StreamRequest{Brand: "claude", Prompt: "hi"}, onEvent)
	if err != nil {
		t.Fatalf("RouteStream should return nil (error already surfaced via onEvent), got: %v", err)
	}
	if len(exec.calls) != 1 {
		t.Fatalf("expected no failover attempt, got calls: %v", exec.calls)
	}
	if len(*got) != 2 {
		t.Fatalf("expected [text, error], got %+v", *got)
	}
	if (*got)[0].Type != "text" || (*got)[1].Type != "error" {
		t.Fatalf("unexpected event sequence: %+v", *got)
	}
}

func TestRouteStream_PreFirstEventNonRateLimitedExitFailsOver(t *testing.T) {
	// Found live 2026-08-26 (Amadeus#18 adım 11): claude exiting 1 with zero
	// stdout (e.g. an untrusted workdir's trust dialog can't render in -p
	// mode) is not rate-limit wording and used to fall through to "success"
	// with zero events ever sent - the client got a bare empty response, no
	// error at all. Handled like a rate limit for the pre-first-event case:
	// silent failover to the next candidate.
	pool := testPool(t)
	exec := newFakeStreamExecutor()
	exec.byAccount["claude-1"] = Result{ExitCode: 1, Stderr: "error: An unknown error occurred (Unexpected)"}
	exec.byAccount["claude-2"] = Result{ExitCode: 0}
	exec.eventsByAccount["claude-2"] = []StreamEvent{{Type: "text", Delta: "ok"}, {Type: "done"}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()))

	onEvent, got := collectEvents()
	err := r.RouteStream(context.Background(), StreamRequest{Brand: "claude", Prompt: "hi"}, onEvent)
	if err != nil {
		t.Fatalf("RouteStream: %v", err)
	}
	if len(exec.calls) != 2 || exec.calls[0] != "claude-1" || exec.calls[1] != "claude-2" {
		t.Fatalf("expected failover claude-1 -> claude-2, got %v", exec.calls)
	}
	if len(*got) != 2 || (*got)[0].Type != "text" || (*got)[0].Delta != "ok" {
		t.Fatalf("unexpected events (should be only claude-2's): %+v", *got)
	}
}

func TestRouteStream_PostFirstEventNonRateLimitedExitEmitsErrorEvent(t *testing.T) {
	pool := testPool(t)
	exec := newFakeStreamExecutor()
	exec.eventsByAccount["claude-1"] = []StreamEvent{{Type: "text", Delta: "partial"}}
	exec.byAccount["claude-1"] = Result{ExitCode: 1, Stderr: "boom"}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()))

	onEvent, got := collectEvents()
	err := r.RouteStream(context.Background(), StreamRequest{Brand: "claude", Prompt: "hi"}, onEvent)
	if err != nil {
		t.Fatalf("RouteStream should return nil (error already surfaced via onEvent), got: %v", err)
	}
	if len(exec.calls) != 1 {
		t.Fatalf("expected no failover attempt once an event has been sent, got calls: %v", exec.calls)
	}
	if len(*got) != 2 || (*got)[0].Type != "text" || (*got)[1].Type != "error" {
		t.Fatalf("unexpected event sequence: %+v", *got)
	}
	if (*got)[1].Message == "" {
		t.Fatal("expected the error event's Message to be non-empty (exit code + stderr)")
	}
}

// An executor that sent the turn's terminal error itself (exit 0) gets an
// error receipt and no second error event.
func TestRouteStream_ReportedFailureIsAnErrorReceiptWithoutASecondEvent(t *testing.T) {
	pool := testPool(t)
	exec := newFakeStreamExecutor()
	exec.eventsByAccount["claude-1"] = []StreamEvent{{Type: "compacting"}, {Type: "error", Terminal: true, Message: "Codex sıkıştırması gerçekleşmedi"}}
	exec.byAccount["claude-1"] = Result{ReportedFailure: "Codex sıkıştırması gerçekleşmedi"}
	receiptDir := t.TempDir()
	r := New(pool, exec, receipt.NewWriter(receiptDir))

	onEvent, got := collectEvents()
	if err := r.RouteStream(context.Background(), StreamRequest{Brand: "claude", Prompt: "hi"}, onEvent); err != nil {
		t.Fatalf("RouteStream: %v", err)
	}
	if len(*got) != 2 || (*got)[1].Type != "error" {
		t.Fatalf("events = %+v, want the executor's own error only", *got)
	}
	receipts := readReceiptLines(t, receiptDir)
	if len(receipts) != 1 || receipts[0].Result != receipt.ResultError || !strings.Contains(receipts[0].ErrorMessage, "gerçekleşmedi") {
		t.Fatalf("receipts = %+v, want 1 error receipt", receipts)
	}
}

func TestRouteStream_PostFirstEventCancellationRemainsCancellation(t *testing.T) {
	pool := testPool(t)
	exec := newFakeStreamExecutor()
	exec.eventsByAccount["claude-1"] = []StreamEvent{{Type: "tool_use", Tool: "Write"}}
	exec.errs["claude-1"] = context.Canceled
	r := New(pool, exec, receipt.NewWriter(t.TempDir()))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	onEvent, got := collectEvents()
	err := r.RouteStream(ctx, StreamRequest{Brand: "claude", Prompt: "hi"}, onEvent)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("RouteStream error = %v, want context.Canceled", err)
	}
	if len(*got) != 1 || (*got)[0].Type != "tool_use" {
		t.Fatalf("cancellation emitted an ordinary error event: %+v", *got)
	}
}

func TestRouteStream_PreFirstEventHardErrorReturnsGoErrorNoFailover(t *testing.T) {
	pool := testPool(t)
	execErr := errors.New("binary not found")
	exec := newFakeStreamExecutor()
	exec.errs["claude-1"] = execErr
	r := New(pool, exec, receipt.NewWriter(t.TempDir()))

	onEvent, got := collectEvents()
	err := r.RouteStream(context.Background(), StreamRequest{Brand: "claude", Prompt: "hi"}, onEvent)
	if err == nil {
		t.Fatal("expected a Go error, got nil")
	}
	if len(exec.calls) != 1 {
		t.Fatalf("a non-rate-limit exec error must never fail over, got calls: %v", exec.calls)
	}
	if len(*got) != 0 {
		t.Fatalf("expected no events (error surfaced as Go error, not onEvent), got %+v", *got)
	}
}

func TestRouteStream_PostFirstEventHardErrorEmitsErrorEvent(t *testing.T) {
	pool := testPool(t)
	execErr := errors.New("subprocess crashed")
	exec := newFakeStreamExecutor()
	exec.eventsByAccount["claude-1"] = []StreamEvent{{Type: "tool_use", Tool: "Bash"}}
	exec.errs["claude-1"] = execErr
	r := New(pool, exec, receipt.NewWriter(t.TempDir()))

	onEvent, got := collectEvents()
	err := r.RouteStream(context.Background(), StreamRequest{Brand: "claude", Prompt: "hi"}, onEvent)
	if err != nil {
		t.Fatalf("expected nil (already surfaced via onEvent), got: %v", err)
	}
	if len(*got) != 2 || (*got)[0].Type != "tool_use" || (*got)[1].Type != "error" {
		t.Fatalf("unexpected events: %+v", *got)
	}
}

func TestRouteStream_NoCandidates(t *testing.T) {
	// An unknown brand alone isn't enough - candidates() always falls
	// through to the "any active brand" tier, same as blocking Route (see
	// TestRouteAllAccountsRateLimited in router_test.go). An empty pool is
	// the direct way to hit the len(candidates)==0 path.
	pool := emptyPool(t)
	exec := newFakeStreamExecutor()
	r := New(pool, exec, receipt.NewWriter(t.TempDir()))

	onEvent, _ := collectEvents()
	err := r.RouteStream(context.Background(), StreamRequest{Brand: "claude", Prompt: "hi"}, onEvent)
	if !errors.Is(err, ErrNoAvailableAccount) {
		t.Fatalf("expected ErrNoAvailableAccount, got %v", err)
	}
}

func newCodexUntrustedWorkdirTestPool(t *testing.T) *accounts.Table {
	t.Helper()
	pool := accounts.New()
	for _, id := range []string{"codex-1", "codex-2"} {
		if err := pool.Add(accounts.Account{ID: id, Brand: "codex", Command: "codex", Active: true}); err != nil {
			t.Fatalf("add account: %v", err)
		}
	}
	return pool
}

func TestCodexUntrustedWorkdirDetectionIsNarrow(t *testing.T) {
	matching := Result{ExitCode: 1, Stderr: CodexUntrustedWorkdirStderrSignature}
	cases := []struct {
		name   string
		brand  string
		result Result
		want   bool
	}{
		{name: "known Codex stderr", brand: "codex", result: matching, want: true},
		{name: "other brand", brand: "claude", result: matching},
		{name: "different stderr", brand: "codex", result: Result{ExitCode: 1, Stderr: "Not inside a trusted directory."}},
		{name: "signature on stdout", brand: "codex", result: Result{ExitCode: 1, Stdout: CodexUntrustedWorkdirStderrSignature}},
		{name: "successful exit", brand: "codex", result: Result{Stderr: CodexUntrustedWorkdirStderrSignature}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isCodexUntrustedWorkdir(tc.brand, tc.result); got != tc.want {
				t.Fatalf("isCodexUntrustedWorkdir() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRoute_CodexUntrustedWorkdirIsFinalWithoutFailover(t *testing.T) {
	exec := &fakeExecutor{
		byAccount: map[string]Result{
			"codex-1": {ExitCode: 1, Stderr: CodexUntrustedWorkdirStderrSignature},
			"codex-2": {ExitCode: 0, Stdout: "must not run"},
		},
		errs: map[string]error{},
	}
	r := New(newCodexUntrustedWorkdirTestPool(t), exec, receipt.NewWriter(t.TempDir()))

	resp, err := r.Route(context.Background(), Request{Brand: "codex", Prompt: "hi"})
	if !errors.Is(err, ErrCodexUntrustedWorkdir) {
		t.Fatalf("Route error = %v, want ErrCodexUntrustedWorkdir", err)
	}
	if err.Error() != ErrCodexUntrustedWorkdir.Error() {
		t.Fatalf("user-facing error = %q, want %q", err, ErrCodexUntrustedWorkdir.Error())
	}
	if resp != nil {
		t.Fatalf("response = %+v, want nil on a final workdir error", resp)
	}
	if len(exec.calls) != 1 {
		t.Fatalf("executor calls = %v, want only the first Codex account", exec.calls)
	}
}

func TestRoute_RealRateLimitOutputStillFailsOver(t *testing.T) {
	exec := &fakeExecutor{
		byAccount: map[string]Result{
			"claude-1": {ExitCode: 1, Stdout: "You've hit your session limit · resets 1am (Europe/Istanbul)"},
			"claude-2": {ExitCode: 0, Stdout: "ok"},
		},
		errs: map[string]error{},
	}
	r := New(testPool(t), exec, receipt.NewWriter(t.TempDir()))

	resp, err := r.Route(context.Background(), Request{Brand: "claude", Prompt: "hi"})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if resp == nil || resp.AccountID != "claude-2" {
		t.Fatalf("response = %+v, want successful claude-2 failover", resp)
	}
	if len(exec.calls) != 2 || exec.calls[0] != "claude-1" || exec.calls[1] != "claude-2" {
		t.Fatalf("executor calls = %v, want claude-1 then claude-2", exec.calls)
	}
}

func TestRouteStream_CodexUntrustedWorkdirIsFinalWithoutFailover(t *testing.T) {
	exec := newFakeStreamExecutor()
	exec.byAccount = map[string]Result{
		"codex-1": {ExitCode: 1, Stderr: CodexUntrustedWorkdirStderrSignature},
		"codex-2": {ExitCode: 0},
	}
	r := New(newCodexUntrustedWorkdirTestPool(t), exec, receipt.NewWriter(t.TempDir()))
	onEvent, events := collectEvents()

	err := r.RouteStream(context.Background(), StreamRequest{Brand: "codex", Prompt: "hi"}, onEvent)
	if !errors.Is(err, ErrCodexUntrustedWorkdir) {
		t.Fatalf("RouteStream error = %v, want ErrCodexUntrustedWorkdir", err)
	}
	if err.Error() != ErrCodexUntrustedWorkdir.Error() {
		t.Fatalf("user-facing error = %q, want %q", err, ErrCodexUntrustedWorkdir.Error())
	}
	if len(exec.calls) != 1 {
		t.Fatalf("executor calls = %v, want only the first Codex account", exec.calls)
	}
	if len(*events) != 0 {
		t.Fatalf("events = %+v, want no event before streaming starts", *events)
	}
}

func TestRouteStream_CodexUntrustedWorkdirEmitsSafeErrorAfterFirstEvent(t *testing.T) {
	exec := newFakeStreamExecutor()
	exec.byAccount = map[string]Result{
		"codex-1": {ExitCode: 1, Stderr: CodexUntrustedWorkdirStderrSignature},
		"codex-2": {ExitCode: 0},
	}
	exec.eventsByAccount["codex-1"] = []StreamEvent{{Type: "text", Delta: "partial"}}
	r := New(newCodexUntrustedWorkdirTestPool(t), exec, receipt.NewWriter(t.TempDir()))
	onEvent, events := collectEvents()

	if err := r.RouteStream(context.Background(), StreamRequest{Brand: "codex", Prompt: "hi"}, onEvent); err != nil {
		t.Fatalf("RouteStream: %v", err)
	}
	if len(exec.calls) != 1 {
		t.Fatalf("executor calls = %v, want no failover after the first event", exec.calls)
	}
	if len(*events) != 2 || (*events)[0].Type != "text" || (*events)[1].Type != "error" {
		t.Fatalf("events = %+v, want text followed by error", *events)
	}
	if (*events)[1].Message != ErrCodexUntrustedWorkdir.Error() {
		t.Fatalf("error event message = %q, want safe message %q", (*events)[1].Message, ErrCodexUntrustedWorkdir.Error())
	}
}

func emptyPool(t *testing.T) *accounts.Table {
	t.Helper()
	path := filepath.Join(t.TempDir(), "accounts.yaml")
	if err := os.WriteFile(path, []byte("accounts: []\n"), 0o600); err != nil {
		t.Fatalf("write accounts.yaml: %v", err)
	}
	p, err := accounts.Load(path)
	if err != nil {
		t.Fatalf("accounts.Load: %v", err)
	}
	return p
}

func TestWithProjectInstructionsIsInvocationScoped(t *testing.T) {
	original := &agents.Agent{Name: "Hera", UserProfile: &agents.UserProfile{Instructions: "User rule."}}
	invocation := withProjectInstructions(original, "Research", "Project rules.", "Project sources.")
	if invocation == original || invocation.UserProfile == nil {
		t.Fatal("project routing did not create an invocation-scoped profile")
	}
	identity := agents.RuntimeContext(*invocation)
	ruleIndex := strings.Index(identity, "User rule.")
	projectIndex := strings.Index(identity, "Project rules.")
	sourceIndex := strings.Index(identity, "Project sources.")
	if ruleIndex < 0 || projectIndex < 0 || sourceIndex < 0 || !(ruleIndex < projectIndex && projectIndex < sourceIndex) {
		t.Fatalf("stream invocation context is missing the profile/project order: %q", identity)
	}
	if original.UserProfile.ProjectInstructions != "" || original.UserProfile.ProjectSourceIndex != "" {
		t.Fatal("project context was written back to the original agent profile")
	}
	if got := withProjectInstructions(original, "Research", " ", ""); got != original {
		t.Fatal("empty project context did not keep the original agent")
	}
}

func TestRouteStream_UnknownAgentPropagatesResolveError(t *testing.T) {
	pool := testPool(t)
	exec := newFakeStreamExecutor()
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(agentTable(t)))

	onEvent, _ := collectEvents()
	err := r.RouteStream(context.Background(), StreamRequest{AgentID: "nope", Prompt: "hi"}, onEvent)
	if !errors.Is(err, ErrUnknownAgent) {
		t.Fatalf("expected ErrUnknownAgent, got %v", err)
	}
}

func TestRouteStream_NonStreamingExecutorReturnsClearError(t *testing.T) {
	pool := testPool(t)
	exec := &fakeExecutor{} // does NOT implement StreamExecutor
	r := New(pool, exec, receipt.NewWriter(t.TempDir()))

	onEvent, _ := collectEvents()
	err := r.RouteStream(context.Background(), StreamRequest{Brand: "claude", Prompt: "hi"}, onEvent)
	if err == nil {
		t.Fatal("expected an error when the configured Executor doesn't support streaming")
	}
}

func TestRouteStream_ModelAppendsFlagAfterAgentExtraArgs(t *testing.T) {
	// resolveBrandAndArgs's doc: req.Args lands last in the merged slice, so
	// a per-message Model override wins over whatever --model an agent's
	// own static ExtraArgs already carries (CLI flag parsers take the last
	// occurrence of a repeated flag).
	pool := testPool(t)
	exec := newFakeStreamExecutor()
	exec.byAccount["claude-1"] = Result{ExitCode: 0}
	table := agentTable(t, agents.Agent{ID: "hades", Name: "Hades", Brand: "claude", ExtraArgs: []string{"--model", "haiku"}})
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(table))

	onEvent, _ := collectEvents()
	err := r.RouteStream(context.Background(), StreamRequest{AgentID: "hades", Prompt: "hi", Model: "opus"}, onEvent)
	if err != nil {
		t.Fatalf("RouteStream: %v", err)
	}

	want := append([]string{"--model", "haiku", "--model", "opus"}, claudeIsolation()...)
	if len(exec.lastArgs) != len(want) {
		t.Fatalf("args = %v, want %v", exec.lastArgs, want)
	}
	for i := range want {
		if exec.lastArgs[i] != want[i] {
			t.Fatalf("args = %v, want %v", exec.lastArgs, want)
		}
	}
}

func TestRouteStream_NoModelLeavesArgsUnchanged(t *testing.T) {
	pool := testPool(t)
	exec := newFakeStreamExecutor()
	exec.byAccount["claude-1"] = Result{ExitCode: 0}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()))

	onEvent, _ := collectEvents()
	err := r.RouteStream(context.Background(), StreamRequest{Brand: "claude", Prompt: "hi"}, onEvent)
	if err != nil {
		t.Fatalf("RouteStream: %v", err)
	}
	if len(exec.lastArgs) != 0 {
		t.Fatalf("args = %v, want empty (no Model set)", exec.lastArgs)
	}
}

func TestRouteStream_EffortUsesBrandCLIArguments(t *testing.T) {
	tests := []struct {
		brand  string
		effort string
		want   []string
	}{
		{brand: "claude", effort: "xhigh", want: []string{"--effort", "xhigh"}},
		{brand: "codex", effort: "ultra", want: []string{"-c", "model_reasoning_effort=ultra"}},
	}
	for _, tc := range tests {
		t.Run(tc.brand, func(t *testing.T) {
			pool := testPool(t)
			exec := newFakeStreamExecutor()
			exec.byAccount[tc.brand+"-1"] = Result{ExitCode: 0}
			r := New(pool, exec, receipt.NewWriter(t.TempDir()))

			if err := r.RouteStream(context.Background(), StreamRequest{Brand: tc.brand, Prompt: "hi", Effort: tc.effort}, func(StreamEvent) {}); err != nil {
				t.Fatalf("RouteStream: %v", err)
			}
			if len(exec.lastArgs) != len(tc.want) {
				t.Fatalf("args = %v, want %v", exec.lastArgs, tc.want)
			}
			for i := range tc.want {
				if exec.lastArgs[i] != tc.want[i] {
					t.Fatalf("args = %v, want %v", exec.lastArgs, tc.want)
				}
			}
		})
	}
}

func TestRouteStream_FastUsesBrandCLIArguments(t *testing.T) {
	tests := []struct {
		brand string
		want  []string
	}{
		{brand: "claude", want: []string{"--settings", `{"fastMode":true}`}},
		{brand: "codex", want: []string{"-c", "service_tier=priority"}},
	}
	for _, tc := range tests {
		t.Run(tc.brand, func(t *testing.T) {
			pool := testPool(t)
			exec := newFakeStreamExecutor()
			exec.byAccount[tc.brand+"-1"] = Result{ExitCode: 0}
			r := New(pool, exec, receipt.NewWriter(t.TempDir()))

			if err := r.RouteStream(context.Background(), StreamRequest{
				Brand: tc.brand, Prompt: "hi", Fast: true,
			}, func(StreamEvent) {}); err != nil {
				t.Fatalf("RouteStream: %v", err)
			}
			if len(exec.lastArgs) != len(tc.want) {
				t.Fatalf("args = %v, want %v", exec.lastArgs, tc.want)
			}
			for i := range tc.want {
				if exec.lastArgs[i] != tc.want[i] {
					t.Fatalf("args = %v, want %v", exec.lastArgs, tc.want)
				}
			}
		})
	}
}

func TestRouteStreamCodexApprovalBridgeAllowsRouterArgsAndRejectsOverrides(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // no personal skills to disable
	bridgeArgs := []string{
		"--ignore-user-config",
		"-c", `mcp_servers.amadeus.url="http://127.0.0.1:4242"`,
		"-c", `mcp_servers.amadeus.default_tools_approval_mode="approve"`,
	}
	cases := []struct {
		name      string
		extraArgs []string
		wantErr   bool
	}{
		{
			name:      "safe model and router settings",
			extraArgs: []string{"--model", "gpt-5", "-c", "model_reasoning_effort=high"},
		},
		{
			name:      "server override",
			extraArgs: []string{"-c", `mcp_servers.personal.url="http://127.0.0.1:4242"`}, wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pool := testPool(t)
			roster := agents.New()
			if err := roster.Add(agents.Agent{ID: "codex-agent", Name: "Codex agent", Brand: "codex", ExtraArgs: tc.extraArgs}); err != nil {
				t.Fatal(err)
			}
			exec := newFakeStreamExecutor()
			exec.eventsByAccount["codex-1"] = []StreamEvent{{Type: "done"}}
			exec.byAccount["codex-1"] = Result{ExitCode: 0}
			r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(roster), withTestCodexHome(t))
			err := r.RouteStream(context.Background(), StreamRequest{
				AgentID: "codex-agent", Prompt: "hi", Effort: "ultra", Fast: true,
				ApprovalBridge: true, BridgeArgs: bridgeArgs,
			}, func(StreamEvent) {})
			if tc.wantErr {
				if !errors.Is(err, ErrUnsafeCodexArgs) || len(exec.calls) != 0 {
					t.Fatalf("RouteStream = %v, calls=%v; want allowlist error before CLI", err, exec.calls)
				}
				return
			}
			if err != nil {
				t.Fatalf("RouteStream: %v", err)
			}
			want := []string{
				"--model", "gpt-5", "-c", "model_reasoning_effort=high",
				"-c", "model_reasoning_effort=ultra", "-c", "service_tier=priority",
			}
			want = append(want, bridgeArgs...)
			if !equalSlices(exec.lastArgs, want) {
				t.Fatalf("Codex args = %v, want sanitized router args plus bridge args %v", exec.lastArgs, want)
			}
		})
	}
}

func TestM10105SubmissionHasOneTypedAuthError(t *testing.T) {
	exec := newFakeStreamExecutor()
	exec.eventsByAccount["claude-1"] = []StreamEvent{{Type: "error", Terminal: true, Code: "authentication_failed", Message: "Authentication failed"}, {Type: "error", Terminal: true, Message: "Authentication failed"}}
	exec.errs["claude-1"] = errors.New("provider exited")
	r := New(testPool(t), exec, receipt.NewWriter(t.TempDir()))
	for i := 0; i < 2; i++ {
		onEvent, events := collectEvents()
		if err := r.RouteStream(context.Background(), StreamRequest{Brand: "claude", Prompt: "work"}, onEvent); err != nil {
			t.Fatal(err)
		}
		if len(*events) != 2 || (*events)[0].Code != "authentication_failed" || (*events)[1].Message != "provider exited" || !(*events)[1].Terminal {
			t.Fatalf("terminal errors=%+v", *events)
		}
	}
}

func TestM10105Fix2ErrorDedupePreservesRealFailures(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		exitErr     error
		exitCode    int
		want        []string
	}{
		{"warning-then-exec-error", `[{"type":"error","message":"hook trust warning"}]`, errors.New("provider exited"), 0, []string{"hook trust warning", "provider exited"}},
		{"warning-then-exit-code", `[{"type":"error","message":"hook trust warning"}]`, nil, 1, []string{"hook trust warning", "exit code 1"}},
		{"same-terminal-error", `[{"type":"error","message":"provider exited","terminal":true},{"type":"error","message":"provider exited","terminal":true}]`, errors.New("provider exited"), 0, []string{"provider exited"}},
		{"different-terminal-errors", `[{"type":"error","message":"first failure","terminal":true},{"type":"error","message":"second failure","terminal":true}]`, nil, 0, []string{"first failure", "second failure"}},
		{"same-message-warning-then-terminal", `[{"type":"error","message":"provider exited"},{"type":"error","message":"provider exited","terminal":true}]`, errors.New("provider exited"), 0, []string{"provider exited", "provider exited"}},
		{"repeated-warnings", `[{"type":"error","message":"warning"},{"type":"error","message":"warning"}]`, nil, 0, []string{"warning", "warning"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exec := newFakeStreamExecutor()
			var input []StreamEvent
			if err := json.Unmarshal([]byte(tc.input), &input); err != nil {
				t.Fatal(err)
			}
			exec.eventsByAccount["codex-1"] = input
			if tc.exitErr != nil {
				exec.errs["codex-1"] = tc.exitErr
			}
			exec.byAccount["codex-1"] = Result{ExitCode: tc.exitCode}
			r := New(testPool(t), exec, receipt.NewWriter(t.TempDir()), withTestCodexHome(t))
			onEvent, events := collectEvents()
			if err := r.RouteStream(context.Background(), StreamRequest{Brand: "codex", Prompt: "work"}, onEvent); err != nil {
				t.Fatal(err)
			}
			if len(*events) != len(tc.want) {
				t.Fatalf("events=%+v, want messages=%v", *events, tc.want)
			}
			for i, message := range tc.want {
				if (*events)[i].Message != message {
					t.Fatalf("event %d=%+v, want %q", i, (*events)[i], message)
				}
			}
		})
	}
}

func TestRouteStream_FailingCLIReasonSurvivesNoAvailableAccount(t *testing.T) {
	for _, wait := range []bool{false, true} {
		pool := testPool(t)
		exec := newFakeStreamExecutor()
		for _, a := range pool.List() {
			exec.byAccount[a.ID] = Result{ExitCode: 127, Stderr: "claude: command not found"}
		}
		r := New(pool, exec, receipt.NewWriter(t.TempDir()))

		onEvent, _ := collectEvents()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := r.RouteStream(ctx, StreamRequest{Brand: "claude", Prompt: "hi", WaitForAccount: wait}, onEvent)
		cancel()
		if !errors.Is(err, ErrNoAvailableAccount) {
			t.Fatalf("wait=%v: want ErrNoAvailableAccount, got %v", wait, err)
		}
		if !strings.Contains(err.Error(), "exit code 127") || !strings.Contains(err.Error(), "command not found") {
			t.Fatalf("wait=%v: the underlying failure is missing from %q", wait, err.Error())
		}
	}
}

func TestRouteStream_RateLimitOnlyStaysTheBareSentinel(t *testing.T) {
	pool := emptyPool(t)
	r := New(pool, newFakeStreamExecutor(), receipt.NewWriter(t.TempDir()))
	onEvent, _ := collectEvents()
	err := r.RouteStream(context.Background(), StreamRequest{Brand: "claude", Prompt: "hi"}, onEvent)
	if err != ErrNoAvailableAccount {
		t.Fatalf("want the bare sentinel, got %v", err)
	}
}
