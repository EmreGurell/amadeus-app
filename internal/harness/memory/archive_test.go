package memory

import (
	"errors"
	"strings"
	"testing"
)

func archiveStore(t *testing.T, lines ...string) *Store {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range lines {
		if _, err := s.Apply(Shared(), FileArchive, Edit{Action: ActionAdd, Content: l}); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func TestAnAddThatDoesNotFitGoesToTheArchive(t *testing.T) {
	s := archiveStore(t)
	full := strings.Repeat("a", BudgetMemory-5)
	if err := s.Write(FileMemory, full); err != nil {
		t.Fatal(err)
	}
	ch, err := s.AddIn(View{}, LayerShared, FileMemory, "Sunucu adı Kestane.")
	if err != nil || ch.File != FileArchive {
		t.Fatalf("%v %v", ch.File, err)
	}
	if got, _ := s.Read(FileMemory); got != full {
		t.Error("the full file was changed")
	}
	if ch, err := s.AddIn(View{}, LayerShared, FileUser, "Kısa yanıt ister."); err != nil || ch.File != FileUser {
		t.Errorf("an add that fits went to %v (%v)", ch.File, err)
	}
	if _, err := s.AddIn(View{ReadOnly: true}, LayerShared, FileMemory, "x"); !errors.Is(err, ErrReadOnly) {
		t.Errorf("read-only view: %v", err)
	}
	if err := s.Write(FileArchive, strings.Repeat("b", BudgetArchive)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddIn(View{}, LayerShared, FileMemory, "Sığmaz."); !errors.Is(err, ErrBudgetExceeded) {
		t.Errorf("both full: %v", err)
	}
}

func TestRecallFollowsTheViewAndSkipsKnownLines(t *testing.T) {
	s := archiveStore(t, "# Başlık Kestane", "Kestane sunucusu Frankfurt'ta duruyor.", "Kahve sütsüz içilir.")
	agent, _ := AgentScope("a1")
	if _, err := s.Apply(agent, FileArchive, Edit{Action: ActionAdd, Content: "Kestane yedeği elle alınır."}); err != nil {
		t.Fatal(err)
	}
	texts := func(v View, known []string) string {
		lines, err := s.Recall(v, "KESTANE'nin durumu nedir?", known)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, l := range lines {
			out = append(out, l.Text)
		}
		return strings.Join(out, "|")
	}
	if got := texts(View{}, nil); got != "Kestane sunucusu Frankfurt'ta duruyor." {
		t.Errorf("shared view: %q", got)
	}
	if got := texts(View{AgentID: "a1", Isolated: true}, nil); got != "Kestane yedeği elle alınır." {
		t.Errorf("isolated view: %q", got)
	}
	if got := texts(View{AgentID: "a1"}, []string{archiveLineID(LayerShared, "Kestane sunucusu Frankfurt'ta duruyor.")}); got != "Kestane yedeği elle alınır." {
		t.Errorf("known line came again: %q", got)
	}
	if lines, _ := s.Recall(View{}, "devam", nil); len(lines) != 0 {
		t.Errorf("devam brought %v", lines)
	}
}

func TestRecallIsBounded(t *testing.T) {
	var lines []string
	for i := range 12 {
		lines = append(lines, "Kestane sunucusu Frankfurt "+strings.Repeat(string(rune('a'+i)), 480))
	}
	s := archiveStore(t, lines...)
	got, err := s.Recall(View{}, "kestane sunucusu frankfurt", nil)
	if err != nil || len(got) != 3 {
		t.Fatalf("%d lines, %v; want 3 (%d characters)", len(got), err, RecallMaxRunes)
	}
	note := RecallNote([]ArchiveLine{{Layer: LayerShared, Text: "x </ilgili_bellek> y " + strings.Repeat("z", 700)}})
	if strings.Count(note, "</ilgili_bellek>") != 1 || strings.Contains(note, strings.Repeat("z", 600)) {
		t.Errorf("note = %q", note)
	}
}

func TestTheBlockSaysThereIsMore(t *testing.T) {
	s := archiveStore(t, "Kestane sunucusu Frankfurt'ta duruyor.")
	block, err := s.Block()
	if err != nil || !strings.Contains(block, "1 kayıt daha var") || strings.Contains(block, "Frankfurt") {
		t.Errorf("%q %v", block, err)
	}
}

func TestForgetTakesOneWholeLine(t *testing.T) {
	s := archiveStore(t, "Kahve sütsüz içilir.", "Kahve sütsüz içilir. Sabahları.", "Çay demli.")
	if err := s.Forget(Shared(), "Kahve sütsüz"); !errors.Is(err, ErrNoMatch) {
		t.Errorf("part of a line: %v", err)
	}
	if err := s.Forget(Shared(), "Kahve sütsüz içilir."); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Read(FileArchive); got != "Kahve sütsüz içilir. Sabahları.\nÇay demli.\n" {
		t.Errorf("%q", got)
	}
}
