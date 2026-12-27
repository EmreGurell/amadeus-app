package agents

import (
	"errors"
	"testing"
)

func TestReplaceAllSwapsAtomicallyAndValidatesFirst(t *testing.T) {
	table := New()
	if err := table.Add(Agent{ID: "old", Name: "Old", Brand: "claude"}); err != nil {
		t.Fatal(err)
	}
	if err := table.ReplaceAll([]Agent{{ID: "b", Name: "B", Brand: "codex"}, {ID: "a", Name: "A", Brand: "claude"}}); err != nil {
		t.Fatalf("ReplaceAll: %v", err)
	}
	got := table.List()
	if len(got) != 2 || got[0].ID != "b" || got[1].ID != "a" {
		t.Fatalf("List after ReplaceAll = %v, want [b a] in items' order", got)
	}
	if _, ok := table.Resolve("old"); ok {
		t.Fatal("removed entry still resolves")
	}
	// Invalid roster leaves the current one untouched.
	err := table.ReplaceAll([]Agent{{ID: "x", Name: "X", Brand: "claude"}, {ID: "", Name: "bad"}})
	if err == nil {
		t.Fatal("expected validation error")
	}
	if table.Len() != 2 {
		t.Fatalf("table changed on invalid roster: %v", table.List())
	}
	if err := table.ReplaceAll([]Agent{{ID: "d", Name: "D", Brand: "claude"}, {ID: "d", Name: "D2", Brand: "claude"}}); !errors.Is(err, ErrDuplicateID) {
		t.Fatalf("duplicate ids: err = %v", err)
	}
	if err := table.ReplaceAll(nil); err != nil || table.Len() != 0 {
		t.Fatalf("empty roster: err = %v, len = %d", err, table.Len())
	}
}
