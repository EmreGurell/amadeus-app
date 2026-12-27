package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"amadeus/internal/envfilter"
	"amadeus/internal/gwtemp"
	"amadeus/internal/harness/tools"
	"amadeus/internal/redact"
	"amadeus/internal/shell"
)

const (
	maxOutput = 64 << 10
	maxReason = 2000
	// waitDelay is Bash's: how long after the shell exits a child still holding
	// the output pipe is waited for.
	waitDelay = 3 * time.Second

	// What a PostToolUse hook reads of the tool's output, and what it may add to
	// it, in characters: one hook, and all of a call's hooks together.
	maxToolContent = 20000
	maxNote        = 10000
	maxNotes       = 20000

	// warnEvery is how often one session hears of the same hook failing the
	// same way.
	warnEvery   = 10 * time.Minute
	maxWarnName = 60
)

// Set is the hook file of one state directory, re-read when it changes.
type Set struct {
	path string
	logf func(format string, args ...any)
	mu   sync.Mutex
	snap atomic.Pointer[snapshot]

	// warned is when each session, hook and reason was last put in a chat.
	warnMu sync.Mutex
	warned map[string]time.Time
	now    func() time.Time // tests
}

// stamp tells two states of the file apart. The zero value is "no file".
type stamp struct {
	state         int
	modTime, size int64
}

type snapshot struct {
	stamp stamp
	hooks []Hook
}

// New returns the hooks of the file at path. Nothing is read until a call.
func New(path string, logf func(format string, args ...any)) *Set {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &Set{path: path, logf: logf, now: time.Now}
}

func (s *Set) stat() stamp {
	info, err := os.Stat(s.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return stamp{}
	case err != nil:
		return stamp{state: 2}
	}
	return stamp{state: 1, modTime: info.ModTime().UnixNano(), size: info.Size()}
}

