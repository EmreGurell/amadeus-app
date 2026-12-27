package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"amadeus/internal/router"
)

// style renders terminal decoration, or nothing at all when the output is not
// a terminal.
//
// Piping `amadeus chat` into a file or a pipeline has to produce plain text:
// escape codes in a transcript someone greps later are noise, and the whole
// point of the receipt/history layers is that this output stays readable.
type style struct{ on bool }

const (
	ansiReset = "\x1b[0m"
	ansiDim   = "\x1b[2m"
	ansiBold  = "\x1b[1m"
	ansiRed   = "\x1b[31m"
	ansiAmber = "\x1b[33m"
	ansiCyan  = "\x1b[36m"
)

func newStyle(w io.Writer, disabled bool) *style {
	if disabled || os.Getenv("NO_COLOR") != "" {
		return &style{}
	}
	f, ok := w.(*os.File)
	if !ok {
		return &style{}
	}
	info, err := f.Stat()
	return &style{on: err == nil && info.Mode()&os.ModeCharDevice != 0}
}

func (s *style) wrap(code, text string) string {
	if !s.on || text == "" {
		return text
	}
	return code + text + ansiReset
}

func (s *style) dim(t string) string  { return s.wrap(ansiDim, t) }
func (s *style) bold(t string) string { return s.wrap(ansiBold, t) }
func (s *style) err(t string) string  { return s.wrap(ansiRed, t) }
func (s *style) warn(t string) string { return s.wrap(ansiAmber, t) }
func (s *style) tool(t string) string { return s.wrap(ansiCyan, t) }

// Output limits for a tool result. A grep over a large repo can return
// megabytes; the model gets the whole thing (the tool's own cap applies),
// while the human gets enough to see what happened and a count of what was
// elided. Truncating for the reader is not the same as truncating for the
// model, and conflating the two would change what the agent knows.
const (
	maxResultLines = 12
	maxResultChars = 800
)

// maxOpenCards bounds the labels kept for calls still waiting for a result.
const maxOpenCards = 256

// renderer turns stream events into terminal output.
type renderer struct {
	out   io.Writer
	style *style
	// atLineStart tracks whether the cursor is at column zero, so a tool card
	// arriving mid-sentence does not get glued onto the end of a text delta.
	atLineStart bool
	// inThinking tracks an open reasoning block, so its deltas keep flowing
	// into one paragraph.
	inThinking bool
	// lastCard is the call id of the card printed last and cards holds the
	// label of every card still waiting for its result. A parallel batch
	// (H2.6) opens several cards before the first result arrives; a result
	// that does not belong to the card right above it is printed under a
	// repeated label instead of under the wrong card.
	lastCard string
	cards    map[string]string
}

func newRenderer(out io.Writer, st *style) *renderer {
	return &renderer{out: out, style: st, atLineStart: true, cards: make(map[string]string)}
}

