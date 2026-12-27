package cliexec

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"amadeus/internal/router"
)

// codex exec --json reports only a turn total on turn.completed and never the
// model's context window, but codex writes a token_count event to its own
// rollout file after every model call: the last call's usage and the window.
// That last call is what is in the context now, so done carries it the same
// way it does for Claude (context_tokens/context_window).

const (
	// token_count lines are small; the tail holds the newest one unless a
	// single later line (a huge tool output) is bigger than this.
	codexContextTailBytes = 2 << 20
	codexContextHold      = 2 * time.Second
	codexContextPoll      = 100 * time.Millisecond
)

type codexTokenCountLine struct {
	Timestamp time.Time `json:"timestamp"`
	Type      string    `json:"type"`
	Payload   struct {
		Type   string `json:"type"`
		TurnID string `json:"turn_id"` // task_complete
		Info   *struct {
			Last *struct {
				InputTokens       int `json:"input_tokens"`
				CachedInputTokens int `json:"cached_input_tokens"`
				OutputTokens      int `json:"output_tokens"`
				TotalTokens       int `json:"total_tokens"`
			} `json:"last_token_usage"`
			Window int `json:"model_context_window"`
		} `json:"info"`
	} `json:"payload"`
}

// codexContextFromRollout returns the newest context fill codex recorded for
// threadID at or after since, and whether codex had already closed the turn
// (a task_complete after that record): only then is it surely the turn's last
// call, not an earlier one whose successor is still being written. Anything
// missing or inconsistent reads as unknown: a wrong percentage is worse than
// none.
func codexContextFromRollout(codexHome, threadID string, since time.Time) (tokens, window int, complete, ok bool) {
	usage, complete, ok := codexUsageFromRollout(codexHome, threadID, since)
	return usage.Tokens, usage.Window, complete, ok
}

// codexContextUsage is one token_count record: the last model call's usage.
type codexContextUsage struct {
	Tokens, Window        int // Tokens is what is in the context now
	Input, Cached, Output int
	At                    time.Time
}

// codexUsageFromRollout is codexContextFromRollout with the whole record. A
// zero since accepts the newest record whenever it was written.
func codexUsageFromRollout(codexHome, threadID string, since time.Time) (usage codexContextUsage, complete, ok bool) {
	tail := readCodexRolloutTail(codexHome, threadID, since)
	if !tail.ok {
		return codexContextUsage{}, false, false
	}
	return tail.usage, tail.complete, true
}

// codexRolloutTail is what the end of a thread's rollout says about the turn
// that started at since. turnID is the turn's own id from its task_complete
// (codex 0.160 writes turn_id there, as on task_started and turn_context): the
// id app-server's thread/fork takes as lastTurnId, so the point a later chat
// can branch from (codex_fork.go). exec --json never shows it.
type codexRolloutTail struct {
	usage    codexContextUsage
	complete bool // a task_complete after since: the turn is closed
	ok       bool // usage is this turn's
	turnID   string
}

// readCodexRolloutTail reads the rollout's tail once, newest line first: the
// turn's task_complete (and with it its id) comes after its last token_count.
func readCodexRolloutTail(codexHome, threadID string, since time.Time) (out codexRolloutTail) {
	path, err := findCodexRollout(codexHome, threadID)
	if err != nil || path == "" {
		return out
	}
	file, err := os.Open(path)
	if err != nil {
		return out
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return out
	}
	offset := info.Size() - codexContextTailBytes
	if offset < 0 {
		offset = 0
	}
	data, err := io.ReadAll(io.NewSectionReader(file, offset, info.Size()-offset))
	if err != nil {
		return out
	}
	lines := bytes.Split(data, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		line := lines[i]
		if offset > 0 && i == 0 {
			break // the first line of a tail read may be cut
		}
		taskComplete := bytes.Contains(line, []byte(`"task_complete"`))
		if !taskComplete && !bytes.Contains(line, []byte(`"token_count"`)) {
			continue
		}
		var entry codexTokenCountLine
		if json.Unmarshal(line, &entry) != nil || entry.Type != "event_msg" {
			continue
		}
		if entry.Timestamp.Before(since) {
			// The newest record predates this turn: no usage of its own. A
			// task_complete already seen is still this turn's.
			return codexRolloutTail{turnID: out.turnID, complete: out.complete}
		}
		if entry.Payload.Type == "task_complete" {
			if !out.complete {
				out.turnID = entry.Payload.TurnID
			}
			out.complete = true
			continue
		}
		if entry.Payload.Type != "token_count" || entry.Payload.Info == nil || entry.Payload.Info.Last == nil {
			continue // a rate-limit-only update carries no usage
		}
		last := entry.Payload.Info.Last
		used := last.TotalTokens
		if used <= 0 {
			used = last.InputTokens + last.OutputTokens
		}
		window := entry.Payload.Info.Window
		if used <= 0 || window <= 0 || used > window {
			return codexRolloutTail{turnID: out.turnID, complete: out.complete}
		}
		out.usage = codexContextUsage{Tokens: used, Window: window, Input: last.InputTokens, Cached: last.CachedInputTokens,
			Output: last.OutputTokens, At: entry.Timestamp}
		out.ok = true
		return out
	}
	return codexRolloutTail{turnID: out.turnID, complete: out.complete}
}

