package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"
	"sync"

	"amadeus/internal/harness/approval"
)

// terminalAsker asks for permission on the terminal and blocks until the
// person answers.
//
// This is the counterpart of the dashboard's approval card, and the reason the
// harness owns its own loop at all: `claude -p` cannot produce a live
// permission prompt (its own --help says the trust dialog is skipped in
// non-interactive mode), so wrapping a CLI could never ask this question.
type terminalAsker struct {
	// in is SHARED with the chat REPL rather than a second reader over the
	// same file. Two bufio.Readers on one stdin lose whatever the first one
	// buffered, which shows up as a swallowed line at the worst moment.
	in    *bufio.Reader
	out   io.Writer
	style *style

	// mu keeps one question on the terminal at a time.
	//
	// On the bridge engine Ask is called from the MCP server's HTTP handler
	// goroutines, so two tool calls can arrive at once - and two askers
	// sharing one stdin would each read half of the person's answer. The
	// native engine runs tools sequentially and never needs this; the bridge
	// cannot promise that, because the loop is on the other side of a socket.
	mu sync.Mutex
}

func newTerminalAsker(in *bufio.Reader, out io.Writer, st *style) *terminalAsker {
	return &terminalAsker{in: in, out: out, style: st}
}

// Ask renders the request and waits. There is no timeout, by the same
// reasoning the Asker interface itself gives: a refused night task produces
// nothing by morning, a paused one can still be finished.
func (a *terminalAsker) Ask(ctx context.Context, req approval.Request) (approval.Decision, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	fmt.Fprintln(a.out)
	fmt.Fprint(a.out, a.style.warn(approval.FormatPrompt(req)))

	for {
		fmt.Fprint(a.out, a.style.dim("[1] bu seferlik  [2] bu oturum  [3] her zaman  [4] reddet")+"\n")
		fmt.Fprint(a.out, a.style.bold("izin? ")) // deliberately no default shown as "yes"

		line, err := a.readLine(ctx)
		if err != nil {
			// Cancelled, or stdin ended. Either way nobody answered, and
			// silence is never consent.
			fmt.Fprintln(a.out)
			return approval.DecisionDeny, err
		}

		decision, ok := parseDecision(line)
		if ok {
			// Closes the prompt line. A terminal echoes the user's Enter, but
			// piped input does not - without this the tool's own output landed
			// on the same line as "izin?" (seen live 2026-09-02).
			fmt.Fprintln(a.out)
			return decision, nil
		}
		// A typo must not be punished with a refusal - the run is paused
		// anyway, so asking again costs nothing and guessing costs a lot.
		fmt.Fprintln(a.out, a.style.dim("anlaşılmadı - 1, 2, 3 veya 4"))
	}
}

// readLine reads one answer, giving up if the context dies first.
//
// The read happens on its own goroutine so a cancelled run does not sit
// blocked on a terminal nobody is typing into. That goroutine is abandoned
// rather than stopped - there is no way to interrupt a blocking stdin read in
// Go - which is safe here precisely because cancellation in this command means
// the process is on its way out.
func (a *terminalAsker) readLine(ctx context.Context) (string, error) {
	type result struct {
		line string
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		line, err := a.in.ReadString('\n')
		ch <- result{line, err}
	}()

	select {
	case r := <-ch:
		if r.err != nil && strings.TrimSpace(r.line) == "" {
			return "", fmt.Errorf("onay okunamadı: %w", r.err)
		}
		return r.line, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// parseDecision maps what a person typed onto a decision.
//
// Numbers are the documented answer; the English decision words are accepted
// too because they are what the allowlist file and the audit log already
// spell, so someone reading those learns a vocabulary that works here as well.
// An empty line is NOT a decision: it is the single most likely accidental
// keypress, and defaulting it to "yes" would make an agent's write one
// carriage return away.
func parseDecision(input string) (approval.Decision, bool) {
	switch strings.ToLower(strings.TrimSpace(input)) {
	case "1", "once", "e", "evet":
		return approval.DecisionOnce, true
	case "2", "session", "oturum":
		return approval.DecisionSession, true
	case "3", "always", "her zaman":
		return approval.DecisionAlways, true
	case "4", "deny", "h", "hayır", "hayir", "red":
		return approval.DecisionDeny, true
	default:
		return "", false
	}
}
