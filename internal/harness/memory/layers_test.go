package memory

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func agentScope(t *testing.T, id string) Scope {
	t.Helper()
	sc, ok := AgentScope(id)
	if !ok {
		t.Fatalf("AgentScope(%q) not available", id)
	}
	return sc
}

func projectScope(t *testing.T, id int) Scope {
	t.Helper()
	sc, ok := ProjectScope(id)
	if !ok {
		t.Fatalf("ProjectScope(%d) not available", id)
	}
	return sc
}

func mustBlock(t *testing.T, s *Store, v View) string {
	t.Helper()
	block, err := s.BlockFor(v)
	if err != nil {
		t.Fatalf("BlockFor(%+v): %v", v, err)
	}
	return block
}

// Kabul 1: the files of the single-store layout are the shared layer, read in
// place - no move, no rename.
func TestLegacyFilesAreTheSharedLayer(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "memory")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "MEMORY.md"), []byte("eski bellek notu\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "USER.md"), []byte("eski kullanıcı notu\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	got, err := s.ReadScope(Shared(), FileMemory)
	if err != nil || got != "eski bellek notu\n" {
		t.Fatalf("ReadScope(shared, MEMORY) = %q, %v", got, err)
	}
	block := mustBlock(t, s, View{AgentID: "hera", ProjectID: 3})
	for _, want := range []string{"<kalici_bellek>", "eski bellek notu", "eski kullanıcı notu", "USER.md", "MEMORY.md", "</kalici_bellek>"} {
		if !strings.Contains(block, want) {
			t.Fatalf("block lacks %q:\n%s", want, block)
		}
	}
	if strings.Contains(block, "Proje katmanı") || strings.Contains(block, "Ajan katmanı") {
		t.Fatalf("empty layers got a heading:\n%s", block)
	}
	// The bare Block is the shared view, and nothing was moved.
	if bare, _ := s.Block(); bare != mustBlock(t, s, View{}) {
		t.Fatalf("Block() differs from the shared view:\n%s\n---\n%s", bare, mustBlock(t, s, View{}))
	}
	// The lock file (H4.1b) is Open's, empty; nothing else was added.
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		if e.Name() != lockFileName {
			names = append(names, e.Name())
		}
	}
	if len(names) != 2 {
		t.Fatalf("store changed the directory: %v", entries)
	}
}

// Kabul 3 (store side): agent text only in that agent's view; project text
// only with the same project; brand chats and empty ids have no agent layer.
func TestAgentAndProjectLayersAreKeyed(t *testing.T) {
	s := newStore(t)
	a := agentScope(t, "hera")
	if err := s.WriteScope(a, FileMemory, "hera'ya özel"); err != nil {
		t.Fatal(err)
	}
	p7 := projectScope(t, 7)
	if err := s.WriteScope(p7, FileMemory, "proje 7 kararı"); err != nil {
		t.Fatal(err)
	}

	if b := mustBlock(t, s, View{AgentID: "hera"}); !strings.Contains(b, "hera'ya özel") || !strings.Contains(b, "Ajan katmanı") {
		t.Fatalf("hera's own view lacks its layer:\n%s", b)
	}
	for _, v := range []View{{AgentID: "zeus"}, {AgentID: ""}, {AgentID: "brand:claude"}, {AgentID: "Hera"}} {
		if b := mustBlock(t, s, v); strings.Contains(b, "hera'ya özel") {
			t.Fatalf("view %+v sees hera's layer:\n%s", v, b)
		}
	}
	if b := mustBlock(t, s, View{AgentID: "zeus", ProjectID: 7}); !strings.Contains(b, "proje 7 kararı") {
		t.Fatalf("project 7 view lacks its layer:\n%s", b)
	}
	for _, id := range []int{0, -7, 8} {
		if b := mustBlock(t, s, View{AgentID: "zeus", ProjectID: id}); strings.Contains(b, "proje 7 kararı") {
			t.Fatalf("project %d sees project 7:\n%s", id, b)
		}
	}
	for _, id := range []string{"", "brand:claude", "brand:codex"} {
		if _, ok := AgentScope(id); ok {
			t.Fatalf("AgentScope(%q) is available, want no agent layer", id)
		}
	}
	if _, ok := ProjectScope(0); ok {
		t.Fatal("ProjectScope(0) is available")
	}
}

