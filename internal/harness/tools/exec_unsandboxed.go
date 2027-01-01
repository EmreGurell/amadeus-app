package tools

// Running one Bash command outside the cage (H5.2e). The model asks with
// unsandboxed: true after a command failed because of the cage; the person is
// asked on a card every time, in every approval mode, and what they say leaves
// nothing standing (the card is once-only). Where nobody can answer a card (a
// scheduled run, a wake-up, a goal's continuation, a sub-agent or room turn)
// the request is refused without a card and the model is told why.
//
// This file holds the tool's side. The gate's earlier checks (blocklist,
// protected paths, permission rules, plan mode) have already run before
// Execute is called: a command they refuse never gets here, so no card is
// opened for it.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	"amadeus/internal/harness/sandbox"
)

// UnsandboxHost is the session's way to ask the person about one command
// outside the cage. The engine binds it to the session's gate; Confirm is nil
// and Person false where nobody reads the turn.
type UnsandboxHost struct {
	// Person: someone reads this turn and can answer a card.
	Person bool
	// Confirm opens the card and waits. The second result is the reason when
	// the answer is no.
	Confirm func(ctx context.Context, call Call, summary string) (bool, string)
}

// ConfigureUnsandbox gives this session's Bash its way to ask for a command
// outside the cage. Gateway-side configuration, never model input.
func (w *Workdir) ConfigureUnsandbox(host *UnsandboxHost) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.unsandbox = host
}

// Unsandbox returns the session's host (nil when there is none).
func (w *Workdir) Unsandbox() *UnsandboxHost {
	if w == nil {
		return nil
	}
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.unsandbox
}

const (
	unsandboxedCardTitle = "Güvenlik kafesinin dışında çalıştırılsın mı?"
	unsandboxedCardWhy   = "Bu komut güvenlik kafesinin içinde çalışmadı. Ajan aynı komutu kafesin dışında bir kez çalıştırmak istiyor. " +
		"Kafesin dışında komut bilgisayarındaki her dosyaya erişebilir."
	// unsandboxedCardDenied is added only when the cage's refusal was seen in the
	// failed command's output.
	unsandboxedCardDenied = "Kafes, izin verilmeyen bir yere erişimi engelledi."

	// A command over either limit gets a warning line in front of the card.
	longCommandLines = 12
	longCommandChars = 600
)

// unsandboxedSummary is the card's text: what the person decides on, in plain
// Turkish. The command is whole (the card's own limits apply, not ours) but its
// hidden characters are shown as escapes (escapeForDisplay); what runs is the
// command as the model sent it. The model's description is not used: it is the
// model's own label. denied: the cage's refusal was seen when it failed.
func unsandboxedSummary(command, dir string, background, denied bool, hosts ...string) string {
	var b strings.Builder
	lines, chars := strings.Count(command, "\n")+1, utf8.RuneCountInString(command)
	if lines > longCommandLines || chars > longCommandChars {
		fmt.Fprintf(&b, "Uzun komut: %d satır, %d karakter. Onaylamadan önce tamamını oku.\n", lines, chars)
	}
	b.WriteString(unsandboxedCardTitle)
	b.WriteString("\n")
	b.WriteString(unsandboxedCardWhy)
	if denied {
		b.WriteString(" ")
		b.WriteString(unsandboxedCardDenied)
	}
	if sandbox.CurrentNetwork().Network == sandbox.NetworkSites {
		b.WriteString(" Site listen de geçerli olmaz.")
	}
	if len(hosts) > 0 {
		b.WriteString("\nListende olmayan site: " + strings.Join(hosts, ", "))
	}
	b.WriteString("\n\nKomut:\n")
	b.WriteString(escapeForDisplay(command))
	b.WriteString("\n\nÇalışma dizini: ")
	b.WriteString(escapeForDisplay(dir))
	if background {
		b.WriteString("\nArka planda başlar ve kafes olmadan çalışmayı sürdürür.")
	}
	return b.String()
}

