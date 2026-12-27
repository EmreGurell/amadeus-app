package checkpoint

import (
	"errors"
	"fmt"
	"math/rand"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// The records of a session are one timeline; "go back to before X" must land
// on the state just before X whatever came between, restores included. These
// tests check file content byte for byte after every step.

func wantFiles(t *testing.T, step string, want map[string]string) {
	t.Helper()
	keys := make([]string, 0, len(want))
	for p := range want {
		keys = append(keys, p)
	}
	sort.Strings(keys)
	for _, p := range keys {
		if got := content(t, p); got != want[p] {
			t.Errorf("%s: %s = %q, want %q", step, filepath.Base(p), got, want[p])
		}
	}
}

// undoLatest is what /geri-al does: undo the newest turn still in effect.
func undoLatest(t *testing.T, s *Store, session string) Report {
	t.Helper()
	latest, ok := s.LatestTurn(session)
	if !ok {
		t.Fatal("no turn in effect to undo")
	}
	rep, err := s.Restore(session, latest.TurnID, RestoreOptions{})
	if err != nil {
		t.Fatalf("undo %s: %v %+v", latest.TurnID, err, rep)
	}
	return rep
}

// (a) Undoing twice walks back two turns, and the second undo keeps what the
// first one restored.
func TestTimelineUndoTwice(t *testing.T) {
	s, w := openTest(t, Limits{}), workdir(t)
	a, b := filepath.Join(w, "a"), filepath.Join(w, "b")
	put(t, a, "a0")
	put(t, b, "b0")
	rec := s.Recorder("s", "t1")
	write(t, rec, a, "a1")
	rec.BeginTurn("t2")
	write(t, rec, b, "b2")

	if rep := undoLatest(t, s, "s"); strings.Join(rep.Undone, ",") != "t2" {
		t.Fatalf("first undo undid %v", rep.Undone)
	}
	wantFiles(t, "after first undo", map[string]string{a: "a1", b: "b0"})
	rep := undoLatest(t, s, "s")
	if len(rep.Conflicts) != 0 {
		t.Errorf("second undo conflicts: %+v", rep.Conflicts)
	}
	wantFiles(t, "after second undo", map[string]string{a: "a0", b: "b0"})
	if _, ok := s.LatestTurn("s"); ok {
		t.Error("a turn still in effect after undoing both")
	}
}

// (b) Redo (going back to before a restore) brings the undone turn back, and
// going back to the first turn afterwards still reaches the very start.
func TestTimelineUndoRedoThenFirst(t *testing.T) {
	s, w := openTest(t, Limits{}), workdir(t)
	a, b := filepath.Join(w, "a"), filepath.Join(w, "b")
	put(t, a, "a0")
	put(t, b, "b0")
	rec := s.Recorder("s", "t1")
	write(t, rec, a, "a1")
	rec.BeginTurn("t2")
	write(t, rec, b, "b2")

	undo := undoLatest(t, s, "s")
	wantFiles(t, "undo t2", map[string]string{a: "a1", b: "b0"})
	if _, err := s.Restore("s", undo.RestoreID, RestoreOptions{}); err != nil {
		t.Fatalf("redo: %v", err)
	}
	wantFiles(t, "redo", map[string]string{a: "a1", b: "b2"})
	if latest, ok := s.LatestTurn("s"); !ok || latest.TurnID != "t2" {
		t.Fatalf("after redo latest = %+v %v, want t2", latest, ok)
	}
	rep, err := s.Restore("s", "t1", RestoreOptions{})
	if err != nil || len(rep.Conflicts) != 0 {
		t.Fatalf("back to t1: %v %+v", err, rep)
	}
	wantFiles(t, "back to t1", map[string]string{a: "a0", b: "b0"})
}

// (c) Two turns on one file: undo the second, then the first, with the right
// state in between.
func TestTimelineSameFileTwoTurns(t *testing.T) {
	s, w := openTest(t, Limits{}), workdir(t)
	a := filepath.Join(w, "a")
	put(t, a, "x0")
	rec := s.Recorder("s", "t1")
	write(t, rec, a, "x1")
	rec.BeginTurn("t2")
	write(t, rec, a, "x2")

	undoLatest(t, s, "s")
	wantFiles(t, "undo t2", map[string]string{a: "x1"})
	undoLatest(t, s, "s")
	wantFiles(t, "undo t1", map[string]string{a: "x0"})
}

// (d) A turn after an undo is undone on its own; then nothing is in effect.
func TestTimelineTurnAfterUndo(t *testing.T) {
	s, w := openTest(t, Limits{}), workdir(t)
	a := filepath.Join(w, "a")
	put(t, a, "a0")
	rec := s.Recorder("s", "t1")
	write(t, rec, a, "a1")
	undoLatest(t, s, "s")
	wantFiles(t, "undo t1", map[string]string{a: "a0"})
	rec.BeginTurn("t3")
	write(t, rec, a, "a3")
	if _, err := s.Restore("s", "t3", RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	wantFiles(t, "undo t3", map[string]string{a: "a0"})
	if latest, ok := s.LatestTurn("s"); ok {
		t.Fatalf("turn still in effect: %+v", latest)
	}
}

// (e) Three turns: back to the middle one, redo, back to the first.
func TestTimelineMiddleRedoFirst(t *testing.T) {
	s, w := openTest(t, Limits{}), workdir(t)
	a, b, c := filepath.Join(w, "a"), filepath.Join(w, "b"), filepath.Join(w, "c")
	put(t, a, "a0")
	put(t, b, "b0")
	rec := s.Recorder("s", "t1")
	write(t, rec, a, "a1")
	rec.BeginTurn("t2")
	write(t, rec, b, "b2")
	write(t, rec, a, "a2")
	rec.BeginTurn("t3")
	write(t, rec, c, "c3")
	write(t, rec, a, "a3")

	mid, err := s.Restore("s", "t2", RestoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	wantFiles(t, "back to t2", map[string]string{a: "a1", b: "b0", c: "<yok>"})
	if _, err := s.Restore("s", mid.RestoreID, RestoreOptions{}); err != nil {
		t.Fatalf("redo: %v", err)
	}
	wantFiles(t, "redo", map[string]string{a: "a3", b: "b2", c: "c3"})
	if _, err := s.Restore("s", "t1", RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	wantFiles(t, "back to t1", map[string]string{a: "a0", b: "b0", c: "<yok>"})
}

// A restore that would change nothing makes no record.
func TestTimelineNothingToDoMakesNoRecord(t *testing.T) {
	s, w := openTest(t, Limits{}), workdir(t)
	a := filepath.Join(w, "a")
	put(t, a, "a0")
	rec := s.Recorder("s", "t1")
	write(t, rec, a, "a1")
	put(t, a, "a0") // reverted by hand
	before, _ := s.List("s")
	rep, err := s.Restore("s", "t1", RestoreOptions{})
	if err != nil || rep.Applied || rep.RestoreID != "" {
		t.Fatalf("restore = %v %+v", err, rep)
	}
	if after, _ := s.List("s"); len(after) != len(before) {
		t.Fatalf("a no-op restore added a record: %d -> %d", len(before), len(after))
	}
}

// (f) Random sequences of turns, undos, redos and restores against a small
// model: every record remembers the files just before it and which records
// were in effect then; going back to X puts both back.
func TestTimelineRandomAgainstModel(t *testing.T) {
	const steps = 200
	rng := rand.New(rand.NewSource(1))
	// The model does not drop old records: keep them all.
	s, w := openTest(t, Limits{MaxSessionTurns: 4 * steps}), workdir(t)
	files := []string{filepath.Join(w, "f0"), filepath.Join(w, "f1"), filepath.Join(w, "f2"), filepath.Join(w, "f3")}
	put(t, files[0], "start0")
	put(t, files[1], "start1")

	type mrec struct {
		id, kind     string
		before       map[string]string
		effectBefore []bool
	}
	disk := map[string]string{files[0]: "start0", files[1]: "start1", files[2]: "<yok>", files[3]: "<yok>"}
	var recs []mrec
	var effect []bool
	copyDisk := func() map[string]string {
		m := make(map[string]string, len(disk))
		for k, v := range disk {
			m[k] = v
		}
		return m
	}
	check := func(step int, what string) {
		t.Helper()
		for _, f := range files {
			if got := content(t, f); got != disk[f] {
				t.Fatalf("step %d (%s): %s = %q, model %q", step, what, filepath.Base(f), got, disk[f])
			}
		}
	}
	ops := map[string]int{}
	restoreTo := func(step, j int, what string) {
		t.Helper()
		ops[what]++
		target := recs[j].before
		same := true
		for _, f := range files {
			if target[f] != disk[f] {
				same = false
			}
		}
		rep, err := s.Restore("s", recs[j].id, RestoreOptions{})
		if err != nil {
			t.Fatalf("step %d (%s %s): %v %+v", step, what, recs[j].id, err, rep)
		}
		if len(rep.Conflicts) != 0 || len(rep.Skipped) != 0 {
			t.Fatalf("step %d (%s): conflicts %+v skipped %+v", step, what, rep.Conflicts, rep.Skipped)
		}
		if same {
			if rep.RestoreID != "" {
				t.Fatalf("step %d: a no-op restore made record %s", step, rep.RestoreID)
			}
			check(step, what)
			return
		}
		if rep.RestoreID == "" {
			t.Fatalf("step %d (%s): no restore record", step, what)
		}
		r := mrec{id: rep.RestoreID, kind: KindRestore, before: copyDisk(), effectBefore: append([]bool(nil), effect...)}
		next := append([]bool(nil), recs[j].effectBefore...)
		for k := j; k < len(recs); k++ {
			next = append(next, false)
		}
		effect = append(next, true)
		recs = append(recs, r)
		for f, v := range target {
			disk[f] = v
		}
		check(step, what)
	}

	rec := s.Recorder("s", "t-0")
	counter := 0
	for step := 0; step < steps; step++ {
		switch op := rng.Intn(8); {
		case op < 4: // a turn writing 1-3 files
			id := fmt.Sprintf("t-%d", step)
			rec.BeginTurn(id)
			recs = append(recs, mrec{id: id, kind: KindTurn, before: copyDisk(), effectBefore: append([]bool(nil), effect...)})
			effect = append(effect, true)
			for _, i := range rng.Perm(len(files))[:1+rng.Intn(3)] {
				counter++
				c := fmt.Sprintf("v%d-step%d", counter, step)
				for n := rng.Intn(2); n >= 0; n-- { // sometimes twice in one turn
					write(t, rec, files[i], c)
					c += "+"
				}
				disk[files[i]] = c[:len(c)-1]
			}
			ops["turn"]++
			check(step, "turn")
		case op < 6: // /geri-al
			j := -1
			for k := len(recs) - 1; k >= 0; k-- {
				if recs[k].kind == KindTurn && effect[k] {
					j = k
					break
				}
			}
			latest, ok := s.LatestTurn("s")
			if j < 0 {
				if ok {
					t.Fatalf("step %d: LatestTurn = %s, model has no turn in effect", step, latest.TurnID)
				}
				continue
			}
			if !ok || latest.TurnID != recs[j].id {
				t.Fatalf("step %d: LatestTurn = %+v %v, model %s", step, latest.TurnID, ok, recs[j].id)
			}
			restoreTo(step, j, "undo")
		case op < 7: // redo: back to before a restore still in effect
			var cand []int
			for k := range recs {
				if recs[k].kind == KindRestore && effect[k] {
					cand = append(cand, k)
				}
			}
			if len(cand) == 0 {
				continue
			}
			restoreTo(step, cand[rng.Intn(len(cand))], "redo")
		default: // back to any record in effect
			var cand []int
			for k := range recs {
				if effect[k] {
					cand = append(cand, k)
				}
			}
			if len(cand) == 0 {
				continue
			}
			restoreTo(step, cand[rng.Intn(len(cand))], "restore")
		}
	}
	t.Logf("adımlar: %v, kayıt: %d", ops, len(recs))
	if ops["undo"] == 0 || ops["redo"] == 0 || ops["restore"] == 0 {
		t.Fatalf("the sequence missed an operation: %v", ops)
	}
	// Records out of effect are refused.
	for k := range recs {
		if !effect[k] {
			if _, err := s.Restore("s", recs[k].id, RestoreOptions{}); !errors.Is(err, ErrAlreadyRestored) {
				t.Fatalf("restoring %s (out of effect) = %v", recs[k].id, err)
			}
			break
		}
	}
}
