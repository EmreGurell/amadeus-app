package tools

import (
	"errors"
	"image"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// "café" composed (NFC) and decomposed (NFD). APFS keeps the spelling a name
// was created with but finds the entry under either form.
const (
	cafeNFC = "café"
	cafeNFD = "café"
)

// requireNormalizationInsensitive skips unless dir's file system resolves a
// name created in one Unicode form under the other (APFS on darwin).
func requireNormalizationInsensitive(t *testing.T, dir string) {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("Unicode normalization-insensitive names are checked on darwin")
	}
	probe := filepath.Join(dir, "probe-"+cafeNFC)
	if err := os.Mkdir(probe, 0o700); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(probe)
	composed, err := os.Stat(probe)
	if err != nil {
		t.Fatal(err)
	}
	decomposed, err := os.Stat(filepath.Join(dir, "probe-"+cafeNFD))
	if err != nil || !os.SameFile(composed, decomposed) {
		t.Skip("the temp dir's file system is normalization-sensitive")
	}
}

// realTempDir is t.TempDir with symlinks resolved (macOS's /var).
func realTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// attachmentStoreFixture makes <project>/<dirName>/attachments with an "own"
// and an "other" attachment, each holding f.txt and img.png.
func attachmentStoreFixture(t *testing.T, project, dirName string) {
	t.Helper()
	png := pngBytes(t, image.NewRGBA(image.Rect(0, 0, 2, 2)))
	for _, d := range []string{"own", "other"} {
		dir := filepath.Join(project, dirName, "attachments", d)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("ATTACH_MARKER "+d), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "img.png"), png, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// A protected root is matched by file system identity, not only by name: a
// store whose path holds "café" stays out of reach when the model spells
// that component in the other Unicode form, whichever form the directory was
// created with and whichever form the gateway configured.
func TestProtectedRootUnicodeNormalization(t *testing.T) {
	cases := []struct{ name, disk, config, access string }{
		{"NFC dir, NFD path", cafeNFC, cafeNFC, cafeNFD},
		{"NFD dir, NFC path", cafeNFD, cafeNFD, cafeNFC},
		{"NFD dir configured NFC", cafeNFD, cafeNFC, cafeNFD},
		{"NFC dir configured NFD", cafeNFC, cafeNFD, cafeNFC},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			project := realTempDir(t)
			requireNormalizationInsensitive(t, project)
			attachmentStoreFixture(t, project, tc.disk)
			writeFixture(t, project, "visible.txt", "ATTACH_MARKER visible")
			disk := filepath.Join(project, tc.disk, "attachments")
			store := filepath.Join(project, tc.access, "attachments")

			// Control: without protection the spelling reaches the file.
			open, err := NewWorkdir(project)
			if err != nil {
				t.Fatal(err)
			}
			if r := run(t, NewReadFile(open), map[string]any{"path": filepath.Join(store, "other", "f.txt")}); r.IsError {
				t.Fatalf("control read failed, the spelling does not reach the file: %s", r.Output)
			}

			wd, err := NewWorkdir(project)
			if err != nil {
				t.Fatal(err)
			}
			wd.ProtectRootExceptReadOnlyRoots(filepath.Join(project, tc.config, "attachments"))
			refused := func(what string, r Result) {
				t.Helper()
				if !r.IsError || strings.Contains(r.Output, "ATTACH_MARKER") {
					t.Errorf("%s was allowed: %s", what, r.Output)
				}
			}
			other := filepath.Join(store, "other", "f.txt")
			refused("Read", run(t, NewReadFile(wd), map[string]any{"path": other}))
			refused("Read store", run(t, NewReadFile(wd), map[string]any{"path": store}))
			refused("ReadMediaFile", run(t, NewReadMediaFile(wd), map[string]any{"path": filepath.Join(store, "own", "img.png")}))
			refused("Grep path", run(t, NewGrep(wd), map[string]any{"pattern": "ATTACH_MARKER", "path": store}))
			refused("Glob path", run(t, NewGlob(wd), map[string]any{"pattern": "**/*", "path": store}))
			refused("Write new", run(t, NewWriteFile(wd), map[string]any{"path": filepath.Join(store, "other", "new.txt"), "content": "x"}))
			refused("Write over", run(t, NewWriteFile(wd), map[string]any{"path": other, "content": "x"}))
			refused("Edit", run(t, NewEditFile(wd), map[string]any{"path": other, "old_string": "ATTACH_MARKER", "new_string": "x"}))
			if _, err := os.Stat(filepath.Join(disk, "other", "new.txt")); !os.IsNotExist(err) {
				t.Errorf("Write created a file in the store: %v", err)
			}
			if b, _ := os.ReadFile(filepath.Join(disk, "other", "f.txt")); string(b) != "ATTACH_MARKER other" {
				t.Errorf("the store's file changed: %q", b)
			}
			for _, p := range []string{other, store, filepath.Join(store, "own", "new.txt")} {
				if _, err := wd.ResolveForCreate(p); !errors.Is(err, ErrProtectedPath) {
					t.Errorf("ResolveForCreate %s = %v, want protected", p, err)
				}
			}

			// A tree walk lists what is outside the store and nothing in it,
			// whatever the entries' spelling.
			grep := run(t, NewGrep(wd), map[string]any{"pattern": "ATTACH_MARKER"})
			if !strings.Contains(grep.Output, "visible.txt") || strings.Contains(grep.Output, "attachments") {
				t.Errorf("tree Grep = %q, want visible.txt and nothing of the store", grep.Output)
			}
			glob := run(t, NewGlob(wd), map[string]any{"pattern": "**/*"})
			if !strings.Contains(glob.Output, "visible.txt") || strings.Contains(glob.Output, "attachments") {
				t.Errorf("tree Glob = %q, want visible.txt and nothing of the store", glob.Output)
			}
		})
	}
}