// current is the file as last parsed; a change logs what does not load, once.
func (s *Set) current() *snapshot {
	if old := s.snap.Load(); old != nil && old.stamp == s.stat() {
		return old
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.stat()
	if old := s.snap.Load(); old != nil && old.stamp == now {
		return old
	}
	next := &snapshot{stamp: now}
	if now.state != 0 {
		file, err := Read(s.path)
		switch {
		case err != nil:
			s.logf("hook dosyası yok sayıldı: %v", err)
		case len(file.Invalid) > 0:
			s.logf("hook dosyası: %d giriş yüklenmedi: %s", len(file.Invalid), strings.Join(file.Invalid, "; "))
		}
		next.hooks = file.Hooks
	}
	s.snap.Store(next)
	return next
}

// PreToolUse runs the hooks matching tool, in file order, until one blocks. by
// names the blocking hook ("" when the call may go on) and reason is its
// redacted, cut explanation. ran says whether any hook matched. A cancelled
// call gets no block: the caller must look at ctx itself.
func (s *Set) PreToolUse(ctx context.Context, tool string, input json.RawMessage, sessionID, dir string) (ran bool, by, reason string) {
	var stdin []byte
	for _, h := range s.current().hooks {
		if h.Event != EventPreToolUse || !h.matches(tool) {
			continue
		}
		ran = true
		if ctx.Err() != nil {
			break
		}
		if stdin == nil {
			stdin = payload(EventPreToolUse, tool, input, sessionID, dir, nil)
		}
		blocked, why, failure := h.run(ctx, stdin, dir)
		if ctx.Err() != nil {
			break
		}
		if failure != "" {
			s.logf("hook %q (araç %q) çalışmadı: %s", h.Name, tool, failure)
			if h.BlockOnFailure {
				blocked, why = true, "hook çalışmadı: "+failure
			} else {
				s.warn(ctx, sessionID, h.Name, failure, "çağrı engellenmedi")
			}
		}
		if blocked {
			return ran, h.Name, cut(why)
		}
	}
	return ran, "", ""
}

// PostToolUse runs every hook matching tool, in file order, and returns what
// each has to tell the model. content is the tool's text output; it is read
// only when a hook matches. A cancelled call gets nothing.
func (s *Set) PostToolUse(ctx context.Context, tool string, input json.RawMessage, sessionID, dir string, isError bool, content func() string) []tools.HookNote {
	var stdin []byte
	var notes []tools.HookNote
	left := maxNotes
	for _, h := range s.current().hooks {
		if h.Event != EventPostToolUse || !h.matches(tool) {
			continue
		}
		if ctx.Err() != nil {
			return nil
		}
		if stdin == nil {
			stdin = payload(EventPostToolUse, tool, input, sessionID, dir, &toolResponse{
				IsError: isError, Content: clean(content(), maxToolContent)})
		}
		a := h.exec(ctx, stdin, dir)
		if ctx.Err() != nil {
			return nil
		}
		if a.failure != "" {
			s.logf("hook %q (araç %q) çalışmadı: %s", h.Name, tool, a.failure)
			s.warn(ctx, sessionID, h.Name, a.failure, "araç sonucu değişmedi")
			continue
		}
		var text string
		switch a.code {
		case 2:
			text = a.stderr
		case 0:
			text = addition(a.stdout)
		}
		if text = clean(text, min(maxNote, left)); text != "" {
			left -= len([]rune(text))
			notes = append(notes, tools.HookNote{Name: h.Name, Text: text})
		}
	}
	return notes
}

// StopInput is what a Stop hook is told about the turn that ended.
type StopInput struct {
	SessionID, Cwd string
	// Active: the turn was itself asked for by a Stop hook.
	Active      bool
	LastMessage string // masked and cut here
}

// HasStop reports whether the file defines a Stop hook now.
func (s *Set) HasStop() bool {
	return slices.ContainsFunc(s.current().hooks, func(h Hook) bool { return h.Event == EventStop })
}

// Stop runs the Stop hooks in file order until one asks for the work to go on
// (again): by names it and reason is its masked, cut explanation. running is
// told of each hook before it starts. A hook that gives no answer asks for
// nothing, and so does a cancelled call: the caller must look at ctx itself.
func (s *Set) Stop(ctx context.Context, in StopInput, running func(name string)) (by, reason string, again bool) {
	var stdin []byte
	for _, h := range s.current().hooks {
		if h.Event != EventStop {
			continue
		}
		if ctx.Err() != nil {
			break
		}
		if stdin == nil {
			stdin, _ = encode(struct {
				Event   string `json:"hook_event_name"`
				Session string `json:"session_id"`
				Cwd     string `json:"cwd"`
				Active  bool   `json:"stop_hook_active"`
				Last    string `json:"last_assistant_message"`
			}{EventStop, in.SessionID, in.Cwd, in.Active, clean(in.LastMessage, maxToolContent)})
		}
		if running != nil {
			running(h.Name)
		}
		a := h.exec(ctx, stdin, in.Cwd)
		if ctx.Err() != nil {
			break
		}
		why, block, failure := "", false, a.failure
		switch {
		case failure != "":
		case a.code == 2:
			// stderr over maxOutput still counts: its cut start is more than
			// the reason keeps (maxNote).
			why, block = a.stderr, true
		default:
			why, block = stopDecision(a.stdout)
		}
		// Going on with nothing to say why is a broken hook.
		if why = clean(why, maxNote); block && why == "" {
			failure = "sebep verilmedi"
		}
		switch {
		case failure != "":
			s.logf("hook %q (tur sonu) çalışmadı: %s", h.Name, failure)
			s.warn(ctx, in.SessionID, h.Name, failure, "tur bitti sayıldı")
		case block:
			return h.Name, why, true
		}
	}
	return "", "", false
}

// stopDecision reads a zero exit's stdout at a turn's end: only the block
// form counts.
func stopDecision(stdout []byte) (reason string, block bool) {
	var top map[string]json.RawMessage
	if json.Unmarshal(stdout, &top) != nil {
		return "", false
	}
	var verdict string
	_ = json.Unmarshal(top["decision"], &verdict)
	_ = json.Unmarshal(top["reason"], &reason)
	return reason, verdict == "block"
}

// warn puts one line in the chat that asked, when it has a way there; the same
// hook failing the same way is said once per warnEvery and session. outcome is
// what became of the call.
// maxWarned bounds the warning memory.
const maxWarned = 1024

func (s *Set) warn(ctx context.Context, sessionID, name, failure, outcome string) {
	send := tools.HookWarnFrom(ctx)
	if send == nil {
		return
	}
	key := sessionID + "\x00" + name + "\x00" + failure
	now := s.now()
	s.warnMu.Lock()
	for k, at := range s.warned {
		if now.Sub(at) >= warnEvery {
			delete(s.warned, k)
		}
	}
	if len(s.warned) >= maxWarned {
		// Many sessions failing at once: forget, rather than grow.
		clear(s.warned)
	}
	_, said := s.warned[key]
	if !said {
		if s.warned == nil {
			s.warned = map[string]time.Time{}
		}
		// Taken before sending: a batch's calls fail side by side.
		s.warned[key] = now
	}
	s.warnMu.Unlock()
	if said {
		return
	}
	// Cut here so that the end of the line survives a long name.
	if r := []rune(name); len(r) > maxWarnName {
		name = string(r[:maxWarnName])
	}
	if send(fmt.Sprintf("Hook \"%s\" çalışmadı (%s); %s.", name, failure, outcome)) != nil {
		s.warnMu.Lock()
		delete(s.warned, key)
		s.warnMu.Unlock()
	}
}

// clean is s masked and cut to n characters.
func clean(s string, n int) string {
	r := []rune(strings.TrimSpace(redact.Text(strings.ToValidUTF8(s, ""))))
	if len(r) > n {
		r = r[:n]
	}
	return string(r)
}

func cut(reason string) string { return clean(reason, maxReason) }

type toolResponse struct {
	IsError bool   `json:"is_error"`
	Content string `json:"content"`
}

// payload is the one JSON object a hook reads on stdin.
func payload(event, tool string, input json.RawMessage, sessionID, dir string, response *toolResponse) []byte {
	var fields map[string]json.RawMessage
	if json.Unmarshal(input, &fields) == nil {
		// Scripts written for Claude Code read file_path.
		if path, ok := fields["path"]; ok && fields["file_path"] == nil {
			fields["file_path"] = path
			input, _ = encode(fields)
		}
	}
	if !json.Valid(input) {
		input = json.RawMessage(`{}`)
	}
	data, _ := encode(struct {
		Event   string          `json:"hook_event_name"`
		Tool    string          `json:"tool_name"`
		Input   json.RawMessage `json:"tool_input"`
		Session string          `json:"session_id"`
		Cwd     string          `json:"cwd"`
		// Absent before the call.
		Response *toolResponse `json:"tool_response,omitempty"`
	}{event, tool, input, sessionID, dir, response})
	return data
}

// encode leaves <, > and & as they are: a hook may grep the raw text.
func encode(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	err := enc.Encode(v)
	return b.Bytes(), err
}

// limited keeps the first maxOutput bytes and drops the rest; over says
// something was dropped.
type limited struct {
	b    bytes.Buffer
	over bool
}

func (l *limited) Write(p []byte) (int, error) {
	n := min(len(p), maxOutput-l.b.Len())
	if n < len(p) {
		l.over = true
	}
	l.b.Write(p[:n])
	return len(p), nil
}

// answer is what a hook process left: its exit code (0 or 2) and output, or why
// it gave none. All zero for a cancelled call.
type answer struct {
	code            int
	stdout          []byte
	stderr, failure string
}

// run executes a PreToolUse hook. failure is set when it gave no answer.
func (h Hook) run(ctx context.Context, stdin []byte, dir string) (blocked bool, reason, failure string) {
	a := h.exec(ctx, stdin, dir)
	switch {
	case a.failure != "":
		return false, "", a.failure
	case a.code == 2:
		return true, a.stderr, ""
	}
	blocked, reason = decision(a.stdout)
	return blocked, reason, ""
}

// exec runs the hook's command once.
func (h Hook) exec(ctx context.Context, stdin []byte, dir string) answer {
	if dir == "" {
		tmp, err := gwtemp.Dir()
		if err != nil {
			return answer{failure: "başlatılamadı: geçici dizin açılamadı"}
		}
		dir = tmp
	}
	var stdout, stderr limited
	sh, err := shell.Path()
	if err != nil {
		return answer{failure: "başlatılamadı: " + err.Error()}
	}
	cmd := exec.Command(sh, "-c", h.Command)
	cmd.Dir = dir
	cmd.Env = envfilter.Environ()
	cmd.Stdin = bytes.NewReader(stdin)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = waitDelay
	tools.OwnProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			err = pathErr.Err // the path stays out of the log
		}
		return answer{failure: "başlatılamadı: " + err.Error()}
	}
	wait := make(chan error, 1)
	go func() { wait <- cmd.Wait() }()
	timer := time.NewTimer(h.Timeout)
	defer timer.Stop()
	select {
	case <-wait:
	case <-ctx.Done():
		_ = tools.KillProcessGroup(cmd)
		<-wait
		return answer{}
	case <-timer.C:
		_ = tools.KillProcessGroup(cmd)
		<-wait
		// A shell that had exited already, with only its pipe still open,
		// answered in time.
		if cmd.ProcessState.ExitCode() < 0 {
			return answer{failure: fmt.Sprintf("süre aşımı (%s)", h.Timeout)}
		}
	}
	switch code := cmd.ProcessState.ExitCode(); code {
	case 0:
		if stdout.over {
			// A cut answer cannot be read; it must not pass as "no objection"
			// unnoticed.
			return answer{failure: "çıktı çok büyük"}
		}
		return answer{stdout: stdout.b.Bytes()}
	case 2:
		return answer{code: 2, stderr: stderr.b.String()}
	case -1:
		return answer{failure: "sinyalle sonlandı"}
	default:
		return answer{failure: fmt.Sprintf("çıkış kodu %d", code)}
	}
}

