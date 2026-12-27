package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func openTestStore(t *testing.T) *Store { return newStore(t) }

// breakLayer makes the agent layer unreadable: its agents directory becomes
// a symlink (ErrSymlink).
func breakLayer(t *testing.T, s *Store, _ Scope) {
	t.Helper()
	if err := os.Symlink(t.TempDir(), filepath.Join(s.Dir(), "agents")); err != nil {
		t.Fatal(err)
	}
}

func TestCLIPinPinsThenReportsChangesOnce(t *testing.T) {
	s := openTestStore(t)
	view := View{AgentID: "ares"}
	if err := s.Write(FileMemory, "A"); err != nil {
		t.Fatal(err)
	}
	pin, note, err := s.AdvanceCLIPin(CLIPin{}, view, true)
	if err != nil || note != "" || pin.View != view.ID() || !strings.Contains(pin.Block, "A") {
		t.Fatalf("first pin = %+v note %q err %v", pin, note, err)
	}
	same, note, err := s.AdvanceCLIPin(pin, view, true)
	if err != nil || note != "" || same.Block != pin.Block {
		t.Fatalf("unchanged disk: note %q err %v", note, err)
	}
	if err := s.Write(FileMemory, "B"); err != nil {
		t.Fatal(err)
	}
	// A turn with no user message (a compaction) is not told: the change
	// waits for the next one.
	held, note, err := s.AdvanceCLIPin(pin, view, false)
	if err != nil || note != "" || held.Block != pin.Block {
		t.Fatalf("no-update turn: note %q err %v", note, err)
	}
	next, note, err := s.AdvanceCLIPin(held, view, true)
	if err != nil || !strings.Contains(note, `katman="ortak"`) || next.Block != pin.Block || next.Full != 1 {
		t.Fatalf("update: %+v note %q err %v", next, note, err)
	}
	if _, note, _ := s.AdvanceCLIPin(next, view, true); note != "" {
		t.Fatalf("update sent twice: %q", note)
	}
}

func TestCLIPinRepinsOnAnotherView(t *testing.T) {
	s := openTestStore(t)
	sc, _ := ProjectScope(5)
	if err := s.WriteScope(sc, FileMemory, "PROJE"); err != nil {
		t.Fatal(err)
	}
	pin, _, _ := s.AdvanceCLIPin(CLIPin{}, View{ProjectID: 5}, true)
	if !strings.Contains(pin.Block, "PROJE") {
		t.Fatalf("project pin = %q", pin.Block)
	}
	moved, note, err := s.AdvanceCLIPin(pin, View{}, true)
	if err != nil || note != "" || strings.Contains(moved.Block, "PROJE") || moved.View != (View{}).ID() {
		t.Fatalf("repin = %+v note %q err %v", moved, note, err)
	}
}

func TestCLIPinOwnWrite(t *testing.T) {
	s := openTestStore(t)
	view := View{}
	pin, _, _ := s.AdvanceCLIPin(CLIPin{}, view, true)
	ch, err := s.ApplyIn(view, LayerShared, FileMemory, Edit{Action: ActionAdd, Content: "KENDI"})
	if err != nil {
		t.Fatal(err)
	}
	known := pin.OwnWrite(ch)
	if _, note, _ := s.AdvanceCLIPin(known, view, true); note != "" {
		t.Fatalf("own write reported: %q", note)
	}
	// A pin that is not there (cleared at a compaction) takes no write: the
	// next turn pins from the disk anyway.
	if got := (CLIPin{}).OwnWrite(ch); got.Pinned() {
		t.Fatalf("own write pinned an empty pin: %+v", got)
	}
}