// codexContextBreakdown splits the last call's usage into the gateway's fixed
// Codex categories. Codex has no finer count: input is cached plus new, output
// includes reasoning, and the rest of the window is free. When the parts do
// not add up to the total (after a compaction the record carries only the
// total) the used split is left out rather than drawn wrong.
func codexContextBreakdown(u codexContextUsage) *router.ContextBreakdown {
	if u.Tokens <= 0 || u.Window <= 0 || u.Tokens > u.Window {
		return nil
	}
	out := &router.ContextBreakdown{Source: "codex"}
	add := func(id, kind string, tokens int) {
		if tokens >= 0 {
			out.Categories = append(out.Categories, router.ContextCategory{ID: id, Kind: kind, Tokens: tokens})
		}
	}
	if u.Cached >= 0 && u.Cached <= u.Input && u.Input+u.Output == u.Tokens {
		add("cached_input", "used", u.Cached)
		add("new_input", "used", u.Input-u.Cached)
		add("output", "used", u.Output)
	}
	add("free_space", "free", u.Window-u.Tokens)
	return out
}

// codexContextFiller adds the rollout's context fill to codex's done event
// without ever stalling the stream reader (a blocked reader would trip the
// inactivity timeout). codex's rollout writer may trail its stdout by a
// moment: if the turn's task_complete is not in the rollout yet, done is held
// and re-read in the background for at most codexContextHold, and goes out
// at once when the process exits (Flush). A turn that never shows as complete
// sends its newest record of this turn, or no numbers at all.
type codexContextFiller struct {
	codexHome string
	since     time.Time
	onEvent   func(router.StreamEvent)
	hold      time.Duration
	poll      time.Duration

	mu   sync.Mutex
	held *router.StreamEvent
	stop chan struct{}
	done chan struct{}
}

func newCodexContextFiller(codexHome string, since time.Time, onEvent func(router.StreamEvent)) *codexContextFiller {
	return &codexContextFiller{codexHome: codexHome, since: since, onEvent: onEvent, hold: codexContextHold, poll: codexContextPoll}
}

func (f *codexContextFiller) Emit(event router.StreamEvent) {
	if event.Type != "done" || event.CLISessionID == "" || event.ContextWindow > 0 {
		f.onEvent(event)
		return
	}
	if f.fill(&event) {
		f.onEvent(event)
		return
	}
	f.mu.Lock()
	if f.held != nil || f.stop != nil { // codex sends one done per turn; a second is passed on as is
		f.mu.Unlock()
		f.onEvent(event)
		return
	}
	f.held = &event
	f.stop, f.done = make(chan struct{}), make(chan struct{})
	stop, done := f.stop, f.done
	f.mu.Unlock()
	go f.wait(stop, done)
}

func (f *codexContextFiller) wait(stop, done chan struct{}) {
	defer close(done)
	deadline := time.NewTimer(f.hold)
	defer deadline.Stop()
	ticker := time.NewTicker(f.poll)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-deadline.C:
			f.release()
			return
		case <-ticker.C:
			f.mu.Lock()
			held := f.held
			f.mu.Unlock()
			if held == nil {
				return
			}
			probe := *held
			if f.fill(&probe) {
				f.release()
				return
			}
		}
	}
}

// Flush runs after the process has exited and its rollout is flushed: a held
// done goes out before RunStream returns.
func (f *codexContextFiller) Flush() {
	f.mu.Lock()
	stop, done := f.stop, f.done
	f.stop = nil
	f.mu.Unlock()
	if stop != nil {
		close(stop)
		<-done
	}
	f.release()
}

// release sends the held done once, with the best numbers the rollout has.
func (f *codexContextFiller) release() {
	f.mu.Lock()
	held := f.held
	f.held = nil
	f.mu.Unlock()
	if held == nil {
		return
	}
	event := *held
	tail := readCodexRolloutTail(f.codexHome, event.CLISessionID, f.since)
	if tail.ok {
		setCodexContext(&event, tail.usage)
	}
	event.ForkAnchor = tail.turnID
	f.onEvent(event)
}

// fill sets the numbers only when codex has closed the turn in its rollout,
// and with them the turn's id as done's fork anchor (H2.8c for Codex). done
// comes only from turn.completed, so a failed or interrupted turn never gets
// one, the same rule as Claude's.
func (f *codexContextFiller) fill(event *router.StreamEvent) bool {
	tail := readCodexRolloutTail(f.codexHome, event.CLISessionID, f.since)
	if !tail.ok || !tail.complete {
		return false
	}
	setCodexContext(event, tail.usage)
	event.ForkAnchor = tail.turnID
	return true
}

func setCodexContext(event *router.StreamEvent, usage codexContextUsage) {
	event.ContextTokens, event.ContextWindow = usage.Tokens, usage.Window
	event.ContextBreakdown = codexContextBreakdown(usage)
}

// codexHomeOf is the CODEX_HOME a codex run uses: the account's own when the
// executor set one, otherwise codex's default.
func codexHomeOf(env []string) string {
	if home := environmentValue(env, "CODEX_HOME"); home != "" {
		return home
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".codex")
	}
	return ""
}
