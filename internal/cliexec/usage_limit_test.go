package cliexec

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

// L1: a bridged turn that hits a usage limit ends with ONE structured error,
// whatever the CLI's wording, exit code or the usage service knows; a turn
// that is not a limit streams exactly what it did before. Real executor, fake
// CLI scripts, real router.

// limitFixture is a pool of two Claude accounts and one Codex account whose
// commands are the given scripts' bodies (printed JSONL lines and an exit
// code), and a router over the real executor.
type limitFixture struct {
	router   *router.Router
	receipts string
}

func writeLimitScript(t *testing.T, dir, name string, lines []string, exit int) string {
	t.Helper()
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	for _, line := range lines {
		b.WriteString("printf '%s\\n' '" + strings.ReplaceAll(line, "'", `'"'"'`) + "'\n")
	}
	fmt.Fprintf(&b, "exit %d\n", exit)
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(b.String()), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func newLimitFixture(t *testing.T, claude []string, claudeExit int, codex []string, codexExit int, opts ...router.Option) *limitFixture {
	t.Helper()
	dir := t.TempDir()
	claudeCmd := writeLimitScript(t, dir, "fake-claude", claude, claudeExit)
	okCmd := writeLimitScript(t, dir, "fake-claude-ok", []string{`{"type":"result","result":"ok","session_id":"s2"}`}, 0)
	codexCmd := writeLimitScript(t, dir, "fake-codex", codex, codexExit)
	var dirs []string
	for _, id := range []string{"claude-1", "claude-2", "codex-1"} {
		d := filepath.Join(dir, id)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		dirs = append(dirs, d)
	}
	content := fmt.Sprintf(`
accounts:
  - id: claude-1
    brand: claude
    config_env: CLAUDE_CONFIG_DIR
    config_path: %s
    command: %s
    active: true
  - id: claude-2
    brand: claude
    config_env: CLAUDE_CONFIG_DIR
    config_path: %s
    command: %s
    active: true
  - id: codex-1
    brand: codex
    config_env: CODEX_HOME
    config_path: %s
    command: %s
    active: true
`, dirs[0], claudeCmd, dirs[1], okCmd, dirs[2], codexCmd)
	path := filepath.Join(dir, "accounts.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	pool, err := accounts.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	receipts := t.TempDir()
	return &limitFixture{router: router.New(pool, New(dir), receipt.NewWriter(receipts), opts...), receipts: receipts}
}

func (f *limitFixture) route(t *testing.T, brand, account string) []router.StreamEvent {
	t.Helper()
	var events []router.StreamEvent
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	err := f.router.RouteStream(ctx, router.StreamRequest{Brand: brand, AccountID: account, Prompt: "iş"}, func(e router.StreamEvent) {
		events = append(events, e)
	})
	if err != nil {
		t.Fatalf("RouteStream: %v", err)
	}
	return events
}

func errorsOf(events []router.StreamEvent) []router.StreamEvent {
	var out []router.StreamEvent
	for _, e := range events {
		if e.Type == "error" {
			out = append(out, e)
		}
	}
	return out
}

func (f *limitFixture) cooling(account string) bool {
	_, ok := f.router.AccountCooldown(account)
	return ok
}

func (f *limitFixture) lastReceipt(t *testing.T) receipt.Receipt {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(f.receipts, "*.jsonl"))
	var last receipt.Receipt
	for _, name := range files {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			if line != "" && json.Unmarshal([]byte(line), &last) != nil {
				t.Fatalf("receipt %q", line)
			}
		}
	}
	return last
}

func claudeResultError(text string) string {
	b, _ := json.Marshal(map[string]any{"type": "result", "is_error": true, "subtype": "error", "session_id": "s1", "result": text})
	return string(b)
}

const claudeInit = `{"type":"system","subtype":"init","session_id":"s1"}`

