package main

import (
	"encoding/json"
	"strings"
	"testing"

	"amadeus/internal/router"
)

func render(events ...router.StreamEvent) string {
	var out strings.Builder
	r := newRenderer(&out, &style{})
	for _, e := range events {
		r.Event(e)
	}
	r.Line()
	return out.String()
}

func TestRendererStreamsTextVerbatim(t *testing.T) {
	got := render(
		router.StreamEvent{Type: "text", Delta: "mer"},
		router.StreamEvent{Type: "text", Delta: "haba"},
	)
	if got != "merhaba\n" {
		t.Errorf("çıktı = %q", got)
	}
}

// A tool card arriving mid-sentence must not be glued onto the end of a text
// delta - the transcript becomes unreadable exactly when something happened.
func TestRendererBreaksTheLineBeforeAToolCard(t *testing.T) {
	got := render(
		router.StreamEvent{Type: "text", Delta: "bakıyorum"},
		router.StreamEvent{Type: "tool_use", Tool: "Read", Input: json.RawMessage(`{"path":"a.txt"}`)},
	)
	lines := strings.Split(strings.TrimRight(got, "\n"), "\n")
	if lines[0] != "bakıyorum" {
		t.Fatalf("ilk satır = %q", lines[0])
	}
	if !strings.Contains(lines[1], "Read") {
		t.Errorf("araç kartı ayrı satırda değil: %q", lines[1])
	}
}

func TestRendererShowsToolInputAndResult(t *testing.T) {
	got := render(
		router.StreamEvent{Type: "tool_use", Tool: "Bash", Input: json.RawMessage(`{"command":"go test ./..."}`)},
		router.StreamEvent{Type: "tool_result", Tool: "Bash", Output: "ok\nPASS"},
	)
	for _, want := range []string{"Bash", "go test ./...", "ok", "PASS"} {
		if !strings.Contains(got, want) {
			t.Errorf("çıktı %q içermiyor:\n%s", want, got)
		}
	}
}

// The model gets the full result (its own tool cap applies); the reader gets a
// bounded view plus a count of what was left out. Truncating for the reader is
// not the same as truncating for the model.
func TestRendererClipsALongResultAndSaysHowMuch(t *testing.T) {
	long := strings.Repeat("satır\n", 400)
	got := render(router.StreamEvent{Type: "tool_result", Tool: "Grep", Output: long})

	if len(got) > 2000 {
		t.Errorf("uzun çıktı kırpılmadı (%d karakter)", len(got))
	}
	if !strings.Contains(got, "karakter daha") {
		t.Errorf("kırpıldığı söylenmiyor:\n%s", got)
	}
}

func TestClipReportsNothingElidedForShortOutput(t *testing.T) {
	body, elided := clip("kısa")
	if body != "kısa" || elided != 0 {
		t.Errorf("clip = %q,%d", body, elided)
	}
	if body, elided := clip(""); body != "" || elided != 0 {
		t.Errorf("clip(\"\") = %q,%d", body, elided)
	}
}

func TestRendererMarksErrors(t *testing.T) {
	got := render(router.StreamEvent{Type: "error", Message: "hesap kotası doldu"})
	if !strings.Contains(got, "hata: hesap kotası doldu") {
		t.Errorf("çıktı = %q", got)
	}
}

// "done" carries a subset of what RunResult reports (no turn or tool counts),
// so rendering it here would print the same turn twice with different numbers.
func TestRendererLeavesTheDoneSummaryToTheCaller(t *testing.T) {
	got := render(router.StreamEvent{Type: "done", InputTokens: 10, OutputTokens: 5})
	if strings.Contains(got, "10") || strings.Contains(got, "token") {
		t.Errorf("done event'i çizildi: %q", got)
	}
}

func TestRendererIgnoresUnknownEventTypes(t *testing.T) {
	if got := render(router.StreamEvent{Type: "gelecekte-eklenen", Delta: "x"}); strings.TrimSpace(got) != "" {
		t.Errorf("bilinmeyen tip çizildi: %q", got)
	}
}