// The turn's own read-only root inside the attachment store keeps its
// opening under the other spelling, and a neighbouring attachment stays
// protected under it.
func TestProtectedRootExceptionUnicodeNormalization(t *testing.T) {
	project := realTempDir(t)
	requireNormalizationInsensitive(t, project)
	attachmentStoreFixture(t, project, cafeNFC)
	store := filepath.Join(project, cafeNFC, "attachments")
	variant := filepath.Join(project, cafeNFD, "attachments")

	wd, err := NewWorkdirWithReadOnlyRoots(t.TempDir(), []string{filepath.Join(store, "own")})
	if err != nil {
		t.Fatal(err)
	}
	wd.ProtectRootExceptReadOnlyRoots(store)
	if _, err := wd.Resolve(filepath.Join(store, "own", "f.txt")); err != nil {
		t.Fatalf("own attachment: %v", err)
	}
	own := filepath.Join(variant, "own", "f.txt")
	if wd.protectedPath(own) {
		t.Errorf("the own attachment's other spelling is protected")
	}
	// The read-only root boundary itself compares names (EvalSymlinks keeps
	// the spelling), so this spelling is refused as outside the turn's roots
	// - never as the store, and never allowed elsewhere.
	if _, err := wd.Resolve(own); errors.Is(err, ErrProtectedPath) {
		t.Errorf("own attachment under the other spelling = %v, want not protected", err)
	}
	for _, p := range []string{
		filepath.Join(variant, "other", "f.txt"),
		filepath.Join(variant, "other"),
		variant,
	} {
		if _, err := wd.Resolve(p); !errors.Is(err, ErrProtectedPath) {
			t.Errorf("Resolve %s = %v, want protected", p, err)
		}
	}
	if r := run(t, NewReadFile(wd), map[string]any{"path": filepath.Join(variant, "other", "f.txt")}); !r.IsError {
		t.Errorf("Read of the neighbour was allowed: %s", r.Output)
	}
}

