package claudesessions

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fixture struct {
	t         *testing.T
	root, cfg string
	l         *Lister
	src       string
	data      []byte
	entry     Entry
}

func newFixture(t *testing.T, data []byte) *fixture {
	t.Helper()
	f := &fixture{t: t, root: t.TempDir(), cfg: t.TempDir(), data: data}
	f.src = filepath.Join(f.root, "-work-proj", uid(1)+".jsonl")
	write(t, f.src, data, base)
	f.l = New(f.root)
	e, ok, err := f.l.Find(uid(1))
	if err != nil || !ok {
		t.Fatal("fixture not found")
	}
	f.entry = e
	return f
}

func (f *fixture) target() string { return filepath.Join(f.cfg, "projects", "-work-target") }

func (f *fixture) files() []string {
	entries, _ := os.ReadDir(f.target())
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func goodData(t *testing.T) []byte {
	return jsonl(t, userLine("u1", "", "merhaba"), assistantLine("a1", "u1", textBlock("selam")))
}

func TestImportCopiesUnderANewUUID(t *testing.T) {
	f := newFixture(t, goodData(t))
	res, err := f.l.Import(f.entry, f.cfg, "/work/target")
	if err != nil {
		t.Fatal(err)
	}
	if !ValidID(res.ID) || res.ID == uid(1) {
		t.Fatalf("id %q", res.ID)
	}
	dst := filepath.Join(f.target(), res.ID+".jsonl")
	got, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(got, f.data) {
		t.Fatalf("copy differs: %v", err)
	}
	if info, _ := os.Stat(dst); info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %v", info.Mode().Perm())
	}
	for _, d := range []string{filepath.Join(f.cfg, "projects"), f.target()} {
		if info, _ := os.Stat(d); info.Mode().Perm() != 0o700 {
			t.Fatalf("%s mode %v", filepath.Base(d), info.Mode().Perm())
		}
	}
	equal(t, texts(res.History.Items), "user:merhaba", "text:selam")
	equal(t, f.files(), res.ID+".jsonl") // no temp file left
	// the lines keep their old sessionId; the original is untouched
	after, _ := os.ReadFile(f.src)
	info, _ := os.Stat(f.src)
	if !bytes.Equal(after, f.data) || !info.ModTime().Equal(base) {
		t.Fatal("the terminal's file changed")
	}
}

func TestImportTwiceMakesTwoCopies(t *testing.T) {
	f := newFixture(t, goodData(t))
	a, err := f.l.Import(f.entry, f.cfg, "/work/target")
	if err != nil {
		t.Fatal(err)
	}
	b, err := f.l.Import(f.entry, f.cfg, "/work/target")
	if err != nil || a.ID == b.ID || len(f.files()) != 2 {
		t.Fatalf("%v %v %v", a.ID, b.ID, err)
	}
}

func TestImportDropsATrailingHalfLine(t *testing.T) {
	data := append(goodData(t), []byte(`{"type":"user","uuid":"u2","parentUuid":"a1","message":{"role":"us`)...)
	f := newFixture(t, data)
	res, err := f.l.Import(f.entry, f.cfg, "/work/target")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(f.target(), res.ID+".jsonl"))
	if !bytes.Equal(got, goodData(t)) {
		t.Fatalf("copy = %q", got)
	}
	after, _ := os.ReadFile(f.src)
	if !bytes.Equal(after, data) {
		t.Fatal("source changed")
	}
}

func TestImportNothingCompleteToCopy(t *testing.T) {
	f := newFixture(t, []byte(`{"type":"user","uuid":"u1"`))
	if _, err := f.l.Import(f.entry, f.cfg, "/work/target"); !errors.Is(err, ErrNothingToCopy) {
		t.Fatalf("err = %v", err)
	}
	if got := f.files(); len(got) != 0 {
		t.Fatalf("left behind: %v", got)
	}
}

func TestImportOversizeIsRefusedAndLeavesNothing(t *testing.T) {
	f := newFixture(t, goodData(t))
	if err := os.Truncate(f.src, MaxCopyBytes+1); err != nil {
		t.Fatal(err)
	}
	e, _, _ := f.l.Find(uid(1))
	if _, err := f.l.Import(e, f.cfg, "/work/target"); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v", err)
	}
	if got := f.files(); len(got) != 0 {
		t.Fatalf("left behind: %v", got)
	}
}

func TestImportRefusesASourceThatBecameALink(t *testing.T) {
	f := newFixture(t, goodData(t))
	other := filepath.Join(t.TempDir(), "gizli.jsonl")
	write(t, other, goodData(t), time.Time{})
	if err := os.Remove(f.src); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, f.src); err != nil {
		t.Fatal(err)
	}
	if _, err := f.l.Import(f.entry, f.cfg, "/work/target"); err == nil {
		t.Fatal("a swapped-in link must not be copied")
	}
	if got := f.files(); len(got) != 0 {
		t.Fatalf("left behind: %v", got)
	}
}

func TestImportRefusesLinkedTargetFolders(t *testing.T) {
	for _, level := range []string{"projects", "encoded"} {
		t.Run(level, func(t *testing.T) {
			f := newFixture(t, goodData(t))
			outside := t.TempDir()
			switch level {
			case "projects":
				if err := os.Symlink(outside, filepath.Join(f.cfg, "projects")); err != nil {
					t.Fatal(err)
				}
			case "encoded":
				if err := os.MkdirAll(filepath.Join(f.cfg, "projects"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, f.target()); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := f.l.Import(f.entry, f.cfg, "/work/target"); !errors.Is(err, ErrUnsafeTarget) {
				t.Fatalf("err = %v", err)
			}
			if entries, _ := os.ReadDir(outside); len(entries) != 0 {
				t.Fatalf("something was written through the link: %v", entries)
			}
		})
	}
}

func TestImportRefusesAMissingConfigDirAndBadWorkdirs(t *testing.T) {
	f := newFixture(t, goodData(t))
	if _, err := f.l.Import(f.entry, filepath.Join(f.cfg, "yok"), "/work/target"); err == nil {
		t.Fatal("a config directory that does not exist is not made up")
	}
	if _, err := f.l.Import(f.entry, f.cfg, "/"+strings.Repeat("a", 200)); !errors.Is(err, ErrWorkdirTooLong) {
		t.Fatalf("err = %v", err)
	}
	if _, err := f.l.Import(f.entry, f.cfg, "/w/😀"); !errors.Is(err, ErrWorkdirUnverified) {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.cfg, "projects")); err == nil {
		t.Fatal("nothing may be created for a refused workdir")
	}
}

// The source may lie inside the target account's own directory: it is still a
// copy under a new uuid, and the original stays.
func TestImportFromTheTargetAccountsOwnDirectory(t *testing.T) {
	cfg := t.TempDir()
	root := filepath.Join(cfg, "projects")
	src := filepath.Join(root, "-work-target", uid(1)+".jsonl")
	write(t, src, goodData(t), base)
	l := New(root)
	e, _, _ := l.Find(uid(1))
	res, err := l.Import(e, cfg, "/work/target")
	if err != nil || res.ID == uid(1) {
		t.Fatalf("%v %v", res.ID, err)
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatal("original gone")
	}
	entries, _ := os.ReadDir(filepath.Dir(src))
	if len(entries) != 2 {
		t.Fatalf("%d files", len(entries))
	}
}