func TestSummarizeInputTruncatesAndFlattens(t *testing.T) {
	if got := summarizeInput(nil); got != "" {
		t.Errorf("boş girdi = %q", got)
	}
	if got := summarizeInput(json.RawMessage("{\"a\":\"b\\nc\"}")); strings.Contains(got, "\n") {
		t.Errorf("satır sonu düzleştirilmedi: %q", got)
	}
	long := json.RawMessage(`{"content":"` + strings.Repeat("x", 500) + `"}`)
	if got := summarizeInput(long); len(got) > 200 || !strings.HasSuffix(got, "…") {
		t.Errorf("uzun girdi kırpılmadı (%d karakter)", len(got))
	}
}

// Piping the transcript into a file must produce plain text: escape codes in
// something someone greps later are noise.
func TestStyleIsOffForNonTerminalOutput(t *testing.T) {
	var buf strings.Builder
	st := newStyle(&buf, false)
	if st.on {
		t.Fatal("terminal olmayan çıktı için renk açık")
	}
	if got := st.err("hata"); got != "hata" {
		t.Errorf("renk kodu sızdı: %q", got)
	}
}

func TestStyleCanBeDisabledExplicitly(t *testing.T) {
	if st := newStyle(nil, true); st.on {
		t.Error("-no-color yok sayıldı")
	}
	if got := (&style{on: true}).dim("x"); !strings.Contains(got, ansiDim) {
		t.Errorf("renk açıkken kod uygulanmadı: %q", got)
	}
}

// Measured live against qwen3:8b (2026-09-02): reasoning arrives one TOKEN per
// event. A line per delta produced a column of single words - the same content,
// unreadable. Deltas have to flow into one block.
func TestRendererFlowsThinkingTokensIntoOneBlock(t *testing.T) {
	got := render(
		router.StreamEvent{Type: "thinking", Delta: "Dosyayı"},
		router.StreamEvent{Type: "thinking", Delta: " okumam"},
		router.StreamEvent{Type: "thinking", Delta: " gerek"},
	)

	lines := strings.Split(strings.TrimRight(got, "\n"), "\n")
	if len(lines) != 1 {
		t.Fatalf("düşünme %d satıra bölündü, want 1:\n%s", len(lines), got)
	}
	if !strings.Contains(lines[0], "Dosyayı okumam gerek") {
		t.Errorf("satır = %q", lines[0])
	}
}

