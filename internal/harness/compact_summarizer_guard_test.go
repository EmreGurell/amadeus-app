package harness

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

// H3.2a fix 1: the summarizer's summary is used only when it is whole and
// small enough, and its failures are recorded without the provider's text.

// notEnoughConversation is a text-heavy stored conversation pruning barely
// shrinks, and the length of a session-model summary that makes it smaller
// but leaves it over the threshold (window 8 000, output reserve 1 000).
func notEnoughConversation(t *testing.T) ([]Message, int) {
	t.Helper()
	msgs := storedConversation(12, 200, 1500)
	for n := 1000; n <= 30_000; n += 1000 {
		text := strings.Repeat("m", n)
		reg, _ := bigRegistry(10, false)
		main := &ctxProvider{window: 8000, summary: func(int, ProviderRequest, func(ProviderEvent)) (ProviderResult, error) {
			return ProviderResult{StopReason: StopEndTurn, Content: text}, nil
		}}
		l := newLoop(t, main, reg, WithMaxTokens(1000), WithSystemPrompt("SYS"))
		cs := l.newContextState("s1", msgs)
		var usage RunResult
		out, err := l.compactMessages(context.Background(), RunRequest{SessionID: "s1"}, cs, l.systemPrompt(""), l.schemas(context.Background(), cs.window), msgs, CompactTriggerAuto, false, &usage)
		if err != nil {
			t.Fatal(err)
		}
		if out.stage == "summary" && !out.trimmed && out.after > out.threshold {
			return msgs, n
		}
	}
	t.Fatal("test setup: no summary length leaves the conversation over the threshold")
	return nil, 0
}

// runNotEnough compacts the conversation once (automatic trigger), the
// session's model answering mainText and, when sideText is not empty, a
// summarizer answering sideText first.
func runNotEnough(t *testing.T, msgs []Message, mainText, sideText string) ([]Message, error, []router.StreamEvent, []string, []string) {
	t.Helper()
	reg, _ := bigRegistry(10, false)
	main := &ctxProvider{window: 8000, summary: func(int, ProviderRequest, func(ProviderEvent)) (ProviderResult, error) {
		return ProviderResult{StopReason: StopEndTurn, Content: mainText}, nil
	}}
	opts := []Option{WithMaxTokens(1000), WithSystemPrompt("SYS")}
	var side *namedProvider
	if sideText != "" {
		side = &namedProvider{name: "side", ctxProvider: &ctxProvider{keepUsage: true,
			summary: func(_ int, req ProviderRequest, _ func(ProviderEvent)) (ProviderResult, error) {
				return ProviderResult{StopReason: StopEndTurn, Content: sideText, InputTokens: realTokens(req)}, nil
			}}}
		opts = append(opts, WithSummarizer(Summarizer{Provider: side, Model: "side-m", AccountID: "side-acct",
			ContextWindow: func() int { return 1_000_000 }}))
	}
	l := newLoop(t, main, reg, opts...)
	cs := l.newContextState("s1", msgs)
	var usage RunResult
	var events []router.StreamEvent
	out, err := l.runCompaction(context.Background(), RunRequest{SessionID: "s1", AccountID: "main-acct"}, cs,
		l.systemPrompt(""), l.schemas(context.Background(), cs.window), msgs, CompactTriggerAuto, false, &usage, collect(&events))
	_, mainKinds := main.snapshot()
	var sideKinds []string
	if side != nil {
		_, sideKinds = side.snapshot()
	}
	return out, err, events, mainKinds, sideKinds
}

// A summarizer's summary that shrinks the conversation but leaves it over
// the threshold is refused: the conversation is left as it was and the
// session's model is asked; its shorter summary is the one in use and the
// turn carries on.
func TestSummarizerSummaryNotSmallEnoughFallsBack(t *testing.T) {
	msgs, n := notEnoughConversation(t)
	sideText := "YAN-UZUN " + strings.Repeat("y", n)
	out, err, events, mainKinds, sideKinds := runNotEnough(t, msgs, "ÖZET kısa: kullanıcı dosyaları inceletti.", sideText)
	if err != nil {
		t.Fatalf("runCompaction: %v", err)
	}
	if countKind(sideKinds, "summary") != 1 || countKind(mainKinds, "summary") != 1 {
		t.Fatalf("summary requests: side %v, main %v", sideKinds, mainKinds)
	}
	if !strings.Contains(out[0].Content, "ÖZET kısa") || !strings.Contains(out[0].Content, "Özeti asistan kendisi yazdı") {
		t.Fatalf("summary block: %.300q", out[0].Content)
	}
	for _, m := range out {
		if strings.Contains(m.Content, "YAN-UZUN") {
			t.Fatal("the refused summary is in the conversation")
		}
	}
	ce := compactEvents(events)
	if len(ce) != 1 || ce[0].CompactModel != "" || ce[0].CompactFallback != fallbackNotEnough {
		t.Fatalf("compact events = %+v", ce)
	}
}

