package skills

import (
	"errors"
	"testing"
)

func TestTableAddResolveList(t *testing.T) {
	table := New()
	if got, want := table.Len(), 0; got != want {
		t.Fatalf("Len() = %d, want %d", got, want)
	}

	err := table.Add(Skill{ID: "s1", Name: "Skill One", Type: "prompt"})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	err = table.Add(Skill{ID: "s2", Name: "Skill Two", Type: "mcp"})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}

	if got, want := table.Len(), 2; got != want {
		t.Fatalf("Len() = %d, want %d", got, want)
	}

	s1, ok := table.Resolve("s1")
	if !ok {
		t.Fatal("Resolve(s1): not found")
	}
	if s1.Name != "Skill One" {
		t.Fatalf("s1.Name = %q, want Skill One", s1.Name)
	}

	list := table.List()
	if len(list) != 2 || list[0].ID != "s1" || list[1].ID != "s2" {
		t.Fatalf("List() = %+v, want insertion order [s1, s2]", list)
	}
}

func TestTableAddDuplicateID(t *testing.T) {
	table := New()
	if err := table.Add(Skill{ID: "s1", Name: "X", Type: "prompt"}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	err := table.Add(Skill{ID: "s1", Name: "Y", Type: "prompt"})
	if !errors.Is(err, ErrDuplicateID) {
		t.Fatalf("Add(dup) err = %v, want ErrDuplicateID", err)
	}
}

func TestTableAddValidation(t *testing.T) {
	cases := []Skill{
		{ID: "", Name: "X", Type: "prompt"},
		{ID: "s1", Name: "", Type: "prompt"},
		{ID: "s1", Name: "X", Type: "bogus"},
	}
	for _, s := range cases {
		table := New()
		if err := table.Add(s); err == nil {
			t.Fatalf("Add(%+v) = nil error, want validation error", s)
		}
	}
}

func TestTableUpdate(t *testing.T) {
	table := New()
	if err := table.Add(Skill{ID: "s1", Name: "Old", Type: "prompt"}); err != nil {
		t.Fatalf("Add: %v", err)
	}

	if err := table.Update("s1", Skill{Name: "New", Type: "mcp"}); err != nil {
		t.Fatalf("Update: %v", err)
	}

	s1, _ := table.Resolve("s1")
	if s1.Name != "New" || s1.Type != "mcp" {
		t.Fatalf("after Update, s1 = %+v", s1)
	}
	if s1.ID != "s1" {
		t.Fatalf("Update changed id to %q, want unchanged s1", s1.ID)
	}
}

func TestTableUpdateNotFound(t *testing.T) {
	table := New()
	err := table.Update("does-not-exist", Skill{Name: "X", Type: "prompt"})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("Update(missing) err = %v, want ErrNotFound", err)
	}
}

func TestTableRemove(t *testing.T) {
	table := New()
	if err := table.Add(Skill{ID: "s1", Name: "X", Type: "prompt"}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := table.Add(Skill{ID: "s2", Name: "Y", Type: "prompt"}); err != nil {
		t.Fatalf("Add: %v", err)
	}

	if err := table.Remove("s1"); err != nil {
		t.Fatalf("Remove: %v", err)
	}

	if _, ok := table.Resolve("s1"); ok {
		t.Fatal("Resolve(s1) after Remove: still found")
	}
	if got, want := table.Len(), 1; got != want {
		t.Fatalf("Len() = %d, want %d", got, want)
	}
	list := table.List()
	if len(list) != 1 || list[0].ID != "s2" {
		t.Fatalf("List() after Remove = %+v, want [s2]", list)
	}
}

func TestTableRemoveNotFound(t *testing.T) {
	table := New()
	err := table.Remove("does-not-exist")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("Remove(missing) err = %v, want ErrNotFound", err)
	}
}
