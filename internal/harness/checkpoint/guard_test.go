package checkpoint

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A file whose current state the restore cannot save first (too large here)
// is treated like a conflict: without force nothing is touched and no record
// is made; with force it is overwritten and the report says so on its own.
func TestRestoreRefusesToOverwriteWhatItCannotSave(t *testing.T) {
	s, w := openTest(t, Limits{MaxFileBytes: 8}), workdir(t)
	a, b := filepath.Join(w, "a"), filepath.Join(w, "b")
	put(t, a, "a0")
	put(t, b, "b0")
	rec := s.Recorder("s", "t1")
	write(t, rec, a, "a1-çok-uzun-içerik") // over 8 bytes: cannot be saved again
	write(t, rec, b, "b1")
	before, _ := s.List("s")

	rep, err := s.Restore("s", "t1", RestoreOptions{})
	if !errors.Is(err, ErrConflict) || rep.Applied {
		t.Fatalf("err = %v, report %+v", err, rep)
	}
	if len(rep.Conflicts) != 1 || rep.Conflicts[0].Path != a || !strings.Contains(rep.Conflicts[0].Reason, "saklanamadı") {
		t.Fatalf("conflicts = %+v", rep.Conflicts)
	}
	wantFiles(t, "refused", map[string]string{a: "a1-çok-uzun-içerik", b: "b1"})
	if after, _ := s.List("s"); len(after) != len(before) {
		t.Fatalf("a refused restore left a record: %d -> %d", len(before), len(after))
	}

	rep, err = s.Restore("s", "t1", RestoreOptions{Force: true})
	if err != nil || !rep.Applied {
		t.Fatalf("forced: %v %+v", err, rep)
	}
	wantFiles(t, "forced", map[string]string{a: "a0", b: "b0"})
	if len(rep.Unrecoverable) != 1 || rep.Unrecoverable[0].Path != a {
		t.Fatalf("unrecoverable = %+v", rep.Unrecoverable)
	}
	// Redo cannot bring a back (its state was not kept), b comes back.
	redo, err := s.Restore("s", rep.RestoreID, RestoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	wantFiles(t, "redo", map[string]string{a: "a0", b: "b1"})
	if len(redo.Skipped) != 1 || redo.Skipped[0].Path != a {
		t.Fatalf("redo skipped = %+v", redo.Skipped)
	}
}

// editManifest rewrites a record's manifest on disk the way something with
// Bash could.
func editManifest(t *testing.T, s *Store, session, turn string, edit func(m map[string]any)) {
	t.Helper()
	path := filepath.Join(s.sessionDir(session), dirName(turn), manifestName)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	edit(m)
	data, _ = json.Marshal(m)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(filepath.Dir(path), afterName))
}

func setFirstPath(p string) func(m map[string]any) {
	return func(m map[string]any) {
		files := m["files"].([]any)
		files[0].(map[string]any)["path"] = p
	}
}

// A manifest edited to point a file outside the allowed roots, or into the
// store itself, is never written through, even with force.
func TestRestoreStaysInsideAllowedRoots(t *testing.T) {
	t.Run("outside the allowed roots", func(t *testing.T) {
		s, w := openTest(t, Limits{}), workdir(t)
		outside := workdir(t)
		a, victim := filepath.Join(w, "a"), filepath.Join(outside, "kurban")
		put(t, a, "a0")
		put(t, victim, "dokunma")
		rec := s.Recorder("s", "t1")
		rec.SetWorkRoot(w)
		write(t, rec, a, "a1")
		editManifest(t, s, "s", "t1", setFirstPath(victim))

		rep, err := s.Restore("s", "t1", RestoreOptions{Force: true, AllowedRoots: []string{w}})
		if err != nil {
			t.Fatal(err)
		}
		if got := content(t, victim); got != "dokunma" {
			t.Fatalf("restore wrote outside the allowed roots: %q", got)
		}
		if len(rep.Skipped) != 1 || rep.Skipped[0].Path != victim || !strings.Contains(rep.Skipped[0].Reason, "izinli") {
			t.Fatalf("skipped = %+v", rep.Skipped)
		}
	})
	t.Run("record work root outside the allowed roots", func(t *testing.T) {
		s, w := openTest(t, Limits{}), workdir(t)
		other := workdir(t)
		a := filepath.Join(w, "a")
		put(t, a, "a0")
		rec := s.Recorder("s", "t1")
		rec.SetWorkRoot(w)
		write(t, rec, a, "a1")
		editManifest(t, s, "s", "t1", func(m map[string]any) { m["work_root"] = other })
		rep, err := s.Restore("s", "t1", RestoreOptions{Force: true, AllowedRoots: []string{w}})
		if err != nil {
			t.Fatal(err)
		}
		if got := content(t, a); got != "a1" {
			t.Fatalf("a record from another work root was applied: %q", got)
		}
		if len(rep.Skipped) != 1 || !strings.Contains(rep.Skipped[0].Reason, "çalışma kökü") {
			t.Fatalf("skipped = %+v", rep.Skipped)
		}
	})
	t.Run("into the store", func(t *testing.T) {
		s, w := openTest(t, Limits{}), workdir(t)
		a := filepath.Join(w, "a")
		put(t, a, "a0")
		rec := s.Recorder("s", "t1")
		write(t, rec, a, "a1")
		inside := filepath.Join(s.Dir(), "ele-gecirildi")
		put(t, inside, "x")
		editManifest(t, s, "s", "t1", setFirstPath(inside))
		// No allowed roots at all: the store is still off limits.
		rep, err := s.Restore("s", "t1", RestoreOptions{Force: true})
		if err != nil {
			t.Fatal(err)
		}
		if got := content(t, inside); got != "x" {
			t.Fatalf("restore wrote into the store: %q", got)
		}
		if len(rep.Skipped) != 1 || !strings.Contains(rep.Skipped[0].Reason, "checkpoint") {
			t.Fatalf("skipped = %+v", rep.Skipped)
		}
	})
}

// A turn the store was told is running (a task runner turn) blocks a restore
// like the Busy callback does.
func TestRestoreRefusedWhileMarkedActive(t *testing.T) {
	s, w := openTest(t, Limits{}), workdir(t)
	p := filepath.Join(w, "a")
	write(t, s.Recorder("s", "t"), p, "x")
	done := s.MarkActive("s")
	if _, err := s.Restore("s", "t", RestoreOptions{}); !errors.Is(err, ErrBusy) {
		t.Fatalf("active: %v", err)
	}
	done()
	done() // idempotent
	if _, err := s.Restore("s", "t", RestoreOptions{}); err != nil {
		t.Fatalf("after done: %v", err)
	}
}
