package approval

import (
	"encoding/json"
	"strings"
	"testing"

	"amadeus/internal/harness/tools"
)

// A new note and an addition are free; what the person wrote is changed or
// removed only after a card that says what (Ada, 2026-12-25).
func TestNoteWritesAskOnlyBeforeChangingWhatStands(t *testing.T) {
	for input, want := range map[string]string{
		`{"action":"create","path":"a.md","content":"x"}`:                           "",
		`{"action":"append","path":"a.md","content":"x"}`:                           "",
		`{"action":"replace","path":"a.md"}`:                                        "", // refused by the tool
		`{"action":"yok","path":"a.md"}`:                                            "",
		`{"action":"delete","path":"Ev/a.md"}`:                                      "MemoryWrite:delete:Ev/a.md",
		`{"action":"replace","path":"Ev/a.md","old_text":"eski","new_text":"yeni"}`: "MemoryWrite:replace:Ev/a.md",
	} {
		req := Classify(tools.Call{Name: tools.ToolMemoryWrite, Input: json.RawMessage(input)})
		if want == "" {
			if req.NeedsApproval() {
				t.Errorf("%s asks", input)
			}
			continue
		}
		if !req.NeedsApproval() || len(req.Signatures) != 1 || req.Signatures[0] != want || !strings.Contains(req.Summary, "Ev/a.md") {
			t.Errorf("%s: %+v", input, req)
		}
		if strings.Contains(input, "eski") && (!strings.Contains(req.Summary, "eski") || !strings.Contains(req.Summary, "yeni")) {
			t.Errorf("the card does not say the change: %q", req.Summary)
		}
	}
}

func TestANoteCardMasksWhatLooksLikeAKey(t *testing.T) {
	key := "sk-" + strings.Repeat("a1B2", 10)
	req := Classify(tools.Call{Name: tools.ToolMemoryWrite, Input: json.RawMessage(`{"action":"replace","path":"a.md","old_text":"eski","new_text":"` + key + `"}`)})
	if !req.NeedsApproval() || strings.Contains(req.Summary+string(req.Input), key) || !strings.Contains(string(req.Input), "eski") {
		t.Errorf("%q %s", req.Summary, req.Input)
	}
}
