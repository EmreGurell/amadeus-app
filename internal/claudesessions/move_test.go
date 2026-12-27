package claudesessions

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func moveSetup(t *testing.T) (l *Lister, from, to, work, enc string) {
	t.Helper()
	l = New(t.TempDir())
	from, to, work = t.TempDir(), t.TempDir(), "/work/proj"
	enc, err := EncodeWorkdir(work)
	if err != nil {
		t.Fatal(err)
	}
	return l, from, to, work, enc
}

func putSession(t *testing.T, cfg, enc, id, data string) string {
	t.Helper()
	p := filepath.Join(cfg, "projects", enc, id+".jsonl")
	write(t, p, []byte(data), time.Time{})
	return p
}

func TestMoveCopiesUnderTheSameIDAndLeavesTheSource(t *testing.T) {
	l, from, to, work, enc := moveSetup(t)
	src := putSession(t, from, enc, id1, "{\"a\":1}\n{\"b\":2}\n{\"half\":")
	if err := l.Move(from, to, work, id1); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(to, "projects", enc, id1+".jsonl"))
	if err != nil || string(got) != "{\"a\":1}\n{\"b\":2}\n" {
		t.Fatalf("copy = %q, %v (a trailing half line is dropped)", got, err)
	}
	if data, _ := os.ReadFile(src); string(data) != "{\"a\":1}\n{\"b\":2}\n{\"half\":" {
		t.Fatalf("source changed: %q", data)
	}
	if info, _ := os.Stat(filepath.Join(to, "projects", enc, id1+".jsonl")); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode())
	}
	if entries, _ := os.ReadDir(filepath.Join(to, "projects", enc)); len(entries) != 1 {
		t.Fatalf("leftovers: %v", entries)
	}
}

func TestMoveReplacesAnOlderCopyOfTheSameChat(t *testing.T) {
	l, from, to, work, enc := moveSetup(t)
	putSession(t, from, enc, id1, "{\"new\":1}\n")
	old := putSession(t, to, enc, id1, "{\"old\":1}\n")
	if err := l.Move(from, to, work, id1); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(old); string(data) != "{\"new\":1}\n" {
		t.Fatalf("not replaced: %q", data)
	}
}

func TestMoveRefusesLinksAndNonFiles(t *testing.T) {
	l, from, to, work, enc := moveSetup(t)
	outside := filepath.Join(t.TempDir(), "x.jsonl")
	write(t, outside, []byte("keep\n"), time.Time{})

	// Source is a link.
	p := filepath.Join(from, "projects", enc, id1+".jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, p); err != nil {
		t.Fatal(err)
	}
	if err := l.Move(from, to, work, id1); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("symlinked source: %v", err)
	}
	// Source is a folder.
	_ = os.Remove(p)
	if err := os.Mkdir(p, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := l.Move(from, to, work, id1); err == nil {
		t.Fatal("a folder was copied")
	}
	_ = os.Remove(p)
	putSession(t, from, enc, id1, "{\"a\":1}\n")

	// Target name is a link: never replaced, never written through.
	tp := filepath.Join(to, "projects", enc, id1+".jsonl")
	if err := os.MkdirAll(filepath.Dir(tp), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, tp); err != nil {
		t.Fatal(err)
	}
	if err := l.Move(from, to, work, id1); !errors.Is(err, ErrUnsafeTarget) {
		t.Fatalf("symlinked target: %v", err)
	}
	if data, _ := os.ReadFile(outside); string(data) != "keep\n" {
		t.Fatalf("written through the link: %q", data)
	}
	if info, err := os.Lstat(tp); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the link was replaced")
	}
}

func TestMoveErrors(t *testing.T) {
	l, from, to, work, enc := moveSetup(t)
	if err := l.Move(from, to, work, id1); !errors.Is(err, ErrSourceMissing) {
		t.Fatalf("no source: %v", err)
	}
	if err := l.Move(from, to, work, "nope"); !errors.Is(err, ErrSourceMissing) {
		t.Fatalf("bad id: %v", err)
	}
	if err := l.Move(from, to, "", id1); !errors.Is(err, ErrWorkdirEmpty) {
		t.Fatalf("empty workdir: %v", err)
	}
	huge := "/"
	for len(huge) < 260 {
		huge += "a"
	}
	if err := l.Move(from, to, huge, id1); !errors.Is(err, ErrWorkdirTooLong) {
		t.Fatalf("long workdir: %v", err)
	}
	if err := l.Move(from, to, "/ü\U0001F600", id1); !errors.Is(err, ErrWorkdirUnverified) {
		t.Fatalf("unsupported workdir: %v", err)
	}
	putSession(t, from, enc, id1, "{\"half\":")
	if err := l.Move(from, to, work, id1); !errors.Is(err, ErrNothingToCopy) {
		t.Fatalf("half line: %v", err)
	}
	if err := l.Move(from, from, work, id1); err != nil {
		t.Fatalf("same directory: %v", err)
	}
	if _, err := os.Stat(filepath.Join(to, "projects", enc, id1+".jsonl")); err == nil {
		t.Fatal("a failed move left a file")
	}
}

// A file in the target that is not simply the beginning of what is moved (it
// was continued there) is kept beside the new one.
func TestMoveKeepsATargetThatWentItsOwnWay(t *testing.T) {
	l, from, to, work, enc := moveSetup(t)
	putSession(t, from, enc, id1, "{\"a\":1}\n{\"a\":2}\n")
	putSession(t, to, enc, id1, "{\"a\":1}\n{\"b\":9}\n")
	if err := l.Move(from, to, work, id1); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(to, "projects", enc)
	if data, _ := os.ReadFile(filepath.Join(dir, id1+".jsonl")); string(data) != "{\"a\":1}\n{\"a\":2}\n" {
		t.Fatalf("moved file: %q", data)
	}
	kept, _ := filepath.Glob(filepath.Join(dir, id1+".jsonl.kept-*"))
	if len(kept) != 1 {
		t.Fatalf("kept files: %d", len(kept))
	}
	if data, _ := os.ReadFile(kept[0]); string(data) != "{\"a\":1}\n{\"b\":9}\n" {
		t.Fatalf("kept file: %q", data)
	}
	// Moved again with more lines: a plain older copy is not kept.
	putSession(t, from, enc, id1, "{\"a\":1}\n{\"a\":2}\n{\"a\":3}\n")
	if err := l.Move(from, to, work, id1); err != nil {
		t.Fatal(err)
	}
	if kept, _ = filepath.Glob(filepath.Join(dir, id1+".jsonl.kept-*")); len(kept) != 1 {
		t.Fatalf("an older copy was kept: %d", len(kept))
	}
}
