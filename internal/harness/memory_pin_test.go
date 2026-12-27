package harness

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"amadeus/internal/harness/memory"
	"amadeus/internal/harness/tools"
)

func openMemStore(t *testing.T) *memory.Store {
	t.Helper()
	s, err := memory.Open(filepath.Join(t.TempDir(), "mem"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// otherProcess is a second Store on the same directory: another session,
// agent or process writing the same memory.
func otherProcess(t *testing.T, s *memory.Store) *memory.Store {
	t.Helper()
	o, err := memory.Open(s.Dir())
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// stored is the conversation as a session record keeps it: through JSON,
// the way every store (conversation, pending) persists it.
func stored(t *testing.T, msgs []Message) []Message {
	t.Helper()
	data, err := MarshalMessages(msgs)
	if err != nil {
		t.Fatal(err)
	}
	out, err := UnmarshalMessages(data)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func runTurn(t *testing.T, l *Loop, prompt string, msgs []Message) []Message {
	t.Helper()
	res, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: prompt, Messages: msgs}, nil)
	if err != nil {
		t.Fatalf("Run(%q): %v", prompt, err)
	}
	return stored(t, res.Messages)
}

func lastContent(req ProviderRequest) string {
	return req.Messages[len(req.Messages)-1].Content
}

func memoryWrite(id, file, content string) ToolCall {
	return toolCall(id, "Memory", fmt.Sprintf(`{"action":"write","file":%q,"content":%q}`, file, content))
}

// Kabul 2: what agent A writes to the shared layer is in agent B's new
// session's system prompt; not in an isolated agent's.
func TestSharedWriteReachesAnotherAgentsNewSession(t *testing.T) {
	store := openMemStore(t)
	reg := tools.NewRegistry()
	reg.Register(tools.NewMemory(store))
	pA := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{memoryWrite("1", "MEMORY", "karar: Postgres kullanılacak")}},
		{StopReason: StopEndTurn, Content: "yazdım"},
	}}
	lA := newLoop(t, pA, reg, WithMemory(store), WithMemoryView(memory.View{AgentID: "a"}))
	runTurn(t, lA, "kararı kaydet", nil)

	pB := &scriptedProvider{turns: []ProviderResult{{StopReason: StopEndTurn, Content: "ok"}}}
	lB := newLoop(t, pB, tools.NewRegistry(), WithMemory(store), WithMemoryView(memory.View{AgentID: "b"}), WithSystemPrompt("SYS"))
	runTurn(t, lB, "ne karar verdik", nil)
	if sys := pB.request(0).System; !strings.Contains(sys, "karar: Postgres kullanılacak") || !strings.HasPrefix(sys, "SYS\n\n<kalici_bellek>") {
		t.Fatalf("B's system prompt lacks A's shared write:\n%s", sys)
	}

	pI := &scriptedProvider{turns: []ProviderResult{{StopReason: StopEndTurn, Content: "ok"}}}
	lI := newLoop(t, pI, tools.NewRegistry(), WithMemory(store), WithMemoryView(memory.View{AgentID: "i", Isolated: true}), WithSystemPrompt("SYS"))
	runTurn(t, lI, "ne karar verdik", nil)
	if sys := pI.request(0).System; sys != "SYS" {
		t.Fatalf("isolated agent sees memory: %q", sys)
	}
}