// When the session's model cannot make it fit either, the outcome is exactly
// today's without a summarizer: the same context_full stop, the same
// conversation, the same compact event (but for the fallback reason).
func TestSummarizerAndSessionModelBothNotEnough(t *testing.T) {
	msgs, n := notEnoughConversation(t)
	mainText := strings.Repeat("m", n)
	want, wantErr, wantEvents, _, _ := runNotEnough(t, msgs, mainText, "")
	got, gotErr, gotEvents, mainKinds, sideKinds := runNotEnough(t, msgs, mainText, "YAN-UZUN "+strings.Repeat("y", n))
	if !errors.Is(wantErr, ErrContextFull) {
		t.Fatalf("test setup: without a summarizer the compaction must stop with context_full, got %v", wantErr)
	}
	if gotErr == nil || gotErr.Error() != wantErr.Error() {
		t.Fatalf("error = %v, want %v", gotErr, wantErr)
	}
	if countKind(sideKinds, "summary") != 1 || countKind(mainKinds, "summary") != 1 {
		t.Fatalf("summary requests: side %v, main %v", sideKinds, mainKinds)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal("conversation differs from the one without a summarizer")
	}
	gce, wce := compactEvents(gotEvents), compactEvents(wantEvents)
	if len(gce) != 1 || len(wce) != 1 || gce[0].CompactFallback != fallbackNotEnough {
		t.Fatalf("compact events = %+v, want one like %+v", gce, wce)
	}
	gce[0].CompactFallback = ""
	if !reflect.DeepEqual(gce[0], wce[0]) {
		t.Fatalf("compact event %+v, want %+v", gce[0], wce[0])
	}
}

// A manual compaction never stops a turn: any smaller summarizer summary is
// kept, over the threshold or not.
func TestManualCompactKeepsASmallerSummarizerSummary(t *testing.T) {
	msgs, n := notEnoughConversation(t)
	reg, _ := bigRegistry(10, false)
	main := &ctxProvider{window: 8000}
	side := &namedProvider{name: "side", ctxProvider: &ctxProvider{keepUsage: true,
		summary: func(_ int, req ProviderRequest, _ func(ProviderEvent)) (ProviderResult, error) {
			return ProviderResult{StopReason: StopEndTurn, Content: "YAN-UZUN " + strings.Repeat("y", n), InputTokens: realTokens(req)}, nil
		}}}
	l := newLoop(t, main, reg, WithMaxTokens(1000), WithSystemPrompt("SYS"),
		WithSummarizer(Summarizer{Provider: side, Model: "side-m", ContextWindow: func() int { return 1_000_000 }}))
	res, err := l.Compact(context.Background(), CompactRequest{SessionID: "s1", Messages: msgs}, nil)
	if err != nil || !res.Compacted || res.Stage != "summary" || !strings.Contains(res.Messages[0].Content, "YAN-UZUN") {
		t.Fatalf("Compact = %+v, %v", res.Note, err)
	}
	if _, kinds := main.snapshot(); len(kinds) != 0 {
		t.Fatalf("session model asked: %v", kinds)
	}
}

// respRecorder keeps requests and responses.
type respRecorder struct {
	mu    sync.Mutex
	recs  []RequestRecord
	resps map[string]ResponseRecord
}

func (r *respRecorder) RecordRequest(_ context.Context, rec RequestRecord) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recs = append(r.recs, rec)
	return fmt.Sprint(len(r.recs)), nil
}

func (r *respRecorder) RecordResponse(_ context.Context, id string, rec ResponseRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.resps == nil {
		r.resps = map[string]ResponseRecord{}
	}
	r.resps[id] = rec
	return nil
}