// Order: shared (USER, MEMORY) -> project -> agent, each layer with its own
// heading; the block says memory is information, not instruction.
func TestBlockOrderAndHeader(t *testing.T) {
	s := newStore(t)
	_ = s.Write(FileUser, "U-ortak")
	_ = s.Write(FileMemory, "M-ortak")
	_ = s.WriteScope(projectScope(t, 2), FileMemory, "M-proje")
	_ = s.WriteScope(agentScope(t, "hera"), FileMemory, "M-ajan")

	b := mustBlock(t, s, View{AgentID: "hera", ProjectID: 2})
	order := []string{"Ortak katman", "U-ortak", "M-ortak", "Proje katmanı", "M-proje", "Ajan katmanı", "M-ajan"}
	last := -1
	for _, w := range order {
		i := strings.Index(b, w)
		if i < 0 || i < last {
			t.Fatalf("%q missing or out of order:\n%s", w, b)
		}
		last = i
	}
	if !strings.Contains(b, "talimat değil") {
		t.Fatalf("block does not say memory is not instruction:\n%s", b)
	}
	if strings.Count(b, "/2200 karakter") != 3 || !strings.Contains(b, "/1375 karakter") {
		t.Fatalf("per-layer usage missing:\n%s", b)
	}
}

// Kabul 2 (store side): the isolated view has neither shared file.
func TestIsolatedViewHasNoSharedLayer(t *testing.T) {
	s := newStore(t)
	_ = s.Write(FileUser, "kullanıcı profili")
	_ = s.Write(FileMemory, "ortak karar")
	_ = s.WriteScope(agentScope(t, "gizli"), FileMemory, "kendi notu")

	b := mustBlock(t, s, View{AgentID: "gizli", Isolated: true})
	if strings.Contains(b, "kullanıcı profili") || strings.Contains(b, "ortak karar") || strings.Contains(b, "Ortak katman") {
		t.Fatalf("isolated view sees the shared layer:\n%s", b)
	}
	if !strings.Contains(b, "kendi notu") {
		t.Fatalf("isolated view lost its own layer:\n%s", b)
	}
	if b := mustBlock(t, newStore(t), View{Isolated: true}); b != "" {
		t.Fatalf("empty isolated view = %q, want empty", b)
	}
}

