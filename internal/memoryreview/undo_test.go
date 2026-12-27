package memoryreview

import (
	"errors"
	"strings"
	"testing"

	"amadeus/internal/harness/memory"
)

// apply1 runs a review with one edit and returns the record's id.
func (r *rig) apply1(e rawEdit) string {
	r.t.Helper()
	r.be.answer = answerJSON(e)
	r.runReview()
	v, err := r.svc.View()
	if err != nil || len(v.Changes) == 0 {
		r.t.Fatalf("no change was recorded: %+v %v", v, err)
	}
	return v.Changes[0].ID
}

func (r *rig) seed(f memory.File, lines ...string) {
	r.t.Helper()
	for _, l := range lines {
		if _, err := r.mem.Apply(memory.Shared(), f, memory.Edit{Action: memory.ActionAdd, Content: l}); err != nil {
			r.t.Fatal(err)
		}
	}
}

func TestUndoOfAnAddRemovesTheLine(t *testing.T) {
	r := newRig(t)
	r.seed(memory.FileUser, "Başka bir satır duruyor burada.")
	id := r.apply1(addEdit("shared", "USER", "Kullanıcı her zaman Türkçe yanıt ister."))
	if err := r.svc.Undo(id); err != nil {
		t.Fatal(err)
	}
	if got := r.read(memory.Shared(), memory.FileUser); strings.TrimSpace(got) != "Başka bir satır duruyor burada." {
		t.Errorf("USER.md = %q", got)
	}
	v, _ := r.svc.View()
	if v.Changes[0].Status != StatusUndone {
		t.Errorf("status = %s", v.Changes[0].Status)
	}
}

func TestUndoOfAReplaceBringsTheOldLineBack(t *testing.T) {
	r := newRig(t)
	r.seed(memory.FileMemory, "Eski bilgi: kullanıcı İngilizce ister.")
	id := r.apply1(rawEdit{Scope: "shared", File: "MEMORY", Action: "replace", OldText: "Eski bilgi: kullanıcı İngilizce ister.",
		Text: "Yeni bilgi: kullanıcı Türkçe ister.", Evidence: evidenceText})
	if got := r.read(memory.Shared(), memory.FileMemory); !strings.Contains(got, "Yeni bilgi") {
		t.Fatalf("not applied: %q", got)
	}
	if err := r.svc.Undo(id); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(r.read(memory.Shared(), memory.FileMemory)); got != "Eski bilgi: kullanıcı İngilizce ister." {
		t.Errorf("MEMORY.md = %q", got)
	}
}

func TestUndoOfARemoveAppendsTheOldLine(t *testing.T) {
	r := newRig(t)
	r.seed(memory.FileMemory, "Silinecek eski satır burada.", "Kalan satır burada duruyor.")
	id := r.apply1(rawEdit{Scope: "shared", File: "MEMORY", Action: "remove", OldText: "Silinecek eski satır burada.", Evidence: evidenceText})
	if got := r.read(memory.Shared(), memory.FileMemory); strings.Contains(got, "Silinecek") {
		t.Fatalf("not removed: %q", got)
	}
	if err := r.svc.Undo(id); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(r.read(memory.Shared(), memory.FileMemory)); got != "Kalan satır burada duruyor.\nSilinecek eski satır burada." {
		t.Errorf("MEMORY.md = %q (the line goes back at the end)", got)
	}
}

func TestUndoTwiceIsHarmlessAndAnUnknownIdIsNotFound(t *testing.T) {
	r := newRig(t)
	id := r.apply1(addEdit("shared", "USER", "Kullanıcı her zaman Türkçe yanıt ister."))
	if err := r.svc.Undo(id); err != nil {
		t.Fatal(err)
	}
	snap := r.read(memory.Shared(), memory.FileUser)
	if err := r.svc.Undo(id); err != nil {
		t.Errorf("second undo: %v", err)
	}
	if r.read(memory.Shared(), memory.FileUser) != snap {
		t.Error("second undo changed the file")
	}
	if err := r.svc.Undo("nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown id: %v", err)
	}
}

func TestUndoRefusesAFileThatChangedSince(t *testing.T) {
	line := "Kullanıcı her zaman Türkçe yanıt ister."
	for name, mutate := range map[string]func(*rig){
		"line edited": func(r *rig) {
			if _, err := r.mem.Apply(memory.Shared(), memory.FileUser, memory.Edit{Action: memory.ActionReplace, OldText: line, NewText: "Kullanıcı artık İngilizce yanıt ister."}); err != nil {
				t.Fatal(err)
			}
		},
		"line removed": func(r *rig) {
			if _, err := r.mem.Apply(memory.Shared(), memory.FileUser, memory.Edit{Action: memory.ActionRemove, OldText: line}); err != nil {
				t.Fatal(err)
			}
		},
		"line now twice": func(r *rig) { r.seed(memory.FileUser, line) },
		"line is a part of a longer one": func(r *rig) {
			if _, err := r.mem.Apply(memory.Shared(), memory.FileUser, memory.Edit{Action: memory.ActionReplace, OldText: line, NewText: line + " Ayrıca ek not."}); err != nil {
				t.Fatal(err)
			}
		},
	} {
		r := newRig(t)
		id := r.apply1(addEdit("shared", "USER", line))
		mutate(r)
		before := r.read(memory.Shared(), memory.FileUser)
		err := r.svc.Undo(id)
		if !errors.Is(err, ErrChanged) || err.Error() != "Bu kayıt sonradan değişmiş; geri alınamadı." {
			t.Errorf("%s: err = %v", name, err)
		}
		if r.read(memory.Shared(), memory.FileUser) != before {
			t.Errorf("%s: the file was changed by a refused undo", name)
		}
		if v, _ := r.svc.View(); v.Changes[0].Status != StatusApplied {
			t.Errorf("%s: record status %s, want it still applied", name, v.Changes[0].Status)
		}
	}
}

