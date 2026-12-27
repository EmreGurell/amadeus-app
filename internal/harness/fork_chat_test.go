package harness

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

// H3.2b: a native main chat's branch is cut from its conversation alone.

func chatTurn(id, prompt, answer string) []Message {
	return []Message{
		{Role: RoleUser, Content: prompt, TurnID: id},
		{Role: RoleAssistant, Content: answer, TurnID: id, TurnEnd: &TurnEnd{InputTokens: 1}},
	}
}

func chatToolTurn(id string) []Message {
	return []Message{
		{Role: RoleUser, Content: "araçlı " + id, TurnID: id, Media: []MediaRef{{MIME: "image/png", SHA256: "ab", Width: 1, Height: 1, Bytes: 1}}},
		{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "c-" + id, Name: "Glob", Input: json.RawMessage(`{"pattern":"*"}`)}}, TurnID: id},
		{Role: RoleTool, ToolCallID: "c-" + id, ToolName: "Glob", Content: "a.txt", TurnID: id},
		{Role: RoleAssistant, Content: "buldum", TurnID: id, TurnEnd: &TurnEnd{OutputTokens: 2}},
	}
}

func joinTurns(parts ...[]Message) []Message {
	var out []Message
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func TestForkChatMessagesCutsAtTheTurn(t *testing.T) {
	conv := joinTurns(chatToolTurn("t1"), chatTurn("t2", "ikinci", "gelecek"))
	before, _ := json.Marshal(conv)
	got, err := ForkChatMessages(conv, "t1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 || got[3].Content != "buldum" || got[0].TurnID != "t1" || got[3].TurnEnd == nil {
		t.Fatalf("copy %+v", got)
	}
	if !reflect.DeepEqual(got, conv[:4]) {
		t.Fatalf("copy differs from the prefix:\n%+v\n%+v", got, conv[:4])
	}
	// Nothing is shared that a later write to the branch could change.
	got[1].ToolCalls[0].Input[0] = 'X'
	got[0].Media[0].SHA256 = "zz"
	got[3].TurnEnd.OutputTokens = 99
	if after, _ := json.Marshal(conv); string(after) != string(before) {
		t.Fatalf("the parent's messages changed:\n%s\n%s", before, after)
	}
	// The last turn: the whole conversation.
	if whole, err := ForkChatMessages(conv, "t2"); err != nil || len(whole) != len(conv) {
		t.Fatalf("last turn: %d %v", len(whole), err)
	}
}

func TestForkChatMessagesRefusals(t *testing.T) {
	manualSummary := Message{Role: RoleUser, Content: "[Amadeus bağlam özeti] gelecek", Summary: true}
	autoSummary := Message{Role: RoleUser, Content: "[Amadeus bağlam özeti] gelecek", Summary: true, TurnID: "t3"}
	stopped := chatTurn("t2", "ikinci", "yarım")
	stopped[1].TurnEnd = nil
	limited := chatTurn("t2", "ikinci", "sınır")
	limited[1].TurnEnd = &TurnEnd{Stop: "tur sınırına ulaşıldı"}
	open := chatToolTurn("t1")
	open = append(open[:2:2], open[3])
	for name, tc := range map[string]struct {
		conv   []Message
		anchor string
		want   error
	}{
		"empty anchor":           {joinTurns(chatTurn("t1", "a", "b")), "", ErrForkTurnNotInConversation},
		"unknown anchor":         {joinTurns(chatTurn("t1", "a", "b")), "t9", ErrForkTurnNotInConversation},
		"stopped turn":           {joinTurns(chatTurn("t1", "a", "b"), stopped), "t2", ErrForkTurnIncomplete},
		"turn limit":             {joinTurns(chatTurn("t1", "a", "b"), limited), "t2", ErrForkTurnIncomplete},
		"open tool call":         {joinTurns(open, chatTurn("t2", "c", "d")), "t1", ErrForkIncompleteToolCall},
		"manual summary, early":  {joinTurns([]Message{manualSummary}, chatTurn("t1", "a", "b"), chatTurn("t2", "c", "d")), "t1", ErrForkTurnCompacted},
		"auto summary, early":    {joinTurns([]Message{autoSummary}, chatTurn("t2", "c", "d"), chatTurn("t3", "e", "f")), "t2", ErrForkTurnCompacted},
		"summary after the cut":  {joinTurns(chatTurn("t1", "a", "b"), []Message{manualSummary}, chatTurn("t2", "c", "d")), "t1", ErrForkTurnCompacted},
		"unstamped before":       {joinTurns([]Message{{Role: RoleUser, Content: "eski"}}, chatTurn("t1", "a", "b"), chatTurn("t2", "c", "d")), "t1", ErrForkTurnCompacted},
		"interleaved turn":       {joinTurns(chatTurn("t1", "a", "b")[:1], chatTurn("t2", "c", "d"), chatTurn("t1", "a", "b")[1:]), "t2", ErrForkTurnCompacted},
		"only the summary left":  {joinTurns([]Message{autoSummary}, chatTurn("t4", "g", "h")), "t3", ErrForkTurnCompacted},
		"earlier turn after cut": {joinTurns(chatTurn("t0", "x", "y")[:1], chatTurn("t1", "a", "b"), chatTurn("t0", "x", "y")[1:]), "t1", ErrForkTurnCompacted},
	} {
		if _, err := ForkChatMessages(tc.conv, tc.anchor); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	// A summary in a conversation branched at its last turn: the copy is the
	// whole conversation, nothing from after the branch point.
	for name, conv := range map[string][]Message{
		"manual": joinTurns([]Message{manualSummary}, chatTurn("t1", "a", "b"), chatTurn("t2", "c", "d")),
		"auto":   joinTurns([]Message{autoSummary}, chatTurn("t2", "c", "d"), chatTurn("t3", "e", "f")),
	} {
		last := conv[len(conv)-1].TurnID
		got, err := ForkChatMessages(conv, last)
		if err != nil || len(got) != len(conv) || !got[0].Summary {
			t.Errorf("%s summary, last turn: %d %v", name, len(got), err)
		}
	}
}
