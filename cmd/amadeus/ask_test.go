package main

import (
	"bufio"
	"context"
	"strings"
	"testing"
	"time"

	"amadeus/internal/harness/approval"
)

func newAsker(input string) (*terminalAsker, *strings.Builder) {
	var out strings.Builder
	return newTerminalAsker(bufio.NewReader(strings.NewReader(input)), &out, &style{}), &out
}

func execRequest() approval.Request {
	return approval.Request{
		ID: "ap-1", SessionID: "s1", Tool: "Bash",
		Risk: approval.RiskExec, Summary: "go test ./...",
		Signatures: []string{"Bash:go test"},
	}
}

func TestParseDecision(t *testing.T) {
	cases := map[string]approval.Decision{
		"1": approval.DecisionOnce, "once": approval.DecisionOnce,
		"e": approval.DecisionOnce, "evet": approval.DecisionOnce,
		"2": approval.DecisionSession, "session": approval.DecisionSession, "oturum": approval.DecisionSession,
		"3": approval.DecisionAlways, "always": approval.DecisionAlways, "her zaman": approval.DecisionAlways,
		"4": approval.DecisionDeny, "deny": approval.DecisionDeny, "h": approval.DecisionDeny,
		"hayır": approval.DecisionDeny, "red": approval.DecisionDeny,
		// Whitespace and case are the user's, not a different answer.
		"  1  ": approval.DecisionOnce, "ONCE": approval.DecisionOnce, "Deny": approval.DecisionDeny,
	}
	for input, want := range cases {
		got, ok := parseDecision(input)
		if !ok || got != want {
			t.Errorf("parseDecision(%q) = %q,%v; want %q", input, got, ok, want)
		}
	}
}

// An empty line is the single most likely accidental keypress. Defaulting it
// to "yes" would put an agent's write one carriage return away.
func TestParseDecisionRejectsEmptyAndGarbage(t *testing.T) {
	for _, input := range []string{"", "   ", "\n", "belki", "y", "yes", "5", "0", "-1"} {
		if got, ok := parseDecision(input); ok {
			t.Errorf("parseDecision(%q) = %q kabul edildi", input, got)
		}
	}
}

func TestAskReturnsTheAnsweredDecision(t *testing.T) {
	for input, want := range map[string]approval.Decision{
		"1\n": approval.DecisionOnce,
		"2\n": approval.DecisionSession,
		"3\n": approval.DecisionAlways,
		"4\n": approval.DecisionDeny,
	} {
		asker, _ := newAsker(input)
		got, err := asker.Ask(context.Background(), execRequest())
		if err != nil {
			t.Fatalf("Ask(%q): %v", input, err)
		}
		if got != want {
			t.Errorf("Ask(%q) = %q, want %q", input, got, want)
		}
	}
}

// The signature is what a session/always answer actually grants, so the prompt
// has to show it - a scope the user cannot see is not an informed decision.
func TestAskShowsTheCommandAndTheScope(t *testing.T) {
	asker, out := newAsker("1\n")

	if _, err := asker.Ask(context.Background(), execRequest()); err != nil {
		t.Fatalf("Ask: %v", err)
	}

	text := out.String()
	for _, want := range []string{"go test ./...", "Bash:go test", "bu seferlik", "reddet"} {
		if !strings.Contains(text, want) {
			t.Errorf("istem %q içermiyor:\n%s", want, text)
		}
	}
}

// A typo must not be punished with a refusal: the run is paused anyway, so
// asking again costs nothing and guessing costs a lot.
func TestAskRepromptsAfterAnUnrecognizedAnswer(t *testing.T) {
	asker, out := newAsker("belki\n\n2\n")

	got, err := asker.Ask(context.Background(), execRequest())
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if got != approval.DecisionSession {
		t.Errorf("karar = %q, want session", got)
	}
	if !strings.Contains(out.String(), "anlaşılmadı") {
		t.Errorf("kullanıcıya neyin yanlış olduğu söylenmedi:\n%s", out.String())
	}
}

// Stdin ending is not consent. It is the `amadeus chat < script.txt` case, and
// the answer has to be no.
func TestAskDeniesWhenInputEnds(t *testing.T) {
	asker, _ := newAsker("")

	got, err := asker.Ask(context.Background(), execRequest())
	if err == nil {
		t.Error("girdi bittiğinde hata bekleniyordu")
	}
	if got != approval.DecisionDeny {
		t.Errorf("karar = %q, want deny", got)
	}
}

// Cancelling must not leave the run parked on a terminal nobody is typing
// into, and must not read as approval either.
func TestAskReturnsOnContextCancel(t *testing.T) {
	// A reader that never produces a line, standing in for an idle terminal.
	blocked := bufio.NewReader(neverReader{})
	var out strings.Builder
	asker := newTerminalAsker(blocked, &out, &style{})

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(10 * time.Millisecond)
		cancel()
	}()

	done := make(chan approval.Decision, 1)
	go func() {
		d, _ := asker.Ask(ctx, execRequest())
		done <- d
	}()

	select {
	case d := <-done:
		if d != approval.DecisionDeny {
			t.Errorf("karar = %q, want deny", d)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("iptal sonrası Ask dönmedi")
	}
}

// neverReader blocks until the test process ends, like a terminal with nobody
// at it.
type neverReader struct{}

func (neverReader) Read([]byte) (int, error) { select {} }

// A last line with no trailing newline is still an answer - the shell's
// heredocs and `printf 1` both produce one.
func TestAskAcceptsAnAnswerWithoutATrailingNewline(t *testing.T) {
	asker, _ := newAsker("3")

	got, err := asker.Ask(context.Background(), execRequest())
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if got != approval.DecisionAlways {
		t.Errorf("karar = %q, want always", got)
	}
}

func TestAskerSatisfiesTheAskerInterface(t *testing.T) {
	asker, _ := newAsker("1\n")
	var _ approval.Asker = asker
}

// A terminal echoes the user's Enter; piped input does not. Without an
// explicit newline the tool's output landed on the same line as the prompt
// (seen live 2026-09-02).
func TestAskClosesThePromptLineAfterAnAnswer(t *testing.T) {
	asker, out := newAsker("1\n")

	if _, err := asker.Ask(context.Background(), execRequest()); err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if !strings.HasSuffix(out.String(), "\n") {
		t.Errorf("istem satırı kapatılmadı: %q", out.String())
	}
}