// assertOneLimit checks the turn's errors are one usage limit error with the
// CLI's text.
func assertOneLimit(t *testing.T, events []router.StreamEvent, message string) router.StreamEvent {
	t.Helper()
	errs := errorsOf(events)
	if len(errs) != 1 {
		t.Fatalf("errors %+v, want one", errs)
	}
	e := errs[0]
	if !e.Terminal || e.Code != router.CodeUsageLimit || e.Message != message || e.Brand == "" || e.Account == "" || e.ErrorClass == "" {
		t.Fatalf("limit error %+v", e)
	}
	for _, other := range events {
		if strings.Contains(other.Message, "mid-stream") || strings.HasPrefix(other.Message, "exit code") {
			t.Fatalf("second error %+v", other)
		}
	}
	return e
}

// (1A) The confirmed Claude wording with a non-zero exit: one error, the
// reset read from the text (its zone given), the five-hour window, and the
// other Claude account usable.
func TestUsageLimitClaudeSessionLimit(t *testing.T) {
	msg := "You've hit your session limit · resets 1am (Europe/Istanbul)"
	f := newLimitFixture(t, []string{claudeInit, claudeResultError(msg)}, 1, nil, 0)
	before := time.Now()
	e := assertOneLimit(t, f.route(t, "claude", "claude-1"), msg)
	if e.RetrySource != router.RetrySourceProvider || e.LimitWindow != "five_hour" || e.Account != "claude-1" || e.Brand != "claude" ||
		e.ErrorClass != "rate_limited" || e.HasFallback == nil || !*e.HasFallback {
		t.Fatalf("limit %+v", e)
	}
	ist, _ := time.LoadLocation("Europe/Istanbul")
	at := e.RetryAt.In(ist)
	if at.Hour() != 1 || at.Minute() != 0 || !e.RetryAt.After(before) || e.RetryAt.Sub(before) > 24*time.Hour {
		t.Fatalf("retry_at %v", e.RetryAt)
	}
	if !f.cooling("claude-1") || f.lastReceipt(t).Result != receipt.ResultRateLimited {
		t.Fatalf("cooldown %v receipt %+v", f.cooling("claude-1"), f.lastReceipt(t))
	}
	// The wire carries the fields, and RetryAt as RFC 3339.
	raw, _ := json.Marshal(e)
	for _, k := range []string{`"code":"usage_limit"`, `"retry_source":"provider"`, `"limit_window":"five_hour"`, `"has_fallback":true`, `"account":"claude-1"`} {
		if !strings.Contains(string(raw), k) {
			t.Fatalf("wire %s lacks %s", raw, k)
		}
	}
}

// (1A) An epoch in the CLI's text is the provider's exact reset.
func TestUsageLimitClaudeEpoch(t *testing.T) {
	reset := time.Now().Add(3 * time.Hour).Truncate(time.Second).UTC()
	msg := fmt.Sprintf("Claude AI usage limit reached|%d", reset.Unix())
	f := newLimitFixture(t, []string{claudeInit, claudeResultError(msg)}, 1, nil, 0)
	e := assertOneLimit(t, f.route(t, "claude", "claude-1"), msg)
	if e.RetrySource != router.RetrySourceProvider || !e.RetryAt.Equal(reset) {
		t.Fatalf("limit %+v", e)
	}
}

// (1A, structured signal) An assistant line the CLI typed "rate_limit" is the
// CLI's report: still one error, and the turn is a limit even without the
// detector's words in it.
func TestUsageLimitClaudeTypedAssistantLine(t *testing.T) {
	line := `{"type":"assistant","error":"rate_limit","message":{"role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"Limit doldu, sonra dene"}]}}`
	f := newLimitFixture(t, []string{claudeInit, line, claudeResultError("Limit doldu, sonra dene")}, 1, nil, 0)
	events := f.route(t, "claude", "claude-1")
	e := assertOneLimit(t, events, "Limit doldu, sonra dene")
	if e.RetrySource != router.RetrySourceEstimate || e.RetryAt.IsZero() {
		t.Fatalf("limit %+v", e)
	}
}

