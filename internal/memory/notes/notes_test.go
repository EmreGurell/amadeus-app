package notes

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"amadeus/internal/memory/vaultread"
)

func newStore(t *testing.T) (*Store, string) {
	t.Helper()
	root := t.TempDir()
	return New(vaultread.New(root, []string{"Kasa/"}), filepath.Join(t.TempDir(), "h")), root
}

func put(t *testing.T, root, name, body string) {
	t.Helper()
	p := filepath.Join(root, name)
	if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(body), 0o644)); err != nil {
		t.Fatal(err)
	}
}

func get(t *testing.T, root, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, name))
	if errors.Is(err, os.ErrNotExist) {
		return "<yok>"
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestEveryChangeCanBeUndone(t *testing.T) {
	s, root := newStore(t)
	put(t, root, "a.md", "bir")
	base := func() string {
		n, err := s.Read("a.md")
		if err != nil {
			t.Fatal(err)
		}
		return n.Digest
	}
	for _, step := range []struct {
		name string
		do   func() (Change, error)
		file string
		want string
	}{
		{"create", func() (Change, error) { return s.Create("Yeni/b.md", "iki", "bot") }, "Yeni/b.md", "iki"},
		{"append", func() (Change, error) { return s.Append("a.md", "iki\nüç\n\n", "bot") }, "a.md", "bir\niki\nüç\n"},
		{"replace", func() (Change, error) { return s.Replace("a.md", "x", base(), "sen") }, "a.md", "x"},
		{"delete", func() (Change, error) { return s.Delete("a.md", base(), "sen") }, "a.md", "<yok>"},
	} {
		before := get(t, root, step.file)
		c, err := step.do()
		if err != nil || c.Action != step.name || get(t, root, step.file) != step.want {
			t.Fatalf("%s: %+v %v %q", step.name, c, err, get(t, root, step.file))
		}
		if u, err := s.Undo(c.ID); err != nil || !u.Undone || get(t, root, step.file) != before {
			t.Fatalf("undo %s: %v %q", step.name, err, get(t, root, step.file))
		}
		if _, err := s.Undo(c.ID); !errors.Is(err, ErrUndone) {
			t.Fatalf("undo %s twice: %v", step.name, err)
		}
	}
	list, err := s.Changes(2)
	if err != nil || len(list) != 2 || list[0].Action != "delete" {
		t.Fatalf("%+v %v", list, err)
	}
	if _, err := s.Undo("yok"); !errors.Is(err, ErrNoChange) {
		t.Fatal(err)
	}
}

func TestNothingOfThePersonsIsLost(t *testing.T) {
	s, root := newStore(t)
	put(t, root, "a.md", "bir")
	if _, err := s.Create("a.md", "x", "bot"); !errors.Is(err, ErrExists) {
		t.Fatal(err)
	}
	n, _ := s.Read("a.md")
	c, err := s.Append("a.md", "bot satırı", "bot")
	if err != nil {
		t.Fatal(err)
	}
	put(t, root, "a.md", "elle yazılan")
	_, err1 := s.Replace("a.md", "x", n.Digest, "bot")
	_, err2 := s.Delete("a.md", n.Digest, "bot")
	_, err3 := s.Undo(c.ID)
	for _, err := range []error{err1, err2, err3} {
		if !errors.Is(err, ErrStale) {
			t.Fatal(err)
		}
	}
	if get(t, root, "a.md") != "elle yazılan" {
		t.Fatal("the person's text was lost")
	}
	// Saved by another program between the read and the write.
	if err := overwrite(filepath.Join(root, "a.md"), []byte("eski"), []byte("yeni")); !errors.Is(err, ErrStale) || get(t, root, "a.md") != "elle yazılan" {
		t.Fatal(err)
	}
	if err := remove(filepath.Join(root, "a.md"), []byte("eski")); !errors.Is(err, ErrStale) || get(t, root, "a.md") != "elle yazılan" {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(root); len(left) != 1 {
		t.Fatalf("%v", left)
	}
	// A refused change leaves no record.
	if list, _ := s.Changes(10); len(list) != 1 {
		t.Fatalf("%+v", list)
	}
}

func TestPathsThatAreNotWritten(t *testing.T) {
	s, root := newStore(t)
	out := t.TempDir()
	put(t, root, "Kasa/k.md", "gizli")
	put(t, root, "n.txt", "x")
	for link, target := range map[string]string{"disari": out, "Kasalink": filepath.Join(root, "Kasa"), "kirik": filepath.Join(out, "yok")} {
		if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"", ".", "../a.md", "/tmp/a.md", "a/../../b.md", "Kasa/a.md", ".obsidian/a.md", "x/.git/a.md", "_trash/a.md", "_TRASH/a.md", "kasa/a.md", "KASA/yeni/a.md",
		"a.txt", ".md", "a", "disari/a.md", "disari/alt/a.md", "Kasalink/a.md", "kirik/a.md", "n.txt/a.md", "a\nb.md"} {
		if _, err := s.Create(p, "x", "bot"); err == nil {
			t.Errorf("%q was written", p)
		}
	}
	for _, p := range []string{"Kasa/k.md", "Kasalink/k.md", "n.txt", "../a.md"} {
		if _, err := s.Append(p, "x", "bot"); err == nil {
			t.Errorf("%q was changed", p)
		}
	}
	if entries, _ := os.ReadDir(out); len(entries) != 0 {
		t.Fatal("a file outside the folder")
	}
}

func TestTextRules(t *testing.T) {
	s, root := newStore(t)
	for _, bad := range []string{"\xff", "a\x00b", strings.Repeat("a", MaxBytes+1)} {
		if _, err := s.Create("a.md", bad, "bot"); err == nil {
			t.Fatal("written")
		}
	}
	put(t, root, "w.md", "bir\r\niki\r\n")
	if _, err := s.Append("w.md", "üç\ndört", "bot"); err != nil || get(t, root, "w.md") != "bir\r\niki\r\nüç\r\ndört\r\n" {
		t.Fatalf("%v %q", err, get(t, root, "w.md"))
	}
	if _, err := s.Append("w.md", " \n", "bot"); err == nil {
		t.Fatal("empty text appended")
	}
}

func TestTheFileKeepsItsIdentityAndTheHistoryIsPrivateAndBounded(t *testing.T) {
	s, root := newStore(t)
	put(t, root, "a.md", "0")
	before, _ := os.Stat(filepath.Join(root, "a.md"))
	for range maxChanges + 5 {
		if _, err := s.Append("a.md", "x", "bot"); err != nil {
			t.Fatal(err)
		}
	}
	after, _ := os.Stat(filepath.Join(root, "a.md"))
	if !os.SameFile(before, after) {
		t.Fatal("the note became another file")
	}
	texts, _ := os.ReadDir(filepath.Join(s.history, "text"))
	list, _ := s.Changes(10000)
	if len(texts) != maxChanges || len(list) != maxChanges {
		t.Fatalf("%d texts, %d changes", len(texts), len(list))
	}
	if info, _ := os.Stat(s.listPath()); info.Mode().Perm() != 0o600 {
		t.Fatal(info.Mode())
	}
	// A history that cannot be read stops the writing, not the reading.
	if err := os.WriteFile(s.listPath(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append("a.md", "y", "bot"); err == nil {
		t.Fatal("written without a way back")
	}
	if _, err := s.Read("a.md"); err != nil {
		t.Fatal(err)
	}
}

// An undo that was cut off before it was recorded is finished by the next one.
func TestAnUndoCutOffIsFinished(t *testing.T) {
	s, root := newStore(t)
	made, err := s.Create("a.md", "bir\n", "sen")
	if err != nil {
		t.Fatal(err)
	}
	more, err := s.Append("a.md", "iki", "sen")
	if err != nil {
		t.Fatal(err)
	}
	put(t, root, "a.md", "bir\n")
	n, _ := s.Read("a.md")
	if c, err := s.Undo(more.ID); err != nil || !c.Undone || get(t, root, "a.md") != "bir\n" {
		t.Fatal(c, err)
	}
	gone, err := s.Delete("a.md", n.Digest, "sen")
	if err != nil {
		t.Fatal(err)
	}
	if c, err := s.Undo(made.ID); err != nil || !c.Undone {
		t.Fatal(c, err)
	}
	put(t, root, "a.md", "bir\n")
	if c, err := s.Undo(gone.ID); err != nil || !c.Undone {
		t.Fatal(c, err)
	}
}

// One folder, written in the two Unicode forms.
func TestAnExcludedFolderInEitherUnicodeForm(t *testing.T) {
	r := vaultread.New(t.TempDir(), []string{"G\u00fcnl\u00fck/"})
	if !r.Excludes("Gu\u0308nlu\u0308k/a.md") || !r.Excludes("g\u00fcnl\u00fck/a.md") || r.Excludes("Gunluk/a.md") {
		t.Fatal("not excluded")
	}
}

func TestLinksAndSearch(t *testing.T) {
	s, root := newStore(t)
	put(t, root, "Proje/Plan.md", "[[Günlük]] ve [[proje/fikir|Fikir]] ve [[Yok]] `[[Kod]]`\n```\n[[Blok]]\n```\n~~~\n[[Dalga]]\n~~~\n[[Günlük#Bölüm]] | [[Tablo\\|t]]")
	put(t, root, "Günlük.md", "---\na: 1\n---\nbkz. [[Plan]] ve [[Plan]]")
	put(t, root, "Arsiv/Günlük.md", "[[Proje/Plan.md]]")
	put(t, root, "Proje/Fikir.md", "limon ağacı")
	put(t, root, "Tablo.md", "x")
	put(t, root, "Kasa/gizli.md", "[[Plan]] limon")
	links, back, err := s.Links("Proje/Plan.md")
	if err != nil {
		t.Fatal(err)
	}
	want := []Link{{"Günlük", "Günlük.md"}, {"proje/fikir", "Proje/Fikir.md"}, {"Yok", ""}, {"Tablo", "Tablo.md"}}
	if !slices.Equal(links, want) || !slices.Equal(back, []string{"Arsiv/Günlük.md", "Günlük.md"}) {
		t.Fatalf("%v %v", links, back)
	}
	hits, err := s.Search("LİMON", 10)
	if err != nil || len(hits) != 1 || hits[0].Path != "Proje/Fikir.md" {
		t.Fatalf("%v %v", hits, err)
	}
}

// Runs on Windows too (ci.yml), where every folder was once refused as
// Amadeus's own.
func TestAFolderBesideTheClosedOnesIsTaken(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	own := filepath.Join(home, "AppData", "Amadeus", "harness")
	for _, d := range []string{own, filepath.Join(home, "Documents", "Notlar"), filepath.Join(home, "Obsidian"), filepath.Join(home, ".gizli")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	history := filepath.Join(t.TempDir(), "h")
	for _, good := range []string{filepath.Join(home, "Documents", "Notlar"), filepath.Join(home, "Obsidian")} {
		saved, err := SaveLocation(history, good, []string{own})
		if err != nil {
			t.Fatalf("%s: %v", good, err)
		}
		if got, err := LoadLocation(history); got != saved || err != nil {
			t.Fatal(got, err)
		}
	}
	for _, bad := range []string{home, filepath.Dir(home), filepath.Join(home, "Documents"), filepath.Join(home, ".gizli"), filepath.Join(home, "AppData"), own} {
		if got, err := SaveLocation(history, bad, []string{own}); err == nil {
			t.Errorf("%s was taken as %s", bad, got)
		}
	}
}

func TestWindowsPathsAreUnderstood(t *testing.T) {
	for _, c := range []struct {
		rel, want string
		in        bool
	}{{`Documents\Notlar`, "Documents/Notlar", true}, {`..\other`, "../other", false}, {"..", "..", false}, {".", ".", true}, {"..notes", "..notes", true}} {
		if got, in := inside(c.rel, '\\'); got != c.want || in != c.in {
			t.Errorf("%s: %s %v", c.rel, got, in)
		}
	}
	for _, c := range []struct {
		drive, real string
		want        bool
	}{{"D:", `D:\Notes`, true}, {"D:", `D:\`, false}, {"c:", `c:\Notes`, false}, {`\\srv\x`, `\\srv\x\n`, false}, {"", "/etc", false}} {
		if got := otherDrive("C:", c.drive, c.real); got != c.want {
			t.Errorf("%s: %v", c.real, got)
		}
	}
}

func TestTheFolderIsChosen(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	history := filepath.Join(t.TempDir(), "h")
	for _, d := range []string{"Obsidian/ev", ".ssh/x", "Library/Caches/x", "Library/Mobile Documents/iCloud~md~obsidian/n", "Documents/amadeus/harness/a", "Documents/amadeus/notlar"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	put(t, home, "dosya.md", "x")
	if err := os.Symlink(filepath.Join(home, ".ssh"), filepath.Join(home, "link")); err != nil {
		t.Fatal(err)
	}
	closed := []string{filepath.Join(home, "Documents/amadeus/harness")}
	if got, err := LoadLocation(history); got != "" || err != nil {
		t.Fatal(got, err)
	}
	for _, bad := range []string{"", "Obsidian", home, "/", "/Volumes", "/etc", filepath.Dir(home), home + "/yok", home + "/dosya.md", home + "/.ssh", home + "/link", home + "/Library",
		home + "/Library/Caches/x", home + "/Documents", home + "/Documents/amadeus", closed[0], closed[0] + "/a", home + "/Documents/Amadeus/HARNESS/a"} {
		var refused ErrFolder
		if got, err := SaveLocation(history, bad, closed); !errors.As(err, &refused) {
			t.Errorf("%q: %q %v", bad, got, err)
		}
	}
	for _, good := range []string{"Obsidian/ev", "Library/Mobile Documents/iCloud~md~obsidian/n", "Documents/amadeus/notlar"} {
		saved, err := SaveLocation(history, filepath.Join(home, good), closed)
		if err != nil {
			t.Fatal(good, err)
		}
		if got, err := LoadLocation(history); got != saved || err != nil {
			t.Fatal(got, err)
		}
	}
	// The chosen folder is gone, and then a link stands in its place.
	last := filepath.Join(home, "Documents/amadeus/notlar")
	if err := os.Remove(last); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadLocation(history); got == "" || err != nil {
		t.Fatal(got, err)
	}
	if err := os.Symlink(closed[0], last); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadLocation(history); got != "" || err == nil {
		t.Fatal(got, err)
	}
	put(t, history, "location.json", `{"folder":"goreli"}`)
	if got, err := LoadLocation(history); got != "" || err == nil {
		t.Fatal(got, err)
	}
}

// The changes of a folder that is no longer the notes' are not undone in the new one.
func TestChangesStayWithTheirFolder(t *testing.T) {
	s, _ := newStore(t)
	c, err := s.Create("a.md", "x", "sen")
	if err != nil {
		t.Fatal(err)
	}
	other := New(vaultread.New(t.TempDir(), nil), s.history)
	if list, err := other.Changes(10); err != nil || len(list) != 0 {
		t.Fatal(list, err)
	}
	if _, err := other.Undo(c.ID); !errors.Is(err, ErrNoChange) {
		t.Fatal(err)
	}
}
