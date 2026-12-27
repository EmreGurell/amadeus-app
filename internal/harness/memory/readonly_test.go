package memory

import (
	"errors"
	"path/filepath"
	"testing"
)

// H4.1c: a read-only view (the agent's memory.write_policy none) reaches the
// store too: ApplyIn refuses every action, whatever layer is named, and the
// file stays. The view's identity does not depend on it.
func TestReadOnlyViewRefusesEveryEdit(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "mem"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Write(FileMemory, "önce"); err != nil {
		t.Fatal(err)
	}
	view := View{AgentID: "salt", ProjectID: 3, ReadOnly: true}
	for _, layer := range []Layer{LayerShared, LayerProject, LayerAgent, ""} {
		for _, e := range []Edit{
			{Action: ActionAdd, Content: "x"},
			{Action: ActionWrite, Content: ""},
			{Action: ActionReplace, OldText: "önce", NewText: "sonra"},
			{Action: ActionRemove, OldText: "önce"},
		} {
			if _, err := s.ApplyIn(view, layer, FileMemory, e); !errors.Is(err, ErrReadOnly) {
				t.Fatalf("ApplyIn(%q, %s) = %v, want ErrReadOnly", layer, e.Action, err)
			}
		}
	}
	if got, _ := s.Read(FileMemory); got != "önce" {
		t.Fatalf("shared MEMORY = %q", got)
	}
	if view.ID() != (View{AgentID: "salt", ProjectID: 3}).ID() {
		t.Fatal("ReadOnly changed the view identity")
	}
}
