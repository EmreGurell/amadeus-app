package memory

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// H4.1b: entry-level edits, applied by the store under its lock.

func mustApply(t *testing.T, s *Store, sc Scope, f File, e Edit) Change {
	t.Helper()
	ch, err := s.Apply(sc, f, e)
	if err != nil {
		t.Fatalf("Apply(%+v): %v", e, err)
	}
	return ch
}

func readScope(t *testing.T, s *Store, sc Scope, f File) string {
	t.Helper()
	got, err := s.ReadScope(sc, f)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestAddAppendsLines(t *testing.T) {
	cases := []struct{ start, content, want string }{
		{"", "ilk", "ilk\n"},
		{"", "\n\nilk\n\n", "ilk\n"},
		{"a\n", "b", "a\nb\n"},
		{"a", "b", "a\nb\n"},
		{"a\n\n\n", "b\nc", "a\nb\nc\n"},
	}
	for _, tc := range cases {
		s := newStore(t)
		if tc.start != "" {
			if err := s.Write(FileMemory, tc.start); err != nil {
				t.Fatal(err)
			}
		}
		ch := mustApply(t, s, Shared(), FileMemory, Edit{Action: ActionAdd, Content: tc.content})
		if got := readScope(t, s, Shared(), FileMemory); got != tc.want {
			t.Errorf("add %q to %q = %q, want %q", tc.content, tc.start, got, tc.want)
		}
		if ch.Content != tc.want || ch.After != Digest(tc.want) || ch.Before != Digest(tc.start) {
			t.Errorf("change = %+v", ch)
		}
	}
}

func TestAddRefusesEmptyContent(t *testing.T) {
	s := newStore(t)
	for _, c := range []string{"", "\n\n", "  \n"} {
		if _, err := s.Apply(Shared(), FileMemory, Edit{Action: ActionAdd, Content: c}); !errors.Is(err, ErrInvalidEdit) {
			t.Fatalf("add %q = %v, want ErrInvalidEdit", c, err)
		}
	}
}

func TestReplaceNeedsExactlyOneMatch(t *testing.T) {
	s := newStore(t)
	const start = "- veritabanı: sqlite\n- dil: go\n- dil: go\n"
	_ = s.Write(FileMemory, start)

	_, err := s.Apply(Shared(), FileMemory, Edit{Action: ActionReplace, OldText: "postgres", NewText: "x"})
	if !errors.Is(err, ErrNoMatch) {
		t.Fatalf("no match = %v", err)
	}
	_, err = s.Apply(Shared(), FileMemory, Edit{Action: ActionReplace, OldText: "- dil: go", NewText: "x"})
	if !errors.Is(err, ErrMultipleMatches) || !strings.Contains(err.Error(), "2 kez") {
		t.Fatalf("two matches = %v, want ErrMultipleMatches naming the count", err)
	}
	// Overlapping occurrences count too: "aa" is in "aaa" twice.
	_ = s.Write(FileUser, "aaa")
	if _, err := s.Apply(Shared(), FileUser, Edit{Action: ActionReplace, OldText: "aa", NewText: "b"}); !errors.Is(err, ErrMultipleMatches) {
		t.Fatalf("overlapping = %v", err)
	}
	if got := readScope(t, s, Shared(), FileMemory); got != start {
		t.Fatalf("a refused replace changed the file: %q", got)
	}

	ch := mustApply(t, s, Shared(), FileMemory, Edit{Action: ActionReplace, OldText: "sqlite", NewText: "postgres"})
	want := "- veritabanı: postgres\n- dil: go\n- dil: go\n"
	if got := readScope(t, s, Shared(), FileMemory); got != want || ch.Content != want {
		t.Fatalf("replace = %q", got)
	}
	for _, e := range []Edit{{Action: ActionReplace, NewText: "x"}, {Action: ActionReplace, OldText: "go"}} {
		if _, err := s.Apply(Shared(), FileMemory, e); !errors.Is(err, ErrInvalidEdit) && !errors.Is(err, ErrMultipleMatches) {
			t.Fatalf("%+v = %v, want refused", e, err)
		}
	}
	if _, err := s.Apply(Shared(), FileMemory, Edit{Action: ActionReplace, OldText: "postgres"}); !errors.Is(err, ErrInvalidEdit) {
		t.Fatalf("empty new_text = %v, want ErrInvalidEdit", err)
	}
}

func TestRemoveLeavesNoBlankLineHeap(t *testing.T) {
	cases := []struct{ start, old, want string }{
		{"- a\n- b\n- c\n", "- b", "- a\n- c\n"},
		{"- a\n- b\n- c\n", "- b\n", "- a\n- c\n"},
		{"- a\n\n- b\n\n- c\n", "- b", "- a\n\n- c\n"},
		{"- a\n- b\n", "- b", "- a\n"},
		{"- a\n- b\n", "- a", "- b\n"},
		{"- a\n- b", "- b", "- a\n"},
		{"x foo y\n", " foo", "x y\n"},
		{"tek kayıt\n", "tek kayıt", ""},
		{"- a\n  - b\n- c\n", "  - b", "- a\n- c\n"},
	}
	for _, tc := range cases {
		s := newStore(t)
		_ = s.Write(FileMemory, tc.start)
		mustApply(t, s, Shared(), FileMemory, Edit{Action: ActionRemove, OldText: tc.old})
		if got := readScope(t, s, Shared(), FileMemory); got != tc.want {
			t.Errorf("remove %q from %q = %q, want %q", tc.old, tc.start, got, tc.want)
		}
	}
	s := newStore(t)
	_ = s.Write(FileMemory, "a\na\n")
	if _, err := s.Apply(Shared(), FileMemory, Edit{Action: ActionRemove, OldText: "a"}); !errors.Is(err, ErrMultipleMatches) {
		t.Fatalf("ambiguous remove = %v", err)
	}
	if _, err := s.Apply(Shared(), FileMemory, Edit{Action: ActionRemove, OldText: "b"}); !errors.Is(err, ErrNoMatch) {
		t.Fatalf("missing remove = %v", err)
	}
}

func TestWriteReplacesTheWholeFile(t *testing.T) {
	s := newStore(t)
	_ = s.Write(FileMemory, "eski")
	ch := mustApply(t, s, Shared(), FileMemory, Edit{Action: ActionWrite, Content: "yeni"})
	if got := readScope(t, s, Shared(), FileMemory); got != "yeni" || ch.Before != Digest("eski") || ch.After != Digest("yeni") {
		t.Fatalf("write = %q, change %+v", got, ch)
	}
	mustApply(t, s, Shared(), FileMemory, Edit{Action: ActionWrite, Content: ""})
	if got := readScope(t, s, Shared(), FileMemory); got != "" {
		t.Fatalf("clear = %q", got)
	}
	if _, err := s.Apply(Shared(), FileMemory, Edit{Action: Action("delete")}); !errors.Is(err, ErrInvalidEdit) {
		t.Fatalf("unknown action = %v", err)
	}
}

// Over budget, every action leaves the file as it was and the error carries
// what is there now, so the model can consolidate in the same turn.
func TestEveryActionOverBudgetLeavesTheFile(t *testing.T) {
	agent, _ := AgentScope("a")
	start := strings.Repeat("x", BudgetAgentMemory-5) + "\nson"
	for _, e := range []Edit{
		{Action: ActionAdd, Content: strings.Repeat("y", 10)},
		{Action: ActionReplace, OldText: "son", NewText: strings.Repeat("z", 20)},
		{Action: ActionWrite, Content: strings.Repeat("w", BudgetAgentMemory+1)},
	} {
		s := newStore(t)
		if err := os.MkdirAll(filepath.Join(s.Dir(), "agents", "a"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(s.Dir(), "agents", "a", "MEMORY.md"), []byte(start), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := s.Apply(agent, FileMemory, e)
		var be *BudgetError
		if !errors.Is(err, ErrBudgetExceeded) || !errors.As(err, &be) {
			t.Fatalf("%s over budget = %v", e.Action, err)
		}
		if be.Current != start || be.Budget != BudgetAgentMemory || be.Used != len([]rune(start)) || be.Want <= be.Budget {
			t.Fatalf("%s budget error = %+v", e.Action, be)
		}
		if !strings.Contains(err.Error(), "fazla") {
			t.Fatalf("%s error does not name the overflow: %v", e.Action, err)
		}
		if got := readScope(t, s, agent, FileMemory); got != start {
			t.Fatalf("%s over budget changed the file", e.Action)
		}
	}
}

// A secret-shaped string never reaches the disk; the change says it was
// masked.
func TestWrittenTextIsRedacted(t *testing.T) {
	const secret = "sk-ant-abcdefghijklmnop1234"
	for _, e := range []Edit{
		{Action: ActionAdd, Content: "anahtar " + secret},
		{Action: ActionWrite, Content: "api_key=hunter2hunter2"},
		{Action: ActionReplace, OldText: "yer", NewText: "token: " + secret},
	} {
		s := newStore(t)
		_ = s.Write(FileMemory, "yer\n")
		ch := mustApply(t, s, Shared(), FileMemory, e)
		got := readScope(t, s, Shared(), FileMemory)
		if strings.Contains(got, secret) || strings.Contains(got, "hunter2") || !strings.Contains(got, "[gizlendi]") {
			t.Fatalf("%s: disk has %q", e.Action, got)
		}
		if !ch.Redacted {
			t.Fatalf("%s: change does not say it masked", e.Action)
		}
	}
	s := newStore(t)
	if ch := mustApply(t, s, Shared(), FileMemory, Edit{Action: ActionAdd, Content: "sıradan not"}); ch.Redacted {
		t.Fatal("plain text reported as masked")
	}
}

// The view decides which layers a session may name; a layer outside it is
// refused by the store, not only by the tool's schema.
func TestApplyInFollowsTheView(t *testing.T) {
	s := newStore(t)
	cases := []struct {
		view    View
		layer   Layer
		ok      bool
		written Layer
	}{
		{View{AgentID: "a", ProjectID: 3}, LayerProject, true, LayerProject},
		{View{AgentID: "a"}, LayerProject, false, ""},
		{View{AgentID: "brand:claude", ProjectID: 3}, LayerAgent, false, ""},
		{View{}, LayerAgent, false, ""},
		{View{AgentID: "a", Isolated: true}, LayerShared, false, ""},
		{View{AgentID: "a"}, Layer("global"), false, ""},
		// No layer named: the narrowest the view has, agent before shared;
		// never project.
		{View{AgentID: "a", ProjectID: 3}, "", true, LayerAgent},
		{View{ProjectID: 3}, "", true, LayerShared},
		{View{AgentID: "brand:codex"}, "", true, LayerShared},
		{View{ProjectID: 3, Isolated: true}, "", false, ""},
		{View{Isolated: true}, "", false, ""},
	}
	for _, tc := range cases {
		ch, err := s.ApplyIn(tc.view, tc.layer, FileMemory, Edit{Action: ActionAdd, Content: "x"})
		if tc.ok != (err == nil) {
			t.Fatalf("%+v %q: err = %v", tc.view, tc.layer, err)
		}
		if !tc.ok {
			if !errors.Is(err, ErrScopeNotInView) {
				t.Fatalf("%+v %q: err = %v, want ErrScopeNotInView", tc.view, tc.layer, err)
			}
			continue
		}
		if ch.Scope.Layer != tc.written {
			t.Fatalf("%+v %q wrote %s, want %s", tc.view, tc.layer, ch.Scope.Layer, tc.written)
		}
	}
	// USER only in the shared layer.
	if _, err := s.ApplyIn(View{AgentID: "a"}, LayerAgent, FileUser, Edit{Action: ActionAdd, Content: "x"}); !errors.Is(err, ErrUnknownFile) {
		t.Fatalf("agent USER = %v", err)
	}
}

func TestViewWritableLayers(t *testing.T) {
	cases := []struct {
		view View
		want []Layer
	}{
		{View{AgentID: "a", ProjectID: 2}, []Layer{LayerShared, LayerProject, LayerAgent}},
		{View{AgentID: "a"}, []Layer{LayerShared, LayerAgent}},
		{View{AgentID: "brand:claude", ProjectID: 2}, []Layer{LayerShared, LayerProject}},
		{View{}, []Layer{LayerShared}},
		{View{AgentID: "a", Isolated: true}, []Layer{LayerAgent}},
	}
	for _, tc := range cases {
		var got []Layer
		for _, sc := range tc.view.Scopes() {
			got = append(got, sc.Layer)
		}
		if strings.Join(layerNames(got), ",") != strings.Join(layerNames(tc.want), ",") {
			t.Fatalf("%+v layers = %v, want %v", tc.view, got, tc.want)
		}
	}
}

func layerNames(ls []Layer) []string {
	out := make([]string, len(ls))
	for i, l := range ls {
		out[i] = string(l)
	}
	return out
}

// Kabul 11: agents/ is a plain file. The first agent write fails, and no
// file appears anywhere: not at the root, not under agents.
func TestAgentsAsAFileRefusesTheFirstWrite(t *testing.T) {
	s := newStore(t)
	_ = s.Write(FileMemory, "ortak")
	if err := os.WriteFile(filepath.Join(s.Dir(), "agents"), []byte("düz dosya"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := tree(t, s.Dir())
	agent, _ := AgentScope("a")
	for _, e := range []Edit{{Action: ActionAdd, Content: "x"}, {Action: ActionWrite, Content: "x"}} {
		if _, err := s.Apply(agent, FileMemory, e); err == nil {
			t.Fatalf("%s through a file named agents succeeded", e.Action)
		}
	}
	if after := tree(t, s.Dir()); after != before {
		t.Fatalf("a refused write left files:\nbefore %s\nafter  %s", before, after)
	}
}

// tree lists every path under dir with its size, sorted.
func tree(t *testing.T, dir string) string {
	t.Helper()
	var out []string
	err := filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		out = append(out, rel+":"+info.Mode().String())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

func TestIfDigestRefusesAChangedFile(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sc := Scope{Layer: LayerShared}
	if _, err := s.Apply(sc, FileMemory, Edit{Action: ActionWrite, Content: "bir"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply(sc, FileMemory, Edit{Action: ActionWrite, Content: "iki", IfDigest: Digest("eski")}); !errors.Is(err, ErrStale) {
		t.Fatalf("err = %v", err)
	}
	if got, _ := s.ReadScope(sc, FileMemory); got != "bir" {
		t.Fatalf("content = %q", got)
	}
	if _, err := s.Apply(sc, FileMemory, Edit{Action: ActionWrite, Content: "iki", IfDigest: Digest("bir")}); err != nil {
		t.Fatal(err)
	}
}
