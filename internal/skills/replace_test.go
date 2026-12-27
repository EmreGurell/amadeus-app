package skills

import (
	"errors"
	"testing"
)

func TestReplaceAllSwapsAtomicallyAndValidatesFirst(t *testing.T) {
	table := New()
	if err := table.Add(Skill{ID: "old", Name: "Old", Type: "prompt"}); err != nil {
		t.Fatal(err)
	}
	if err := table.ReplaceAll([]Skill{{ID: "b", Name: "B", Type: "mcp"}, {ID: "a", Name: "A", Type: "prompt"}}); err != nil {
		t.Fatalf("ReplaceAll: %v", err)
	}
	if got := table.List(); len(got) != 2 || got[0].ID != "b" || got[1].ID != "a" {
		t.Fatalf("List = %v", got)
	}
	if _, ok := table.Resolve("old"); ok {
		t.Fatal("removed entry still resolves")
	}
	if err := table.ReplaceAll([]Skill{{ID: "x", Name: "X", Type: "prompt"}, {ID: "", Name: "bad", Type: "prompt"}}); err == nil || table.Len() != 2 {
		t.Fatalf("invalid roster: err = %v, len = %d", err, table.Len())
	}
	if err := table.ReplaceAll([]Skill{{ID: "d", Name: "D", Type: "prompt"}, {ID: "d", Name: "D2", Type: "prompt"}}); !errors.Is(err, ErrDuplicateID) {
		t.Fatalf("duplicate ids: err = %v", err)
	}
}
