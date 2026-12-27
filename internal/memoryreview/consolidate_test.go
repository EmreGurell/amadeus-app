package memoryreview

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"amadeus/internal/harness/memory"
)

func TestCheckMerge(t *testing.T) {
	for _, tc := range []struct {
		name string
		old  []string
		text string
		want string
	}{
		{"same subject once", []string{"- Kullanıcı kısa özet ister", "- Kullanıcı sade açıklama ister"}, "Kullanıcı kısa özet, sade açıklama ister", ""},
		{"shorten one", []string{"- Yedekler her gece otomatik olarak alınır ve dış diske taşınır"}, "Yedekler her gece alınır, dış diske taşınır", ""},
		{"a noun in -ma is no negation", []string{"- Sulama sabah altıda çalışır", "- Sulama hafta sonu da çalışır"}, "Sulama sabah altıda, hafta sonu da çalışır", ""},
		{"lost verb", []string{"- Sulama her sabah çalışır, süresi yirmi dakikadır", "- Sulama hafta sonu da çalışır, yağmur varsa çalışmaz"}, "Sulama her sabah çalışır, süresi yirmi dakikadır, hafta sonu da yağmur varsa çalışmaz", "limit"},
		{"an or put between", []string{"- Yedek her gece saat ikide güvenle alınır", "- Anahtar her hafta sonu mutlaka silinir"}, "Yedek gece güvenle alınır veya Anahtar hafta sonu silinir", "word"},
		{"lost condition", []string{"- Sulama akşamları yağmur yağarsa uzun süre çalışır"}, "Sulama akşamları yağmur uzun süre çalışır", "limit"},
		// What Haiku and luna answered in the live probe.
		{"live: watering", []string{"- Sulama sistemi her sabah saat 06:30'da çalışır, süresi 20 dakikadır.", "- Sulama sistemi hafta sonu da çalışır, yağmur varsa çalışmaz."}, "Sulama sistemi her sabah saat 06:30'da çalışır, süresi 20 dakikadır; hafta sonu da çalışır, yağmur varsa çalışmaz.", ""},
		{"live: reports", []string{"- Raporlar kısa yazılır, uzun rapor istenmez.", "- Raporlar Türkçe yazılır."}, "Raporlar kısa yazılır, uzun rapor istenmez; Türkçe yazılır.", ""},
		{"live: backups", []string{"- Yedekler harici diskte tutulur, buluta gönderilmez.", "- Yedekler 30 gün saklanır, sonra silinir."}, "Yedekler harici diskte tutulur, buluta gönderilmez; 30 gün saklanır, sonra silinir.", ""},
		{"new word", []string{"- Kullanıcı kısa özet ister", "- Kullanıcı sade açıklama ister"}, "Kullanıcı kısa rapor, sade açıklama ister", "word"},
		{"inflected", []string{"- Kullanıcı kısa özet ister", "- Kullanıcı sade açıklama ister"}, "Kullanıcı kısa özetler, sade açıklama ister", "word"},
		{"swapped states", []string{"- Gölge okuma şu anda kapalı", "- Canlı yazma şu anda açık"}, "Gölge okuma açık, canlı yazma kapalı", "order"},
		{"mixed subject", []string{"- Ali sabahları kahve sever", "- Veli sabahları çay sever"}, "Ali sabahları çay sever", "subject"},
		{"lost negation", []string{"- Push işlemi origin tarafına yapılmadı", "- Push bekliyor"}, "Push işlemi origin tarafına bekliyor", "limit"},
		{"lost not", []string{"- The old panel is not used by anyone here"}, "The old panel is used by anyone", "limit"},
		{"lost what not is about", []string{"- Panel yeni sürümde güvenli değil henüz bence"}, "Panel yeni sürümde değil henüz bence", "limit"},
		{"capital negation", []string{"- Eski sunucu artık aktif DEĞİL bilgin olsun"}, "Eski sunucu artık aktif bilgin olsun", "limit"},
		{"lost number", []string{"- Sunucu 8080 kapısında uzun süredir çalışır"}, "Sunucu kapısında uzun süredir çalışır", "number"},
		{"cut path", []string{"- Plan .context/is-plani.html dosyasında durur her zaman"}, "Plan .context/is-plani dosyasında durur", "name"},
		{"cut code", []string{"- Komut `go test ./...` her birleştirmeden önce çalışır mutlaka"}, "Komut `go test` her birleştirmeden önce çalışır", "code"},
		{"lost most", []string{"- Kullanıcı kahve çay su ayran limonata şerbet sever"}, "Kullanıcı kahve sever", "lost"},
		{"not shorter", []string{"- Kullanıcı kısa özet ister"}, "Kullanıcı kısa özet ister", "length"},
		{"two rows", []string{"- Kullanıcı kısa özet ister", "- Kullanıcı sade açıklama ister"}, "Kullanıcı kısa özet\nsade açıklama ister", "control"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines := mergeLines(strings.Join(tc.old, "\n"), nil)
			m := rawMerge{Text: tc.text}
			for _, l := range lines {
				if l.Locked {
					t.Fatalf("locked: %q", l.Text)
				}
				m.Lines = append(m.Lines, l.N)
			}
			_, text, reason := checkMerge(lines, m, map[int]bool{})
			if reason != tc.want {
				t.Fatalf("reason = %q, want %q", reason, tc.want)
			}
			if reason == "" && text != "- "+tc.text {
				t.Fatalf("text = %q", text)
			}
		})
	}
}

