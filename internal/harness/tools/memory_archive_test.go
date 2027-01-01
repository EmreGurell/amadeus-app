package tools

import (
	"strings"
	"testing"

	"amadeus/internal/harness/memory"
)

func TestMemoryToolOverflowSearchAndArchiveRules(t *testing.T) {
	tool, store := newMemoryTool(t)
	if err := store.Write(memory.FileMemory, strings.Repeat("a", memory.BudgetMemory)); err != nil {
		t.Fatal(err)
	}
	res := run(t, tool, map[string]any{"action": "add", "scope": "shared", "content": "Kestane sunucusu Frankfurt'ta."})
	if res.IsError || !strings.Contains(res.Output, "ARCHIVE.md: kayıt eklendi") || !strings.Contains(res.Output, "uzun süreli belleğe yazıldı") {
		t.Fatalf("overflow: %s", res.Output)
	}
	if res := run(t, tool, map[string]any{"action": "search", "query": "kestane"}); res.IsError || !strings.Contains(res.Output, "[shared] Kestane") {
		t.Errorf("search: %s", res.Output)
	}
	if res := run(t, tool, map[string]any{"action": "search"}); !res.IsError {
		t.Error("search without a query")
	}
	if res := run(t, tool, map[string]any{"action": "write", "scope": "shared", "file": "ARCHIVE", "content": ""}); !res.IsError {
		t.Error("the whole long-term memory was rewritten")
	}
	if res := run(t, tool, map[string]any{"action": "read"}); strings.Contains(res.Output, "Kestane") || !strings.Contains(res.Output, "ARCHIVE.md") {
		t.Errorf("read: %s", res.Output)
	}
	if res := run(t, tool, map[string]any{"action": "read", "file": "ARCHIVE"}); !strings.Contains(res.Output, "Kestane") {
		t.Errorf("read ARCHIVE: %s", res.Output)
	}
	if res := run(t, NewMemoryFor(store, memory.View{ReadOnly: true}), map[string]any{"action": "search", "query": "kestane"}); res.IsError {
		t.Errorf("read-only search: %s", res.Output)
	}
}