// Kabul 9: whatever the id, the agent directory stays one level under
// agents/, and two different ids never share one.
func TestSafeNameNeverEscapesOrCollides(t *testing.T) {
	ids := []string{
		"hera", "../x", "..", ".", "a/b", "a\\b", "/etc", "x\x00y", " hera", "Hera", "HERA",
		strings.Repeat("a", 64), strings.Repeat("a", 65), strings.Repeat("a", 500),
		"h." + strings.Repeat("0", 32), SafeName("Hera"), "brandx", "a..b", "-x", "_x",
	}
	s := newStore(t)
	agentsRoot := filepath.Join(s.Dir(), "agents")
	seen := map[string]string{}
	for _, id := range ids {
		name := SafeName(id)
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") || len(name) > 64 {
			t.Fatalf("SafeName(%q) = %q, not a safe single path element", id, name)
		}
		folded := strings.ToLower(name)
		if prev, dup := seen[folded]; dup {
			t.Fatalf("SafeName(%q) = %q collides (case-insensitively) with %q", id, name, prev)
		}
		seen[folded] = id

		sc, ok := AgentScope(id)
		if !ok {
			continue
		}
		if err := s.WriteScope(sc, FileMemory, "x"); err != nil {
			t.Fatalf("WriteScope(%q): %v", id, err)
		}
		dir, err := s.scopeDir(sc)
		if err != nil {
			t.Fatal(err)
		}
		if filepath.Dir(dir) != agentsRoot {
			t.Fatalf("agent %q stored at %s, outside %s", id, dir, agentsRoot)
		}
	}
	// Plain lowercase ids are kept as they are: the directory is readable.
	if SafeName("hera") != "hera" || SafeName("code-reviewer_2") != "code-reviewer_2" {
		t.Fatalf("plain ids are not kept verbatim: %q %q", SafeName("hera"), SafeName("code-reviewer_2"))
	}
	// A scope built by hand with a bad key is refused, never joined.
	for _, sc := range []Scope{
		{Layer: LayerAgent, Key: ""}, {Layer: LayerAgent, Key: "brand:claude"},
		{Layer: LayerProject, Key: "../1"}, {Layer: LayerProject, Key: "0"}, {Layer: LayerProject, Key: "07"},
		{Layer: LayerProject, Key: "-1"}, {Layer: LayerShared, Key: "x"}, {Layer: Layer("other")},
	} {
		if err := s.WriteScope(sc, FileMemory, "x"); !errors.Is(err, ErrInvalidScope) {
			t.Fatalf("WriteScope(%+v) = %v, want ErrInvalidScope", sc, err)
		}
	}
	entries, _ := os.ReadDir(s.Dir())
	for _, e := range entries {
		if e.Name() != "agents" && e.Name() != lockFileName {
			t.Fatalf("unexpected entry at the store root: %s", e.Name())
		}
	}
}

// Kabul 10: agent and project layers have their own budgets; over budget is
// an error and the file is unchanged. USER exists only in the shared layer.
func TestLayerBudgets(t *testing.T) {
	s := newStore(t)
	for _, sc := range []Scope{agentScope(t, "hera"), projectScope(t, 4)} {
		if err := s.WriteScope(sc, FileMemory, "önceki"); err != nil {
			t.Fatal(err)
		}
		err := s.WriteScope(sc, FileMemory, strings.Repeat("ş", BudgetAgentMemory+1))
		if !errors.Is(err, ErrBudgetExceeded) {
			t.Fatalf("%+v over budget = %v, want ErrBudgetExceeded", sc, err)
		}
		if got, _ := s.ReadScope(sc, FileMemory); got != "önceki" {
			t.Fatalf("%+v changed by a rejected write: %q", sc, got)
		}
		if err := s.WriteScope(sc, FileMemory, strings.Repeat("ş", 2200)); err != nil {
			t.Fatalf("%+v at budget: %v", sc, err)
		}
		if err := s.WriteScope(sc, FileUser, "x"); !errors.Is(err, ErrUnknownFile) {
			t.Fatalf("%+v USER = %v, want ErrUnknownFile", sc, err)
		}
		used, budget, err := s.UsageScope(sc, FileMemory)
		if err != nil || used != 2200 || budget != 2200 {
			t.Fatalf("UsageScope = %d/%d, %v", used, budget, err)
		}
	}
	if BudgetAgentMemory != 2200 || BudgetProjectMemory != 2200 || BudgetMemory != 2200 || BudgetUser != 1375 {
		t.Fatal("budgets changed")
	}
}

func TestUpdatesAreEmptyWithoutChange(t *testing.T) {
	s := newStore(t)
	_ = s.Write(FileMemory, "aynı")
	v := View{AgentID: "hera", ProjectID: 1}
	snap, err := s.Snapshot(v)
	if err != nil {
		t.Fatal(err)
	}
	pin := NewPin(snap)
	if up := ComputeUpdate(pin.Digests, snap, 0); up.Note != "" || up.Full != 0 || len(up.Digests) != 0 {
		t.Fatalf("update without a change: %+v", up)
	}
	// A layer that appears empty in both is no change either, even when the
	// known set never named it.
	if up := ComputeUpdate(Digests{}, mustSnap(t, newStore(t), v), 0); up.Note != "" {
		t.Fatalf("empty store against empty known: %+v", up)
	}
}

