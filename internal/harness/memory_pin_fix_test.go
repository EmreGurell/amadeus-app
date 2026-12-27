package harness

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/harness/memory"
	"amadeus/internal/harness/tools"
)

// hookProvider is a snapshotProvider that runs before(i) ahead of answering
// its i-th request (0-based): another process acting while the session's
// model is "thinking", inside a Run.
type hookProvider struct {
	snapshotProvider
	hookMu sync.Mutex
	n      int
	before func(i int)
}

func (p *hookProvider) Complete(ctx context.Context, req ProviderRequest, onEvent func(ProviderEvent)) (ProviderResult, error) {
	p.hookMu.Lock()
	i := p.n
	p.n++
	p.hookMu.Unlock()
	if p.before != nil {
		p.before(i)
	}
	return p.snapshotProvider.Complete(ctx, req, onEvent)
}

func writeLayer(t *testing.T, s *memory.Store, sc memory.Scope, content string) {
	t.Helper()
	if err := s.WriteScope(sc, memory.FileMemory, content); err != nil {
		t.Fatal(err)
	}
}

// viewTurn runs one turn of msgs under view with a new Loop (a new Build)
// and returns the stored conversation and the one request it sent.
func viewTurn(t *testing.T, store *memory.Store, view memory.View, prompt string, msgs []Message) ([]Message, ProviderRequest) {
	t.Helper()
	p := &snapshotProvider{}
	l := newLoop(t, p, cacheRegistry(), WithSystemPrompt("SYS"), WithMemory(store), WithMemoryView(view))
	out := runTurn(t, l, prompt, msgs)
	if len(p.reqs) != 1 {
		t.Fatalf("%d requests, want 1", len(p.reqs))
	}
	return out, p.reqs[0]
}

// sentText is everything a request carries as text: system and messages.
func sentText(req ProviderRequest) string {
	var b strings.Builder
	b.WriteString(req.System)
	for _, m := range req.Messages {
		b.WriteString("\n")
		b.WriteString(m.Content)
	}
	return b.String()
}

// F1: when the session's view changes (moved out of a project, to another
// project, isolated, another agent) the block is rendered again for the new
// view and pinned again; the old layer's text is sent nowhere.
func TestViewChangePinsTheBlockAgain(t *testing.T) {
	agentA, _ := memory.AgentScope("a")
	proj5, _ := memory.ProjectScope(5)
	proj6, _ := memory.ProjectScope(6)
	cases := []struct {
		name     string
		from, to memory.View
		gone     string // text that must not be sent after the change
		present  string // text the new block must carry ("" none)
	}{
		{"proje A → proje yok", memory.View{AgentID: "x", ProjectID: 5}, memory.View{AgentID: "x"}, "beşin kuralı", "ortak gerçek"},
		{"proje A → proje B", memory.View{AgentID: "x", ProjectID: 5}, memory.View{AgentID: "x", ProjectID: 6}, "beşin kuralı", "altının kuralı"},
		{"yalıtım kapalı → açık", memory.View{AgentID: "a"}, memory.View{AgentID: "a", Isolated: true}, "ortak gerçek", "A'nın notu"},
		{"ajan değişimi", memory.View{AgentID: "a"}, memory.View{AgentID: "b"}, "A'nın notu", "ortak gerçek"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := openMemStore(t)
			_ = store.Write(memory.FileMemory, "ortak gerçek")
			writeLayer(t, store, agentA, "A'nın notu")
			writeLayer(t, store, proj5, "beşin kuralı")
			writeLayer(t, store, proj6, "altının kuralı")

			msgs, first := viewTurn(t, store, tc.from, "bir", nil)
			if !strings.Contains(first.System, tc.gone) {
				t.Fatalf("setup: first block lacks %q:\n%s", tc.gone, first.System)
			}
			msgs, second := viewTurn(t, store, tc.to, "iki", msgs)
			if strings.Contains(sentText(second), tc.gone) {
				t.Fatalf("old layer still sent after the view changed:\n%s", sentText(second))
			}
			if tc.present != "" && !strings.Contains(second.System, tc.present) {
				t.Fatalf("new block lacks %q:\n%s", tc.present, second.System)
			}
			if got := lastContent(second); got != "iki" {
				t.Fatalf("a fresh pin came with an update: %q", got)
			}
			m := msgs[0].Memory
			if m == nil || !m.Pinned || m.View != tc.to.ID() {
				t.Fatalf("pin not renewed for the new view: %+v", m)
			}
			for i, mm := range msgs[1:] {
				if mm.Memory != nil {
					t.Fatalf("message %d kept an old mark: %+v", i+1, mm.Memory)
				}
			}

			// The new pin holds: a third turn under the same view sends the
			// same prefix byte for byte.
			_, third := viewTurn(t, store, tc.to, "üç", msgs)
			if third.System != second.System {
				t.Fatalf("pin moved on the next turn:\n%s\n---\n%s", second.System, third.System)
			}
		})
	}
}

