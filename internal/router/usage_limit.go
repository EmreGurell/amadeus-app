package router

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"amadeus/internal/accounts"
)

// One structured usage limit error per bridged turn (L1).
//
// A CLI reports a usage limit in its own words, on its own error line (Claude's
// result with is_error, Codex's error / turn.failed), while the router only
// learns the turn was a limit once the process has exited (the detector reads
// the whole Result). Before L1 the client got the CLI's line as a plain error
// and then a second one from the router ("rate limit hit mid-stream", or
// "exit code N" when the detector missed the wording), and the second one hid
// the first. Now the CLI's terminal error is held until the attempt's outcome
// is known: a limit sends one error carrying the CLI's text and the limit's
// fields; anything else sends the held error unchanged, before whatever the
// router adds, exactly as before.

// UsageWindowLookup reports the usage window of account that is full right
// now (the usage service's kind: "five_hour", "weekly", "weekly_model",
// "primary", "secondary") and when it resets. ok is false when none is known
// to be full. It must not start a probe or block on one.
type UsageWindowLookup func(account accounts.Account) (kind string, resetsAt time.Time, ok bool)

// WithUsageWindows lets a usage limit error say when the account's full
// window resets (RetrySourceUsageWindow) and which window it is.
func WithUsageWindows(lookup UsageWindowLookup) Option {
	return func(r *Router) { r.usageWindows = lookup }
}

// streamOut is RouteStream's event gate: response tracking for the failover
// rule, the terminal error de-duplication, and the held CLI terminal error.
type streamOut struct {
	mu             sync.Mutex
	onEvent        func(StreamEvent)
	firstEventSent bool
	terminalErrors map[string]bool
	held           []StreamEvent
}

func newStreamOut(onEvent func(StreamEvent)) *streamOut {
	return &streamOut{onEvent: onEvent, terminalErrors: make(map[string]bool)}
}

// executorEvent is what an executor (through PrepareCandidate's wrapper) sends.
// A terminal error without a code is the CLI's own failure report: it is held
// until the attempt ends (finish / usageLimit) or another event comes, which
// sends it first so the order never changes.
func (o *streamOut) executorEvent(e StreamEvent) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if e.Type == "error" && e.Terminal && e.Code == "" {
		if o.terminalErrors[e.Message] {
			return
		}
		o.terminalErrors[e.Message] = true
		// Held, but already an answer: the failover rule treats it as sent,
		// as it did when it went out at once.
		o.firstEventSent = true
		o.held = append(o.held, e)
		return
	}
	o.deliverLocked(e)
}

// routerEvent is an event the router itself sends: anything held goes first.
func (o *streamOut) routerEvent(e StreamEvent) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.deliverLocked(e)
}

func (o *streamOut) deliverLocked(e StreamEvent) {
	o.flushLocked()
	// Warnings and distinct failures must reach the client. Only an exact
	// terminal repeat describes the same failure twice.
	if e.Type == "error" && e.Terminal {
		if o.terminalErrors[e.Message] {
			return
		}
		o.terminalErrors[e.Message] = true
	}
	// A CLI can announce its session before discovering a rate limit.
	// Preserve failover until it has produced actual response content. A
	// notice is the gateway's own line (a connector left out while the bridge
	// was set up), said before the CLI even runs.
	if e.Type != "session" && e.Type != "notice" {
		o.firstEventSent = true
	}
	o.onEvent(e)
}

func (o *streamOut) flushLocked() {
	held := o.held
	o.held = nil
	for _, e := range held {
		o.onEvent(e)
	}
}

// finish sends what is still held: the attempt was not a usage limit.
func (o *streamOut) finish() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.flushLocked()
}

// control sends a control signal (account_switch, H3.2d): in order with the
// rest, but never response content, so the failover rule is not touched.
func (o *streamOut) control(e StreamEvent) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.flushLocked()
	o.onEvent(e)
}

// accountSwitchNotice is a bridged turn's account_switch line, in the words a
// native main chat's says it (harness.failoverNotice; the router cannot import
// harness).
func accountSwitchNotice(from, to, class string) string {
	reason := "hız sınırı"
	if class == "quota_exhausted" {
		reason = "kota doldu"
	}
	return fmt.Sprintf("Hesap değişti: %s → %s (%s)", from, to, reason)
}