// Kabul 3: an agent's layer only in its own sessions; a project's only with
// the same project; brand chats and empty ids have no agent layer.
func TestAgentAndProjectLayersReachOnlyTheirSessions(t *testing.T) {
	store := openMemStore(t)
	sc, _ := memory.AgentScope("a")
	if err := store.WriteScope(sc, memory.FileMemory, "A'nın kendi notu"); err != nil {
		t.Fatal(err)
	}
	ps, _ := memory.ProjectScope(5)
	if err := store.WriteScope(ps, memory.FileMemory, "proje beşin kuralı"); err != nil {
		t.Fatal(err)
	}
	system := func(v memory.View) string {
		p := &scriptedProvider{turns: []ProviderResult{{StopReason: StopEndTurn, Content: "ok"}}}
		l := newLoop(t, p, tools.NewRegistry(), WithMemory(store), WithMemoryView(v))
		runTurn(t, l, "merhaba", nil)
		return p.request(0).System
	}
	if s := system(memory.View{AgentID: "a"}); !strings.Contains(s, "A'nın kendi notu") {
		t.Fatalf("A's new session lacks its own layer:\n%s", s)
	}
	for _, id := range []string{"b", "", "brand:claude"} {
		if s := system(memory.View{AgentID: id}); strings.Contains(s, "A'nın kendi notu") {
			t.Fatalf("agent %q sees A's layer:\n%s", id, s)
		}
	}
	if s := system(memory.View{AgentID: "b", ProjectID: 5}); !strings.Contains(s, "proje beşin kuralı") {
		t.Fatalf("project 5 session lacks its layer:\n%s", s)
	}
	if s := system(memory.View{AgentID: "a", ProjectID: 6}); strings.Contains(s, "proje beşin kuralı") {
		t.Fatalf("project 6 sees project 5:\n%s", s)
	}
}

// Kabul 4: the session's own write changes neither the next turn's system
// prompt nor its user message.
func TestOwnWriteKeepsTheSystemPromptAndAddsNoUpdate(t *testing.T) {
	store := openMemStore(t)
	if err := store.Write(memory.FileMemory, "ilk gerçek"); err != nil {
		t.Fatal(err)
	}
	reg := cacheRegistry()
	reg.Register(tools.NewMemory(store))
	p := &snapshotProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{memoryWrite("1", "MEMORY", "ikinci gerçek")}},
		{StopReason: StopEndTurn, Content: "yazdım"},
		{StopReason: StopEndTurn, Content: "tamam"},
	}}
	l := newLoop(t, p, reg, WithSystemPrompt("SYS"), WithMemory(store), WithMemoryView(memory.View{AgentID: "a"}))
	msgs := runTurn(t, l, "hatırla", nil)
	runTurn(t, l, "devam", msgs)

	if len(p.reqs) != 3 {
		t.Fatalf("%d requests, want 3", len(p.reqs))
	}
	assertPrefixStable(t, p.reqs)
	if !strings.Contains(p.reqs[2].System, "ilk gerçek") || strings.Contains(p.reqs[2].System, "ikinci gerçek") {
		t.Fatalf("system prompt moved after the session's own write:\n%s", p.reqs[2].System)
	}
	if got := lastContent(p.reqs[2]); got != "devam" {
		t.Fatalf("own write produced an update: %q", got)
	}
}

// Kabul 5: another session's write keeps this session's system prompt and
// arrives as the layer's whole new text on the next user message; that
// message is replayed byte for byte, and the change is not reported again.
func TestForeignWriteArrivesAsAReplayedUpdate(t *testing.T) {
	store := openMemStore(t)
	_ = store.Write(memory.FileUser, "profil")
	_ = store.Write(memory.FileMemory, "ilk gerçek")
	p := &snapshotProvider{}
	l := newLoop(t, p, cacheRegistry(), WithSystemPrompt("SYS"), WithMemory(store), WithMemoryView(memory.View{AgentID: "a"}))
	msgs := runTurn(t, l, "bir", nil)

	if err := otherProcess(t, store).Write(memory.FileMemory, "başkasının kararı"); err != nil {
		t.Fatal(err)
	}
	msgs = runTurn(t, l, "iki", msgs)
	runTurn(t, l, "üç", msgs)

	assertPrefixStable(t, p.reqs)
	note := lastContent(p.reqs[1])
	for _, want := range []string{`<bellek_guncellemesi katman="ortak">`, "yerine geçer", "başkasının kararı", "profil"} {
		if !strings.Contains(note, want) {
			t.Fatalf("turn 2 user message lacks %q:\n%s", want, note)
		}
	}
	if !strings.HasSuffix(note, "iki") || strings.Contains(note, "ilk gerçek") {
		t.Fatalf("turn 2 user message = %q", note)
	}
	if strings.Contains(p.reqs[1].System, "başkasının kararı") {
		t.Fatal("the foreign write reached the system prompt")
	}
	if got := lastContent(p.reqs[2]); got != "üç" {
		t.Fatalf("the same change was reported again: %q", got)
	}
	// Bookkeeping never reaches a provider.
	for i, r := range p.reqs {
		for j, m := range r.Messages {
			if m.Memory != nil {
				t.Fatalf("request %d message %d carries the memory mark", i+1, j)
			}
		}
	}
}

