package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"amadeus/internal/harness/tools"
)

func TestChatStreamRejectsInvalidPerMessageSkills(t *testing.T) {
	lookup := func(id string) (chatSkill, bool) {
		known := map[string]chatSkill{
			"prompt": {ID: "prompt", Name: "Planning", Type: "prompt", Content: "Plan the work."},
			"mcp":    {ID: "mcp", Name: "Tools", Type: "mcp", Content: ""},
		}
		skill, ok := known[id]
		return skill, ok
	}
	cases := []struct {
		name, ids, want string
	}{
		{name: "unknown id", ids: `"missing"`, want: "skill bulunamadı: missing"},
		{name: "mcp skill", ids: `"mcp"`, want: "yalnız yönerge skilleri tek mesajda kullanılabilir: Tools"},
		{name: "more than three", ids: `"prompt","prompt","prompt","prompt"`, want: "tek mesajda en fazla 3 skill kullanılabilir"},
	}
	router := testRouter(t, &fakeStreamExecutor{})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/v1/chat/stream",
				strings.NewReader(`{"brand":"claude","prompt":"go","skill_ids":[`+tc.ids+`]}`))
			response := httptest.NewRecorder()
			handleChatStream(response, request, router, chatStreamDeps{resolveSkill: lookup})
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), tc.want) {
				t.Fatalf("status=%d body=%q, want 400 containing %q", response.Code, response.Body.String(), tc.want)
			}
		})
	}
}

func TestResolveChatSkillInstructionsDeduplicatesAndKeepsEmptyInputUnchanged(t *testing.T) {
	lookup := func(id string) (chatSkill, bool) {
		if id != "planning" {
			return chatSkill{}, false
		}
		return chatSkill{ID: id, Name: "Planning", Type: "prompt", Content: "Plan carefully."}, true
	}
	ids, instructions, err := resolveChatSkillInstructions([]string{"planning", "planning"}, lookup)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != "planning" {
		t.Fatalf("unique ids = %v, want [planning]", ids)
	}
	if instructions != "### Skill: Planning\nPlan carefully." {
		t.Fatalf("instructions do not contain the expected heading and content: %q", instructions)
	}

	emptyIDs, emptyInstructions, err := resolveChatSkillInstructions(nil, lookup)
	if err != nil || emptyIDs != nil || emptyInstructions != "" {
		t.Fatalf("empty input = (%v, %q, %v), want (nil, empty, nil)", emptyIDs, emptyInstructions, err)
	}
}

func TestChatSkillInstructionLimitsUseUnicodeCodePoints(t *testing.T) {
	one := chatSkill{Name: "One", Content: strings.Repeat("a", maxChatSkillContentRunes) + "🌱"}
	oneInstructions := chatSkillInstructions([]chatSkill{one})
	oneContent := strings.SplitN(oneInstructions, "### Skill: One\n", 2)[1]
	if got := len([]rune(oneContent)); got != maxChatSkillContentRunes {
		t.Fatalf("one-skill content has %d runes, want %d", got, maxChatSkillContentRunes)
	}
	if !strings.HasSuffix(oneContent, chatSkillTruncationMarker) {
		t.Fatalf("one-skill content missing truncation marker: %q", oneContent[len(oneContent)-20:])
	}

	large := strings.Repeat("🌱", maxChatSkillTotalRunes)
	three := []chatSkill{
		{Name: "One", Content: large}, {Name: "Two", Content: large}, {Name: "Three", Content: large},
	}
	instructions := chatSkillInstructions(three)
	var totalRunes int
	for _, skill := range three {
		content := strings.SplitN(instructions, "### Skill: "+skill.Name+"\n", 2)[1]
		content = strings.SplitN(content, "\n\n### Skill:", 2)[0]
		if got := len([]rune(content)); got > maxChatSkillContentRunes || got > maxChatSkillTotalRunes/len(three) {
			t.Fatalf("%s content has %d runes, over its limit", skill.Name, got)
		}
		if !strings.HasSuffix(content, chatSkillTruncationMarker) {
			t.Fatalf("%s content missing truncation marker", skill.Name)
		}
		totalRunes += len([]rune(content))
	}
	if totalRunes != maxChatSkillTotalRunes {
		t.Fatalf("total skill content has %d runes, want %d", totalRunes, maxChatSkillTotalRunes)
	}
}

func TestChatTurnPutsSkillInstructionsInThePromptNotTheRequests(t *testing.T) {
	const instructions = "### Skill: Planning\nPlan carefully."
	turn := &chatTurn{brand: "codex", body: chatStreamRequest{
		Prompt: "review", DisplayPrompt: "review", SkillIDs: []string{"planning"}, SkillInstructions: instructions,
	}}
	turn.applyTurnContext()
	want := chatSkillBlockOpen + "\n" + chatSkillBlockFrame + "\n\n" + instructions + "\n" + chatSkillBlockClose + "\n\nreview"
	if got := turn.request().Prompt; got != want {
		t.Fatalf("CLI/router prompt = %q, want %q", got, want)
	}
	if turn.body.DisplayPrompt != "review" {
		t.Fatalf("display prompt = %q, want what the user typed", turn.body.DisplayPrompt)
	}
	bridge := turn.chatBridgeEngineRequest(&chatSession{chatMetadata: chatMetadata{ID: "chat-1", WorkDir: t.TempDir()}},
		"brand:codex", "account-1", nil, nil, 0)
	if strings.Contains(bridge.ProjectInstructions+bridge.ProjectSourceIndex, "Plan carefully.") {
		t.Fatal("skill text reached the MCP bridge request")
	}
}

// H2.9c: each body in the block a user-picked skill travels in opens with
// the same header line the native Skill tool's result does, so the model
// sees one form for a skill body. The limits are the tool's too.
func TestChatSkillBlockSharesTheSkillToolShape(t *testing.T) {
	instructions := chatSkillInstructions([]chatSkill{
		{Name: "Planning", Content: "Plan carefully."},
		{Name: "Code Review", Content: "Read the tests first."},
	})
	block := chatSkillBlock(instructions)
	res := tools.NewSkill([]tools.SkillEntry{{Name: "Planning", Content: "Plan carefully."}}).Execute(context.Background(), json.RawMessage(`{"skill":"Planning"}`))
	if !strings.Contains(block, res.Output) {
		t.Fatalf("the Skill tool's body %q does not appear verbatim in the chat block:\n%s", res.Output, block)
	}
	if maxChatSkillContentRunes != tools.SkillContentMaxRunes {
		t.Fatal("chat and tool per-skill limits differ")
	}
}