// The summarizer's provider text - which may echo the conversation or a URL -
// reaches neither the log, nor its receipt line, nor the request log, nor the
// compact event; its class and HTTP status do. The session's own requests
// are recorded as they always were.
func TestSummarizerErrorTextStaysOut(t *testing.T) {
	const marker = "GİZLİ-İŞARET kullanıcı dosyaları okutup inceletti https://ornek.invalid/gizli-yol"
	for _, tc := range []struct {
		name   string
		err    error
		status string
	}{
		{"permanent 400", HTTPError(http.StatusBadRequest, nil, errors.New("openai-compat: HTTP 400: "+marker)), "HTTP 400"},
		{"transient 503", HTTPError(http.StatusServiceUnavailable, nil, errors.New("openai-compat: HTTP 503: "+marker)), "HTTP 503"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			log.SetOutput(&logs)
			defer log.SetOutput(os.Stderr)
			side := &namedProvider{name: "side-adapter", ctxProvider: &ctxProvider{summary: func(int, ProviderRequest, func(ProviderEvent)) (ProviderResult, error) {
				return ProviderResult{}, tc.err
			}}}
			rec := &respRecorder{}
			receipts := t.TempDir()
			l, main := sideLoop(t, side, 100_000, WithRequestRecorder(rec), WithReceipts(receipt.NewWriter(receipts)))
			var events []router.StreamEvent
			if _, err := l.Run(context.Background(), sideRun, collect(&events)); err != nil {
				t.Fatalf("Run: %v", err)
			}
			if _, kinds := main.snapshot(); countKind(kinds, "summary") == 0 {
				t.Fatal("session model did not summarize")
			}
			if strings.Contains(logs.String(), "GİZLİ-İŞARET") || strings.Contains(logs.String(), "ornek.invalid") {
				t.Fatalf("log carries the provider text:\n%s", logs.String())
			}
			if !strings.Contains(logs.String(), tc.status) {
				t.Fatalf("log does not name the status %q:\n%s", tc.status, logs.String())
			}
			sideLines := 0
			for _, r := range readReceipts(t, receipts) {
				if strings.Contains(r.ErrorMessage, "GİZLİ") || strings.Contains(r.ErrorMessage, "ornek.invalid") {
					t.Fatalf("receipt carries the provider text: %+v", r)
				}
				if r.AccountID == "side-acct" {
					sideLines++
					if r.Result != receipt.ResultError || !strings.Contains(r.ErrorMessage, tc.status) {
						t.Fatalf("side receipt %+v", r)
					}
				}
			}
			if sideLines == 0 {
				t.Fatal("no side receipt line")
			}
			rec.mu.Lock()
			sideResps := 0
			for i, r := range rec.recs {
				resp := rec.resps[fmt.Sprint(i+1)]
				if r.AccountID != "side-acct" {
					continue
				}
				sideResps++
				if resp.OK || strings.Contains(resp.Error, "GİZLİ") || strings.Contains(resp.Error, "ornek.invalid") ||
					!strings.Contains(resp.Error, tc.status) || resp.ErrorClass == "" {
					t.Fatalf("side response record %+v", resp)
				}
			}
			rec.mu.Unlock()
			if sideResps == 0 {
				t.Fatal("no side request recorded")
			}
			for _, e := range compactEvents(events) {
				if strings.Contains(e.CompactFallback, "GİZLİ") || strings.Contains(e.CompactFallback, "ornek.invalid") || e.CompactFallback == "" {
					t.Fatalf("compact event %+v", e)
				}
			}
		})
	}
}

// The session's own failed request is recorded with the provider's text as
// before: the change is the summarizer's alone.
func TestSessionErrorTextIsRecordedAsBefore(t *testing.T) {
	const marker = "ANA-HATA-METNİ"
	p := &ctxProvider{turn: func(int, ProviderRequest) (ProviderResult, error) {
		return ProviderResult{}, HTTPError(http.StatusBadRequest, nil, errors.New("HTTP 400: "+marker))
	}}
	rec := &respRecorder{}
	reg, _ := bigRegistry(10, false)
	l := newLoop(t, p, reg, WithRequestRecorder(rec), WithRetryPolicy(noSleep()))
	if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "q"}, nil); err == nil {
		t.Fatal("Run succeeded")
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if resp := rec.resps["1"]; !strings.Contains(resp.Error, marker) {
		t.Fatalf("session response record %+v", resp)
	}
}
