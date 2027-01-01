package memoryreview

import (
	"encoding/json"
	"errors"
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

// fillMoves seeds shared MEMORY.md nearly full with three lines of its own.
func (r *rig) fillMoves(lines ...string) string {
	r.t.Helper()
	content := strings.Join(lines, "\n") + "\n- " + strings.Repeat("d", memory.BudgetMemory*88/100) + "\n"
	if err := r.mem.Write(memory.FileMemory, content); err != nil {
		r.t.Fatal(err)
	}
	return content
}

const moveLine = "- Kestane sunucusu Frankfurt'ta duruyor, yedeği elle alınır"

func TestALineIsMovedToTheLongTermMemoryAndBack(t *testing.T) {
	r := newRig(t)
	before := r.fillMoves("- ASLA canlı sunucuya dokunma", moveLine, "- Çay demli içilir her zaman")
	// The prohibition, a number that is no line and a repeat are all refused.
	r.be.answer = `{"merges":[],"moves":[1,9,2,2]}`
	r.runReview()
	if got := r.read(memory.Shared(), memory.FileMemory); got != strings.Replace(before, moveLine+"\n", "", 1) {
		t.Fatalf("MEMORY = %q", got[:200])
	}
	if got := r.read(memory.Shared(), memory.FileArchive); got != moveLine+"\n" {
		t.Fatalf("ARCHIVE = %q", got)
	}
	recs, err := r.svc.changes.list()
	if err != nil || len(recs) != 1 || recs[0].Action != ActionMove || recs[0].Old != moveLine {
		t.Fatalf("records = %+v, %v", recs, err)
	}
	if err := r.svc.Undo(recs[0].ID); err != nil {
		t.Fatal(err)
	}
	if got := r.read(memory.Shared(), memory.FileMemory); lineCount(got, moveLine) != 1 {
		t.Fatal("the line did not come back")
	}
	if got := r.read(memory.Shared(), memory.FileArchive); strings.TrimSpace(got) != "" {
		t.Fatalf("ARCHIVE after undo = %q", got)
	}
	r.clock.Advance(mergeEvery + time.Hour)
	r.be.answer = `{"merges":[],"moves":[2,3,4]}`
	r.runReview()
	if got := r.read(memory.Shared(), memory.FileMemory); lineCount(got, moveLine) != 1 {
		t.Fatal("a move that was undone was made again")
	}
}

func TestMovesStopAtTheGoalAndNeverTouchTheProfile(t *testing.T) {
	r := newRig(t)
	long := "- " + strings.Repeat("e", memory.BudgetMemory*21/100)
	if err := r.mem.Write(memory.FileMemory, strings.Join([]string{long, strings.ReplaceAll(long, "e", "f"), strings.ReplaceAll(long, "e", "g"), strings.ReplaceAll(long, "e", "h"), moveLine}, "\n")); err != nil {
		t.Fatal(err)
	}
	r.be.answer = `{"merges":[],"moves":[1,2,3,4,5]}`
	r.runReview()
	if got := r.read(memory.Shared(), memory.FileMemory); lineCount(got, moveLine) != 1 || lineCount(got, long) != 0 {
		t.Fatal("moved past the goal, or nothing")
	}

	r = newRig(t)
	profile := moveLine + "\n- " + strings.Repeat("d", memory.BudgetUser*88/100)
	if err := r.mem.Write(memory.FileUser, profile); err != nil {
		t.Fatal(err)
	}
	r.be.answer = `{"merges":[],"moves":[1]}`
	r.runReview()
	if got := r.read(memory.Shared(), memory.FileUser); got != profile {
		t.Fatal("a profile line was moved")
	}
	if strings.Contains(tidyPrompt(false), "moves") || strings.Contains(tidyPrompt(true)+tidyPrompt(false), "{{") {
		t.Fatal("prompt")
	}
}

// A file tried by the version that could only merge is looked at once more.
func TestAFileTriedBeforeMovesExistedIsTriedAgain(t *testing.T) {
	r := newRig(t)
	content := r.fillMoves(moveLine)
	if err := writeJSONAtomic(r.dir, mergeFile, mergeState{Files: map[string]mergeMark{"shared/MEMORY": {At: r.clock.Now(), Digest: memory.Digest(content)}}}); err != nil {
		t.Fatal(err)
	}
	r.be.answer = `{"merges":[],"moves":[1]}`
	r.runReview()
	if got := r.read(memory.Shared(), memory.FileArchive); lineCount(got, moveLine) != 1 {
		t.Fatal("not tried again")
	}
}

func TestACrashDuringAMoveIsSettled(t *testing.T) {
	for _, gone := range []bool{false, true} {
		r := newRig(t)
		content := moveLine + "\n- öbür\n"
		want := StatusDropped
		if gone {
			content, want = "- öbür\n", StatusApplied
		}
		if err := r.mem.Write(memory.FileMemory, content); err != nil {
			t.Fatal(err)
		}
		// The long-term memory got its copy; the crash came before or after the
		// line left MEMORY.md.
		if err := r.mem.Write(memory.FileArchive, moveLine+"\n"); err != nil {
			t.Fatal(err)
		}
		id, err := r.svc.changes.begin(Record{Layer: "shared", File: "MEMORY", Action: ActionMove, Old: moveLine})
		if err != nil {
			t.Fatal(err)
		}
		r.restart()
		if rec, err := r.svc.changes.get(id); err != nil || rec.Status != want {
			t.Errorf("gone=%v: %+v %v", gone, rec, err)
		}
		if n := lineCount(r.read(memory.Shared(), memory.FileMemory)+r.read(memory.Shared(), memory.FileArchive), moveLine); n != 1 {
			t.Errorf("gone=%v: the line stands %d times", gone, n)
		}
	}
}

func TestALineTheLongTermMemoryHasStaysWhereItIs(t *testing.T) {
	r := newRig(t)
	content := r.fillMoves(moveLine)
	if err := r.mem.Write(memory.FileArchive, moveLine+"\n"); err != nil {
		t.Fatal(err)
	}
	r.be.answer = `{"merges":[],"moves":[1]}`
	r.runReview()
	if r.read(memory.Shared(), memory.FileMemory) != content || r.read(memory.Shared(), memory.FileArchive) != moveLine+"\n" {
		t.Fatal("moved")
	}
}

func TestStandingRulesDoNotMove(t *testing.T) {
	for line, want := range map[string]bool{
		"- Always answer in Turkish": true, "- Answer in Turkish": true, "- Her zaman testleri çalıştır": true, "- Kullanıcı kısa özet ister": true,
		"- Yanıtlar Türkçe olsun": true, "- Yedeği mutlaka elle al": true, moveLine: false, "- Lale Market 12 Kasım'da yayınlandı": false,
	} {
		if general(line) != want {
			t.Errorf("%q: %v", line, !want)
		}
	}
	r := newRig(t)
	content := r.fillMoves("- Yanıtlar Türkçe olsun, gereksiz söz olmasın")
	r.be.answer = `{"merges":[],"moves":[1]}`
	r.runReview()
	if r.read(memory.Shared(), memory.FileMemory) != content {
		t.Fatal("a standing rule was moved")
	}
}

func TestAnUndoOfAMoveCanBeFinishedLater(t *testing.T) {
	r := newRig(t)
	r.fillMoves(moveLine)
	r.be.answer = `{"merges":[],"moves":[1]}`
	r.runReview()
	recs, _ := r.svc.changes.list()
	if len(recs) != 1 {
		t.Fatalf("%+v", recs)
	}
	// The first undo put the line back and stopped there.
	if _, err := r.mem.Apply(memory.Shared(), memory.FileMemory, memory.Edit{Action: memory.ActionAdd, Content: moveLine}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Undo(recs[0].ID); err != nil {
		t.Fatal(err)
	}
	if n := lineCount(r.read(memory.Shared(), memory.FileMemory), moveLine); n != 1 || strings.TrimSpace(r.read(memory.Shared(), memory.FileArchive)) != "" {
		t.Fatalf("MEMORY has it %d times, ARCHIVE = %q", n, r.read(memory.Shared(), memory.FileArchive))
	}
}

// stuckArchive cannot take a line out of the long-term memory.
type stuckArchive struct{ Memory }

func (stuckArchive) Forget(memory.Scope, string) error { return errors.New("busy") }

func TestAHalfMoveThatCannotBeClearedStaysPending(t *testing.T) {
	r := newRig(t)
	r.fillMoves(moveLine)
	if err := r.mem.Write(memory.FileArchive, moveLine+"\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.changes.begin(Record{Layer: "shared", File: "MEMORY", Action: ActionMove, Old: moveLine}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.changes.reconcile(stuckArchive{r.mem}); err == nil {
		t.Fatal("no error")
	}
	if got := r.svc.changes.body.Records[0].Status; got != StatusPending {
		t.Fatalf("status %q", got)
	}
	if err := r.svc.changes.reconcile(r.mem); err != nil {
		t.Fatal(err)
	}
	if got := r.svc.changes.body.Records[0].Status; got != StatusDropped || strings.TrimSpace(r.read(memory.Shared(), memory.FileArchive)) != "" {
		t.Fatalf("status %q", got)
	}
}
