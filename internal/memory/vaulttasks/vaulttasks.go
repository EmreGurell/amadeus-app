// Package vaulttasks parses to-do items out of two vault note shapes
// (Amadeus#10): an Obsidian kanban-plugin board ("- [ ] emoji **Title** ·
// [[Link]]" checkbox lines under "## " section headings, stopping at the
// plugin's trailing "%% kanban:settings %%" block) and a Daily note's
// "## Sıradaki" checklist (plain "- [ ] text" lines, sometimes wrapped
// across indented continuation lines). Read-only: this package only
// extracts structured items and a stable per-line ID, it never writes
// anything - see internal/httpapi's vault endpoints and
// internal/memory/approval for the write side (always approval-gated).
package vaulttasks

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
)

// KanbanItem is one open (unchecked) checkbox item found on a kanban board.
type KanbanItem struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Priority string `json:"priority"` // "🔴" | "🟡" | "🟢" | ""
	Section  string `json:"section"`
	RawLine  string `json:"-"` // the exact source line - used as original_line when proposing a completion, never serialized to the API response
}

// DailyTask is one open (unchecked) checkbox item found in a Daily note's
// "## Sıradaki" section.
type DailyTask struct {
	ID      string `json:"id"`
	Text    string `json:"text"`
	RawLine string `json:"-"` // the exact first physical line - continuation lines are folded into Text but never into RawLine
}

var (
	checkboxRe = regexp.MustCompile(`^- \[([ xX])\] (.*)$`)
	priorityRe = regexp.MustCompile(`^(🔴|🟡|🟢)\s*`)
	headingRe  = regexp.MustCompile(`^##\s+(.*)$`)
)

// StableID returns a short, stable identifier for a raw checkbox line -
// used both when listing (so the frontend has something to send back) and
// when completing (so the gateway can re-find and verify the exact same
// line before editing it). Two byte-identical lines collide to the same ID
// on purpose (see the spec's Edge Cases: real duplicate lines are unlikely,
// and completing matches the first occurrence).
func StableID(rawLine string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(rawLine)))
	return hex.EncodeToString(sum[:])[:12]
}

// ParseKanban extracts open checkbox items from an Obsidian kanban-plugin
// board's body. projectFilter, when non-empty, keeps only items whose
// checkbox line contains it verbatim (e.g. "[[Projects/Amadeus]]") -
// matching against the raw line, not just the title, since the project
// link normally trails the title on the same line.
func ParseKanban(body, projectFilter string) []KanbanItem {
	var out []KanbanItem
	section := ""
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "%%") {
			break
		}
		if m := headingRe.FindStringSubmatch(line); m != nil {
			section = strings.TrimSpace(m[1])
			continue
		}
		m := checkboxRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		if strings.ToLower(m[1]) == "x" {
			continue // done items are excluded - this endpoint only surfaces open work
		}
		if projectFilter != "" && !strings.Contains(line, projectFilter) {
			continue
		}

		rest := m[2]
		priority := ""
		if pm := priorityRe.FindStringSubmatch(rest); pm != nil {
			priority = pm[1]
			rest = strings.TrimSpace(rest[len(pm[0]):])
		}
		// Title should be plain, readable text - strip the trailing
		// "· [[links]]" section (Section already carries board position,
		// and callers already filtered by project) and the **bold**
		// markdown wrapping this vault's kanban convention always puts
		// around the title.
		rest = strings.TrimSpace(strings.SplitN(rest, "·", 2)[0])
		rest = strings.TrimSpace(strings.Trim(rest, "*"))

		out = append(out, KanbanItem{
			ID:       StableID(line),
			Title:    rest,
			Priority: priority,
			Section:  section,
			RawLine:  line,
		})
	}
	return out
}

// ParseDailyTasks extracts open checkbox items from a Daily note's
// "## Sıradaki" section. Returns nil (not an error) if that heading isn't
// present - not every day's note has one. A checkbox line's wrapped
// continuation (plain indented text on the following line(s), common in
// this vault's daily notes) is folded into that task's Text; RawLine stays
// the first physical line only, so completing a wrapped task still only
// ever replaces that one line.
func ParseDailyTasks(body string) []DailyTask {
	section := extractSection(strings.Split(body, "\n"), "Sıradaki")
	if section == nil {
		return nil
	}

	var out []DailyTask
	openIdx := -1
	for _, line := range section {
		if m := checkboxRe.FindStringSubmatch(line); m != nil {
			if strings.ToLower(m[1]) == "x" {
				openIdx = -1
				continue
			}
			out = append(out, DailyTask{ID: StableID(line), Text: strings.TrimSpace(m[2]), RawLine: line})
			openIdx = len(out) - 1
			continue
		}

		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			openIdx = -1 // a blank line ends the current task's continuation, not just a pause
			continue
		}
		if openIdx >= 0 {
			out[openIdx].Text += " " + trimmed
		}
	}
	return out
}

// extractSection returns the lines strictly between a "## {heading}" line
// and the next "## " heading (or end of body). nil if heading isn't found.
func extractSection(lines []string, heading string) []string {
	start := -1
	for i, line := range lines {
		if m := headingRe.FindStringSubmatch(line); m != nil && strings.TrimSpace(m[1]) == heading {
			start = i + 1
			break
		}
	}
	if start == -1 {
		return nil
	}

	end := len(lines)
	for i := start; i < len(lines); i++ {
		if headingRe.MatchString(lines[i]) {
			end = i
			break
		}
	}
	return lines[start:end]
}
