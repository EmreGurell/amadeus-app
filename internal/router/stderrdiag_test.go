package router

import (
	"bytes"
	"context"
	"log"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/receipt"
)

func TestStderrDiagMasksCredentials(t *testing.T) {
	cases := []struct {
		name   string
		in     string
		secret string
	}{
		{"anthropic key", "auth failed for sk-ant-api03-AAAABBBBCCCCDDDD", "sk-ant-api03-AAAABBBBCCCCDDDD"},
		{"github token", "remote: ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZ012345 rejected", "ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZ012345"},
		{"jwt", "token eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NSJ9.c2lnbmF0dXJl expired", "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NSJ9.c2lnbmF0dXJl"},
		{"bearer header", "Authorization: Bearer abcdef0123456789xyz", "abcdef0123456789xyz"},
		{"env dump", `CLAUDE_API_KEY=hunter2hunter2 not accepted`, "hunter2hunter2"},
		{"json body", `{"access_token":"ya29.aVeryLongValue","expires_in":3600}`, "ya29.aVeryLongValue"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := stderrDiag(c.in)
			if strings.Contains(got, c.secret) {
				t.Fatalf("stderrDiag(%q) = %q, still contains the credential", c.in, got)
			}
			if !strings.Contains(got, redactedMark) {
				t.Fatalf("stderrDiag(%q) = %q, want it to show something was hidden", c.in, got)
			}
		})
	}
}

// Found in review: the value pattern stopped at the first space or quote, so
// everything after it stayed in the clear, and anything shorter than four
// characters was never masked at all. Values below are obvious placeholders,
// never real credentials.
func TestStderrDiagMasksWholeQuotedAndShortValues(t *testing.T) {
	cases := []struct {
		name  string
		in    string
		leaks []string // substrings that must not survive
		keeps []string // diagnosis that must survive
	}{
		{
			name:  "spaces inside a quoted value",
			in:    `config error: password="alpha beta gamma" rejected`,
			leaks: []string{"alpha", "beta", "gamma"},
			keeps: []string{"config error", "password=", "rejected"},
		},
		{
			name:  "escaped quote inside a JSON value",
			in:    `{"api_key":"aa\"bb cc","model":"opus"}`,
			leaks: []string{"aa", "bb", "cc"},
			keeps: []string{`"model":"opus"`},
		},
		{
			name:  "single-quoted TOML value",
			in:    `auth_token = 'one two three'`,
			leaks: []string{"one", "two", "three"},
			keeps: []string{"auth_token"},
		},
		{
			name:  "short unquoted value",
			in:    `token=abc rejected`,
			leaks: []string{"abc"},
			keeps: []string{"token=", "rejected"},
		},
		{
			name:  "single character value",
			in:    `secret: x`,
			leaks: []string{": x"},
			keeps: []string{"secret"},
		},
		{
			name:  "unterminated quoted value",
			in:    "password=\"alpha beta\nnext line is fine",
			leaks: []string{"alpha", "beta"},
			keeps: []string{"next line is fine"},
		},
		{
			name:  "unterminated at end of input",
			in:    `password="alpha beta`,
			leaks: []string{"alpha", "beta"},
			keeps: []string{"password="},
		},
		{
			name:  "quoted field name",
			in:    `{"access_token": "aa bb", "expires_in": 3600}`,
			leaks: []string{"aa bb"},
			keeps: []string{"expires_in"},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := stderrDiag(c.in)
			for _, leak := range c.leaks {
				if strings.Contains(got, leak) {
					t.Errorf("stderrDiag(%q) = %q, still leaks %q", c.in, got, leak)
				}
			}
			for _, keep := range c.keeps {
				if !strings.Contains(got, keep) {
					t.Errorf("stderrDiag(%q) = %q, lost the diagnosis %q", c.in, got, keep)
				}
			}
			if !strings.Contains(got, redactedMark) {
				t.Errorf("stderrDiag(%q) = %q, want it to show something was hidden", c.in, got)
			}
		})
	}
}

