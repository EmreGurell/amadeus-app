package tools

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"amadeus/internal/harness/memory"
)

// H4.1b: the Memory tool bound to a session's view.

func scopedMemoryTool(t *testing.T, view memory.View) (Tool, *memory.Store) {
	t.Helper()
	store, err := memory.Open(filepath.Join(t.TempDir(), "memory"))
	if err != nil {
		t.Fatal(err)
	}
	return NewMemoryFor(store, view), store
}

type memorySchema struct {
	Properties map[string]struct {
		Enum []string `json:"enum"`
	} `json:"properties"`
	Required []string `json:"required"`
}

func schemaOf(t *testing.T, tool Tool) memorySchema {
	t.Helper()
	var s memorySchema
	if err := json.Unmarshal(tool.Schema().Parameters, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func layerText(t *testing.T, s *memory.Store, layer memory.Layer, key string) string {
	t.Helper()
	got, err := s.ReadScope(memory.Scope{Layer: layer, Key: key}, memory.FileMemory)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// Kabul 2: the scope enum is the session's, fixed at construction; the
// description carries only the rules of the layers in it.
func TestMemorySchemaFollowsTheView(t *testing.T) {
	cases := []struct {
		name  string
		view  memory.View
		scope []string
		file  []string
		rules []string
		not   []string
	}{
		{"agent and project", memory.View{AgentID: "a", ProjectID: 4},
			[]string{"shared", "project", "agent"}, []string{"MEMORY", "USER", "ARCHIVE"},
			[]string{"→ shared + file: USER", "→ project", "→ agent", "kullanıcıya sor"}, nil},
		{"no project", memory.View{AgentID: "a"},
			[]string{"shared", "agent"}, []string{"MEMORY", "USER", "ARCHIVE"},
			[]string{"Bu projeye ait kararlar ve gerçekler → shared", "→ agent"}, []string{"→ project"}},
		{"brand chat", memory.View{AgentID: "brand:claude", ProjectID: 4},
			[]string{"shared", "project"}, []string{"MEMORY", "USER", "ARCHIVE"},
			[]string{"→ project"}, []string{"→ agent"}},
		{"no agent", memory.View{},
			[]string{"shared"}, []string{"MEMORY", "USER", "ARCHIVE"},
			[]string{"→ shared + file: USER"}, []string{"→ agent", "→ project", "kullanıcıya sor"}},
		{"isolated", memory.View{AgentID: "a", Isolated: true},
			[]string{"agent"}, []string{"MEMORY", "ARCHIVE"},
			[]string{"→ agent"}, []string{"shared", "USER"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tool, _ := scopedMemoryTool(t, tc.view)
			s := schemaOf(t, tool)
			if got := s.Properties["scope"].Enum; !reflect.DeepEqual(got, tc.scope) {
				t.Fatalf("scope enum = %v, want %v", got, tc.scope)
			}
			if got := s.Properties["file"].Enum; !reflect.DeepEqual(got, tc.file) {
				t.Fatalf("file enum = %v, want %v", got, tc.file)
			}
			if got := s.Properties["action"].Enum; !reflect.DeepEqual(got, []string{"read", "search", "add", "replace", "remove", "write"}) {
				t.Fatalf("action enum = %v", got)
			}
			desc := tool.Schema().Description
			for _, r := range tc.rules {
				if !strings.Contains(desc, r) {
					t.Errorf("description lacks %q:\n%s", r, desc)
				}
			}
			for _, n := range tc.not {
				if strings.Contains(desc, n) {
					t.Errorf("description has %q:\n%s", n, desc)
				}
			}
			for _, common := range []string{"TEK katmana", "AGENTS.md / CLAUDE.md", "yazarken zorunlu",
				"birleştirme / yeniden düzenleme için", "bu oturumun bellek bloğunu değiştirmez"} {
				if !strings.Contains(desc, common) {
					t.Errorf("description lacks %q", common)
				}
			}
			// Fixed for the session: the same bytes every time.
			if again := tool.Schema(); again.Description != desc || string(again.Parameters) != string(tool.Schema().Parameters) {
				t.Fatal("schema changed between calls")
			}
		})
	}
}

// Kabul 2: a value outside the session's enum is refused by the tool (the
// schema is not trusted) and nothing is written.
func TestMemoryRefusesALayerOutsideTheView(t *testing.T) {
	cases := []struct {
		view  memory.View
		scope string
	}{
		{memory.View{AgentID: "a"}, "project"},
		{memory.View{AgentID: "brand:claude"}, "agent"},
		{memory.View{}, "agent"},
		{memory.View{AgentID: "a", Isolated: true}, "shared"},
		{memory.View{AgentID: "a"}, "global"},
	}
	for _, tc := range cases {
		for _, action := range []string{"read", "add", "write"} {
			tool, store := scopedMemoryTool(t, tc.view)
			res := run(t, tool, map[string]any{"action": action, "scope": tc.scope, "file": "MEMORY", "content": "x"})
			if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") {
				t.Fatalf("%+v %s %s = %q, want invalid_input", tc.view, action, tc.scope, res.Output)
			}
			if got, _ := store.Read(memory.FileMemory); got != "" {
				t.Fatalf("refused call wrote %q", got)
			}
		}
	}
	tool, _ := scopedMemoryTool(t, memory.View{AgentID: "a"})
	if res := run(t, tool, map[string]any{"action": "add", "scope": "agent", "file": "USER", "content": "x"}); !res.IsError {
		t.Fatalf("USER in the agent layer accepted: %q", res.Output)
	}
}

// Kabul 3: a write with no scope (an old CLI session, an old client) goes to
// the narrowest layer of the view: agent, else shared; never project.
func TestMemoryWriteWithoutScopeFallsBack(t *testing.T) {
	tool, store := scopedMemoryTool(t, memory.View{AgentID: "a", ProjectID: 9})
	res := run(t, tool, map[string]any{"action": "write", "file": "MEMORY", "content": "eski istemci"})
	if res.IsError {
		t.Fatal(res.Output)
	}
	if got := layerText(t, store, memory.LayerAgent, "a"); got != "eski istemci" {
		t.Fatalf("agent layer = %q", got)
	}
	if got, _ := store.Read(memory.FileMemory); got != "" {
		t.Fatalf("shared layer = %q", got)
	}
	if got := layerText(t, store, memory.LayerProject, "9"); got != "" {
		t.Fatalf("project layer = %q", got)
	}
	if !strings.Contains(res.Output, "ajan katmanı") {
		t.Fatalf("result does not name the layer: %q", res.Output)
	}

	tool, store = scopedMemoryTool(t, memory.View{AgentID: "brand:codex", ProjectID: 9})
	if res := run(t, tool, map[string]any{"action": "add", "file": "MEMORY", "content": "ajansız"}); res.IsError {
		t.Fatal(res.Output)
	}
	if got, _ := store.Read(memory.FileMemory); got != "ajansız\n" {
		t.Fatalf("shared layer = %q", got)
	}

	tool, _ = scopedMemoryTool(t, memory.View{ProjectID: 9, Isolated: true})
	if res := run(t, tool, map[string]any{"action": "add", "file": "MEMORY", "content": "x"}); !res.IsError || !strings.Contains(res.Output, "scope") {
		t.Fatalf("isolated without an agent = %q, want an error asking for scope", res.Output)
	}
}

// Kabul 4 at the tool: add, replace, remove and their errors.
func TestMemoryEntryActions(t *testing.T) {
	tool, store := scopedMemoryTool(t, memory.View{AgentID: "a", ProjectID: 2})
	add := func(c string) Result {
		return run(t, tool, map[string]any{"action": "add", "scope": "project", "content": c})
	}
	if res := add("- dil: go"); res.IsError {
		t.Fatal(res.Output)
	}
	if res := add("- db: sqlite"); res.IsError || res.Memory == nil || res.Memory.Scope.Layer != memory.LayerProject {
		t.Fatalf("add = %+v", res)
	}
	res := run(t, tool, map[string]any{"action": "replace", "scope": "project", "old_text": "sqlite", "new_text": "postgres"})
	if res.IsError {
		t.Fatal(res.Output)
	}
	res = run(t, tool, map[string]any{"action": "replace", "scope": "project", "old_text": "yok", "new_text": "x"})
	if !res.IsError || !strings.Contains(res.Output, "geçmiyor") {
		t.Fatalf("no match = %q", res.Output)
	}
	_ = add("- dil: go")
	res = run(t, tool, map[string]any{"action": "remove", "scope": "project", "old_text": "- dil: go"})
	if !res.IsError || !strings.Contains(res.Output, "2 kez") {
		t.Fatalf("two matches = %q", res.Output)
	}
	res = run(t, tool, map[string]any{"action": "remove", "scope": "project", "old_text": "- db: postgres"})
	if res.IsError {
		t.Fatal(res.Output)
	}
	if got := layerText(t, store, memory.LayerProject, "2"); got != "- dil: go\n- dil: go\n" {
		t.Fatalf("project layer = %q", got)
	}
	for _, bad := range []map[string]any{
		{"action": "add", "scope": "project"},
		{"action": "replace", "scope": "project", "old_text": "go"},
		{"action": "remove", "scope": "project"},
		{"action": "write", "scope": "project"},
	} {
		if res := run(t, tool, bad); !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") {
			t.Fatalf("%v = %q, want invalid_input", bad, res.Output)
		}
	}
}

// Kabul 4: over budget the error carries the file as it is, its fill, and
// the consolidate instruction; the class stays budget_exceeded.
func TestMemoryBudgetErrorCarriesTheCurrentContent(t *testing.T) {
	tool, store := scopedMemoryTool(t, memory.View{AgentID: "a"})
	start := strings.Repeat("k", memory.BudgetAgentMemory-3)
	if res := run(t, tool, map[string]any{"action": "write", "scope": "agent", "content": start}); res.IsError {
		t.Fatal(res.Output)
	}
	res := run(t, tool, map[string]any{"action": "write", "scope": "agent", "content": start + "taşan kayıt"})
	if !res.IsError || !strings.HasPrefix(res.Output, ClassBudgetExceeded+":") {
		t.Fatalf("Output = %q", res.Output)
	}
	for _, want := range []string{start, "2197/2200", "write ile yeniden yaz", "birleştir"} {
		if !strings.Contains(res.Output, want) {
			t.Fatalf("budget error lacks %q", want)
		}
	}
	if res.Memory != nil {
		t.Fatal("a refused write reports a change")
	}
	if got := layerText(t, store, memory.LayerAgent, "a"); got != start {
		t.Fatal("file changed")
	}
}

// Kabul 9: read without a scope shows every layer the view has, with
// headings and fill; an isolated view never shows the shared layer.
func TestMemoryReadWithoutScopeShowsEveryLayer(t *testing.T) {
	tool, store := scopedMemoryTool(t, memory.View{AgentID: "a", ProjectID: 3})
	_ = store.Write(memory.FileUser, "kullanıcı profili")
	_ = store.Write(memory.FileMemory, "ortak not")
	ag, _ := memory.AgentScope("a")
	_ = store.WriteScope(ag, memory.FileMemory, "ajan notu")
	res := run(t, tool, map[string]any{"action": "read"})
	if res.IsError {
		t.Fatal(res.Output)
	}
	for _, want := range []string{"Ortak katman (shared)", "USER.md", "kullanıcı profili", "ortak not",
		"Proje katmanı (project)", "boş", "Ajan katmanı (agent)", "ajan notu", "/2200"} {
		if !strings.Contains(res.Output, want) {
			t.Fatalf("read lacks %q:\n%s", want, res.Output)
		}
	}
	if strings.Index(res.Output, "Ortak") > strings.Index(res.Output, "Proje") || strings.Index(res.Output, "Proje") > strings.Index(res.Output, "Ajan") {
		t.Fatalf("layer order:\n%s", res.Output)
	}

	isolated := NewMemoryFor(store, memory.View{AgentID: "a", Isolated: true})
	res = run(t, isolated, map[string]any{"action": "read"})
	if res.IsError || strings.Contains(res.Output, "ortak not") || strings.Contains(res.Output, "kullanıcı profili") || !strings.Contains(res.Output, "ajan notu") {
		t.Fatalf("isolated read:\n%s", res.Output)
	}

	res = run(t, tool, map[string]any{"action": "read", "scope": "agent"})
	if res.IsError || !strings.Contains(res.Output, "ajan notu") || strings.Contains(res.Output, "ortak not") {
		t.Fatalf("scoped read:\n%s", res.Output)
	}
}

// Kabul 8: the tool says when it masked a secret.
func TestMemoryResultSaysItMasked(t *testing.T) {
	tool, store := scopedMemoryTool(t, memory.View{})
	res := run(t, tool, map[string]any{"action": "add", "scope": "shared", "content": "anahtar sk-ant-abcdefghijklmnop1234"})
	if res.IsError || !strings.Contains(res.Output, "maskelendi") {
		t.Fatalf("Output = %q", res.Output)
	}
	if got, _ := store.Read(memory.FileMemory); strings.Contains(got, "abcdefghijklmnop") {
		t.Fatalf("disk = %q", got)
	}
	res = run(t, tool, map[string]any{"action": "add", "scope": "shared", "content": "düz not"})
	if strings.Contains(res.Output, "maskelendi") {
		t.Fatalf("Output = %q", res.Output)
	}
}

// The result of a write carries the store's digests from under the lock;
// the loop reads them instead of reading the disk itself.
func TestMemoryWriteResultCarriesTheDigests(t *testing.T) {
	tool, store := scopedMemoryTool(t, memory.View{AgentID: "a"})
	_ = store.Write(memory.FileMemory, "önce")
	res := run(t, tool, map[string]any{"action": "add", "scope": "shared", "content": "sonra"})
	if res.IsError || res.Memory == nil {
		t.Fatalf("res = %+v", res)
	}
	if res.Memory.Before != memory.Digest("önce") || res.Memory.After != memory.Digest("önce\nsonra\n") || res.Memory.Key() != "shared/MEMORY" {
		t.Fatalf("change = %+v", res.Memory)
	}
	if res := run(t, tool, map[string]any{"action": "read"}); res.Memory != nil {
		t.Fatal("a read reports a change")
	}
}

// F2: the digests are the store's from under the lock, not the file as it
// was when the call came in. The write is stopped right before it takes the
// lock (the store's hook), another process changes the file, then the write
// goes on: Before is the foreign content's digest, After the foreign content
// plus the entry. Channels only, no sleeps.
func TestMemoryWriteDigestsAreTakenUnderTheLock(t *testing.T) {
	tool, store := scopedMemoryTool(t, memory.View{})
	_ = store.Write(memory.FileMemory, "eski\n")
	other, err := memory.Open(store.Dir())
	if err != nil {
		t.Fatal(err)
	}
	waiting, proceed := make(chan struct{}), make(chan struct{})
	store.SetBeforeLockHookForTest(func() {
		close(waiting)
		<-proceed
	})
	done := make(chan Result, 1)
	go func() {
		done <- run(t, tool, map[string]any{"action": "add", "scope": "shared", "content": "oturumun"})
	}()
	<-waiting
	if err := other.Write(memory.FileMemory, "yabancı\n"); err != nil {
		t.Fatal(err)
	}
	close(proceed)
	res := <-done
	if res.IsError || res.Memory == nil {
		t.Fatalf("res = %+v", res)
	}
	if res.Memory.Before != memory.Digest("yabancı\n") {
		t.Fatalf("Before = %s, want the foreign content's %s (eski: %s)", res.Memory.Before, memory.Digest("yabancı\n"), memory.Digest("eski\n"))
	}
	if res.Memory.After != memory.Digest("yabancı\noturumun\n") {
		t.Fatalf("After = %s", res.Memory.After)
	}
}

// F4: Result.Memory carries the whole file; it never goes out as JSON with
// a result.
func TestMemoryChangeIsNotSerialized(t *testing.T) {
	res := Result{Output: "yazıldı", Memory: &memory.Change{Content: "dosyanın tamamı", Before: "b", After: "a"}}
	data, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(data); strings.Contains(s, "Memory") || strings.Contains(s, "dosyanın tamamı") || !strings.Contains(s, "yazıldı") {
		t.Fatalf("json = %s", s)
	}
}

// The legacy constructor is the shared view: sessionless paths
// (mcp-serve, /v1/mcp) and every caller from before the layers.
func TestNewMemoryIsTheSharedView(t *testing.T) {
	store, _ := memory.Open(filepath.Join(t.TempDir(), "m"))
	s := schemaOf(t, NewMemory(store))
	if got := s.Properties["scope"].Enum; !reflect.DeepEqual(got, []string{"shared"}) {
		t.Fatalf("scope enum = %v", got)
	}
}