// escapeForDisplay is the one place text meant for a person's eyes (a command on
// a card) has its hidden characters made visible: control characters (C0, DEL,
// C1; a newline and a tab stay), bidirectional controls, zero-width characters
// become \u{202E}, and a byte that is not valid UTF-8 becomes \xFF. It changes
// what is shown, never what runs.
func escapeForDisplay(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && n == 1:
			fmt.Fprintf(&b, "\\x%02X", s[i])
		case hiddenRune(r):
			fmt.Fprintf(&b, "\\u{%X}", r)
		default:
			b.WriteString(s[i : i+n])
		}
		i += n
	}
	return b.String()
}

func hiddenRune(r rune) bool {
	switch {
	case r == '\n' || r == '\t':
		return false
	case r < 0x20, r == 0x7F, r >= 0x80 && r <= 0x9F:
		return true
	case r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069:
		return true
	case r == 0x200E, r == 0x200F, r == 0x061C:
		return true
	case r >= 0x200B && r <= 0x200D, r == 0x2060, r == 0xFEFF:
		return true
	}
	return false
}

// cageFailLimit bounds how many failed commands a session remembers.
const cageFailLimit = 64

// CageFailLog remembers, per session, the commands that ran INSIDE the cage and
// failed (non-zero exit; denied: the cage's refusal showed in the output). Only
// such a command may be asked for outside the cage, and only once: asking spends
// the record. Memory only, so a gateway restart clears it; the least recently
// recorded entry goes first when the log is full. The key is the whole command
// text and the working directory, byte for byte.
type CageFailLog struct {
	mu      sync.Mutex
	entries []cageFailEntry // oldest first
}

type cageFailEntry struct {
	key    string
	denied bool
	hosts  []string // sites the list refused it
}

func cageFailKey(command, dir string) string { return command + "\x00" + dir }

func (l *CageFailLog) record(command, dir string, denied bool, hosts ...string) {
	key := cageFailKey(command, dir)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.dropLocked(key)
	l.entries = append(l.entries, cageFailEntry{key: key, denied: denied, hosts: hosts})
	if over := len(l.entries) - cageFailLimit; over > 0 {
		l.entries = append([]cageFailEntry(nil), l.entries[over:]...)
	}
}

// lookup reports whether command failed in the cage in dir, whether the cage's
// refusal was seen, and the sites it was refused.
func (l *CageFailLog) lookup(command, dir string) (denied, ok bool, hosts []string) {
	key := cageFailKey(command, dir)
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, e := range l.entries {
		if e.key == key {
			return e.denied, true, e.hosts
		}
	}
	return false, false, nil
}

func (l *CageFailLog) forget(command, dir string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.dropLocked(cageFailKey(command, dir))
}

func (l *CageFailLog) size() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.entries)
}

func (l *CageFailLog) dropLocked(key string) {
	for i, e := range l.entries {
		if e.key == key {
			l.entries = append(l.entries[:i], l.entries[i+1:]...)
			return
		}
	}
}

// cageFailures is the session's log of commands that failed in the cage: the
// one shared by every turn of the session when ShareCageFailures was called,
// otherwise this Workdir's own.
func (w *Workdir) cageFailures() *CageFailLog {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cageFails == nil {
		w.cageFails = &CageFailLog{}
	}
	return w.cageFails
}

// ShareCageFailures makes this Workdir use the failure log of session. The
// engine builds a new Workdir every turn, so the log lives in a process-wide
// store keyed by session id: it outlives a turn and dies with the gateway.
func (w *Workdir) ShareCageFailures(session string) {
	if session == "" {
		return
	}
	log := cageFailureLogs.forSession(session)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.cageFails = log
}

// RecordCageFailureForTest puts a failed-in-the-cage command in a session's log
// without running a cage (tests of other packages).
func RecordCageFailureForTest(session, command, dir string, denied bool) {
	cageFailureLogs.forSession(session).record(command, dir, denied)
}

// cageFailSessions bounds how many sessions the store remembers.
const cageFailSessions = 256

// cageFailureLogs is the process-wide store behind ShareCageFailures.
var cageFailureLogs = &cageFailureStore{}