func mustSnap(t *testing.T, s *Store, v View) Snapshot {
	t.Helper()
	snap, err := s.Snapshot(v)
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

// A changed layer comes back as its whole new text, replacing the old; an
// emptied layer says so; unchanged layers are not repeated.
func TestUpdateCarriesTheWholeChangedLayer(t *testing.T) {
	s := newStore(t)
	v := View{AgentID: "hera", ProjectID: 1}
	_ = s.Write(FileUser, "profil")
	_ = s.Write(FileMemory, "eski karar")
	_ = s.WriteScope(agentScope(t, "hera"), FileMemory, "ajan notu")
	pin := NewPin(mustSnap(t, s, v))

	_ = s.Write(FileMemory, "yeni karar")
	_ = s.WriteScope(agentScope(t, "hera"), FileMemory, "")
	up := ComputeUpdate(pin.Digests, mustSnap(t, s, v), 0)

	for _, want := range []string{
		`<bellek_guncellemesi katman="ortak">`, "yerine geçer", "profil", "yeni karar",
		`<bellek_guncellemesi katman="ajan">`, "Katman boşaldı", "</bellek_guncellemesi>",
	} {
		if !strings.Contains(up.Note, want) {
			t.Fatalf("note lacks %q:\n%s", want, up.Note)
		}
	}
	if strings.Contains(up.Note, "eski karar") || strings.Contains(up.Note, `katman="proje"`) {
		t.Fatalf("note carries old text or an unchanged layer:\n%s", up.Note)
	}
	if up.Full != 2 {
		t.Fatalf("Full = %d, want 2 (one per changed layer)", up.Full)
	}
	// Applying the update's digests makes the same state "known".
	known := pin.Digests.Merge(up.Digests)
	if again := ComputeUpdate(known, mustSnap(t, s, v), up.Full); again.Note != "" {
		t.Fatalf("the same change noted twice: %s", again.Note)
	}
}

// Kabul 8 (store side): past the cap only a one-line note per layer.
func TestUpdateCapLeavesAOneLineNote(t *testing.T) {
	s := newStore(t)
	v := View{}
	pin := NewPin(mustSnap(t, s, v))
	_ = s.Write(FileMemory, "uzun ve önemli karar metni")

	up := ComputeUpdate(pin.Digests, mustSnap(t, s, v), MaxFullUpdates)
	if up.Full != 0 || strings.Contains(up.Note, "uzun ve önemli") || strings.Count(up.Note, "\n") != 0 {
		t.Fatalf("capped update = %+v", up)
	}
	if !strings.Contains(up.Note, "Memory") || !strings.Contains(up.Note, `katman="ortak"`) {
		t.Fatalf("capped note does not point at the tool: %q", up.Note)
	}
	if MaxFullUpdates != 8 {
		t.Fatalf("MaxFullUpdates = %d", MaxFullUpdates)
	}
}

// The isolated view never reports a shared change.
func TestIsolatedViewIgnoresSharedChanges(t *testing.T) {
	s := newStore(t)
	v := View{AgentID: "gizli", Isolated: true}
	pin := NewPin(mustSnap(t, s, v))
	_ = s.Write(FileMemory, "ortak yeni")
	if up := ComputeUpdate(pin.Digests, mustSnap(t, s, v), 0); up.Note != "" {
		t.Fatalf("isolated view got a shared update: %s", up.Note)
	}
}

func TestWriteKeyNamesTheLayerFile(t *testing.T) {
	if got := Shared().KeyFor(FileUser); got != "shared/USER" {
		t.Fatalf("KeyFor = %q", got)
	}
	if Digest("") == Digest("x") || Digest("x") != Digest("x") {
		t.Fatal("Digest is not a content digest")
	}
}