// F1: an unchanged view keeps the pinned prefix byte for byte across Loops,
// even with the disk changed (that arrives as an update).
func TestSameViewKeepsThePrefix(t *testing.T) {
	store := openMemStore(t)
	_ = store.Write(memory.FileMemory, "ilk gerçek")
	view := memory.View{AgentID: "a", ProjectID: 5}
	msgs, first := viewTurn(t, store, view, "bir", nil)
	if m := msgs[0].Memory; m == nil || m.View != view.ID() {
		t.Fatalf("pin without the view id: %+v", m)
	}
	_ = otherProcess(t, store).Write(memory.FileMemory, "yeni gerçek")
	_, second := viewTurn(t, store, view, "iki", msgs)
	if second.System != first.System {
		t.Fatalf("prefix moved with the same view:\n%s\n---\n%s", first.System, second.System)
	}
	if !strings.Contains(lastContent(second), "yeni gerçek") {
		t.Fatalf("change not reported: %q", lastContent(second))
	}
}

// F1: a pin saved without a view id counts as unknown and is pinned again
// once, from disk, for the current view.
func TestPinWithoutViewIsPinnedAgainOnce(t *testing.T) {
	store := openMemStore(t)
	proj5, _ := memory.ProjectScope(5)
	writeLayer(t, store, proj5, "beşin kuralı")
	_ = store.Write(memory.FileMemory, "ortak gerçek")
	snap, err := store.Snapshot(memory.View{ProjectID: 5})
	if err != nil {
		t.Fatal(err)
	}
	pin := memory.NewPin(snap)
	old := []Message{
		{Role: RoleUser, Content: "eski", Memory: &MemoryMark{Pinned: true, Block: pin.Block, Digests: pin.Digests}},
		{Role: RoleAssistant, Content: "eski yanıt"},
	}
	view := memory.View{}
	msgs, second := viewTurn(t, store, view, "iki", old)
	if strings.Contains(sentText(second), "beşin kuralı") {
		t.Fatalf("pin without a view id kept:\n%s", sentText(second))
	}
	if m := msgs[0].Memory; m == nil || !m.Pinned || m.View != view.ID() {
		t.Fatalf("not pinned again: %+v", m)
	}
	_, third := viewTurn(t, store, view, "üç", msgs)
	if third.System != second.System {
		t.Fatal("pinned again a second time")
	}
}

// F2 at the loop: a layer that cannot be read (a symlink) is not an empty
// layer; the Run goes without a block and nothing is pinned.
func TestUnreadableLayerLeavesTheSessionUnpinned(t *testing.T) {
	store := openMemStore(t)
	_ = store.Write(memory.FileMemory, "ortak gerçek")
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(store.Dir(), "agents")); err != nil {
		t.Fatal(err)
	}
	msgs, req := viewTurn(t, store, memory.View{AgentID: "a"}, "bir", nil)
	if req.System != "SYS" {
		t.Fatalf("system with an unreadable layer: %q", req.System)
	}
	if msgs[0].Memory != nil {
		t.Fatalf("pinned from a failed snapshot: %+v", msgs[0].Memory)
	}
}

// memoryLoop is a Loop whose model writes writes to MEMORY.md in order, one
// Memory call (under toolName) per request; before(i) runs ahead of request i.
func memoryLoop(t *testing.T, store *memory.Store, writes []string, toolName string, before func(i int)) (*Loop, *hookProvider) {
	t.Helper()
	var turns []ProviderResult
	for i, w := range writes {
		call := memoryWrite(string(rune('1'+i)), "MEMORY", w)
		call.Name = toolName
		turns = append(turns, ProviderResult{StopReason: StopToolUse, ToolCalls: []ToolCall{call}})
	}
	turns = append(turns, ProviderResult{StopReason: StopEndTurn, Content: "yazdım"})
	p := &hookProvider{snapshotProvider: snapshotProvider{turns: turns}, before: before}
	reg := cacheRegistry()
	reg.Register(tools.NewMemory(store))
	return newLoop(t, p, reg, WithSystemPrompt("SYS"), WithMemory(store), WithMemoryView(memory.View{AgentID: "a"})), p
}