// cageFailureStore keeps one CageFailLog per session, the oldest session first
// out when there are more than cageFailSessions.
type cageFailureStore struct {
	mu    sync.Mutex
	order []string
	logs  map[string]*CageFailLog
}

func (s *cageFailureStore) forSession(id string) *CageFailLog {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l, ok := s.logs[id]; ok {
		return l
	}
	if s.logs == nil {
		s.logs = map[string]*CageFailLog{}
	}
	l := &CageFailLog{}
	s.logs[id] = l
	s.order = append(s.order, id)
	if len(s.order) > cageFailSessions {
		delete(s.logs, s.order[0])
		s.order = append([]string(nil), s.order[1:]...)
	}
	return l
}

func (s *cageFailureStore) size() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.logs)
}

const unsandboxedNoPersonEN = "There is no one to ask in this turn (an automatic, scheduled or headless turn), so the command was NOT run outside the sandbox " +
	"and no card was opened. Do not set unsandboxed again here. Continue another way, or tell the user in your reply what needs to run outside the sandbox."

const unsandboxedNotTriedEN = "unsandboxed was refused and no card was opened: this exact command has not failed inside the sandbox in this session. " +
	"Run the command normally first (without unsandboxed). Only if it then fails because of the sandbox, ask once for the same command, with the same workdir, using unsandboxed: true."

const unsandboxedDeclinedEN = "The user declined to run this command outside the sandbox, so it was NOT run. Do not ask again with unsandboxed and do not try to get around the refusal; " +
	"continue another way or tell the user what is blocked."

// confirmUnsandboxed opens the card for one command and returns whether it may
// run outside the cage. A refusal is the result to answer with.
func (t *bashTool) confirmUnsandboxed(ctx context.Context, command, dir string, background bool) (Result, bool) {
	// Only a command that failed inside the cage may be asked for outside it.
	log := t.wd.cageFailures()
	denied, failed, hosts := log.lookup(command, dir)
	if !failed {
		return Fail(ClassDenied, "%s", unsandboxedNotTriedEN), false
	}
	host := t.wd.Unsandbox()
	if host == nil || !host.Person || host.Confirm == nil {
		return Fail(ClassDenied, "%s", unsandboxedNoPersonEN), false
	}
	// One card per failure: the record is spent whatever the answer is.
	defer log.forget(command, dir)
	// The card's text (the summary) holds the command and the directory; the
	// call's input carries neither, so the card shows the summary once and not
	// the command a second time as its "target".
	input, _ := json.Marshal(map[string]any{"unsandboxed": true})
	call := Call{ID: ToolCallID(ctx), Name: ToolBash, Input: input}
	if approved, _ := host.Confirm(ctx, call, unsandboxedSummary(command, dir, background, denied, hosts...)); !approved {
		return FailWithCode(CodeApprovalDenied, ClassDenied, "%s", unsandboxedDeclinedEN), false
	}
	return Result{}, true
}

// watchCageFailure makes a caged background job record itself in the session's
// failure log if it ends with a non-zero exit (the foreground path records in
// runForeground).
func (t *bashTool) watchCageFailure(out *jobOutput, command, dir string, use cageUse) {
	if !use.caged() {
		return
	}
	log := t.wd.cageFailures()
	out.onCageFail = func(denied bool) { log.record(command, dir, denied, use.net.refused()...) }
}

// cageUse is how ONE command meets the cage: the sandbox setting as it was when
// the call started (read once) and whether the person let it out.
type cageUse struct {
	view   sandbox.View
	bypass bool
	// net: the command's internet is limited to the list of sites.
	net *commandNet
}

func newCageUse() cageUse {
	use := cageUse{view: sandbox.Snapshot()}
	if use.view.State == sandbox.StateOn && sandbox.CurrentNetwork().Network == sandbox.NetworkSites {
		use.net = newCommandNet()
	}
	return use
}

// caged reports whether the command runs inside the cage.
func (u cageUse) caged() bool { return u.view.State == sandbox.StateOn && !u.bypass }