// (1B) Wording the detector used to miss ("weekly limit", "usage limit"): one
// structured error instead of the CLI's line plus "exit code 1", and now a
// cooldown. With nothing else known the reset is the cooldown's estimate.
func TestUsageLimitClaudeWeeklyAndUsage(t *testing.T) {
	for msg, window := range map[string]string{
		"You've hit your weekly limit":        "weekly",
		"You've reached your usage limit.":    "",
		"You've hit your org's monthly usage": "",
	} {
		t.Run(msg, func(t *testing.T) {
			f := newLimitFixture(t, []string{claudeInit, claudeResultError(msg)}, 1, nil, 0)
			events := f.route(t, "claude", "claude-1")
			if !router.MentionsUsageLimit(msg) {
				// Not limit wording: the turn is an ordinary failure.
				if got := errorsOf(events); len(got) != 2 || got[0].Code != "" || got[1].Message != "exit code 1" || f.cooling("claude-1") {
					t.Fatalf("errors %+v", got)
				}
				return
			}
			e := assertOneLimit(t, events, msg)
			if e.RetrySource != router.RetrySourceEstimate || e.LimitWindow != window {
				t.Fatalf("limit %+v", e)
			}
			until, ok := f.router.AccountCooldown("claude-1")
			if !ok || !e.RetryAt.Equal(until) {
				t.Fatalf("retry_at %v, cooldown %v %v", e.RetryAt, until, ok)
			}
		})
	}
}

// (1C) The CLI reports the limit and exits 0: one structured error, a
// cooldown, a rate_limited receipt.
func TestUsageLimitClaudeExitZero(t *testing.T) {
	msg := "You've hit your usage limit"
	f := newLimitFixture(t, []string{claudeInit, claudeResultError(msg)}, 0, nil, 0)
	assertOneLimit(t, f.route(t, "claude", "claude-1"), msg)
	if !f.cooling("claude-1") || f.lastReceipt(t).Result != receipt.ResultRateLimited {
		t.Fatal("exit 0 limit not recorded as one")
	}
}

// (1) A failure that is not a limit streams what it did before: the CLI's
// error, then the router's exit line; no code, no cooldown.
func TestUsageLimitOtherFailureUnchanged(t *testing.T) {
	f := newLimitFixture(t, []string{claudeInit, `{"type":"assistant","message":{"content":[{"type":"text","text":"yarım"}]}}`, claudeResultError("Something broke")}, 1, nil, 0)
	events := f.route(t, "claude", "claude-1")
	var got []string
	for _, e := range events {
		got = append(got, e.Type+":"+e.Message+e.Delta+":"+e.Code)
	}
	if strings.Join(got, "|") != "session::|text:yarım:|error:Something broke:|error:exit code 1:" {
		t.Fatalf("events %q", got)
	}
	if f.cooling("claude-1") {
		t.Fatal("cooling after a non-limit failure")
	}
}

// (2) "429" and "quota" in the model's reply or a tool's output are not a
// limit: neither in a turn that succeeds nor in one that fails otherwise.
// Before L1 the failing one was a limit (the detector read the reply too).
func TestUsageLimitNotFromModelOrToolText(t *testing.T) {
	reply := `{"type":"assistant","message":{"content":[{"type":"text","text":"API 429 döndü, quota aşıldı diyor; rate limit kodunu düzelttim"}]}}`
	tool := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"curl x"}}]}}`
	result := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"HTTP 429 Too Many Requests: quota exceeded"}]}}`
	done := `{"type":"result","result":"ok","session_id":"s1"}`
	for name, tc := range map[string]struct {
		lines []string
		exit  int
		want  string
	}{
		"success": {[]string{claudeInit, tool, result, reply, done}, 0, "done"},
		"failure": {[]string{claudeInit, tool, result, reply, claudeResultError("boom")}, 1, "boom|exit code 1"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLimitFixture(t, tc.lines, tc.exit, nil, 0)
			events := f.route(t, "claude", "claude-1")
			var ends []string
			for _, e := range events {
				switch {
				case e.Type == "done":
					ends = append(ends, "done")
				case e.Type == "error":
					if e.Code != "" {
						t.Fatalf("coded %+v", e)
					}
					ends = append(ends, e.Message)
				}
			}
			if strings.Join(ends, "|") != tc.want || f.cooling("claude-1") {
				t.Fatalf("ends %q, cooling %v", ends, f.cooling("claude-1"))
			}
		})
	}
}

