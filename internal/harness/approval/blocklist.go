// Package approval is the harness's live permission gate: the thing that makes
// a tool call stop and wait for a human answer.
//
// This is what `claude -p` structurally cannot do. In non-interactive mode the
// CLI never raises a pending permission request - it decides internally and
// returns "permission denied" (its own --help: "The workspace trust dialog is
// skipped when Claude is run in non-interactive mode"). Once tool execution
// moves into Amadeus, the decision point moves with it, and a real approval
// prompt becomes possible for the first time (Amadeus#20).
//
// Layers run in order: blocklist (never passable), approval mode, rule table (which
// tools ask at all), and decision scope (once/session/always/deny).
package approval

import "regexp"

// blockRule is one hardline pattern plus the plain-language reason shown to
// the user and the model when it fires.
//
// perSegment says where the pattern is matched, and the distinction is load
// bearing in both directions:
//
//   - false (default): matched against the WHOLE command line. Required for
//     shapes that are built out of operators - a fork bomb and a
//     `curl … | sh` stop matching the moment you split on `|`.
//   - true: matched against each segment separately. Required for patterns
//     anchored to the start of a command, so `go build && reboot` is caught
//     while `echo 'reboot notları'` is not.
type blockRule struct {
	re         *regexp.Regexp
	reason     string
	perSegment bool
}

// blocklist holds irreversible operations. These are refused even when the
// user has previously said "always allow" for a matching signature - that is
// the entire point of the layer, and it has its own test.
//
// Fixed patterns, no LLM judgement: a model asked to rate risk can be talked
// out of its answer, and a security control that argues is not a control. The
// tradeoff is honest and recorded in Amadeus#20: this is an accident
// preventer, not a security boundary. A determined shell can hide any of these
// behind a variable, and nothing here pretends otherwise.
var blocklist = []blockRule{
	{
		// Recursive delete aimed at the filesystem root or the home directory.
		re:     regexp.MustCompile(`(?i)\brm\s+(-[a-zA-Z]*[rR][a-zA-Z]*\s+|-[a-zA-Z]*[fF][a-zA-Z]*\s+)+(/|/\*|~|~/\*|\$HOME|\${HOME})(\s|$|/\*)`),
		reason: "kök veya ev dizinini özyinelemeli silme",
	},
	{
		re:     regexp.MustCompile(`(?i)--no-preserve-root`),
		reason: "rm'in kök koruma kaldırma bayrağı",
	},
	{
		// Classic fork bomb, with or without spaces.
		re:     regexp.MustCompile(`:\s*\(\s*\)\s*\{[^}]*\|\s*:\s*&[^}]*\}\s*;\s*:`),
		reason: "fork bomb",
	},
	{
		re:     regexp.MustCompile(`(?i)\bdd\b[^|;&]*\bof=/dev/`),
		reason: "disk aygıtına doğrudan yazma",
	},
	{
		re:     regexp.MustCompile(`(?i)\bmkfs(\.[a-z0-9]+)?\b`),
		reason: "dosya sistemi biçimlendirme",
	},
	{
		re:     regexp.MustCompile(`(?i)\bchmod\s+(-[a-zA-Z]+\s+)*777\s+(/|/etc|/usr|/var|/bin|/sbin)(\s|$)`),
		reason: "sistem dizinine 777 izni",
	},
	{
		// curl/wget piped into a shell - the standard remote-code-execution
		// shape, and one a model reaches for often because install docs use it.
		re:     regexp.MustCompile(`(?i)\b(curl|wget)\b[^|]*\|\s*(sudo\s+)?(ba|z|k)?sh\b`),
		reason: "indirilen içeriği doğrudan kabuğa aktarma",
	},
	{
		re:     regexp.MustCompile(`(?i)\b(DROP\s+(TABLE|DATABASE|SCHEMA)|TRUNCATE\s+TABLE)\b`),
		reason: "yıkıcı SQL",
	},
	{
		// Force push. --force-with-lease deliberately survives: it refuses when
		// the remote moved, which makes it the safe form. The trailing (\s|$)
		// is what distinguishes them, and it is why no lookahead is needed -
		// Go's RE2 has none.
		re:     regexp.MustCompile(`(?i)\bgit\s+push\b[^;&|]*\s(--force|-f)(\s|$)`),
		reason: "zorla push (--force-with-lease kullan)",
	},
	{
		// Anchored to the start of a segment, unlike the rules above.
		// "shutdown" and "reboot" are ordinary words: `echo 'reboot notları' >
		// x.md` must not be blocked, and an unanchored \breboot\b blocks it.
		// The other rules can stay position-free because their shapes
		// (rm -rf /, mkfs, dd of=/dev/) do not occur in prose.
		re:         regexp.MustCompile(`(?i)^\s*(sudo\s+)?(shutdown|reboot|halt|poweroff)\b`),
		reason:     "makineyi kapatma veya yeniden başlatma",
		perSegment: true,
	},
	{
		re:     regexp.MustCompile(`(?i)>\s*/dev/(sd|nvme|disk|hd)`),
		reason: "blok aygıtına yönlendirme",
	},
}

