package accounts

import (
	"errors"
	"testing"
)

func TestReplaceAllSwapsAtomicallyAndValidatesFirst(t *testing.T) {
	table := New()
	if err := table.Add(Account{ID: "old", Brand: "claude", Command: "claude", Active: true}); err != nil {
		t.Fatal(err)
	}
	if err := table.ReplaceAll([]Account{{ID: "b", Brand: "codex", Command: "codex", Active: true}, {ID: "a", Brand: "claude", Command: "claude", Active: true}}); err != nil {
		t.Fatalf("ReplaceAll: %v", err)
	}
	if got := table.List(); len(got) != 2 || got[0].ID != "b" || got[1].ID != "a" {
		t.Fatalf("List = %v", got)
	}
	if _, ok := table.Resolve("old"); ok {
		t.Fatal("removed entry still resolves")
	}
	if err := table.ReplaceAll([]Account{{ID: "x", Brand: "claude", Command: "claude"}, {ID: "", Brand: "claude", Command: "claude"}}); err == nil || table.Len() != 2 {
		t.Fatalf("invalid roster: err = %v, len = %d", err, table.Len())
	}
	if err := table.ReplaceAll([]Account{{ID: "d", Brand: "claude", Command: "claude"}, {ID: "d", Brand: "claude", Command: "claude"}}); !errors.Is(err, ErrDuplicateID) {
		t.Fatalf("duplicate ids: err = %v", err)
	}
}
