package cliexec

import "amadeus/internal/router"

// Ollama streaming (Amadeus#18, adım 3). Unlike claude/codex, `ollama run`
// has no JSON structure and no session/resume concept - it just streams
// plain text to stdout. Confirmed live 2026-08-24 via exec.Cmd (the real
// gateway invocation shape, not an interactive shell):
//
//   - Without --hidethinking, a reasoning model (qwen3:8b) streams its raw
//     chain-of-thought first ("Thinking...\n<reasoning>\n...done thinking.\n\n")
//     as if it were the answer - --hidethinking suppresses it entirely,
//     leaving only the real response text.
//   - The interactive TTY path (a real terminal) renders an animated
//     spinner and word-wrap redraw codes (\x1b[...D\x1b[K) via ANSI escapes;
//     a subprocess invocation (exec.Cmd, not a tty) never emits the spinner,
//     and --hidethinking removes the one redraw-code source that did still
//     appear (the wrapped chain-of-thought lines) - the captured output was
//     byte-for-byte clean with --hidethinking.
//   - Output genuinely streams byte-by-byte in real time (confirmed with a
//     20-item counting prompt: ~40ms between characters), not buffered and
//     flushed once at the end - a simple incremental stdout read (done by
//     the router's shared streaming executor, adım 4) is sufficient, no
//     special buffering logic needed here.

// OllamaStreamArgs returns `ollama run`'s argv for a streaming chat call.
// --hidethinking is required, not optional - see package doc above.
func OllamaStreamArgs(model, prompt string) []string {
	return []string{"run", model, prompt, "--hidethinking"}
}

// OllamaTextEvent wraps one raw stdout read chunk as a normalized "text"
// event. Trivial by design: ollama's stdout needs no parsing (no JSON, no
// line framing) - the router's streaming executor forwards each read
// verbatim via this constructor so the "how do I turn a raw read into an
// event" decision lives in one place per brand, same as the claude/codex
// parsers.
func OllamaTextEvent(chunk []byte) router.StreamEvent {
	return router.StreamEvent{Type: "text", Delta: string(chunk)}
}

// OllamaDoneEvent is emitted once the ollama subprocess exits successfully.
// No CLISessionID (ollama has no resume concept - Out of Scope in Amadeus#18)
// and no CostUSD (Amadeus#14: cost isn't tracked for local models).
func OllamaDoneEvent() router.StreamEvent {
	return router.StreamEvent{Type: "done"}
}

// OllamaErrorEvent is emitted when the ollama subprocess fails (non-zero
// exit, or fails to start) - message is whatever stderr/start-error text
// the caller captured.
func OllamaErrorEvent(message string) router.StreamEvent {
	return router.StreamEvent{Type: "error", Message: message}
}