// agentBoundaryRules are not part of the Amadeus#20 destructive-operation
// list (BlocklistSize stays 11). They keep an agent from answering approval
// cards, or choosing a chat's approval mode, through the shell (D11).
var agentBoundaryRules = []blockRule{
	{
		// Accident preventer, not a boundary: the real separation is that no
		// tool offers approval at all.
		re:     regexp.MustCompile(`(?i)\bamadeus\s+approve\b|/v1/harness/approvals\b`),
		reason: "onay kararı vermek kullanıcıya aittir; ajan onay kartını yanıtlayamaz",
	},
	{
		// Same kind of accident preventer. A chat's recorded mode reaches every
		// sub-agent in its room (docs/agent/room-approval-inheritance.md), so an
		// agent must not set it through the shell either.
		re:     regexp.MustCompile(`(?i)/v1/chat/approval-mode\b`),
		reason: "onay modunu seçmek kullanıcıya aittir; ajan onay modunu değiştiremez",
	},
}

// Blocked reports whether command hits the blocklist, with the reason.
//
// Each rule is matched at its own scope (see blockRule.perSegment): most
// against the whole line, the anchored ones against each segment. Doing it all
// one way breaks in one direction or the other - whole-line only lets
// `go build && reboot` through, segment-only stops a fork bomb from matching
// at all.
//
// Only bash commands are checked. The file tools cannot express any of these
// operations, and running their arguments through shell-shaped patterns would
// produce false positives (a file legitimately named "reboot-notes.md" is not
// a shutdown command).
//
// The per-segment rules see every parsed command (at any depth, so
// `(reboot)`, `{ reboot; }` and `if x; then reboot; fi` are caught) and also
// the compatibility split (blockView.compat), which keeps every place the
// earlier text splitter found a segment start. Every rule also sees each
// command normalized to its executable words. A command the parser cannot
// analyze is matched more broadly instead (unanalyzedBlockView).
//
// Since H5.1b the view also holds what wrappers run (`env reboot`, `nice sudo
// rm -rf /`, `find -exec`), and a script a command runs (`bash -c '…'`, eval,
// ssh, watch) is checked as a command of its own, up to maxUnwrap deep. Both
// only add matches.
func Blocked(command string) (string, bool) { return blockedAt(command, 0) }

func blockedAt(command string, depth int) (string, bool) {
	view := blockSegments(command)
	segments := append(append([]string(nil), view.compat...), view.commands...)
	if len(segments) == 0 {
		segments = []string{command}
	}
	for _, rule := range blocklist {
		if !rule.perSegment {
			if rule.re.MatchString(command) || (view.relaxed != "" && rule.re.MatchString(view.relaxed)) {
				return rule.reason, true
			}
		}
		for _, seg := range segments {
			if rule.perSegment && rule.re.MatchString(seg) {
				return rule.reason, true
			}
		}
		for _, seg := range view.normalized {
			// Normalizing quoted arguments must not turn `echo 'git push
			// --force'` into an executable push. Additional matches start
			// at the actual command, preserving the legacy prose behavior.
			if location := rule.re.FindStringIndex(seg); location != nil && location[0] == 0 {
				return rule.reason, true
			}
		}
	}
	for _, rule := range agentBoundaryRules {
		if rule.re.MatchString(command) {
			return rule.reason, true
		}
	}
	if depth < maxUnwrap {
		for _, script := range view.scripts {
			if reason, blocked := blockedAt(script, depth+1); blocked {
				return reason, true
			}
		}
	}
	return "", false
}

// BlocklistSize returns how many rules are active, for diagnostics and to keep
// the documented count honest.
func BlocklistSize() int { return len(blocklist) }
