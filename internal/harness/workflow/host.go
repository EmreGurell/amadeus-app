package workflow

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"amadeus/internal/envfilter"
	"amadeus/internal/gwtemp"
	"amadeus/internal/redact"
)

// The parent's half: starts the child, answers its calls, enforces the limits
// and always ends the process and removes its directory.

// Limits are a run's fixed bounds. The gateway uses DefaultLimits; tests make
// some of them small.
type Limits struct {
	// Timeout is the run's own time: it stands still while an agent() call is
	// under way. Wall bounds the whole run, those calls included.
	Timeout       time.Duration
	Wall          time.Duration
	MaxCalls      int
	Parallel      int
	MaxToolResult int // bytes of one tool result handed to the script
	MemLimit      uint64
}

// DefaultLimits are the gateway's.
func DefaultLimits() Limits {
	return Limits{Timeout: 300 * time.Second, Wall: time.Hour, MaxCalls: 500, Parallel: 8, MaxToolResult: 1 << 20, MemLimit: 512 << 20}
}

// Host is shared by every turn of the gateway: one run per chat at a time, and
// the shutdown that ends the ones still going.
type Host struct {
	// Exe is the program run as `Exe workflow-run`; "": this one.
	Exe    string
	Limits Limits
	// Started is told each child's process id and directory (tests).
	Started func(pid int, dir string)
	// LeftBehindAfter overrides how long a finished run waits for inner calls
	// that ignore its cancel (tests); 0: two seconds.
	LeftBehindAfter time.Duration

	// leftover counts runs whose inner calls outlived them.
	leftover atomic.Int64

	mu     sync.Mutex
	busy   map[string]bool
	stops  map[*context.CancelFunc]bool
	closed bool
	runs   sync.WaitGroup
}

// NewHost returns a Host with the default limits.
func NewHost() *Host { return &Host{Limits: DefaultLimits()} }

// Acquire takes the chat's one run slot.
// leftBehindAfter is how long a finished run waits for its inner calls.
func (h *Host) leftBehindAfter() time.Duration {
	if h.LeftBehindAfter > 0 {
		return h.LeftBehindAfter
	}
	return 2 * time.Second
}

func (h *Host) Acquire(sessionID string) (release func(), ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	// Inner calls an earlier run left behind (they did not notice its cancel in
	// time) are still running in this process: no new run starts until they
	// are gone, or runs could pile such calls up.
	if h.busy[sessionID] || h.leftover.Load() > 0 {
		return nil, false
	}
	if h.busy == nil {
		h.busy = map[string]bool{}
	}
	h.busy[sessionID] = true
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.busy, sessionID)
	}, true
}

// Shutdown ends every run and waits at most wait for them to clean up.
func (h *Host) Shutdown(wait time.Duration) {
	h.mu.Lock()
	h.closed = true
	for stop := range h.stops {
		(*stop)()
	}
	h.mu.Unlock()
	done := make(chan struct{})
	go func() { h.runs.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(wait):
	}
}

// Spec is one run.
type Spec struct {
	Script string
	// Tools are the names the script may call.
	Tools []string
	// Call runs one of them. seq counts the run's calls from 1. It is called
	// from several goroutines, at most Limits.Parallel at once.
	Call func(ctx context.Context, seq int, tool string, args json.RawMessage) (text string, isError bool)
	// Explore answers one explore() call (nil: there is none, and the call fails).
	// It masks its own answer: masking the whole text could break its JSON.
	Explore func(ctx context.Context, seq int, args json.RawMessage) (text string, isError bool)
	// Agent answers one agent() call, on the same terms.
	Agent func(ctx context.Context, seq int, args json.RawMessage) (text string, isError bool)
}

// clock is a run's own time: it calls expired when limit has passed, not
// counting what goes by between pause and resume.
type clock struct {
	mu     sync.Mutex
	timer  *time.Timer
	left   time.Duration
	since  time.Time
	paused int
	ended  bool
	expire func()
}

func newClock(limit time.Duration, expired func()) *clock {
	c := &clock{left: limit, since: time.Now(), expire: expired}
	c.timer = time.AfterFunc(limit, c.fired)
	return c
}

func (c *clock) fired() {
	c.mu.Lock()
	// A timer that fired just as a pause began is not the end.
	over := c.paused == 0 && !c.ended && time.Since(c.since) >= c.left
	c.mu.Unlock()
	if over {
		c.expire()
	}
}

func (c *clock) pause() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.paused++; c.paused == 1 {
		c.timer.Stop()
		c.left -= time.Since(c.since)
	}
}

func (c *clock) resume() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.paused--; c.paused == 0 && !c.ended {
		c.since = time.Now()
		c.timer = time.AfterFunc(c.left, c.fired)
	}
}

