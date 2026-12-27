package harness

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"amadeus/internal/harness/tools"
)

// ToolSearch results in compaction (H2.9d). A ToolSearch result carries the
// schemas of the deferred tools the model is about to call through CallTool;
// pruning it would leave the model guessing arguments. So:
//
//   - pruning keeps the newest successful ToolSearch result verbatim, within
//     what is left of the skill bodies' budget (compactPlan.skillKeep; the two
//     share it, skills first); older results, and one that does not fit, are
//     pruned like any result;
//   - a summary is followed by one line naming the tools whose schemas were
//     handed over in the summarized part, never the schemas: the model
//     searches again (a CallTool error also carries the target's schema).

// searchedTools reports the tools a successful ToolSearch result m handed
// over; false for any other message.
func searchedTools(m Message) ([]string, bool) {
	if m.Role != RoleTool || m.ToolName != tools.ToolToolSearch || m.IsError {
		return nil, false
	}
	names := tools.SearchedToolNames(m.Content)
	return names, len(names) > 0
}

// protectedToolSearchResult is the index of the newest ToolSearch result that
// handed over schemas, when it fits budget tokens; -1 otherwise.
func protectedToolSearchResult(messages []Message, budget int, mc mediaCost) int {
	for i := len(messages) - 1; i >= 0; i-- {
		if _, ok := searchedTools(messages[i]); !ok {
			continue
		}
		if estimateMessage(messages[i], mc) <= budget {
			return i
		}
		return -1
	}
	return -1
}

// searchedToolNames lists, in order of first hand-over, the tools whose
// schemas messages' ToolSearch results carry.
func searchedToolNames(messages []Message) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range messages {
		names, _ := searchedTools(m)
		for _, name := range names {
			if !seen[name] {
				seen[name] = true
				out = append(out, name)
			}
		}
	}
	return out
}

// summarizedSearchedTools is the tools whose schemas head (the part a summary
// replaces) carried and the kept tail does not carry again.
func summarizedSearchedTools(head, tail []Message) []string {
	inTail := map[string]bool{}
	for _, name := range searchedToolNames(tail) {
		inTail[name] = true
	}
	var out []string
	for _, name := range searchedToolNames(head) {
		if !inTail[name] {
			out = append(out, name)
		}
	}
	return out
}

// The reminder line's bounds: at most this many names, the whole line (its
// newline apart) at most this many runes, each name cut at reminderNameRunes.
// The tools left out are counted.
const (
	reminderMaxNames  = 20
	reminderMaxRunes  = 600
	reminderNameRunes = 80
)

// searchedToolsReminderLine is the one line the summary block carries for
// them; "" when none. It names at most reminderMaxNames tools and stays within
// reminderMaxRunes; the rest are "ve N tane daha".
func searchedToolsReminderLine(names []string) string {
	if len(names) == 0 {
		return ""
	}
	line := func(shown []string) string {
		text := "Şemaları yüklenmiş araçlar: " + strings.Join(shown, ", ")
		if left := len(names) - len(shown); left > 0 {
			text += fmt.Sprintf(" ve %d tane daha", left)
		}
		return text + "; şema gerekiyorsa " + tools.ToolToolSearch + " ile yeniden ara."
	}
	shown := make([]string, 0, min(len(names), reminderMaxNames))
	for _, name := range names {
		if len(shown) == reminderMaxNames {
			break
		}
		if r := []rune(name); len(r) > reminderNameRunes {
			name = string(r[:reminderNameRunes])
		}
		// Always the first name; then only while the line (with the count of
		// the rest this name would leave) still fits.
		if len(shown) > 0 && utf8.RuneCountInString(line(append(shown[:len(shown):len(shown)], name))) > reminderMaxRunes {
			break
		}
		shown = append(shown, name)
	}
	return line(shown) + "\n"
}
