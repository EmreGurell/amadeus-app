package tools

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// newTestWorkdir builds a Workdir over a fresh temp dir. t.TempDir() lives
// under /var on macOS, which is itself a symlink to /private/var - so this
// helper doubles as a standing check that NewWorkdir resolves its own root
// (an unresolved root would make every containment test below fail).
func newTestWorkdir(t *testing.T) (*Workdir, string) {
	t.Helper()
	dir := t.TempDir()
	w, err := NewWorkdir(dir)
	if err != nil {
		t.Fatalf("NewWorkdir(%q): %v", dir, err)
	}
	return w, w.Root()
}

func TestNewWorkdirRejectsMissingAndNonDirectory(t *testing.T) {
	if _, err := NewWorkdir(""); err == nil {
		t.Fatal("NewWorkdir(\"\") = nil error, want error")
	}
	if _, err := NewWorkdir(filepath.Join(t.TempDir(), "yok")); err == nil {
		t.Fatal("NewWorkdir(missing) = nil error, want error")
	}

	file := filepath.Join(t.TempDir(), "dosya.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := NewWorkdir(file); err == nil {
		t.Fatal("NewWorkdir(file) = nil error, want error")
	}
}

func TestResolveAcceptsPathsInsideWorkdir(t *testing.T) {
	w, root := newTestWorkdir(t)
	if err := os.MkdirAll(filepath.Join(root, "internal", "router"), 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "internal", "router", "router.go")
	if err := os.WriteFile(target, []byte("package router"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Relative, and absolute-but-inside: both are legitimate, because models
	// echo absolute paths back from earlier tool output.
	for _, in := range []string{"internal/router/router.go", target} {
		got, err := w.Resolve(in)
		if err != nil {
			t.Fatalf("Resolve(%q): %v", in, err)
		}
		if got != target {
			t.Fatalf("Resolve(%q) = %q, want %q", in, got, target)
		}
	}
}

func TestResolveRejectsTraversal(t *testing.T) {
	w, _ := newTestWorkdir(t)

	for _, in := range []string{"../etc/passwd", "../../../../etc/passwd", "/etc/passwd"} {
		_, err := w.Resolve(in)
		if err == nil {
			t.Fatalf("Resolve(%q) = nil error, want rejection", in)
		}
		// Either containment refused it, or it does not exist on this box -
		// both are safe outcomes; what matters is that it is never allowed.
		if !errors.Is(err, ErrOutsideWorkdir) && !os.IsNotExist(err) {
			t.Fatalf("Resolve(%q) error = %v, want ErrOutsideWorkdir or not-exist", in, err)
		}
	}
}

// TestResolveRejectsSymlinkEscape is the reason Workdir resolves symlinks at
// all. A textual prefix check on the cleaned path lets this through: the path
// "disari/gizli.txt" starts with the workdir root as a string, while the file
// it actually opens sits outside it.
func TestResolveRejectsSymlinkEscape(t *testing.T) {
	w, root := newTestWorkdir(t)

	outside := t.TempDir()
	secret := filepath.Join(outside, "gizli.txt")
	if err := os.WriteFile(secret, []byte("sır"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "disari")); err != nil {
		t.Skipf("symlink desteklenmiyor: %v", err)
	}

	if _, err := w.Resolve("disari/gizli.txt"); !errors.Is(err, ErrOutsideWorkdir) {
		t.Fatalf("Resolve through escaping symlink = %v, want ErrOutsideWorkdir", err)
	}
	// The link itself resolves outside too, so it is refused as well.
	if _, err := w.Resolve("disari"); !errors.Is(err, ErrOutsideWorkdir) {
		t.Fatalf("Resolve(symlink dir) = %v, want ErrOutsideWorkdir", err)
	}
}

func TestResolveAllowsSymlinkStayingInside(t *testing.T) {
	w, root := newTestWorkdir(t)

	realDir := filepath.Join(root, "gercek")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(realDir, "not.md")
	if err := os.WriteFile(target, []byte("içerik"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realDir, filepath.Join(root, "kisayol")); err != nil {
		t.Skipf("symlink desteklenmiyor: %v", err)
	}

	got, err := w.Resolve("kisayol/not.md")
	if err != nil {
		t.Fatalf("Resolve through inside-symlink: %v", err)
	}
	if got != target {
		t.Fatalf("Resolve = %q, want %q", got, target)
	}
}

func TestReadOnlyRootsAreReadableButNeverWritable(t *testing.T) {
	workRoot := t.TempDir()
	attachmentRoot := t.TempDir()
	outsideRoot := t.TempDir()
	attachment := writeFixture(t, attachmentRoot, "notes.txt", "needle\n")
	outside := writeFixture(t, outsideRoot, "secret.txt", "outside\n")
	wd, err := NewWorkdirWithReadOnlyRoots(workRoot, []string{attachmentRoot})
	if err != nil {
		t.Fatal(err)
	}

	read := run(t, NewReadFile(wd), map[string]any{"path": attachment})
	if read.IsError || read.Output != "     1\tneedle" {
		t.Fatalf("Read result = %+v, want attachment contents", read)
	}
	glob := run(t, NewGlob(wd), map[string]any{"path": attachmentRoot, "pattern": "*.txt"})
	if glob.IsError || !strings.Contains(glob.Output, attachment) {
		t.Fatalf("glob result = %+v, want a reusable absolute attachment path", glob)
	}
	grep := run(t, NewGrep(wd), map[string]any{"path": attachmentRoot, "pattern": "needle", "output_mode": "content"})
	if grep.IsError || !strings.Contains(grep.Output, attachment+":1:needle") {
		t.Fatalf("grep result = %+v, want absolute attachment path and match", grep)
	}

	write := run(t, NewWriteFile(wd), map[string]any{"path": attachment, "content": "changed"})
	if !write.IsError || !strings.HasPrefix(write.Output, ClassOutsideWorkdir+":") {
		t.Fatalf("Write result = %+v, want outside_workdir", write)
	}
	edit := run(t, NewEditFile(wd), map[string]any{
		"path": attachment, "old_string": "needle", "new_string": "changed",
	})
	if !edit.IsError || !strings.HasPrefix(edit.Output, ClassOutsideWorkdir+":") {
		t.Fatalf("Edit result = %+v, want outside_workdir", edit)
	}
	if _, err := wd.Resolve(outside); !errors.Is(err, ErrOutsideWorkdir) {
		t.Fatalf("Resolve outside root = %v, want ErrOutsideWorkdir", err)
	}

	if err := os.Symlink(outside, filepath.Join(attachmentRoot, "escape.txt")); err != nil {
		t.Skipf("symlink not supported: %v", err)
	}
	if _, err := wd.Resolve(filepath.Join(attachmentRoot, "escape.txt")); !errors.Is(err, ErrOutsideWorkdir) {
		t.Fatalf("Resolve through extra-root symlink = %v, want ErrOutsideWorkdir", err)
	}
}

func TestNewWorkdirRejectsOverlappingReadOnlyRoot(t *testing.T) {
	root := t.TempDir()
	child := filepath.Join(root, "attachments")
	if err := os.Mkdir(child, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := NewWorkdirWithReadOnlyRoots(root, []string{child}); err == nil {
		t.Fatal("NewWorkdirWithReadOnlyRoots accepted a nested read-only root")
	}
}

func TestResolveForCreateChecksParentDirectory(t *testing.T) {
	w, root := newTestWorkdir(t)

	got, err := w.ResolveForCreate("yeni.txt")
	if err != nil {
		t.Fatalf("ResolveForCreate(new file): %v", err)
	}
	if want := filepath.Join(root, "yeni.txt"); got != want {
		t.Fatalf("ResolveForCreate = %q, want %q", got, want)
	}
}

// TestResolveForCreateAllowsSeveralMissingSegments: Write creates
// intermediate directories, so more than one trailing segment can be absent.
// The resolver has to climb to the deepest existing ancestor rather than
// giving up at the immediate parent.
func TestResolveForCreateAllowsSeveralMissingSegments(t *testing.T) {
	w, root := newTestWorkdir(t)

	got, err := w.ResolveForCreate("a/b/c/d.txt")
	if err != nil {
		t.Fatalf("ResolveForCreate(deep new path): %v", err)
	}
	if want := filepath.Join(root, "a", "b", "c", "d.txt"); got != want {
		t.Fatalf("ResolveForCreate = %q, want %q", got, want)
	}
}

// TestResolveForCreateRejectsNonDirectoryAncestor: "dosya.txt/alt.txt" is not
// a missing directory, it is a file in the way. That is a real error and must
// not be silently treated as a path to keep climbing past.
func TestResolveForCreateRejectsNonDirectoryAncestor(t *testing.T) {
	w, root := newTestWorkdir(t)
	if err := os.WriteFile(filepath.Join(root, "dosya.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := w.ResolveForCreate("dosya.txt/alt.txt"); err == nil {
		t.Fatal("ResolveForCreate through a file ancestor = nil error, want error")
	}
}

// TestResolveForCreateRejectsWriteThroughEscapingSymlink covers the write
// half of the symlink hole: the file does not exist yet, so EvalSymlinks
// cannot resolve it, and only the parent check stands between the model and
// a write outside the workdir.
func TestResolveForCreateRejectsWriteThroughEscapingSymlink(t *testing.T) {
	w, root := newTestWorkdir(t)

	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "disari")); err != nil {
		t.Skipf("symlink desteklenmiyor: %v", err)
	}

	if _, err := w.ResolveForCreate("disari/yeni.txt"); !errors.Is(err, ErrOutsideWorkdir) {
		t.Fatalf("ResolveForCreate through escaping symlink = %v, want ErrOutsideWorkdir", err)
	}
}

func TestResolveForCreateRejectsDanglingSymlink(t *testing.T) {
	w, root := newTestWorkdir(t)
	if err := os.Symlink(filepath.Join(t.TempDir(), "missing.txt"), filepath.Join(root, "dangling")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.ResolveForCreate("dangling"); err == nil {
		t.Fatal("a dangling symlink cannot be treated as a missing regular file")
	}
}

// TestContainsRejectsSiblingWithSharedPrefix locks in why filepath.Rel is used
// instead of strings.HasPrefix: "/tmp/wd-backup" must not count as inside
// "/tmp/wd".
func TestContainsRejectsSiblingWithSharedPrefix(t *testing.T) {
	parent := t.TempDir()
	inside := filepath.Join(parent, "wd")
	sibling := filepath.Join(parent, "wd-backup")
	for _, d := range []string{inside, sibling} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	w, err := NewWorkdir(inside)
	if err != nil {
		t.Fatal(err)
	}

	real, err := filepath.EvalSymlinks(sibling)
	if err != nil {
		t.Fatal(err)
	}
	if w.contains(real) {
		t.Fatalf("contains(%q) = true for a sibling sharing the %q prefix", real, w.Root())
	}
}

func TestRelRendersPathsForModelMessages(t *testing.T) {
	w, root := newTestWorkdir(t)
	if got, want := w.Rel(filepath.Join(root, "a", "b.go")), filepath.Join("a", "b.go"); got != want {
		t.Fatalf("Rel = %q, want %q", got, want)
	}
}

func TestTruncateMarksWhatItCut(t *testing.T) {
	if got := Truncate("kısa", 100); got != "kısa" {
		t.Fatalf("Truncate under limit = %q, want unchanged", got)
	}

	long := strings.Repeat("a", 50)
	got := Truncate(long, 10)
	if !strings.HasPrefix(got, strings.Repeat("a", 10)) {
		t.Fatalf("Truncate lost the head: %q", got)
	}
	if !strings.Contains(got, "kırpıldı") || !strings.Contains(got, "50") {
		t.Fatalf("Truncate = %q, want a marker naming the total length", got)
	}
}

// TestTruncateKeepsValidUTF8 matters because this vault and these sources are
// Turkish: cutting mid-rune would hand the model a broken string.
func TestTruncateKeepsValidUTF8(t *testing.T) {
	s := strings.Repeat("ğ", 20) // 2 bytes per rune
	got := Truncate(s, 11)       // odd limit, lands mid-rune
	head := strings.SplitN(got, "\n\n[", 2)[0]
	for i, r := range head {
		if r == '�' {
			t.Fatalf("Truncate produced an invalid rune at byte %d: %q", i, head)
		}
	}
}
