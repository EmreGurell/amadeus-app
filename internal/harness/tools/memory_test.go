package tools

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/harness/memory"
)

func newMemoryTool(t *testing.T) (Tool, *memory.Store) {
	t.Helper()
	store, err := memory.Open(filepath.Join(t.TempDir(), "memory"))
	if err != nil {
		t.Fatalf("memory.Open: %v", err)
	}
	return NewMemory(store), store
}

func TestMemoryReadEmptyIsExplicit(t *testing.T) {
	tool, _ := newMemoryTool(t)

	res := run(t, tool, map[string]any{"action": "read", "file": "MEMORY"})

	if res.IsError {
		t.Fatalf("read on a fresh store failed: %s", res.Output)
	}
	// "" would leave the model unsure whether the tool even ran.
	if !strings.Contains(res.Output, "boş") {
		t.Fatalf("Output = %q, want an explicit empty message", res.Output)
	}
}

func TestMemoryWriteThenRead(t *testing.T) {
	tool, store := newMemoryTool(t)

	res := run(t, tool, map[string]any{
		"action": "write", "file": "USER", "content": "Ada, İstanbul. Türkçe cevap ister.",
	})
	if res.IsError {
		t.Fatalf("write failed: %s", res.Output)
	}
	// The agent has to learn the pin rule from the tool's own reply -
	// otherwise it will expect its write to take effect this turn (H4.1a:
	// the session's block stays, new sessions and a compaction see it).
	if !strings.Contains(res.Output, "yeni oturum") || !strings.Contains(res.Output, "bloğu değişmez") {
		t.Fatalf("Output = %q, want it to state the freeze rule", res.Output)
	}

	got, err := store.Read(memory.FileUser)
	if err != nil {
		t.Fatal(err)
	}
	if got != "Ada, İstanbul. Türkçe cevap ister." {
		t.Fatalf("stored content = %q", got)
	}

	res = run(t, tool, map[string]any{"action": "read", "file": "USER"})
	if res.IsError || !strings.Contains(res.Output, "İstanbul") {
		t.Fatalf("read = %+v, want the written content", res)
	}
}

// TestMemoryOverBudgetUsesItsOwnClass: "consolidate first" is a distinct
// outcome, not a generic failure - the loop, the receipt and the tests all key
// off the class.
func TestMemoryOverBudgetUsesItsOwnClass(t *testing.T) {
	tool, store := newMemoryTool(t)
	if err := store.Write(memory.FileMemory, "korunmalı"); err != nil {
		t.Fatal(err)
	}

	res := run(t, tool, map[string]any{
		"action": "write", "file": "MEMORY", "content": strings.Repeat("a", memory.BudgetMemory+50),
	})

	if !res.IsError || !strings.HasPrefix(res.Output, ClassBudgetExceeded+":") {
		t.Fatalf("Output = %q, want %s", res.Output, ClassBudgetExceeded)
	}
	if got, _ := store.Read(memory.FileMemory); got != "korunmalı" {
		t.Fatalf("a rejected write modified the file: %q", got)
	}
}

func TestMemoryShowsRemainingCapacity(t *testing.T) {
	tool, _ := newMemoryTool(t)

	res := run(t, tool, map[string]any{"action": "write", "file": "MEMORY", "content": strings.Repeat("a", 220)})

	if res.IsError {
		t.Fatalf("write failed: %s", res.Output)
	}
	// Without a usage figure the agent has no basis for deciding when to
	// consolidate.
	if !strings.Contains(res.Output, "220/2200") {
		t.Fatalf("Output = %q, want the usage figure", res.Output)
	}
}

func TestMemoryRejectsBadArguments(t *testing.T) {
	tool, _ := newMemoryTool(t)

	cases := []struct {
		name string
		args map[string]any
	}{
		{"unknown file", map[string]any{"action": "read", "file": "SOUL"}},
		{"unknown action", map[string]any{"action": "delete", "file": "MEMORY"}},
		{"write without content", map[string]any{"action": "write", "file": "MEMORY"}},
		{"unknown field", map[string]any{"action": "read", "file": "MEMORY", "path": "x"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := run(t, tool, tc.args)
			if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") {
				t.Fatalf("Output = %q, want invalid_input", res.Output)
			}
		})
	}
}

// TestMemoryCanBeClearedDeliberately: an empty string is a legitimate write
// (the agent decided the file was noise), distinct from omitting the field.
func TestMemoryCanBeClearedDeliberately(t *testing.T) {
	tool, store := newMemoryTool(t)
	if err := store.Write(memory.FileMemory, "eski"); err != nil {
		t.Fatal(err)
	}

	res := run(t, tool, map[string]any{"action": "write", "file": "MEMORY", "content": ""})

	if res.IsError {
		t.Fatalf("clearing rejected: %s", res.Output)
	}
	if got, _ := store.Read(memory.FileMemory); got != "" {
		t.Fatalf("file not cleared: %q", got)
	}
}

// sharedMemory is store bound to the shared view, what a registry got before
// the layers (H4.1b).
func sharedMemory(store *memory.Store) *SessionMemory { return MemoryFor(store, memory.View{}) }

// F4 (H4.1a) checked MemoryWriteOf, which read the written layer and content
// out of the call's input for the loop. Since H4.1b the write's own result
// carries them (Result.Memory, from under the store's lock), so the function
// is gone; the legacy name is covered at the loop
// (TestOwnWriteUnderTheLegacyNameAddsNoUpdate). Here: a write's result
// carries the change, a refused one does not.
func TestMemoryWriteResultCarriesTheChange(t *testing.T) {
	tool, _ := newMemoryTool(t)
	res := tool.Execute(context.Background(), json.RawMessage(`{"action":"write","file":"MEMORY","content":"x"}`))
	if res.IsError || res.Memory == nil || res.Memory.Key() != "shared/MEMORY" || res.Memory.After != memory.Digest("x") {
		t.Fatalf("res = %+v", res)
	}
	res = tool.Execute(context.Background(), json.RawMessage(`{"action":"write","file":"SOUL","content":"x"}`))
	if !res.IsError || res.Memory != nil {
		t.Fatalf("refused write = %+v", res)
	}
}