// The answer must not continue the dimmed reasoning paragraph.
func TestRendererClosesThinkingBeforeTheAnswer(t *testing.T) {
	got := render(
		router.StreamEvent{Type: "thinking", Delta: "düşünüyorum"},
		router.StreamEvent{Type: "text", Delta: "cevap"},
	)
	lines := strings.Split(strings.TrimRight(got, "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("satır sayısı = %d, want 2:\n%s", len(lines), got)
	}
	if !strings.Contains(lines[0], "düşünüyorum") || lines[1] != "cevap" {
		t.Errorf("satırlar = %q", lines)
	}
}

// A newline inside a reasoning delta keeps the block's prefix, so the second
// paragraph is still visibly reasoning and not the model's answer.
func TestRendererKeepsThePrefixAcrossThinkingNewlines(t *testing.T) {
	got := render(router.StreamEvent{Type: "thinking", Delta: "bir\niki"})
	for _, line := range strings.Split(strings.TrimRight(got, "\n"), "\n") {
		if !strings.HasPrefix(line, "  · ") {
			t.Errorf("satır düşünme önekini taşımıyor: %q", line)
		}
	}
}

func TestRendererIgnoresEmptyThinkingDeltas(t *testing.T) {
	// Claude's thinking delta arrives empty in practice (Amadeus#19 finding);
	// it must not open a block that never gets content.
	if got := render(router.StreamEvent{Type: "thinking", Delta: ""}); strings.TrimSpace(got) != "" {
		t.Errorf("boş düşünme çizildi: %q", got)
	}
}

// H2.10: a resend after a transient provider failure gets its own line, so
// the half answer above it reads as discarded rather than glued to the
// resend's text.
func TestRendererSeparatesARetriedRequest(t *testing.T) {
	got := render(
		router.StreamEvent{Type: "text", Delta: "yarım"},
		router.StreamEvent{Type: "provider_retry", Message: "sağlayıcı hatası (stream_read), yeniden deneniyor (2/5)", Attempt: 2, MaxAttempts: 5},
		router.StreamEvent{Type: "text", Delta: "tam"},
	)
	want := "yarım\n↻ sağlayıcı hatası (stream_read), yeniden deneniyor (2/5) - üstteki yarım yanıt geçersiz\ntam\n"
	if got != want {
		t.Errorf("çıktı = %q, want %q", got, want)
	}
}

// A parallel batch (H2.6) opens all its cards before the first result comes
// back. Each result must be readable as belonging to its own call: the one
// right under its card as before, the others under a repeated label.
func TestRendererAttributesBatchResultsToTheirCards(t *testing.T) {
	got := render(
		router.StreamEvent{Type: "tool_use", Tool: "Read", CallID: "c1", Input: json.RawMessage(`{"path":"a.txt"}`)},
		router.StreamEvent{Type: "tool_use", Tool: "Read", CallID: "c2", Input: json.RawMessage(`{"path":"b.txt"}`)},
		router.StreamEvent{Type: "tool_result", Tool: "Read", CallID: "c1", Output: "A-ICERIK"},
		router.StreamEvent{Type: "tool_result", Tool: "Read", CallID: "c2", Output: "B-ICERIK"},
	)
	lines := strings.Split(strings.TrimRight(got, "\n"), "\n")
	at := func(want string) int {
		for i, l := range lines {
			if strings.Contains(l, want) {
				return i
			}
		}
		t.Fatalf("çıktıda %q yok:\n%s", want, got)
		return -1
	}
	// A's result is introduced by a label naming a.txt, B's by one naming b.txt.
	a, b := at("A-ICERIK"), at("B-ICERIK")
	if !strings.Contains(lines[a-1], "↳ Read") || !strings.Contains(lines[a-1], "a.txt") {
		t.Errorf("A sonucunun üstündeki satır a.txt çağrısını göstermiyor: %q\n%s", lines[a-1], got)
	}
	if !strings.Contains(lines[b-1], "↳ Read") || !strings.Contains(lines[b-1], "b.txt") {
		t.Errorf("B sonucunun üstündeki satır b.txt çağrısını göstermiyor: %q\n%s", lines[b-1], got)
	}
}

// One call at a time renders exactly as before: no repeated label.
func TestRendererSequentialCallsHaveNoRepeatedLabel(t *testing.T) {
	got := render(
		router.StreamEvent{Type: "tool_use", Tool: "Read", CallID: "c1", Input: json.RawMessage(`{"path":"a.txt"}`)},
		router.StreamEvent{Type: "tool_result", Tool: "Read", CallID: "c1", Output: "A"},
		router.StreamEvent{Type: "tool_use", Tool: "Read", CallID: "c2", Input: json.RawMessage(`{"path":"b.txt"}`)},
		router.StreamEvent{Type: "tool_result", Tool: "Read", CallID: "c2", Output: "B"},
	)
	if strings.Contains(got, "↳") {
		t.Errorf("sıralı çağrıda tekrar etiketi çıktı:\n%s", got)
	}
}

// A message that joined the running turn (H2.8a) is one line after whatever
// the assistant had printed: newlines folded, long text clipped.
func TestRendererShowsAMidTurnUserMessageOnOneLine(t *testing.T) {
	got := render(
		router.StreamEvent{Type: "text", Delta: "testleri koşuyorum"},
		router.StreamEvent{Type: "user_message", Delta: "dur,\nönce   lint", InputID: "cmd-1"},
		router.StreamEvent{Type: "text", Delta: "tamam"},
	)
	if got != "testleri koşuyorum\n› dur, önce lint\ntamam\n" {
		t.Fatalf("çıktı = %q", got)
	}
	long := render(router.StreamEvent{Type: "user_message", Delta: strings.Repeat("ş", 300)})
	if lines := strings.Split(strings.TrimRight(long, "\n"), "\n"); len(lines) != 1 || !strings.HasSuffix(lines[0], "…") || len([]rune(lines[0])) != 2+160+1 {
		t.Fatalf("uzun mesaj = %q", long)
	}
}
