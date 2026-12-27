package harness

import (
	"fmt"
	"strings"

	"amadeus/internal/harness/tools"
)

// Loaded skill bodies in the native loop (H2.9c). The Skill tool hands a
// skill's instructions over as a tool result; to compaction that is just
// another tool result, and pruning it would leave the model working from a
// skill it can no longer see. So:
//
//   - pruning keeps the newest load of each skill verbatim, within a budget of
//     its own (compactSkillKeepMaxTokens); older loads of the same skill, and
//     whatever does not fit the budget, are pruned like any result, into a
//     placeholder that names the skill to reload;
//   - a summary is told not to copy skill bodies, and the block that replaces
//     the summarized part names the skills that were loaded there.
const (
	// compactSkillKeepMaxTokens caps the loaded skill bodies pruning keeps,
	// together. Claude Code re-attaches the latest call of each skill after
	// compaction within 25 000 tokens in total; the same total here. One body
	// is already capped by tools.SkillContentMaxRunes (24 000 runes, about
	// 8-10 000 estimated tokens), so the budget holds two or three skills -
	// more than a turn usually loads. It never exceeds the ordinary keep
	// share (compactPlan.keepTool): a small window keeps fewer skills rather
	// than failing to make room.
	compactSkillKeepMaxTokens = 25_000
)

// loadedSkill reports the skill whose body tool message m carries; false for
// any other message, an error, an "already loaded" answer or a placeholder.
func loadedSkill(m Message) (string, bool) {
	if m.Role != RoleTool || m.ToolName != tools.ToolSkill || m.IsError {
		return "", false
	}
	return tools.LoadedSkillName(m.Content)
}

// protectedSkillResults returns the indexes of the skill bodies pruning must
// keep: walking from the newest, each skill's newest load while the bodies
// kept so far fit keep tokens. A load the model has not seen yet is never
// pruned anyway; it still counts as its skill's newest load and against the
// budget.
func protectedSkillResults(messages []Message, keep int, mc mediaCost) map[int]bool {
	protected, _ := protectedSkillResultsUsed(messages, keep, mc)
	return protected
}

// protectedSkillResultsUsed is protectedSkillResults with the tokens the kept
// bodies take, keep+1 once one did not fit: what is left of keep goes to the
// newest ToolSearch result (H2.9d).
func protectedSkillResultsUsed(messages []Message, keep int, mc mediaCost) (map[int]bool, int) {
	protected := map[int]bool{}
	seen := map[string]bool{}
	used := 0
	for i := len(messages) - 1; i >= 0; i-- {
		name, ok := loadedSkill(messages[i])
		if !ok {
			continue
		}
		key := strings.ToLower(name)
		if seen[key] {
			continue // an older load of a skill already kept (or dropped)
		}
		seen[key] = true
		tok := estimateMessage(messages[i], mc)
		if used+tok > keep {
			// Over budget: this and every older skill's newest load fall to
			// ordinary pruning - the oldest go first.
			used = keep + 1
			continue
		}
		used += tok
		protected[i] = true
	}
	return protected, used
}

// prunedSkillPlaceholder replaces a pruned skill body. It starts with the
// pruned prefix (pruning twice changes nothing) and not with the skill
// header (it is no longer a loaded body).
func prunedSkillPlaceholder(name string) string {
	return fmt.Sprintf("%s — skill gövdesi budandı; gerekirse %s ile yeniden yükle: %s]", prunedToolResultPrefix, tools.ToolSkill, name)
}

// loadedSkillNames lists, in order of first load, the skills whose body
// messages carry.
func loadedSkillNames(messages []Message) []string {
	var names []string
	seen := map[string]bool{}
	for _, m := range messages {
		if name, ok := loadedSkill(m); ok && !seen[strings.ToLower(name)] {
			seen[strings.ToLower(name)] = true
			names = append(names, name)
		}
	}
	return names
}

// summarizedSkills is the skills loaded in head (the part a summary
// replaces) whose body the kept tail does not carry again: the ones the model
// is reminded of after the summary.
func summarizedSkills(head, tail []Message) []string {
	inTail := map[string]bool{}
	for _, name := range loadedSkillNames(tail) {
		inTail[strings.ToLower(name)] = true
	}
	var out []string
	for _, name := range loadedSkillNames(head) {
		if !inTail[strings.ToLower(name)] {
			out = append(out, name)
		}
	}
	return out
}

// skillReminderLine is the one line the summary block carries for skills
// loaded before the summary; "" when none.
func skillReminderLine(names []string) string {
	if len(names) == 0 {
		return ""
	}
	return "Yüklü skill'ler: " + strings.Join(names, ", ") + "; gövde gerekiyorsa " + tools.ToolSkill + " ile yeniden yükle.\n"
}

// compactSummarySkillNote is added to the summary instruction when the
// summarized conversation loaded skills: their names come back after the
// summary, their bodies can be reloaded, so copying them only costs room.
const compactSummarySkillNote = "\n7. " + tools.ToolSkill + " aracıyla yüklenen skill talimatlarını özete kopyalama; " +
	"skill'ler özetin ardından adlarıyla hatırlatılır ve gerekirse yeniden yüklenir."