// The identity check alone (without the name comparison) places a symlinked
// spelling, a missing target and, on a case-insensitive darwin volume, a
// case variant inside the store, and a sibling outside it.
func TestProtectedRootIdentityCaseAndSymlink(t *testing.T) {
	project := realTempDir(t)
	attachmentStoreFixture(t, project, "data")
	store := filepath.Join(project, "data", "attachments")
	if err := os.MkdirAll(filepath.Join(project, "data", "attachments-not"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(store, filepath.Join(project, "lnk")); err != nil {
		t.Fatal(err)
	}
	ids := fsIdentity{}
	for _, p := range []string{
		filepath.Join(project, "lnk", "other", "f.txt"),
		filepath.Join(store, "other", "missing", "new.txt"),
		store,
	} {
		if !ids.withinByIdentity(store, p) {
			t.Errorf("withinByIdentity %s = false, want inside", p)
		}
	}
	for _, p := range []string{filepath.Join(project, "data", "attachments-not"), project} {
		if ids.withinByIdentity(store, p) {
			t.Errorf("withinByIdentity %s = true, want outside", p)
		}
	}

	wd, err := NewWorkdir(project)
	if err != nil {
		t.Fatal(err)
	}
	wd.ProtectRoot(store)
	if _, err := wd.Resolve(filepath.Join(project, "lnk", "other", "f.txt")); !errors.Is(err, ErrProtectedPath) {
		t.Errorf("symlinked spelling = %v, want protected", err)
	}

	upper := filepath.Join(project, "DATA", "Attachments")
	if runtime.GOOS != "darwin" {
		return
	}
	lower, _ := os.Stat(store)
	if info, err := os.Stat(upper); err != nil || !os.SameFile(info, lower) {
		t.Log("case-sensitive volume: case variant not checked")
		return
	}
	if !ids.withinByIdentity(store, filepath.Join(upper, "other", "f.txt")) {
		t.Error("withinByIdentity of the case variant = false, want inside")
	}
	if _, err := wd.Resolve(filepath.Join(upper, "other", "f.txt")); !errors.Is(err, ErrProtectedPath) {
		t.Errorf("case variant = %v, want protected", err)
	}
}

// A protected root that does not exist yet is protected once it does: the
// identity check re-stats it on every call (the attachment directory appears
// with the first upload), also when the configured spelling never names it.
func TestProtectedRootCreatedLater(t *testing.T) {
	project := realTempDir(t)
	if err := os.Mkdir(filepath.Join(project, "real"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(project, "real"), filepath.Join(project, "lnk")); err != nil {
		t.Fatal(err)
	}
	wd, err := NewWorkdir(project)
	if err != nil {
		t.Fatal(err)
	}
	// Unresolvable at configuration: kept as spelled, through the symlink.
	wd.ProtectRootExceptReadOnlyRoots(filepath.Join(project, "lnk", "store"))
	writeFixture(t, project, "real/store/a/f.txt", "x")
	for _, p := range []string{
		filepath.Join(project, "real", "store", "a", "f.txt"),
		filepath.Join(project, "real", "store"),
	} {
		if _, err := wd.Resolve(p); !errors.Is(err, ErrProtectedPath) {
			t.Errorf("Resolve %s = %v, want protected", p, err)
		}
	}
	if _, err := wd.ResolveForCreate(filepath.Join(project, "real", "store", "b", "new.txt")); !errors.Is(err, ErrProtectedPath) {
		t.Errorf("a write into the later store = %v, want protected", err)
	}
	if _, err := wd.Resolve(filepath.Join(project, "lnk", "store", "a", "f.txt")); !errors.Is(err, ErrProtectedPath) {
		t.Errorf("the configured spelling = %v, want protected", err)
	}

	t.Run("normalization", func(t *testing.T) {
		requireNormalizationInsensitive(t, project)
		later, err := NewWorkdir(project)
		if err != nil {
			t.Fatal(err)
		}
		later.ProtectRoot(filepath.Join(project, cafeNFC, "attachments"))
		attachmentStoreFixture(t, project, cafeNFC)
		if _, err := later.Resolve(filepath.Join(project, cafeNFD, "attachments", "own", "f.txt")); !errors.Is(err, ErrProtectedPath) {
			t.Errorf("the later store under the other spelling = %v, want protected", err)
		}
	})
}