func TestUndoOfARemoveRefusesWhenTheFileIsFull(t *testing.T) {
	r := newRig(t)
	r.seed(memory.FileMemory, "Silinecek satır, bütçeyi dolduracak.")
	id := r.apply1(rawEdit{Scope: "shared", File: "MEMORY", Action: "remove", OldText: "Silinecek satır, bütçeyi dolduracak.", Evidence: evidenceText})
	for _, f := range []string{strings.Repeat("x", 300), strings.Repeat("y", 300), strings.Repeat("z", 300), strings.Repeat("u", 300),
		strings.Repeat("v", 300), strings.Repeat("w", 300), strings.Repeat("q", 300), strings.Repeat("r", 80)} {
		r.seed(memory.FileMemory, f)
	}
	err := r.svc.Undo(id)
	if !errors.Is(err, ErrFull) || strings.Contains(err.Error(), "memory:") {
		t.Errorf("err = %v, want the plain budget message", err)
	}
}

func TestUndoWorksWithTheSwitchOff(t *testing.T) {
	r := newRig(t)
	id := r.apply1(addEdit("shared", "USER", "Kullanıcı her zaman Türkçe yanıt ister."))
	if err := r.svc.SetEnabled(false); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Undo(id); err != nil {
		t.Fatalf("undo with the switch off: %v", err)
	}
}

func TestWhatWasUndoneIsNotProposedAgain(t *testing.T) {
	r := newRig(t)
	line := "Kullanıcı her zaman Türkçe yanıt ister."
	id := r.apply1(addEdit("shared", "USER", line))
	if err := r.svc.Undo(id); err != nil {
		t.Fatal(err)
	}
	r.be.answer = answerJSON(addEdit("shared", "USER", strings.ToUpper(line[:1])+strings.ToLower(line[1:])+" "))
	r.be.answer = answerJSON(addEdit("shared", "USER", "kullanıcı   her zaman türkçe yanıt ister."))
	r.runReview()
	if got := r.read(memory.Shared(), memory.FileUser); strings.TrimSpace(got) != "" {
		t.Errorf("the undone line came back: %q", got)
	}
	// A different line is still welcome.
	r.be.answer = answerJSON(addEdit("shared", "USER", "Kullanıcı kısa ve doğrudan cevap tercih eder."))
	r.runReview()
	if got := r.read(memory.Shared(), memory.FileUser); !strings.Contains(got, "kısa ve doğrudan") {
		t.Errorf("a different line was refused: %q", got)
	}
}

func TestACrashLeavesAPendingRecordThatTheNextStartSettles(t *testing.T) {
	r := newRig(t)
	r.seed(memory.FileMemory, "Eski satır duruyor burada ve değişecekti.")
	add := Record{Layer: "shared", File: "USER", Action: "add", New: "Yazıldı ama kayıt kapanmadı, satır dosyada."}
	lost := Record{Layer: "shared", File: "USER", Action: "add", New: "Yazılamadı, çöküş yazmadan önce oldu."}
	repl := Record{Layer: "shared", File: "MEMORY", Action: "replace", Old: "Eski satır duruyor burada ve değişecekti.", New: "Yeni satır yazılmadı, eski hâlâ orada."}
	for _, rec := range []*Record{&add, &lost, &repl} {
		id, err := r.svc.changes.begin(*rec)
		if err != nil {
			t.Fatal(err)
		}
		rec.ID = id
	}
	// The crash happened after the first write, before its record was closed.
	if _, err := r.mem.Apply(memory.Shared(), memory.FileUser, memory.Edit{Action: memory.ActionAdd, Content: add.New}); err != nil {
		t.Fatal(err)
	}
	r.restart() // reconcile runs at the start
	for rec, want := range map[string]string{add.ID: StatusApplied, lost.ID: StatusDropped, repl.ID: StatusDropped} {
		got, err := r.svc.changes.get(rec)
		if err != nil || got.Status != want {
			t.Errorf("record %s: status %q (%v), want %s", rec, got.Status, err, want)
		}
	}
	v, _ := r.svc.View()
	if len(v.Changes) != 1 || v.Changes[0].NewText != add.New {
		t.Errorf("shown = %+v", v.Changes)
	}
}

func TestOnlyTheNewestTwoHundredRecordsAreKept(t *testing.T) {
	r := newRig(t)
	for i := 0; i < MaxRecords+7; i++ {
		id, err := r.svc.changes.begin(Record{Layer: "shared", File: "USER", Action: "add", New: strings.Repeat("a", 12) + string(rune('A'+i%26))})
		if err != nil {
			t.Fatal(err)
		}
		if err := r.svc.changes.finish(id, StatusApplied, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	recs, _ := r.svc.changes.list()
	if len(recs) != MaxRecords {
		t.Errorf("records = %d, want %d", len(recs), MaxRecords)
	}
}