// Kabul 6: a session record loaded by a new Loop (a new Build, a new process)
// keeps the pinned block even though the disk changed; the change arrives as
// an update. A conversation saved before the pin existed is pinned on the
// first turn that meets it.
func TestPinSurvivesANewLoop(t *testing.T) {
	store := openMemStore(t)
	_ = store.Write(memory.FileMemory, "ilk gerçek")
	view := memory.View{AgentID: "a"}
	p1 := &snapshotProvider{}
	msgs := runTurn(t, newLoop(t, p1, cacheRegistry(), WithSystemPrompt("SYS"), WithMemory(store), WithMemoryView(view)), "bir", nil)

	_ = otherProcess(t, store).Write(memory.FileMemory, "yeni gerçek")
	p2 := &snapshotProvider{}
	runTurn(t, newLoop(t, p2, cacheRegistry(), WithSystemPrompt("SYS"), WithMemory(otherProcess(t, store)), WithMemoryView(view)), "iki", msgs)

	if p2.reqs[0].System != p1.reqs[0].System {
		t.Fatalf("resumed session got a new system prompt:\n%s\n---\n%s", p1.reqs[0].System, p2.reqs[0].System)
	}
	if !reflect.DeepEqual(p2.reqs[0].Messages[:len(p1.reqs[0].Messages)], p1.reqs[0].Messages) {
		t.Fatal("resumed session rewrote earlier messages")
	}
	if note := lastContent(p2.reqs[0]); !strings.Contains(note, "yeni gerçek") {
		t.Fatalf("change did not arrive as an update: %q", note)
	}

	// Legacy: no pin in the record.
	legacy := []Message{{Role: RoleUser, Content: "eski soru"}, {Role: RoleAssistant, Content: "eski yanıt"}}
	p3 := &snapshotProvider{}
	l3 := newLoop(t, p3, cacheRegistry(), WithSystemPrompt("SYS"), WithMemory(store), WithMemoryView(view))
	msgs = runTurn(t, l3, "üç", legacy)
	if msgs[0].Memory == nil || !msgs[0].Memory.Pinned {
		t.Fatalf("legacy conversation not pinned: %+v", msgs[0])
	}
	_ = store.Write(memory.FileMemory, "en yeni gerçek")
	runTurn(t, l3, "dört", msgs)
	if p3.reqs[1].System != p3.reqs[0].System || !strings.Contains(p3.reqs[0].System, "yeni gerçek") {
		t.Fatalf("legacy pin not kept:\n%s\n---\n%s", p3.reqs[0].System, p3.reqs[1].System)
	}
}

// Kabul 7 (manual): a compaction renders the block from disk again and pins
// it; earlier updates go with the old block, and the next turns keep the new
// one without reporting what it already holds.
func TestCompactionPinsTheBlockAgain(t *testing.T) {
	store := openMemStore(t)
	_ = store.Write(memory.FileMemory, "eski gerçek")
	view := memory.View{AgentID: "a"}
	p := &ctxProvider{window: 200_000}
	l := newLoop(t, p, tools.NewRegistry(), WithMemory(store), WithMemoryView(view))
	msgs := runTurn(t, l, "bir", chatConversation(10, 600, 1500))
	_ = store.Write(memory.FileMemory, "ara gerçek")
	msgs = runTurn(t, l, "iki", msgs) // carries an update
	_ = store.Write(memory.FileMemory, "yeni gerçek")

	res, err := l.Compact(context.Background(), CompactRequest{SessionID: "s1", Messages: msgs}, nil)
	if err != nil || !res.Compacted {
		t.Fatalf("Compact: %v %s", err, res.Note)
	}
	got := stored(t, res.Messages)
	if m := got[0].Memory; m == nil || !m.Pinned || !strings.Contains(m.Block, "yeni gerçek") {
		t.Fatalf("compacted conversation is not pinned again: %+v", got[0].Memory)
	}
	for i, m := range got[1:] {
		if m.Memory != nil {
			t.Fatalf("message %d kept an old memory mark: %+v", i+1, m.Memory)
		}
	}
	n := len(p.reqs)
	msgs = runTurn(t, l, "üç", got)
	runTurn(t, l, "dört", msgs)
	reqs, _ := p.snapshot()
	after := reqs[n:]
	if !strings.Contains(after[0].System, "yeni gerçek") || after[1].System != after[0].System {
		t.Fatalf("block after compaction:\n%s\n---\n%s", after[0].System, after[1].System)
	}
	if lastContent(after[0]) != "üç" || lastContent(after[1]) != "dört" {
		t.Fatalf("update after a fresh pin: %q / %q", lastContent(after[0]), lastContent(after[1]))
	}
}