func (o *streamOut) hasEvent() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.firstEventSent
}

// usageLimit sends the attempt's one usage limit error, built from the held
// CLI error's text (fallback: the router's own line) by build. Held errors are
// folded into it. When the CLI's report already went out (a text or tool
// event came after it, and it had to go first to keep the order), it cannot
// be taken back: the limit error then follows it in the router's own words
// and is the turn's last error, the one the client's card reads (the
// transcript's last meaningful item). It is the only one with the limit's
// fields.
//
// build runs outside the gate's lock (it reads the router's and the usage
// service's state); the executor has returned, so nothing else sends then.
func (o *streamOut) usageLimit(fallback string, build func(message string) StreamEvent) {
	o.mu.Lock()
	message := heldLimitMessage(o.held, fallback)
	// Every held report folds into the one error (a Codex error line and a
	// turn.failed with other words are one failure).
	o.held = nil
	o.mu.Unlock()
	e := build(message)
	o.mu.Lock()
	defer o.mu.Unlock()
	o.flushLocked()
	o.terminalErrors[e.Message] = true
	o.firstEventSent = true
	o.onEvent(e)
}

// heldLimitMessage is the text of the one limit error: the held CLI report
// that names the limit (the first one when several do), else the first held
// one, else fallback.
func heldLimitMessage(held []StreamEvent, fallback string) string {
	for _, e := range held {
		if MentionsUsageLimit(e.Message) {
			return e.Message
		}
	}
	if len(held) > 0 {
		return held[0].Message
	}
	return fallback
}

// usageLimitEvent is a bridged attempt's usage limit error: the CLI's message,
// the account, and what is known of the reset. cooldownEnd is the cooldown the
// router just wrote (the estimate).
func (r *Router) usageLimitEvent(acc accounts.Account, message, cliText string, cooldownEnd time.Time, now time.Time) StreamEvent {
	e := StreamEvent{Type: "error", Terminal: true, Message: message, Code: CodeUsageLimit,
		ErrorClass: usageLimitClass(cliText), Brand: acc.Brand, Account: acc.ID}
	window := ""
	var usageReset time.Time
	if r.usageWindows != nil {
		if kind, resets, ok := r.usageWindows(acc); ok {
			window = kind
			if resets.After(now) {
				usageReset = resets
			}
		}
	}
	switch {
	case !providerEpochReset(cliText).IsZero():
		e.RetryAt, e.RetrySource = providerEpochReset(cliText), RetrySourceProvider
	case !usageReset.IsZero():
		e.RetryAt, e.RetrySource = usageReset, RetrySourceUsageWindow
	case !providerWallClockReset(cliText, now).IsZero():
		e.RetryAt, e.RetrySource = providerWallClockReset(cliText, now), RetrySourceProvider
	case !cooldownEnd.IsZero():
		e.RetryAt, e.RetrySource = cooldownEnd, RetrySourceEstimate
	}
	if window == "" {
		window = textLimitWindow(acc.Brand, cliText)
	}
	e.LimitWindow = window
	fallback := r.hasUsableAccount(acc)
	e.HasFallback = &fallback
	return e
}

// hasUsableAccount reports whether another active account of acc's brand is a
// candidate right now (not cooling down, resolvable here).
func (r *Router) hasUsableAccount(acc accounts.Account) bool {
	return len(r.UsableOthers(acc.Brand, acc.ID)) > 0
}

// UsableOthers are the accounts of brand, other than exceptID, that are
// candidates right now: the same rule a failover uses (active, not cooling
// down, resolvable on this machine). The usage limit card's "has a fallback"
// and the chat account move's list of targets both read it, so they agree.
func (r *Router) UsableOthers(brand, exceptID string) []accounts.Account {
	var out []accounts.Account
	for _, a := range r.candidates(brand, "", false) {
		if a.ID != exceptID && a.Brand == brand {
			out = append(out, a)
		}
	}
	return out
}