// (4) The usage service knows the account's full window: its reset and kind
// win over the cooldown estimate (an epoch in the text still wins over it).
func TestUsageLimitUsageWindow(t *testing.T) {
	resets := time.Now().Add(26 * time.Hour).Truncate(time.Second)
	lookup := router.WithUsageWindows(func(a accounts.Account) (string, time.Time, bool) {
		if a.ID == "claude-1" || a.ID == "codex-1" {
			kind := "weekly"
			if a.Brand == "codex" {
				kind = "secondary"
			}
			return kind, resets, true
		}
		return "", time.Time{}, false
	})
	t.Run("claude", func(t *testing.T) {
		f := newLimitFixture(t, []string{claudeInit, claudeResultError("You've hit your usage limit")}, 1, nil, 0, lookup)
		e := assertOneLimit(t, f.route(t, "claude", "claude-1"), "You've hit your usage limit")
		if e.RetrySource != router.RetrySourceUsageWindow || !e.RetryAt.Equal(resets) || e.LimitWindow != "weekly" {
			t.Fatalf("limit %+v", e)
		}
	})
	t.Run("none", func(t *testing.T) {
		none := router.WithUsageWindows(func(accounts.Account) (string, time.Time, bool) { return "", time.Time{}, false })
		f := newLimitFixture(t, []string{claudeInit, claudeResultError("You've hit your usage limit")}, 1, nil, 0, none)
		e := assertOneLimit(t, f.route(t, "claude", "claude-1"), "You've hit your usage limit")
		if e.RetrySource != router.RetrySourceEstimate {
			t.Fatalf("limit %+v", e)
		}
	})
	t.Run("codex", func(t *testing.T) {
		msg := "You've hit your usage limit. Try again later."
		lines := []string{`{"type":"thread.started","thread_id":"th1"}`, `{"type":"error","message":"` + msg + `"}`, `{"type":"turn.failed","error":{"message":"` + msg + `"}}`}
		f := newLimitFixture(t, nil, 0, lines, 1, lookup)
		e := assertOneLimit(t, f.route(t, "codex", "codex-1"), msg)
		if e.RetrySource != router.RetrySourceUsageWindow || e.LimitWindow != "secondary" || e.Brand != "codex" || e.HasFallback == nil || *e.HasFallback {
			t.Fatalf("limit %+v", e)
		}
	})
}

// (3) Codex: a top-level error / turn.failed line used to be dropped with its
// text; a failure that is not a limit now says why, and a limit is the one
// structured error.
func TestUsageLimitCodexErrorLines(t *testing.T) {
	t.Run("not a limit", func(t *testing.T) {
		f := newLimitFixture(t, nil, 0, []string{`{"type":"thread.started","thread_id":"th1"}`, `{"type":"turn.failed","error":{"message":"API Error"}}`}, 1)
		got := errorsOf(f.route(t, "codex", "codex-1"))
		if len(got) != 2 || got[0].Message != "API Error" || !got[0].Terminal || got[0].Code != "" || got[1].Message != "exit code 1" {
			t.Fatalf("errors %+v", got)
		}
	})
	t.Run("limit", func(t *testing.T) {
		msg := "You've hit your usage limit."
		f := newLimitFixture(t, nil, 0, []string{`{"type":"thread.started","thread_id":"th1"}`, `{"type":"error","message":"` + msg + `"}`, `{"type":"turn.failed","error":{"message":"` + msg + `"}}`}, 1)
		e := assertOneLimit(t, f.route(t, "codex", "codex-1"), msg)
		if e.RetrySource != router.RetrySourceEstimate || !f.cooling("codex-1") {
			t.Fatalf("limit %+v", e)
		}
	})
	t.Run("stderr only", func(t *testing.T) {
		// The fake prints nothing about the limit on stdout but some text; a
		// CLI that says it only on stderr still gets one structured error,
		// with that line.
		script := filepath.Join(t.TempDir(), "codex-stderr")
		body := "#!/bin/sh\nprintf '%s\\n' '{\"type\":\"thread.started\",\"thread_id\":\"th1\"}' '{\"type\":\"item.completed\",\"item\":{\"id\":\"i1\",\"type\":\"agent_message\",\"text\":\"başladım\"}}'\necho 'ERROR: rate limit reached for this account' >&2\nexit 1\n"
		if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
		f := newLimitFixtureCodexCommand(t, script)
		e := assertOneLimit(t, f.route(t, "codex", "codex-1"), "ERROR: rate limit reached for this account")
		if e.Code != router.CodeUsageLimit {
			t.Fatalf("limit %+v", e)
		}
	})
}