func TestLinesThatMustNotBeMergedAreLocked(t *testing.T) {
	content := strings.Join([]string{
		"# Notlar", "- serbest satır burada", "- ASLA canlı sunucuya dokunma", "- SAKIN silme", "- You must not push", "- Deploy often, don't skip validation", "- Deploy often, don’t skip checks",
		"- üst satır", "  - alt satır", "- iki kez", "- iki kez", "- geri alınan", "## Diğer", "- öbür bölüm satırı",
	}, "\n")
	lines := mergeLines(content, map[string]bool{mergeKey("- geri alınan"): true})
	var free []string
	for _, l := range lines {
		if !l.Locked {
			free = append(free, l.Text)
		}
	}
	if strings.Join(free, "|") != "- serbest satır burada|- öbür bölüm satırı" {
		t.Fatalf("free = %q", free)
	}
	if _, _, reason := checkMerge(lines, rawMerge{Lines: []int{1, len(lines)}, Text: "serbest satır burada"}, map[int]bool{}); reason != "section" {
		t.Fatalf("reason = %q", reason)
	}
}

const (
	mergeA = "- Kullanıcı kısa özet ister"
	mergeB = "- Kullanıcı sade açıklama ister"
	mergeN = "- Kullanıcı kısa özet, sade açıklama ister"
)

// fill seeds MEMORY.md to about 90 percent with a and b around the filler.
func (r *rig) fill() string {
	r.t.Helper()
	content := mergeA + "\n- " + strings.Repeat("d", memory.BudgetMemory*88/100) + "\n" + mergeB
	if _, err := r.mem.ApplyIn(r.be.view, memory.LayerShared, memory.FileMemory, memory.Edit{Action: memory.ActionWrite, Content: content}); err != nil {
		r.t.Fatal(err)
	}
	return r.read(memory.Scope{Layer: memory.LayerShared}, memory.FileMemory)
}

func mergeAnswer(text string, lines ...int) string {
	b, _ := json.Marshal(map[string]any{"merges": []rawMerge{{Lines: lines, Text: text}}})
	return string(b)
}

func TestANearlyFullFileIsMergedLoggedAndUndone(t *testing.T) {
	r := newRig(t)
	before := r.fill()
	r.be.answer = mergeAnswer(strings.TrimPrefix(mergeN, "- "), 1, 3)
	r.runReview()
	sc := memory.Scope{Layer: memory.LayerShared}
	if got := r.read(sc, memory.FileMemory); lineCount(got, mergeN) != 1 || lineCount(got, mergeA)+lineCount(got, mergeB) != 0 {
		t.Fatal("not merged")
	}
	recs, err := r.svc.changes.list()
	if err != nil || len(recs) != 1 || recs[0].Action != ActionMerge || recs[0].Old != mergeA+"\n"+mergeB || recs[0].New != mergeN {
		t.Fatalf("records = %+v, %v", recs, err)
	}
	if _, _, n := r.be.counts(); n != 2 {
		t.Fatalf("model calls = %d, want the merge and the review", n)
	}
	r.svc.mu.Lock()
	runs := len(r.svc.state.Runs)
	r.svc.mu.Unlock()
	if runs != 2 {
		t.Fatalf("runs counted = %d, want 2", runs)
	}
	if err := r.svc.changes.undo(r.mem, recs[0].ID); err != nil {
		t.Fatal(err)
	}
	got := r.read(sc, memory.FileMemory)
	if lineCount(got, mergeA) != 1 || lineCount(got, mergeB) != 1 || lineCount(got, mergeN) != 0 || len(got) != len(before) {
		t.Fatal("undo did not bring the lines back")
	}
	// The person said no: the same lines are not merged again.
	r.clock.Advance(25 * time.Hour)
	r.runReview()
	if got := r.read(sc, memory.FileMemory); lineCount(got, mergeN) != 0 {
		t.Fatal("an undone merge came back")
	}
}