// fix1 F3: a pin that cannot be read from the disk is still made, with an
// empty block and nothing known; it is the session's pin from then on, and
// what it missed comes as an update once the disk reads again. The old block
// of another view is never kept.
func TestCLIPinUnreadableDiskPinsAnEmptyBlock(t *testing.T) {
	s := openTestStore(t)
	sc, _ := AgentScope("ares")
	view := View{AgentID: "ares"}
	if err := s.Write(FileMemory, "ORTAK"); err != nil {
		t.Fatal(err)
	}
	pin, _, _ := s.AdvanceCLIPin(CLIPin{}, view, true)
	breakLayer(t, s, sc)
	for name, from := range map[string]CLIPin{
		"first turn":  {},
		"view change": {View: "other", Block: "<kalici_bellek>eski</kalici_bellek>", Known: Digests{"shared/MEMORY": "x"}, Full: 2},
	} {
		got, note, err := s.AdvanceCLIPin(from, view, true)
		if err == nil || note != "" {
			t.Fatalf("%s: note %q err %v", name, note, err)
		}
		if got.View != view.ID() || got.Block != "" || len(got.Known) != 0 || got.Full != 0 {
			t.Fatalf("%s: unreadable pin = %+v, want the view with an empty block", name, got)
		}
	}
	// The same view keeps its pin and is told nothing.
	kept, note, err := s.AdvanceCLIPin(pin, view, true)
	if err == nil || kept.Block != pin.Block || kept.View != pin.View || note != "" {
		t.Fatalf("unreadable update = %+v note %q err %v", kept, note, err)
	}
	// The empty pin holds; the disk reads again: the block stays empty, the
	// layers it missed come as an update, once.
	empty, _, _ := s.AdvanceCLIPin(CLIPin{}, view, true)
	if err := os.Remove(filepath.Join(s.Dir(), "agents")); err != nil {
		t.Fatal(err)
	}
	next, note, err := s.AdvanceCLIPin(empty, view, true)
	if err != nil || next.Block != "" || next.View != view.ID() || !strings.Contains(note, "ORTAK") || next.Full != 1 {
		t.Fatalf("after the disk healed = %+v note %q err %v", next, note, err)
	}
	if _, note, _ := s.AdvanceCLIPin(next, view, true); note != "" {
		t.Fatalf("update sent twice: %q", note)
	}
}

// fix1 F5: a write to a layer the pin's view does not have (a late call of an
// earlier turn, made under a wider view) is not taken as known.
func TestCLIPinOwnWriteOutsideTheViewIsIgnored(t *testing.T) {
	s := openTestStore(t)
	wide := View{AgentID: "ares", ProjectID: 5}
	narrow := View{AgentID: "ares", Isolated: true}
	pin, _, _ := s.AdvanceCLIPin(CLIPin{}, narrow, true)
	for _, layer := range []Layer{LayerShared, LayerProject} {
		ch, err := s.ApplyIn(wide, layer, FileMemory, Edit{Action: ActionAdd, Content: "GEC"})
		if err != nil {
			t.Fatal(err)
		}
		if got := pin.OwnWrite(ch); len(got.Known) != len(pin.Known) || got.Known[ch.Key()] != pin.Known[ch.Key()] {
			t.Fatalf("%s write outside the view became known: %+v", layer, got.Known)
		}
	}
	// Another agent's layer has the same key ("agent/MEMORY"): not this view's.
	other := View{AgentID: "hera"}
	ch, err := s.ApplyIn(other, LayerAgent, FileMemory, Edit{Action: ActionAdd, Content: "HERA"})
	if err != nil {
		t.Fatal(err)
	}
	if got := pin.OwnWrite(ch); got.Known[ch.Key()] != pin.Known[ch.Key()] {
		t.Fatalf("another agent's write became known: %+v", got.Known)
	}
	// The view's own layer still is.
	ch, err = s.ApplyIn(narrow, LayerAgent, FileMemory, Edit{Action: ActionAdd, Content: "ARES"})
	if err != nil {
		t.Fatal(err)
	}
	if got := pin.OwnWrite(ch); got.Known[ch.Key()] != ch.After {
		t.Fatalf("the view's own write was not known: %+v", got.Known)
	}
}

// fix1 F2: a turn's pin is committed once its prompt reached the CLI, over
// what the record holds then: unchanged, it becomes next; a write that landed
// in between (a late own write) is kept under the turn's update.
func TestCommitCLIPin(t *testing.T) {
	base := CLIPin{View: "shared", Block: "B", Known: Digests{"shared/MEMORY": "a", "shared/USER": "u"}, Full: 1}
	next := CLIPin{View: "shared", Block: "B", Known: Digests{"shared/MEMORY": "b", "shared/USER": "u"}, Full: 2}
	if got := CommitCLIPin(base, base, next); !EqualCLIPin(got, next) {
		t.Fatalf("unchanged record: %+v", got)
	}
	current := CLIPin{View: "shared", Block: "B", Known: Digests{"shared/MEMORY": "a", "shared/USER": "u2"}, Full: 1}
	want := CLIPin{View: "shared", Block: "B", Known: Digests{"shared/MEMORY": "b", "shared/USER": "u2"}, Full: 2}
	if got := CommitCLIPin(current, base, next); !EqualCLIPin(got, want) {
		t.Fatalf("record changed in between: %+v, want %+v", got, want)
	}
	// A new pin replaces whatever the record held.
	repin := CLIPin{View: "none"}
	if got := CommitCLIPin(current, base, repin); !EqualCLIPin(got, repin) {
		t.Fatalf("repin: %+v", got)
	}
}
