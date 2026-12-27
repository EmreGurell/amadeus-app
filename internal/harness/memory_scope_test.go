package harness

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/memory"
	"amadeus/internal/harness/tools"
)

// H4.1b at the loop: entry-level writes in every layer, and the digests the
// store takes under its lock in place of the loop's own read.

func memoryEdit(id, input string) ToolCall { return toolCall(id, "Memory", input) }

func scopedLoop(t *testing.T, store *memory.Store, view memory.View, p Provider, opts ...Option) *Loop {
	t.Helper()
	reg := cacheRegistry()
	reg.Register(tools.NewMemoryFor(store, view))
	opts = append([]Option{WithSystemPrompt("SYS"), WithMemory(store), WithMemoryView(view)}, opts...)
	return newLoop(t, p, reg, opts...)
}

// Kabul 6: the session's own writes - every action, every layer - add no
// update on the next turn and leave the system prompt as pinned.
func TestOwnEntryWritesInEveryLayerAddNoUpdate(t *testing.T) {
	store := openMemStore(t)
	view := memory.View{AgentID: "a", ProjectID: 4}
	_ = store.Write(memory.FileMemory, "ortak başlangıç\n")
	calls := []string{
		`{"action":"add","scope":"shared","content":"ortak ek"}`,
		`{"action":"add","scope":"shared","file":"USER","content":"kullanıcı ek"}`,
		`{"action":"add","scope":"agent","content":"ajan ek"}`,
		`{"action":"add","scope":"project","content":"proje ek"}`,
		`{"action":"replace","scope":"agent","old_text":"ajan ek","new_text":"ajan değişti"}`,
		`{"action":"remove","scope":"project","old_text":"proje ek"}`,
		`{"action":"replace","scope":"shared","old_text":"ortak ek","new_text":"ortak değişti"}`,
		`{"action":"write","scope":"agent","content":"ajan baştan"}`,
		`{"action":"add","content":"kapsamsız"}`,
	}
	var turns []ProviderResult
	for i, c := range calls {
		turns = append(turns, ProviderResult{StopReason: StopToolUse, ToolCalls: []ToolCall{memoryEdit(fmt.Sprint(i), c)}})
	}
	turns = append(turns, ProviderResult{StopReason: StopEndTurn, Content: "yazdım"}, ProviderResult{StopReason: StopEndTurn, Content: "tamam"})
	p := &snapshotProvider{turns: turns}
	l := scopedLoop(t, store, view, p)
	msgs := runTurn(t, l, "yaz", nil)
	for _, m := range msgs {
		if m.Role == RoleTool && m.IsError {
			t.Fatalf("write failed: %s", m.Content)
		}
	}
	runTurn(t, l, "sonra", msgs)
	assertPrefixStable(t, p.reqs)
	if got := lastContent(p.reqs[len(p.reqs)-1]); got != "sonra" {
		t.Fatalf("own writes produced an update: %q", got)
	}
	ag, _ := memory.AgentScope("a")
	if got, _ := store.ReadScope(ag, memory.FileMemory); got != "ajan baştan\nkapsamsız\n" {
		t.Fatalf("agent layer = %q", got)
	}
}

// Kabul 6: a foreign change to the agent layer between the session's reads
// is still reported after the session's own write over it.
func TestForeignAgentChangeUnderAnOwnAddIsReported(t *testing.T) {
	store := openMemStore(t)
	view := memory.View{AgentID: "a"}
	ag, _ := memory.AgentScope("a")
	_ = store.WriteScope(ag, memory.FileMemory, "K\n")
	other := otherProcess(t, store)
	p := &hookProvider{snapshotProvider: snapshotProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{memoryEdit("1", `{"action":"add","scope":"agent","content":"oturumun"}`)}},
		{StopReason: StopEndTurn, Content: "yazdım"},
	}}, before: func(i int) {
		if i == 0 {
			if _, err := other.Apply(ag, memory.FileMemory, memory.Edit{Action: memory.ActionAdd, Content: "yabancı"}); err != nil {
				t.Error(err)
			}
		}
	}}
	l := scopedLoop(t, store, view, p)
	msgs := runTurn(t, l, "yaz", nil)
	runTurn(t, l, "sonra", msgs)
	note := lastContent(p.reqs[len(p.reqs)-1])
	if !strings.Contains(note, `<bellek_guncellemesi katman="ajan">`) || !strings.Contains(note, "yabancı") || !strings.Contains(note, "oturumun") {
		t.Fatalf("no agent update after an own write over a foreign change: %q", note)
	}
}

