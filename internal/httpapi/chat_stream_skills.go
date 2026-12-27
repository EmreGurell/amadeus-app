package httpapi

import (
	"fmt"
	"regexp"
	"strings"

	"amadeus/internal/harness/tools"
)

const (
	maxChatSkillIDs           = 3
	maxChatSkillContentRunes  = tools.SkillContentMaxRunes
	maxChatSkillTotalRunes    = 48_000
	chatSkillTruncationMarker = "[truncated]"
)

// Per-message skill instructions travel in the user message, not the system
// prompt (H2.2c). The system prompt is the start of the provider's cached
// prefix: a skill that entered it for one turn and left it the next rewrote
// the whole conversation twice at full price. In the user message the block
// is written once and stays in the history like the rest of that message;
// that is the trade-off (it keeps taking context space on later turns, where
// before it was gone after its turn), and the frame sentence scopes it to
// this message so the behaviour stays the same.
//
// Each skill's header line is the one the native Skill tool's result starts
// with (tools.SkillHeader; H2.9c), so the model sees one form for a skill
// body.
const (
	chatSkillBlockOpen  = "<skill_talimatlari>"
	chatSkillBlockClose = "</skill_talimatlari>"
	chatSkillBlockFrame = "Bu talimatlar yalnız bu mesaj için seçilen skill'lerden gelir; bu mesajı yanıtlarken uygula."
)

// chatSkillTagRe matches the block's own tags in any case and with inner
// spaces, so skill content cannot close the block early (the same
// neutralization internal/harness/instructions applies to its block).
var chatSkillTagRe = regexp.MustCompile(`(?i)<\s*(/?)\s*skill_talimatlari(?:\s[^<>]{0,64})?>`)

// chatProjectSourcesChangedNote is added to the user message, never to the
// system prompt, when the project's current source index differs from the one
// pinned to the chat session. The tool name is the one the pinned index
// itself uses (agents.projectSourceIndex), so the model sees one name.
const chatProjectSourcesChangedNote = "<proje_kaynaklari_notu>Proje kaynak listesi bu sohbet başladıktan sonra değişti; güncel liste için " +
	tools.ToolProjectSourcesSearch + " aracını kullan.</proje_kaynaklari_notu>"

type chatSkill struct {
	ID      string
	Name    string
	Type    string
	Content string
	Source  string
	Active  *bool
}

func chatSkillLookup(deps *SkillsDeps) func(string) (chatSkill, bool) {
	return func(id string) (chatSkill, bool) {
		if deps == nil || deps.Table == nil {
			return chatSkill{}, false
		}
		skill, ok := deps.Table.Resolve(id)
		if !ok {
			return chatSkill{}, false
		}
		return chatSkill{ID: skill.ID, Name: skill.Name, Type: skill.Type, Content: skill.Content, Source: skill.Source, Active: skill.Active}, true
	}
}

func hasChatSkillContent(skill chatSkill) bool { return strings.TrimSpace(skill.Content) != "" }

func resolveChatSkillInstructions(ids []string, lookup func(string) (chatSkill, bool)) ([]string, string, error) {
	if len(ids) > maxChatSkillIDs {
		return nil, "", fmt.Errorf("tek mesajda en fazla %d skill kullanılabilir", maxChatSkillIDs)
	}
	if len(ids) == 0 {
		return nil, "", nil
	}

	uniqueIDs := make([]string, 0, len(ids))
	resolved := make([]chatSkill, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		var skill chatSkill
		var ok bool
		if lookup != nil {
			skill, ok = lookup(id)
		}
		if !ok {
			return nil, "", fmt.Errorf("skill bulunamadı: %s", id)
		}
		if skill.Type != "prompt" {
			return nil, "", fmt.Errorf("yalnız yönerge skilleri tek mesajda kullanılabilir: %s", skill.Name)
		}
		uniqueIDs = append(uniqueIDs, id)
		resolved = append(resolved, skill)
	}
	return uniqueIDs, chatSkillInstructions(resolved), nil
}

func chatSkillInstructions(skills []chatSkill) string {
	if len(skills) == 0 {
		return ""
	}
	contentBudget := maxChatSkillContentRunes
	if totalBudget := maxChatSkillTotalRunes / len(skills); totalBudget < contentBudget {
		contentBudget = totalBudget
	}
	markerRunes := len([]rune(chatSkillTruncationMarker))
	var sections []string
	for _, skill := range skills {
		content := skill.Content
		runes := []rune(content)
		if len(runes) > contentBudget {
			keep := contentBudget - markerRunes
			content = string(runes[:keep]) + chatSkillTruncationMarker
		}
		sections = append(sections, tools.SkillHeader(skill.Name)+"\n"+content)
	}
	return strings.Join(sections, "\n\n")
}

// chatSkillBlock wraps resolved skill instructions for the user message.
func chatSkillBlock(instructions string) string {
	if strings.TrimSpace(instructions) == "" {
		return ""
	}
	body := chatSkillTagRe.ReplaceAllString(instructions, `<\${1}skill_talimatlari>`)
	return chatSkillBlockOpen + "\n" + chatSkillBlockFrame + "\n\n" + body + "\n" + chatSkillBlockClose
}

// chatModelPrompt is the user message the model receives: the sources note,
// then the memory update (memoryNote, H4.1e: the layers another session
// changed since the chat's block was pinned), then the skill block, then what
// the user sent. With none, prompt is returned unchanged. When the client
// rebuilt earlier context into prompt (fork's first turn, Ollama: prompt ends
// with typed, display_prompt), the prefix goes right before the typed text,
// so the rebuilt earlier messages keep the bytes they have on every other
// turn.
func chatModelPrompt(prompt, typed string, sourcesChanged bool, memoryNote, skillInstructions string) string {
	var parts []string
	if sourcesChanged {
		parts = append(parts, chatProjectSourcesChangedNote)
	}
	if memoryNote != "" {
		parts = append(parts, memoryNote)
	}
	if block := chatSkillBlock(skillInstructions); block != "" {
		parts = append(parts, block)
	}
	if len(parts) == 0 {
		return prompt
	}
	prefix := strings.Join(parts, "\n\n") + "\n\n"
	if typed != "" && len(typed) < len(prompt) && strings.HasSuffix(prompt, typed) {
		cut := len(prompt) - len(typed)
		return prompt[:cut] + prefix + typed
	}
	return prefix + prompt
}