// (3, fix 1) Codex's top-level error and a turn.failed with other words are
// one failure: a limit folds both into exactly one terminal error carrying
// the limit's text; the same lines without a limit stream as before, in
// order, before the router's exit line.
func TestUsageLimitCodexErrorThenDifferentTurnFailed(t *testing.T) {
	started := `{"type":"thread.started","thread_id":"th1"}`
	t.Run("limit", func(t *testing.T) {
		msg := "You've hit your usage limit. Try again later."
		f := newLimitFixture(t, nil, 0, []string{started, `{"type":"error","message":"` + msg + `"}`, `{"type":"turn.failed","error":{"message":"Turn failed"}}`}, 1)
		events := f.route(t, "codex", "codex-1")
		var terminal []router.StreamEvent
		for _, e := range events {
			if e.Type == "error" && e.Terminal {
				terminal = append(terminal, e)
			}
		}
		if len(terminal) != 1 || terminal[0].Code != router.CodeUsageLimit || terminal[0].Message != msg {
			t.Fatalf("terminal errors %+v", terminal)
		}
		assertOneLimit(t, events, msg)
	})
	t.Run("limit text second", func(t *testing.T) {
		msg := "You've hit your usage limit."
		f := newLimitFixture(t, nil, 0, []string{started, `{"type":"error","message":"stream disconnected"}`, `{"type":"turn.failed","error":{"message":"` + msg + `"}}`}, 1)
		assertOneLimit(t, f.route(t, "codex", "codex-1"), msg)
	})
	t.Run("not a limit", func(t *testing.T) {
		f := newLimitFixture(t, nil, 0, []string{started, `{"type":"error","message":"API Error"}`, `{"type":"turn.failed","error":{"message":"Turn failed"}}`}, 1)
		var got []string
		for _, e := range errorsOf(f.route(t, "codex", "codex-1")) {
			if e.Code != "" {
				t.Fatalf("coded %+v", e)
			}
			got = append(got, e.Message)
		}
		if strings.Join(got, "|") != "API Error|Turn failed|exit code 1" || f.cooling("codex-1") {
			t.Fatalf("errors %q", got)
		}
	})
}

func newLimitFixtureCodexCommand(t *testing.T, command string) *limitFixture {
	t.Helper()
	dir := t.TempDir()
	home := filepath.Join(dir, "codex-1")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "accounts.yaml")
	content := fmt.Sprintf("accounts:\n  - id: codex-1\n    brand: codex\n    config_env: CODEX_HOME\n    config_path: %s\n    command: %s\n    active: true\n", home, command)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	pool, err := accounts.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	receipts := t.TempDir()
	return &limitFixture{router: router.New(pool, New(dir), receipt.NewWriter(receipts)), receipts: receipts}
}

func TestCodexParserErrorLines(t *testing.T) {
	p := NewCodexStreamParser()
	if got := p.Parse(`{"type":"error","message":"boom"}`); len(got) != 1 || got[0].Type != "error" || !got[0].Terminal || got[0].Message != "boom" {
		t.Fatalf("error line %+v", got)
	}
	// The turn.failed that repeats it is the same failure.
	if got := p.Parse(`{"type":"turn.failed","error":{"message":"boom"}}`); len(got) != 0 {
		t.Fatalf("repeat %+v", got)
	}
	if got := p.Parse(`{"type":"turn.failed","error":{"message":"other"}}`); len(got) != 1 || got[0].Message != "other" {
		t.Fatalf("turn.failed %+v", got)
	}
	// A shape that differs is skipped, not a crash, and other lines still parse.
	if got := p.Parse(`{"type":"error","message":{"x":1}}`); len(got) != 0 {
		t.Fatalf("odd shape %+v", got)
	}
	if got := p.Parse(`{"type":"thread.started","thread_id":"th"}`); len(got) != 1 || got[0].CLISessionID != "th" {
		t.Fatalf("thread %+v", got)
	}
}