// Masking is applied once and stays applied - a second pass must not start
// eating the mark itself or the text around it.
func TestStderrDiagIsStable(t *testing.T) {
	in := `password="alpha beta" and token=xy`
	once := stderrDiag(in)
	if twice := stderrDiag(once); twice != once {
		t.Fatalf("stderrDiag not stable:\n first: %q\nsecond: %q", once, twice)
	}
}

// Masking must not eat the diagnosis: the reason the run failed has to
// survive, otherwise the receipt is no more useful than a bare exit code.
func TestStderrDiagKeepsTheMessage(t *testing.T) {
	got := stderrDiag("Error: CODEX_HOME points to /srv/nope, but that path does not exist")
	if !strings.Contains(got, "does not exist") || !strings.Contains(got, "/srv/nope") {
		t.Fatalf("stderrDiag = %q, want the real error text preserved", got)
	}
	if stderrDiag("   \n  ") != "" {
		t.Errorf("blank stderr should produce no diagnostic")
	}
}

func TestStderrDiagCapsLength(t *testing.T) {
	got := stderrDiag(strings.Repeat("ç", 5000)) // multi-byte on purpose
	if len(got) > maxStderrDiag+64 {
		t.Fatalf("len = %d, want it capped near %d", len(got), maxStderrDiag)
	}
	if !strings.Contains(got, "truncated") {
		t.Fatalf("got %q, want it to say it was truncated", got)
	}
}

// The blocking path used to record nothing but an exit code - the live
// 2026-09-04 incident took several rounds to diagnose because of it.
func TestRouteRecordsMaskedStderrOnNonZeroExit(t *testing.T) {
	pool := testPool(t)
	exec := &fakeExecutor{byAccount: map[string]Result{
		"claude-1": {Stdout: "", Stderr: "Invalid API key sk-ant-api03-SECRETSECRETSECRET provided", ExitCode: 1},
	}}
	receiptDir := t.TempDir()
	r := New(pool, exec, receipt.NewWriter(receiptDir))

	if _, err := r.Route(context.Background(), Request{Brand: "claude", Prompt: "hi"}); err != nil {
		t.Fatalf("Route: %v", err)
	}

	receipts := readReceiptLines(t, receiptDir)
	if len(receipts) != 1 {
		t.Fatalf("receipts = %d, want 1", len(receipts))
	}
	msg := receipts[0].ErrorMessage
	if !strings.Contains(msg, "exit code 1") || !strings.Contains(msg, "Invalid API key") {
		t.Fatalf("ErrorMessage = %q, want the exit code and the CLI's own reason", msg)
	}
	if strings.Contains(msg, "SECRETSECRETSECRET") {
		t.Fatalf("ErrorMessage = %q, leaked the credential", msg)
	}
}

// The streamed path sends the diagnostic to the CLIENT as well as to the
// receipt, so both have to be masked - it used to forward stderr raw.
func TestRouteStreamMasksStderrInEventAndReceipt(t *testing.T) {
	pool := testPool(t)
	exec := newFakeStreamExecutor()
	exec.eventsByAccount["claude-1"] = []StreamEvent{{Type: "text", Delta: "partial"}}
	exec.byAccount["claude-1"] = Result{
		ExitCode: 1,
		Stderr:   `login failed: password="alpha beta gamma" and token=xy`,
	}
	receiptDir := t.TempDir()
	r := New(pool, exec, receipt.NewWriter(receiptDir))

	onEvent, got := collectEvents()
	if err := r.RouteStream(context.Background(), StreamRequest{Brand: "claude", Prompt: "hi"}, onEvent); err != nil {
		t.Fatalf("RouteStream: %v", err)
	}

	if len(*got) != 2 || (*got)[1].Type != "error" {
		t.Fatalf("unexpected event sequence: %+v", *got)
	}
	receipts := readReceiptLines(t, receiptDir)
	if len(receipts) != 1 {
		t.Fatalf("receipts = %d, want 1", len(receipts))
	}

	for name, msg := range map[string]string{
		"client event": (*got)[1].Message,
		"receipt":      receipts[0].ErrorMessage,
	} {
		for _, leak := range []string{"alpha", "beta", "gamma", "xy"} {
			if strings.Contains(msg, leak) {
				t.Errorf("%s = %q, leaks %q", name, msg, leak)
			}
		}
		if !strings.Contains(msg, "exit code 1") || !strings.Contains(msg, "login failed") {
			t.Errorf("%s = %q, want the exit code and the CLI's own reason", name, msg)
		}
	}
}