// Event renders one stream event.
//
// "done" is deliberately not rendered here: its counters are a subset of what
// RunResult carries (turns and tool calls are not on the event), and printing
// both would report the same turn twice with different numbers.
func (r *renderer) Event(ev router.StreamEvent) {
	if ev.Type != "thinking" {
		r.endThinking()
	}

	switch ev.Type {
	case "text":
		r.write(ev.Delta)

	case "thinking":
		// Deltas are appended to one flowing block rather than printed as
		// lines. Measured live 2026-09-02 against qwen3:8b: reasoning arrives
		// one TOKEN per event, so a line per delta produced a column of single
		// words - technically the same content, unreadable in practice.
		if ev.Delta == "" {
			return
		}
		if !r.inThinking {
			r.newlineIfNeeded()
			fmt.Fprint(r.out, r.style.dim("  · "))
			r.inThinking = true
		}
		fmt.Fprint(r.out, r.style.dim(strings.ReplaceAll(ev.Delta, "\n", "\n  · ")))
		r.atLineStart = false

	case "tool_use":
		r.newlineIfNeeded()
		fmt.Fprintf(r.out, "%s %s\n", r.style.tool("⏺"), r.style.bold(ev.Tool))
		summary := summarizeInput(ev.Input)
		if summary != "" {
			fmt.Fprintln(r.out, r.style.dim("  "+summary))
		}
		r.atLineStart = true
		r.lastCard = ev.CallID
		if ev.CallID != "" {
			// A call whose result never arrives (a cancelled turn) leaves
			// its label behind; a renderer lives for the whole chat, so the
			// map is emptied before it can grow without bound.
			if len(r.cards) >= maxOpenCards {
				clear(r.cards)
			}
			r.cards[ev.CallID] = strings.TrimSpace(ev.Tool + " " + summary)
		}

	case "tool_result":
		if ev.CallID != "" {
			if ev.CallID != r.lastCard {
				// Not the card right above: say whose result this is.
				label := r.cards[ev.CallID]
				if label == "" {
					label = ev.Tool
				}
				r.newlineIfNeeded()
				fmt.Fprintln(r.out, r.style.dim("  ↳ "+label))
				r.lastCard = ev.CallID
			}
			delete(r.cards, ev.CallID)
		}
		body, elided := clip(ev.Output)
		paint := r.style.dim
		if ev.IsError {
			paint = r.style.err
		}
		for _, line := range splitLines(body) {
			fmt.Fprintln(r.out, paint("  │ "+line))
		}
		if elided > 0 {
			fmt.Fprintln(r.out, r.style.dim(fmt.Sprintf("  │ … %d karakter daha", elided)))
		}
		r.atLineStart = true

	case "approval_request":
		// Only the HTTP layer raises this event; on the terminal the asker
		// prints the question itself. Rendered anyway rather than dropped, so
		// a future caller that does forward it is not silently ignored.
		r.newlineIfNeeded()
		fmt.Fprintln(r.out, r.style.warn("izin isteniyor: "+ev.Summary))
		r.atLineStart = true

	case "provider_retry":
		// The request is being resent after a transient failure. Whatever
		// the failed attempt already printed stays on screen (a terminal
		// cannot unprint it), so this line marks where the discarded part
		// ends; the resend may repeat the same text below it.
		r.newlineIfNeeded()
		fmt.Fprintln(r.out, r.style.warn("↻ "+ev.Message+" - üstteki yarım yanıt geçersiz"))
		r.atLineStart = true

	case "compacting":
		// One line each for the start and the end of a compaction, from
		// either engine: the native loop's (H2.7a) or a bridge CLI's own.
		r.newlineIfNeeded()
		fmt.Fprintln(r.out, r.style.dim("⋯ bağlam sıkıştırılıyor"+compactTriggerSuffix(ev.CompactTrigger)))
		r.atLineStart = true

	case "compact":
		r.newlineIfNeeded()
		line := "✓ bağlam sıkıştırıldı" + compactTriggerSuffix(ev.CompactTrigger)
		switch {
		case ev.PreTokens > 0 && ev.PostTokens > 0:
			line += fmt.Sprintf(": %d → %d token", ev.PreTokens, ev.PostTokens)
		case ev.PreTokens > 0:
			line += fmt.Sprintf(": önce %d token", ev.PreTokens)
		}
		fmt.Fprintln(r.out, r.style.dim(line))
		r.atLineStart = true

	case "user_message":
		// A message written while the turn ran joined it (H2.8a): one line,
		// after whatever the assistant had printed so far.
		r.newlineIfNeeded()
		text := strings.Join(strings.Fields(ev.Delta), " ")
		if len([]rune(text)) > 160 {
			text = string([]rune(text)[:160]) + "…"
		}
		fmt.Fprintln(r.out, r.style.bold("› "+text))
		r.atLineStart = true

	case "error":
		r.newlineIfNeeded()
		fmt.Fprintln(r.out, r.style.err("hata: "+ev.Message))
		r.atLineStart = true
	}
}

// compactTriggerSuffix names a manual compaction; auto is the default and
// says nothing.
func compactTriggerSuffix(trigger string) string {
	if trigger == "manual" {
		return " (elle)"
	}
	return ""
}

func (r *renderer) write(s string) {
	if s == "" {
		return
	}
	fmt.Fprint(r.out, s)
	r.atLineStart = strings.HasSuffix(s, "\n")
}

func (r *renderer) newlineIfNeeded() {
	if !r.atLineStart {
		fmt.Fprintln(r.out)
		r.atLineStart = true
	}
}

// endThinking closes an open reasoning block so the answer that follows starts
// on its own line rather than continuing the dimmed paragraph.
func (r *renderer) endThinking() {
	if r.inThinking {
		r.inThinking = false
		r.newlineIfNeeded()
	}
}

// Line ends whatever block is open, so the next prompt starts clean.
func (r *renderer) Line() {
	r.endThinking()
	r.newlineIfNeeded()
}

func splitLines(s string) []string {
	return strings.Split(strings.TrimRight(s, "\n"), "\n")
}

// clip shortens a tool result for display and reports how much was left out.
func clip(s string) (string, int) {
	if s == "" {
		return "", 0
	}
	original := len(s)
	if len(s) > maxResultChars {
		s = s[:maxResultChars]
	}
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > maxResultLines {
		lines = lines[:maxResultLines]
		s = strings.Join(lines, "\n")
	} else {
		s = strings.Join(lines, "\n")
	}
	if elided := original - len(s); elided > 0 {
		return s, elided
	}
	return s, 0
}

// summarizeInput renders a tool's arguments as one short line. Raw JSON is
// what the model sent; a person reading along wants the command or the path.
func summarizeInput(input []byte) string {
	if len(input) == 0 {
		return ""
	}
	s := strings.TrimSpace(string(input))
	s = strings.ReplaceAll(s, "\n", " ")
	const max = 160
	if len(s) > max {
		return s[:max] + "…"
	}
	return s
}