func TestAMergeIsTriedOnceADayAndNotOnAnUnchangedFile(t *testing.T) {
	r := newRig(t)
	r.fill()
	calls := func() int { _, _, n := r.be.counts(); return n }
	r.be.answer = `{"merges":[]}`
	r.runReview()
	if calls() != 2 {
		t.Fatalf("calls = %d", calls())
	}
	r.clock.Advance(25 * time.Hour)
	n := calls()
	r.runReview()
	if calls() != n+1 {
		t.Fatalf("an unchanged file was tried again: %d calls", calls()-n)
	}
}

func TestAFileWithRoomIsNotMerged(t *testing.T) {
	r := newRig(t)
	r.seed(memory.FileMemory, mergeA, mergeB)
	r.runReview()
	if _, _, n := r.be.counts(); n != 1 {
		t.Fatalf("calls = %d", n)
	}
}

func TestAMergeOverAChangedFileOrAReadOnlyPolicyWritesNothing(t *testing.T) {
	for name, meddle := range map[string]func(r *rig){
		"line changed": func(r *rig) {
			if _, err := r.mem.ApplyIn(memory.View{AgentID: "a1", ProjectID: 7}, memory.LayerShared, memory.FileMemory, memory.Edit{Action: memory.ActionRemove, OldText: mergeB}); err != nil {
				r.t.Fatal(err)
			}
		},
		"read only": func(r *rig) {
			r.be.mu.Lock()
			r.be.view.ReadOnly = true
			r.be.mu.Unlock()
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.fill()
			r.be.answer = mergeAnswer(strings.TrimPrefix(mergeN, "- "), 1, 3)
			r.be.block = make(chan struct{})
			done := make(chan struct{})
			go func() { r.runReview(); close(done) }()
			r.waitFor("the merge call", func() bool { _, _, n := r.be.counts(); return n == 1 })
			meddle(r)
			close(r.be.block)
			<-done
			if got := r.read(memory.Scope{Layer: memory.LayerShared}, memory.FileMemory); lineCount(got, mergeN) != 0 || lineCount(got, mergeA) != 1 {
				t.Fatal("written")
			}
		})
	}
}

func TestUndoOfAMergeRefusesAChangedLine(t *testing.T) {
	r := newRig(t)
	r.fill()
	r.be.answer = mergeAnswer(strings.TrimPrefix(mergeN, "- "), 1, 3)
	r.runReview()
	recs, _ := r.svc.changes.list()
	if len(recs) != 1 {
		t.Fatalf("records = %d", len(recs))
	}
	if _, err := r.mem.ApplyIn(r.be.view, memory.LayerShared, memory.FileMemory, memory.Edit{Action: memory.ActionReplace, OldText: mergeN, NewText: "- başka"}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.changes.undo(r.mem, recs[0].ID); err != ErrChanged {
		t.Fatalf("err = %v", err)
	}
}

func TestACrashDuringAMergeIsSettled(t *testing.T) {
	r := newRig(t)
	r.fill()
	if _, err := r.svc.changes.begin(Record{Layer: "shared", File: "MEMORY", Action: ActionMerge, Old: mergeA + "\n" + mergeB, New: mergeN}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.changes.reconcile(r.mem); err != nil {
		t.Fatal(err)
	}
	if recs, _ := r.svc.changes.list(); len(recs) != 0 {
		t.Fatalf("an unwritten merge counts as applied: %+v", recs)
	}
}

func TestAMergeLeavesPlaceForTheReviewUnderTheDailyCap(t *testing.T) {
	r := newRig(t)
	r.fill()
	r.svc.mu.Lock()
	for i := 0; i < DailyCap-1; i++ {
		r.svc.state.Runs = append(r.svc.state.Runs, r.clock.Now())
	}
	r.svc.mu.Unlock()
	r.runReview()
	if _, _, n := r.be.counts(); n != 1 {
		t.Fatalf("calls = %d, want only the review", n)
	}
}

func TestSwapLinesKeepsTheRowEnds(t *testing.T) {
	got, ok := swapLines("a\r\nb\r\nc\r\n", []string{"a", "c"}, []string{"ac"})
	if !ok || got != "ac\r\nb\r\n" {
		t.Fatalf("%q %v", got, ok)
	}
}
