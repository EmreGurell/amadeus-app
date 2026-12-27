package harness

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

func forkFixture() []Message {
	return []Message{
		{Role: RoleUser, Content: "ilk", TurnID: "t1"},
		{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "c1", Name: "Read", Input: json.RawMessage(`{"path":"a.txt"}`)}}, TurnID: "t1"},
		{Role: RoleTool, ToolCallID: "c1", ToolName: "Read", Content: "x", TurnID: "t1"},
		{Role: RoleUser, Content: "dur", MidTurn: true, TurnID: "t1"},
		{Role: RoleAssistant, Content: "tamam", TurnID: "t1", TurnEnd: &TurnEnd{InputTokens: 3}},
		{Role: RoleUser, Content: "ikinci", TurnID: "t2"},
		{Role: RoleAssistant, Content: "bitti", TurnID: "t2", TurnEnd: &TurnEnd{}},
	}
}

// providerView is a message without the bookkeeping fields, which never
// reach a provider.
func providerView(ms []Message) []Message {
	out := make([]Message, len(ms))
	for i, m := range ms {
		m.TurnID, m.TurnEnd = "", nil
		out[i] = m
	}
	return out
}

func TestForkMessagesCutsAtTheTurnsLastMessageAndClearsBookkeeping(t *testing.T) {
	src := forkFixture()
	order := map[string]int{"t1": 0, "t2": 1}
	got, err := ForkMessages(src, "t1", order)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 5 {
		t.Fatalf("len = %d, want 5: %+v", len(got), got)
	}
	if !reflect.DeepEqual(got, providerView(src[:5])) {
		t.Fatalf("provider-visible content changed:\n got %+v\nwant %+v", got, providerView(src[:5]))
	}
	for _, m := range got {
		if m.TurnID != "" || m.TurnEnd != nil {
			t.Fatalf("bookkeeping kept: %+v", m)
		}
	}
	// The copy does not share tool call input with the source.
	got[1].ToolCalls[0].Input[2] = 'X'
	if string(src[1].ToolCalls[0].Input) != `{"path":"a.txt"}` {
		t.Fatal("copy aliases the source's tool input")
	}
	if src[0].TurnID != "t1" || src[4].TurnEnd == nil {
		t.Fatal("source was modified")
	}

	whole, err := ForkMessages(src, "", nil)
	if err != nil || !reflect.DeepEqual(whole, providerView(src)) {
		t.Fatalf("whole = %+v, %v", whole, err)
	}
}

func TestForkMessagesRefusals(t *testing.T) {
	order := map[string]int{"t1": 0, "t2": 1, "t3": 2}
	src := forkFixture()
	if _, err := ForkMessages(src, "t3", order); !errors.Is(err, ErrForkTurnNotInConversation) {
		t.Fatalf("absent turn: %v", err)
	}
	// A compaction in t3 puts its summary in front of the tail it kept.
	compacted := append([]Message{{Role: RoleUser, Content: "özet", TurnID: "t3"}}, src[5:]...)
	compacted = append(compacted, Message{Role: RoleUser, Content: "üçüncü", TurnID: "t3"})
	if _, err := ForkMessages(compacted, "t2", order); !errors.Is(err, ErrForkTurnCompacted) {
		t.Fatalf("turn behind a later summary: %v", err)
	}
	if got, err := ForkMessages(compacted, "t3", order); err != nil || len(got) != 4 {
		t.Fatalf("compacting turn itself: %d, %v", len(got), err)
	}
	// A stamp the log does not know is not trusted to be earlier.
	if _, err := ForkMessages(compacted, "t2", map[string]int{"t2": 1}); !errors.Is(err, ErrForkTurnCompacted) {
		t.Fatalf("unknown stamp: %v", err)
	}
	half := []Message{
		{Role: RoleUser, Content: "yaz", TurnID: "t1"},
		{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "c9", Name: "Write"}}, TurnID: "t1"},
	}
	if _, err := ForkMessages(half, "t1", order); !errors.Is(err, ErrForkIncompleteToolCall) {
		t.Fatalf("half tool call: %v", err)
	}
	if _, err := ForkMessages(half, "", nil); !errors.Is(err, ErrForkIncompleteToolCall) {
		t.Fatalf("half tool call at the end: %v", err)
	}
}

// An unstamped conversation (saved before N39) can only be copied whole.
func TestForkMessagesUnstampedConversation(t *testing.T) {
	src := providerView(forkFixture())
	if _, err := ForkMessages(src, "t1", map[string]int{"t1": 0}); !errors.Is(err, ErrForkTurnNotInConversation) {
		t.Fatalf("err = %v", err)
	}
	got, err := ForkMessages(src, "", nil)
	if err != nil || !reflect.DeepEqual(got, src) {
		t.Fatalf("whole = %+v, %v", got, err)
	}
}

// A branch keeps the Summary mark: it says what the message is, not which
// turn of the parent added it, and a branch reading its list back from the
// summary must trust it like the parent did (H2.9e).
func TestForkMessagesKeepsTheSummaryMark(t *testing.T) {
	src := append([]Message{{Role: RoleUser, Content: compactSummaryHeader + " özet", Summary: true, TurnID: "t1"}}, forkFixture()...)
	got, err := ForkMessages(src, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !got[0].Summary || got[0].TurnID != "" {
		t.Fatalf("forked summary = %+v", got[0])
	}
}