// Kabul 7 (automatic): a compaction inside a Run pins the block again, and
// the request after it sends the new block.
func TestAutoCompactionPinsTheBlockAgain(t *testing.T) {
	store := openMemStore(t)
	_ = store.Write(memory.FileMemory, "eski gerçek")
	view := memory.View{AgentID: "a"}
	snap, err := store.Snapshot(view)
	if err != nil {
		t.Fatal(err)
	}
	pin := memory.NewPin(snap)
	old := storedConversation(30, 3000, 300)
	// With the view id: a pin without one is pinned again at the Run's start
	// (F1), which would leave the compaction's repin untested.
	old[0].Memory = &MemoryMark{Pinned: true, Block: pin.Block, View: view.ID(), Digests: pin.Digests}
	_ = store.Write(memory.FileMemory, "yeni gerçek")

	reg, _ := bigRegistry(100, false)
	p := &ctxProvider{window: 8000, limit: 8000}
	l := newLoop(t, p, reg, WithMaxTokens(1000), WithMemory(store), WithMemoryView(view))
	res, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "devam et", Messages: old}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	reqs, kinds := p.snapshot()
	last := reqs[len(reqs)-1]
	if kinds[len(kinds)-1] != "normal" || !strings.Contains(last.System, "yeni gerçek") || strings.Contains(last.System, "eski gerçek") {
		t.Fatalf("request after compaction (%v) sends:\n%s", kinds, last.System)
	}
	if strings.Contains(lastContent(last), "bellek_guncellemesi") {
		t.Fatalf("update kept beside a fresh pin: %q", lastContent(last))
	}
	if m := res.Messages[0].Memory; m == nil || !m.Pinned || !strings.Contains(m.Block, "yeni gerçek") {
		t.Fatalf("result not pinned again: %+v", m)
	}
}

// Kabul 8: past MaxFullUpdates a change is a one-line note.
func TestUpdateCapTurnsIntoAOneLineNote(t *testing.T) {
	store := openMemStore(t)
	other := otherProcess(t, store)
	p := &snapshotProvider{}
	l := newLoop(t, p, cacheRegistry(), WithMemory(store), WithMemoryView(memory.View{}))
	msgs := runTurn(t, l, "başla", nil)
	for i := 1; i <= memory.MaxFullUpdates+1; i++ {
		text := fmt.Sprintf("değişiklik %d", i)
		_ = other.Write(memory.FileMemory, text)
		msgs = runTurn(t, l, fmt.Sprintf("tur %d", i), msgs)
		note := lastContent(p.reqs[len(p.reqs)-1])
		full := strings.Contains(note, text)
		if i <= memory.MaxFullUpdates && !full {
			t.Fatalf("update %d is not whole: %q", i, note)
		}
		if i > memory.MaxFullUpdates && (full || !strings.Contains(note, "Memory aracıyla oku")) {
			t.Fatalf("update %d past the cap: %q", i, note)
		}
	}
	assertPrefixStable(t, p.reqs)
}

// Without a store nothing changes: no mark, the base prompt only.
func TestNoMemoryStoreLeavesTheConversationAlone(t *testing.T) {
	p := &snapshotProvider{}
	l := newLoop(t, p, cacheRegistry(), WithSystemPrompt("SYS"))
	msgs := runTurn(t, l, "bir", nil)
	if msgs[0].Memory != nil || p.reqs[0].System != "SYS" {
		t.Fatalf("memory mark without a store: %+v %q", msgs[0].Memory, p.reqs[0].System)
	}
}
