package harness

import (
	"reflect"
	"testing"
)

func TestCloseUnansweredToolCalls(t *testing.T) {
	asked := Message{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "a", Name: "Read"}, {ID: "b", Name: "Bash"}, {ID: "c", Name: "Write"}}}
	ran := Message{Role: RoleTool, ToolCallID: "a", ToolName: "Read", Content: "dosya"}
	in := []Message{{Role: RoleUser, Content: "selam"}, asked, ran}

	got := CloseUnansweredToolCalls(in, "t1", "")
	if len(in) != 3 {
		t.Fatalf("input changed: %d messages", len(in))
	}
	want := []Message{in[0], asked, ran,
		{Role: RoleTool, ToolCallID: "b", ToolName: "Bash", Content: UnansweredToolOutput, IsError: true, TurnID: "t1"},
		{Role: RoleTool, ToolCallID: "c", ToolName: "Write", Content: UnansweredToolOutput, IsError: true, TurnID: "t1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
	// Closed once: a second pass adds nothing.
	if again := CloseUnansweredToolCalls(got, "t1", ""); len(again) != len(got) {
		t.Fatalf("second pass added %d", len(again)-len(got))
	}
}

func TestCloseUnansweredToolCallsLeavesCompleteConversations(t *testing.T) {
	for name, in := range map[string][]Message{
		"empty":          nil,
		"user last":      {{Role: RoleUser, Content: "selam"}},
		"text answer":    {{Role: RoleUser, Content: "selam"}, {Role: RoleAssistant, Content: "merhaba"}},
		"all answered":   {{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "a", Name: "Read"}}}, {Role: RoleTool, ToolCallID: "a"}},
		"earlier closed": {{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "a"}}}, {Role: RoleTool, ToolCallID: "a"}, {Role: RoleUser, Content: "devam"}},
	} {
		if got := CloseUnansweredToolCalls(in, "t", "x"); !reflect.DeepEqual(got, in) {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func TestCloseInterruptedTurn(t *testing.T) {
	user := Message{Role: RoleUser, Content: "1'den 200'e say", TurnID: "t1"}
	asked := Message{Role: RoleAssistant, Content: "yazıyorum", ToolCalls: []ToolCall{{ID: "a", Name: "Read"}, {ID: "b", Name: "Write"}}, TurnID: "t1"}
	ran := Message{Role: RoleTool, ToolCallID: "a", ToolName: "Read", Content: "dosya", TurnID: "t1"}
	note := func(content string) Message { return Message{Role: RoleAssistant, Content: content, TurnID: "t1"} }
	closedB := Message{Role: RoleTool, ToolCallID: "b", ToolName: "Write", Content: UnansweredToolOutput, IsError: true, TurnID: "t1"}
	for name, tc := range map[string]struct {
		in      []Message
		partial string
		want    []Message
	}{
		// Stopped while the first response streamed: the text the client
		// saw is kept before the note.
		"on the prompt": {[]Message{user}, "1, 2, 3", []Message{user, note("1, 2, 3\n\n" + InterruptedByUserNote)}},
		"no partial":    {[]Message{user}, "  ", []Message{user, note(InterruptedByUserNote)}},
		// Stopped on the calls: they are closed, then the note. The text
		// of the response that asked for them is already in it.
		"on the calls": {[]Message{user, asked, ran}, "yazıyorum", []Message{user, asked, ran, closedB, note(InterruptedByUserNote)}},
		// Every result in, the next response was streaming.
		"on a result": {[]Message{user, asked, ran, closedB}, "yarım", []Message{user, asked, ran, closedB, note("yarım\n\n" + InterruptedByUserNote)}},
	} {
		t.Run(name, func(t *testing.T) {
			before := append([]Message(nil), tc.in...)
			got := CloseInterruptedTurn(tc.in, "t1", tc.partial, InterruptedByUserNote)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %+v", got)
			}
			if !reflect.DeepEqual(tc.in, before) {
				t.Fatalf("input changed: %+v", tc.in)
			}
			// One note: a second pass leaves it as it is.
			if again := CloseInterruptedTurn(got, "t1", "başka", InterruptedByErrorNote); !reflect.DeepEqual(again, got) {
				t.Fatalf("second pass: %+v", again)
			}
		})
	}
}

func TestCloseInterruptedTurnLeavesAnsweredConversations(t *testing.T) {
	for name, in := range map[string][]Message{
		"empty":       nil,
		"text answer": {{Role: RoleUser, Content: "selam"}, {Role: RoleAssistant, Content: "merhaba"}},
	} {
		if got := CloseInterruptedTurn(in, "t", "kısmi", InterruptedByErrorNote); !reflect.DeepEqual(got, in) {
			t.Errorf("%s: %+v", name, got)
		}
	}
}