// The blocking receipt gets the same treatment for the same shapes.
func TestRouteReceiptMasksQuotedAndShortSecrets(t *testing.T) {
	pool := testPool(t)
	exec := &fakeExecutor{byAccount: map[string]Result{
		"claude-1": {ExitCode: 1, Stderr: `auth: secret = "one two three", pin=7`},
	}}
	receiptDir := t.TempDir()
	r := New(pool, exec, receipt.NewWriter(receiptDir))

	if _, err := r.Route(context.Background(), Request{Brand: "claude", Prompt: "hi"}); err != nil {
		t.Fatalf("Route: %v", err)
	}

	msg := readReceiptLines(t, receiptDir)[0].ErrorMessage
	for _, leak := range []string{"one", "two", "three"} {
		if strings.Contains(msg, leak) {
			t.Errorf("ErrorMessage = %q, leaks %q", msg, leak)
		}
	}
	if !strings.Contains(msg, "auth:") || !strings.Contains(msg, "secret") {
		t.Errorf("ErrorMessage = %q, want the failing field still named", msg)
	}
}

func TestDiagnosticsMaskProfileBeforeTruncationAcrossRoutes(t *testing.T) {
	profile := agents.UserProfile{
		FullName:        "FQ7",
		Nickname:        "NK4",
		WorkDescription: "WD2",
		Instructions:    "Long instruction fingerprint " + strings.Repeat("instruction-fragment-", 60),
	}
	profiles := agents.NewUserProfileStore(filepath.Join(t.TempDir(), "user-profile.json"))
	if err := profiles.Save(profile); err != nil {
		t.Fatalf("Save(profile): %v", err)
	}
	stderr := "full_name=" + profile.FullName +
		" nickname=" + profile.Nickname +
		" work_description=" + profile.WorkDescription +
		" instructions=" + profile.Instructions + strings.Repeat(" harmless output", 100)
	if len(stderr) <= maxStderrDiag {
		t.Fatalf("test stderr length = %d, want more than %d", len(stderr), maxStderrDiag)
	}

	var logs bytes.Buffer
	previousLogOutput := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previousLogOutput) })

	blockingReceiptDir := t.TempDir()
	blocking := New(testPool(t), &fakeExecutor{byAccount: map[string]Result{
		"claude-1": {ExitCode: 1, Stderr: stderr},
	}}, receipt.NewWriter(blockingReceiptDir), WithUserProfileStore(profiles))
	response, err := blocking.Route(context.Background(), Request{Brand: "claude", Prompt: "hi"})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	blockingReceipts := readReceiptLines(t, blockingReceiptDir)
	if len(blockingReceipts) != 1 {
		t.Fatalf("blocking receipts = %d, want 1", len(blockingReceipts))
	}
	if response.Diagnostic != blockingReceipts[0].ErrorMessage {
		t.Fatal("blocking response and receipt diagnostics differ")
	}

	streamReceiptDir := t.TempDir()
	streamExec := newFakeStreamExecutor()
	streamExec.eventsByAccount["claude-1"] = []StreamEvent{{Type: "text", Delta: "partial"}}
	streamExec.byAccount["claude-1"] = Result{ExitCode: 1, Stderr: stderr}
	streaming := New(testPool(t), streamExec, receipt.NewWriter(streamReceiptDir), WithUserProfileStore(profiles))
	onEvent, events := collectEvents()
	if err := streaming.RouteStream(context.Background(), StreamRequest{Brand: "claude", Prompt: "hi"}, onEvent); err != nil {
		t.Fatalf("RouteStream: %v", err)
	}
	streamReceipts := readReceiptLines(t, streamReceiptDir)
	if len(streamReceipts) != 1 {
		t.Fatalf("stream receipts = %d, want 1", len(streamReceipts))
	}
	if len(*events) != 2 || (*events)[1].Type != "error" {
		t.Fatalf("unexpected stream event sequence: %+v", *events)
	}
	if (*events)[1].Message != streamReceipts[0].ErrorMessage {
		t.Fatal("stream error event and receipt diagnostics differ")
	}
	if response.Diagnostic != streamReceipts[0].ErrorMessage {
		t.Fatal("blocking and stream diagnostics differ")
	}

	privateText := []string{
		profile.FullName,
		profile.Nickname,
		profile.WorkDescription,
		profile.Instructions[:64],
	}
	surfaces := map[string]string{
		"blocking response": response.Diagnostic,
		"blocking receipt":  blockingReceipts[0].ErrorMessage,
		"stream event":      (*events)[1].Message,
		"stream receipt":    streamReceipts[0].ErrorMessage,
		"logs":              logs.String(),
	}
	for name, surface := range surfaces {
		for _, private := range privateText {
			if strings.Contains(surface, private) {
				t.Errorf("%s contains profile text", name)
			}
		}
		if !strings.Contains(surface, "[user profile]") {
			t.Errorf("%s is missing the profile redaction marker", name)
		}
	}
	if !strings.Contains(response.Diagnostic, "truncated") {
		t.Error("diagnostic is missing the stderr truncation marker")
	}
	if strings.Count(logs.String(), response.Diagnostic) != 2 {
		t.Error("expected both routes to log the shared masked diagnostic")
	}
}