// usageLimitClass is the limit's error_class: a spent quota when the CLI says
// so, otherwise a rate limit (a window that resets on its own).
func usageLimitClass(text string) string {
	t := strings.ToLower(text)
	if strings.Contains(t, "quota") {
		return "quota_exhausted"
	}
	return "rate_limited"
}

// textLimitWindow names the window a Claude limit message is about, from the
// CLI's words: its session limit is the five-hour window.
func textLimitWindow(brand, text string) string {
	if brand != "claude" {
		return ""
	}
	t := strings.ToLower(text)
	switch {
	case strings.Contains(t, "session limit"), strings.Contains(t, "5-hour limit"), strings.Contains(t, "five-hour limit"):
		return "five_hour"
	case strings.Contains(t, "weekly limit"):
		return "weekly"
	}
	return ""
}

var epochResetPattern = regexp.MustCompile(`(?i)limit reached\|(\d{10,13})\b`)

// providerEpochReset reads "…limit reached|<unix seconds or ms>", the reset
// time the Claude CLI puts in its limit message. Zero when absent.
func providerEpochReset(text string) time.Time {
	m := epochResetPattern.FindStringSubmatch(text)
	if m == nil {
		return time.Time{}
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil || n <= 0 {
		return time.Time{}
	}
	if len(m[1]) == 13 {
		return time.UnixMilli(n).UTC()
	}
	return time.Unix(n, 0).UTC()
}

var wallClockResetPattern = regexp.MustCompile(`(?i)resets?\s+(?:at\s+)?(?:(?:on\s+)?([a-z]{3})[a-z]*\.?\s+(\d{1,2}),?\s+(?:at\s+)?)?(\d{1,2})(?::(\d{2}))?\s*(am|pm)?\s*\(([A-Za-z_]+(?:/[A-Za-z_+\-0-9]+)*)\)`)

var monthNames = []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}

// providerWallClockReset reads "resets 1am (Europe/Istanbul)" (the confirmed
// Claude wording), "resets 2:30pm (UTC)" and "resets Oct 30, 2pm (<zone>)": the
// next such time after now in that zone. A time without a zone cannot be
// placed and gives zero, as does an unknown zone.
func providerWallClockReset(text string, now time.Time) time.Time {
	m := wallClockResetPattern.FindStringSubmatch(text)
	if m == nil {
		return time.Time{}
	}
	monthName, dayText, hourText, minuteText, meridiem, zone := m[1], m[2], m[3], m[4], m[5], m[6]
	if meridiem == "" && minuteText == "" {
		return time.Time{}
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return time.Time{}
	}
	hour, _ := strconv.Atoi(hourText)
	minute := 0
	if minuteText != "" {
		minute, _ = strconv.Atoi(minuteText)
	}
	if meridiem != "" {
		if hour < 1 || hour > 12 {
			return time.Time{}
		}
		hour %= 12
		if strings.EqualFold(meridiem, "pm") {
			hour += 12
		}
	}
	if hour > 23 || minute > 59 {
		return time.Time{}
	}
	local := now.In(loc)
	if monthName != "" {
		month := 0
		for i, name := range monthNames {
			if strings.EqualFold(monthName, name) {
				month = i + 1
			}
		}
		day, _ := strconv.Atoi(dayText)
		if month == 0 || day < 1 || day > 31 {
			return time.Time{}
		}
		at := time.Date(local.Year(), time.Month(month), day, hour, minute, 0, 0, loc)
		if at.Before(now.Add(-24 * time.Hour)) {
			at = time.Date(local.Year()+1, time.Month(month), day, hour, minute, 0, 0, loc)
		}
		return at.UTC()
	}
	at := time.Date(local.Year(), local.Month(), local.Day(), hour, minute, 0, 0, loc)
	if !at.After(now) {
		at = time.Date(local.Year(), local.Month(), local.Day()+1, hour, minute, 0, 0, loc)
	}
	return at.UTC()
}

// stderrLimitLine is the first line of stderr that reads as a usage limit,
// masked and capped like any stderr the client sees; "" when none does.
func stderrLimitLine(stderr string) string {
	for _, line := range strings.Split(stderr, "\n") {
		if MentionsUsageLimit(line) {
			return stderrDiag(line)
		}
	}
	return ""
}