// F3: another process writes C while the session's turn runs, then the
// session writes D over it in the same Run. The own write must not hide C's
// change: the next user turn gets the layer as it is now.
func TestOwnWriteOverAForeignChangeStillReportsTheLayer(t *testing.T) {
	store := openMemStore(t)
	_ = store.Write(memory.FileMemory, "K")
	other := otherProcess(t, store)
	l, p := memoryLoop(t, store, []string{"D-oturumun"}, "Memory", func(i int) {
		if i == 0 {
			_ = other.Write(memory.FileMemory, "C-yabancı")
		}
	})
	msgs := runTurn(t, l, "yaz", nil)
	runTurn(t, l, "sonra", msgs)
	note := lastContent(p.reqs[len(p.reqs)-1])
	if !strings.Contains(note, "bellek_guncellemesi") || !strings.Contains(note, "D-oturumun") {
		t.Fatalf("no update after an own write over a foreign change: %q", note)
	}
}

// F3: two own writes in a row, nothing foreign: no update.
func TestTwoOwnWritesAddNoUpdate(t *testing.T) {
	store := openMemStore(t)
	_ = store.Write(memory.FileMemory, "K")
	l, p := memoryLoop(t, store, []string{"D1", "D2"}, "Memory", nil)
	msgs := runTurn(t, l, "yaz", nil)
	runTurn(t, l, "sonra", msgs)
	if got := lastContent(p.reqs[len(p.reqs)-1]); got != "sonra" {
		t.Fatalf("own writes produced an update: %q", got)
	}
}

// F3: own write, then a foreign write after the turn: the foreign one is
// reported.
func TestForeignWriteAfterAnOwnWriteIsReported(t *testing.T) {
	store := openMemStore(t)
	_ = store.Write(memory.FileMemory, "K")
	l, p := memoryLoop(t, store, []string{"D"}, "Memory", nil)
	msgs := runTurn(t, l, "yaz", nil)
	_ = otherProcess(t, store).Write(memory.FileMemory, "E-yabancı")
	runTurn(t, l, "sonra", msgs)
	if note := lastContent(p.reqs[len(p.reqs)-1]); !strings.Contains(note, "E-yabancı") {
		t.Fatalf("foreign write after an own write not reported: %q", note)
	}
}

// F4: an own write through the legacy tool name is still the session's own.
func TestOwnWriteUnderTheLegacyNameAddsNoUpdate(t *testing.T) {
	store := openMemStore(t)
	_ = store.Write(memory.FileMemory, "K")
	l, p := memoryLoop(t, store, []string{"D"}, "memory", nil)
	msgs := runTurn(t, l, "yaz", nil)
	if r := msgs[len(msgs)-2]; r.Role != RoleTool || r.IsError {
		t.Fatalf("legacy-named write did not run: %+v", r)
	}
	runTurn(t, l, "sonra", msgs)
	if got := lastContent(p.reqs[len(p.reqs)-1]); got != "sonra" {
		t.Fatalf("legacy-named own write produced an update: %q", got)
	}
}

// F5: the summary request's estimate counts the memory updates the request
// carries (withMemoryNotes), as the request itself does.
func TestSummaryEstimateCountsMemoryNotes(t *testing.T) {
	plain := []Message{{Role: RoleUser, Content: "soru"}, {Role: RoleAssistant, Content: "yanıt"}}
	marked := []Message{
		{Role: RoleUser, Content: "soru", Memory: &MemoryMark{Note: strings.Repeat("bellek güncellemesi ", 400)}},
		{Role: RoleAssistant, Content: "yanıt"},
	}
	if a, b := summaryRequestEstimate("SYS", nil, plain), summaryRequestEstimate("SYS", nil, marked); b <= a+500 {
		t.Fatalf("estimate ignores the note: plain %d, marked %d", a, b)
	}
}