// addition reads a zero exit's stdout after a call: the added context, or the
// reason of the old block form. Nothing else counts, so no hook replaces or
// hides a tool's result.
func addition(stdout []byte) string {
	var top map[string]json.RawMessage
	if json.Unmarshal(stdout, &top) != nil {
		return ""
	}
	text := func(m map[string]json.RawMessage, key string) string {
		var v string
		_ = json.Unmarshal(m[key], &v)
		return v
	}
	var specific map[string]json.RawMessage
	_ = json.Unmarshal(top["hookSpecificOutput"], &specific)
	out := text(specific, "additionalContext")
	if reason := text(top, "reason"); text(top, "decision") == "block" && reason != "" {
		if out != "" {
			out += "\n"
		}
		out += reason
	}
	return out
}

// decision reads a zero exit's stdout. Only a refusal counts: allow, ask,
// updatedInput and every other field are ignored, and so is plain text.
func decision(stdout []byte) (bool, string) {
	var top map[string]json.RawMessage
	if json.Unmarshal(stdout, &top) != nil {
		return false, ""
	}
	text := func(m map[string]json.RawMessage, key string) string {
		var v string
		_ = json.Unmarshal(m[key], &v)
		return v
	}
	var specific map[string]json.RawMessage
	_ = json.Unmarshal(top["hookSpecificOutput"], &specific)
	if text(specific, "permissionDecision") == "deny" {
		return true, text(specific, "permissionDecisionReason")
	}
	if text(top, "decision") == "block" {
		return true, text(top, "reason")
	}
	return false, ""
}
