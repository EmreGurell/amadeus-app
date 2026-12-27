package main

import (
	"strings"
	"testing"

	"amadeus/internal/router"
)

// /sıkıştır (H2.7a) compacts the carried conversation outside a turn: one
// summary request, the two event lines, a closing note; the next turn
// continues from the compacted conversation. With nothing to compact it says
// so and asks no model.
func TestChatCompactCommand(t *testing.T) {
	fake := &fakeOllama{turns: []string{
		finalTurn(strings.Repeat("uzun cevap ", 300)),
		finalTurn("ÖZET: kullanıcı uzun bir soru sordu"),
		finalTurn("devam ettim"),
	}}
	env := newChatEnv(t, fake.start(t))

	input := "/sıkıştır\n" + strings.Repeat("uzun soru ", 300) + "\n/compact\nikinci soru\n/çık\n"
	out, _, err := env.run(t, input)
	if err != nil {
		t.Fatalf("runChat: %v", err)
	}
	for _, want := range []string{
		"sıkıştırılacak bir konuşma yok",
		"⋯ bağlam sıkıştırılıyor (elle)",
		"✓ bağlam sıkıştırıldı (elle)",
		"· konuşma sıkıştırıldı (özet): 2 → 2 mesaj",
		"devam ettim",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("çıktı %q içermiyor:\n%s", want, out)
		}
	}
	if fake.calls != 3 {
		t.Errorf("modele %d istek gitti, want 3 (tur, özet, tur)", fake.calls)
	}
}

func TestChatHelpListsCompact(t *testing.T) {
	env := newChatEnv(t, (&fakeOllama{}).start(t))
	out, _, err := env.run(t, "/yardım\n/çık\n")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "/sıkıştır") {
		t.Errorf("/yardım /sıkıştır'ı listelemiyor:\n%s", out)
	}
}

func TestRendererShowsCompaction(t *testing.T) {
	got := render(
		router.StreamEvent{Type: "text", Delta: "yarım"},
		router.StreamEvent{Type: "compacting", CompactTrigger: "auto"},
		router.StreamEvent{Type: "compact", CompactTrigger: "auto", PreTokens: 161000},
		router.StreamEvent{Type: "compact", CompactTrigger: "manual", PreTokens: 900, PostTokens: 300},
		router.StreamEvent{Type: "compact"},
	)
	want := "yarım\n⋯ bağlam sıkıştırılıyor\n✓ bağlam sıkıştırıldı: önce 161000 token\n" +
		"✓ bağlam sıkıştırıldı (elle): 900 → 300 token\n✓ bağlam sıkıştırıldı\n"
	if got != want {
		t.Errorf("çıktı =\n%q\nwant\n%q", got, want)
	}
}