func (c *clock) stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ended = true
	c.timer.Stop()
}

// Outcome is what a run came to. Every text in it that came from the script or
// a tool is as the child sent it, except Logs, which are masked.
type Outcome struct {
	Status     string
	Result     json.RawMessage
	Logs       []string
	Calls      int
	ToolErrors int
	Notes      []string
}

type stderrTail struct {
	mu  sync.Mutex
	buf []byte
}

func (s *stderrTail) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// The start of a fatal error names its cause.
	if room := 8<<10 - len(s.buf); room > 0 {
		s.buf = append(s.buf, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

func (s *stderrTail) contains(text string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return bytes.Contains(s.buf, []byte(text))
}

// Run runs spec to its end.
func (h *Host) Run(ctx context.Context, spec Spec) (out Outcome) {
	out.Status = StatusError
	note := func(format string, args ...any) {
		n := fmt.Sprintf(format, args...)
		if !slices.Contains(out.Notes, n) {
			out.Notes = append(out.Notes, n)
		}
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var stopped atomic.Bool
	var expired atomic.Pointer[time.Duration] // the limit that ended the run
	own := newClock(h.Limits.Timeout, func() { expired.CompareAndSwap(nil, &h.Limits.Timeout); cancel() })
	defer own.stop()
	if h.Limits.Wall > 0 {
		wall := time.AfterFunc(h.Limits.Wall, func() { expired.CompareAndSwap(nil, &h.Limits.Wall); cancel() })
		defer wall.Stop()
	}
	stop := context.CancelFunc(func() { stopped.Store(true); cancel() })
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		out.Status = StatusCancelled
		note("gateway kapanıyor")
		return out
	}
	if h.stops == nil {
		h.stops = map[*context.CancelFunc]bool{}
	}
	h.stops[&stop] = true
	h.runs.Add(1)
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.stops, &stop)
		h.mu.Unlock()
		h.runs.Done()
	}()

	exe := h.Exe
	if exe == "" {
		var err error
		if exe, err = os.Executable(); err != nil {
			note("gateway ikilisi bulunamadı")
			return out
		}
	}
	// An empty directory of its own inside the gateway's private one; a dead
	// gateway's is swept with that directory at the next start.
	parent, err := gwtemp.Private()
	if err != nil {
		note("özel geçici dizin yok, iş akışı çalıştırılmadı")
		return out
	}
	dir, err := os.MkdirTemp(parent, "workflow-*")
	if err != nil {
		note("geçici dizin açılamadı")
		return out
	}
	defer os.RemoveAll(dir)

	cmd := envfilter.Command(exe, Command)
	cmd.Dir = dir
	cmd.Env = []string{} // nothing of the gateway's, secrets or not
	cmd.WaitDelay = 2 * time.Second
	stderr := &stderrTail{}
	cmd.Stderr = stderr
	ownProcessGroup(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		note("alt süreç açılamadı")
		return out
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		note("alt süreç açılamadı")
		return out
	}
	if err := cmd.Start(); err != nil {
		log.Printf("workflow: alt süreç başlatılamadı: %v", err)
		note("alt süreç başlatılamadı")
		return out
	}

	lines := make(chan []byte)
	quit := make(chan struct{})
	go readLines(stdout, lines, quit)
	var waitOnce sync.Once
	wait := func() { waitOnce.Do(func() { _ = cmd.Wait() }) }
	defer func() {
		close(quit)
		killGroup(cmd)
		wait()
	}()
	if h.Started != nil {
		h.Started(cmd.Process.Pid, dir)
	}

	callCtx, cancelCalls := context.WithCancel(runCtx)
	var calls sync.WaitGroup
	var toolErrors atomic.Int64
	var cutResult atomic.Bool
	defer func() {
		cancelCalls()
		done := make(chan struct{})
		go func() { calls.Wait(); close(done) }()
		// A call that does not notice the cancel is left behind; its answer
		// goes to a closed pipe.
		select {
		case <-done:
		case <-time.After(h.leftBehindAfter()):
			h.leftover.Add(1)
			go func() { <-done; h.leftover.Add(-1) }()
		}
		out.ToolErrors = int(toolErrors.Load())
		if cutResult.Load() {
			note("bir araç sonucu %d bayt sınırında kırpıldı", h.Limits.MaxToolResult)
		}
	}()

	var writeMu sync.Mutex
	enc := json.NewEncoder(stdin)
	enc.SetEscapeHTML(false)
	send := func(m message) {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = enc.Encode(m) // a dead child shows up on stdout
	}
	go send(message{T: msgRun, Script: spec.Script, Tools: spec.Tools, MemLimit: h.Limits.MemLimit})

	slots := make(chan struct{}, max(1, h.Limits.Parallel))
	exploreSlots := make(chan struct{}, exploreParallel)
	agentSlots := make(chan struct{}, agentParallel)
	panicked := make(chan struct{}, 1)
	logBytes := 0
	ended := func() bool {
		if runCtx.Err() == nil {
			return false
		}
		if limit := expired.Load(); ctx.Err() == nil && !stopped.Load() && limit != nil {
			out.Status = StatusTimeout
			note("süre doldu (%s)", *limit)
			return true
		}
		out.Status = StatusCancelled
		note("iş akışı durduruldu")
		return true
	}
	for {
		var line []byte
		var open bool
		select {
		case <-runCtx.Done():
			ended()
			return out
		case <-panicked:
			note("bir iç araç çağrısı beklenmedik bir hatayla durdu")
			return out
		case line, open = <-lines:
		}
		if ended() {
			return out
		}
		if !open {
			wait()
			if cmd.ProcessState.ExitCode() == exitMemory || stderr.contains("out of memory") {
				out.Status = StatusLimit
				note("bellek sınırı aşıldı")
			} else {
				note("alt süreç beklenmedik biçimde sonlandı")
			}
			return out
		}
		var m message
		if err := json.Unmarshal(line, &m); err != nil {
			note("alt süreçten okunamayan bir ileti geldi")
			return out
		}
		switch m.T {
		case msgCall:
			if out.Calls >= h.Limits.MaxCalls {
				out.Status = StatusLimit
				note("iç araç çağrısı sınırı (%d) aşıldı", h.Limits.MaxCalls)
				return out
			}
			explore := m.Tool == ExploreCall
			agent := m.Tool == AgentCall
			if !explore && !agent && !slices.Contains(spec.Tools, m.Tool) {
				note("tanınmayan araç çağrısı")
				return out
			}
			out.Calls++
			calls.Add(1)
			go func(seq int) {
				defer calls.Done()
				defer func() {
					if p := recover(); p != nil {
						log.Printf("workflow: iç çağrı paniği (%s): %v", m.Tool, p)
						select {
						case panicked <- struct{}{}:
						default:
						}
					}
				}()
				sem := slots
				switch {
				case explore:
					sem = exploreSlots
				case agent:
					sem = agentSlots
					own.pause()
					defer own.resume()
				}
				select {
				case sem <- struct{}{}:
				case <-callCtx.Done():
					return
				}
				defer func() { <-sem }()
				if callCtx.Err() != nil {
					return
				}
				var text string
				var isError bool
				switch {
				case agent && spec.Agent == nil:
					text, isError = "agent bu oturumda yok; araçları kullan", true
				case agent:
					text, isError = spec.Agent(callCtx, seq, m.Args)
				case !explore:
					text, isError = spec.Call(callCtx, seq, m.Tool, m.Args)
					// Masked before the script sees it, and before the cut: a
					// cut first could leave half a secret the patterns miss.
					text = redact.Text(text)
				case spec.Explore == nil:
					text, isError = "explore bu oturumda yok; araçları kullan", true
				default:
					text, isError = spec.Explore(callCtx, seq, m.Args)
				}
				if isError {
					toolErrors.Add(1)
				}
				if len(text) > h.Limits.MaxToolResult {
					text = cut(text, h.Limits.MaxToolResult) + "\n[sonuç kırpıldı]"
					cutResult.Store(true)
				}
				send(message{T: msgResult, ID: m.ID, OK: !isError, Text: text})
			}(out.Calls)
		case msgLog:
			text := redact.Text(m.Text)
			if len(out.Logs) >= maxLogLines || logBytes+len(text) > maxLogBytes {
				if text = cut(text, maxLogBytes-logBytes); len(out.Logs) < maxLogLines && text != "" {
					out.Logs = append(out.Logs, text)
					logBytes += len(text)
				}
				note("günlük sınırı (%d satır, %d KiB) aşıldı, fazlası atıldı", maxLogLines, maxLogBytes>>10)
				continue
			}
			out.Logs = append(out.Logs, text)
			logBytes += len(text)
		case msgDone:
			if m.Status == StatusOK {
				out.Status = StatusOK
			}
			out.Result = m.Result
			if m.Note != "" {
				note("%s", strings.TrimSpace(m.Note))
			}
			return out
		}
	}
}

// readLines hands the child's stdout over line by line and closes lines at its
// end, or at a line longer than maxLineBytes.
func readLines(r io.Reader, lines chan<- []byte, quit <-chan struct{}) {
	defer close(lines)
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64<<10), maxLineBytes)
	for scanner.Scan() {
		select {
		case lines <- bytes.Clone(scanner.Bytes()):
		case <-quit:
			return
		}
	}
}