func TestStreamProjectIdentityIsRedactedFromLogsAndReceipts(t *testing.T) {
	projectName := "ProjectNameFingerprint"
	projectInstructions := "Project instructions fingerprint"
	receiptDir := t.TempDir()
	var logs bytes.Buffer
	previousLogOutput := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previousLogOutput) })

	exec := newFakeStreamExecutor()
	exec.byAccount["claude-1"] = Result{
		ExitCode: 1,
		Stderr:   "project_name=" + projectName + " project_instructions=" + projectInstructions,
	}
	r := New(testPool(t), exec, receipt.NewWriter(receiptDir))
	err := r.RouteStream(context.Background(), StreamRequest{
		Brand: "claude", ProjectName: projectName, ProjectInstructions: projectInstructions,
	}, func(StreamEvent) {})

	receipts := readReceiptLines(t, receiptDir)
	if len(receipts) == 0 {
		t.Fatalf("stream failure receipt was not written: %v", err)
	}
	surfaces := []string{logs.String()}
	for _, rec := range receipts {
		surfaces = append(surfaces, rec.ErrorMessage)
	}
	for _, surface := range surfaces {
		for _, raw := range []string{projectName, projectInstructions} {
			if strings.Contains(surface, raw) {
				t.Errorf("diagnostic surface contains project identity field %q", raw)
			}
		}
	}
}

// A clean run stays clean: no diagnostic is invented for exit code 0.
func TestRouteLeavesSuccessfulReceiptsWithoutDiagnostics(t *testing.T) {
	pool := testPool(t)
	exec := &fakeExecutor{byAccount: map[string]Result{
		"claude-1": {Stdout: "hi", Stderr: "some harmless warning", ExitCode: 0},
	}}
	receiptDir := t.TempDir()
	r := New(pool, exec, receipt.NewWriter(receiptDir))

	if _, err := r.Route(context.Background(), Request{Brand: "claude", Prompt: "hi"}); err != nil {
		t.Fatalf("Route: %v", err)
	}
	receipts := readReceiptLines(t, receiptDir)
	if len(receipts) != 1 || receipts[0].ErrorMessage != "" {
		t.Fatalf("ErrorMessage = %q, want empty on a clean run", receipts[0].ErrorMessage)
	}
}