// F2 at the loop: the file changes while the session's own write waits for
// the lock (the store's hook stops the write right before it, another
// process writes, the write goes on). The write's Before is the foreign
// content, not what the session knew, so the session does not move what it
// knows forward and the next turn reports the change - with the foreign
// entry and the session's own. A Before read ahead of the lock would match
// what the session knew and swallow the foreign entry.
func TestForeignChangeWhileAnOwnWriteWaitsForTheLockIsReported(t *testing.T) {
	store := openMemStore(t)
	view := memory.View{AgentID: "a"}
	_ = store.Write(memory.FileMemory, "K\n")
	other := otherProcess(t, store)
	var once sync.Once
	store.SetBeforeLockHookForTest(func() {
		once.Do(func() {
			if err := other.Write(memory.FileMemory, "K\nyabancı\n"); err != nil {
				t.Error(err)
			}
		})
	})
	p := &snapshotProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{memoryEdit("1", `{"action":"add","scope":"shared","content":"oturumun"}`)}},
		{StopReason: StopEndTurn, Content: "yazdım"},
		{StopReason: StopEndTurn, Content: "tamam"},
	}}
	l := scopedLoop(t, store, view, p)
	msgs := runTurn(t, l, "yaz", nil)
	for _, m := range msgs {
		if m.Role == RoleTool && m.IsError {
			t.Fatalf("write failed: %s", m.Content)
		}
	}
	if got, _ := store.Read(memory.FileMemory); got != "K\nyabancı\noturumun\n" {
		t.Fatalf("shared MEMORY = %q", got)
	}
	runTurn(t, l, "sonra", msgs)
	note := lastContent(p.reqs[len(p.reqs)-1])
	if !strings.Contains(note, `<bellek_guncellemesi`) || !strings.Contains(note, "yabancı") || !strings.Contains(note, "oturumun") {
		t.Fatalf("no update after a foreign change under the own write's lock wait: %q", note)
	}
}

// Kabul 11: the approval resume path (executeDecided) learns the session's
// own write too: no update on the next turn.
func TestOwnWriteAfterAnApprovalAddsNoUpdate(t *testing.T) {
	store := openMemStore(t)
	view := memory.View{AgentID: "a", ProjectID: 2}
	_ = store.Write(memory.FileMemory, "K\n")
	p := &snapshotProvider{turns: []ProviderResult{
		{StopReason: StopEndTurn, Content: "merhaba"},
		{StopReason: StopEndTurn, Content: "devam ettim"},
		{StopReason: StopEndTurn, Content: "tamam"},
	}}
	gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		t.Error("asked again for a decided call")
		return approval.DecisionDeny, nil
	}), approval.WithMemoryView(view))
	l := scopedLoop(t, store, view, p, WithGate(gate))
	msgs := runTurn(t, l, "bir", nil)

	call := memoryEdit("w1", `{"action":"add","scope":"project","content":"onaylı kayıt"}`)
	prior := append(msgs, Message{Role: RoleUser, Content: "kaydet"}, Message{Role: RoleAssistant, ToolCalls: []ToolCall{call}})
	res, err := l.Resume(context.Background(), ResumeRequest{
		RunRequest: RunRequest{SessionID: "s1", Messages: prior},
		Call:       call,
		Decision:   approval.DecisionOnce,
		Request:    approval.ClassifyIn(tools.Call{ID: "w1", Name: "Memory", Input: call.Input}, view),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ps, _ := memory.ProjectScope(2)
	if got, _ := store.ReadScope(ps, memory.FileMemory); got != "onaylı kayıt\n" {
		t.Fatalf("project layer = %q", got)
	}
	runTurn(t, l, "sonra", stored(t, res.Messages))
	if got := lastContent(p.reqs[len(p.reqs)-1]); got != "sonra" {
		t.Fatalf("own write after an approval produced an update: %q", got)
	}
}

// Kabul 11: two Memory writes to the same file in one model response both
// land, and neither is reported back as a foreign change.
func TestTwoWritesToOneFileInOneResponse(t *testing.T) {
	store := openMemStore(t)
	view := memory.View{AgentID: "a"}
	_ = store.Write(memory.FileMemory, "K\n")
	p := &snapshotProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{
			memoryEdit("1", `{"action":"add","scope":"shared","content":"bir"}`),
			memoryEdit("2", `{"action":"add","scope":"shared","content":"iki"}`),
		}},
		{StopReason: StopEndTurn, Content: "yazdım"},
	}}
	l := scopedLoop(t, store, view, p)
	msgs := runTurn(t, l, "yaz", nil)
	if got, _ := store.Read(memory.FileMemory); got != "K\nbir\niki\n" {
		t.Fatalf("shared = %q", got)
	}
	runTurn(t, l, "sonra", msgs)
	if got := lastContent(p.reqs[len(p.reqs)-1]); got != "sonra" {
		t.Fatalf("two own writes produced an update: %q", got)
	}
}

// A failed write (over budget) leaves no mark; the session's knowledge stays
// as it was.
func TestRefusedWriteLeavesNoMark(t *testing.T) {
	store := openMemStore(t)
	view := memory.View{AgentID: "a"}
	p := &snapshotProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{memoryEdit("1", fmt.Sprintf(`{"action":"write","scope":"agent","content":%q}`, strings.Repeat("x", memory.BudgetAgentMemory+1)))}},
		{StopReason: StopEndTurn, Content: "yazamadım"},
	}}
	l := scopedLoop(t, store, view, p)
	msgs := runTurn(t, l, "yaz", nil)
	for _, m := range msgs {
		if m.Role == RoleTool && m.Memory != nil {
			t.Fatalf("refused write marked: %+v", m.Memory)
		}
	}
}

// Kabul 11: pinning again for a new view keeps every non-memory field of the
// conversation - TurnID, TurnEnd, MidTurn, tool fields - as they were.
func TestRepinOnViewChangeKeepsOtherMessageFields(t *testing.T) {
	store := openMemStore(t)
	_ = store.Write(memory.FileMemory, "ortak")
	msgs, _ := viewTurn(t, store, memory.View{AgentID: "a", ProjectID: 1}, "bir", nil)
	msgs[0].TurnID = "t1"
	msgs[len(msgs)-1].TurnEnd = &TurnEnd{InputTokens: 7, Stop: "dur"}
	msgs = append(msgs,
		Message{Role: RoleUser, Content: "ara", MidTurn: true, TurnID: "t1"},
		Message{Role: RoleAssistant, ToolCalls: []ToolCall{toolCall("c", "Read", `{"path":"a"}`)}, TurnID: "t1"},
		Message{Role: RoleTool, Content: "içerik", ToolCallID: "c", ToolName: "Read", IsError: true, TurnID: "t1"},
	)
	before := stored(t, msgs)

	after, _ := viewTurn(t, store, memory.View{AgentID: "b"}, "iki", stored(t, msgs))
	if len(after) < len(before) {
		t.Fatalf("messages lost: %d < %d", len(after), len(before))
	}
	if after[0].Memory == nil || after[0].Memory.View != (memory.View{AgentID: "b"}).ID() {
		t.Fatalf("not pinned for the new view: %+v", after[0].Memory)
	}
	for i := range before {
		b, a := before[i], after[i]
		b.Memory, a.Memory = nil, nil
		if !reflect.DeepEqual(a, b) {
			t.Fatalf("message %d changed by the repin:\nbefore %+v\nafter  %+v", i, b, a)
		}
	}
}
