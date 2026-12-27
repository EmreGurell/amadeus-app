package engine

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/harness"
	"amadeus/internal/receipt"
	"amadeus/internal/taskmodels"
)

// An Ollama summarizer that stops at num_predict (done_reason "length")
// wrote half a summary: it is refused, the session's model writes both
// summaries, and the compact events say why.
func TestOllamaSummarizerCutAtTheOutputCapFallsBack(t *testing.T) {
	mainSrv, mainRec := newCountingServer(t, effortModels, false)
	var mu sync.Mutex
	asked := 0
	olSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		mu.Lock()
		asked++
		mu.Unlock()
		fmt.Fprintf(w, `{"message":{"role":"assistant","content":"YAN KESİK ÖZET: kullanıcı"},"done":false}`+"\n"+
			`{"message":{"role":"assistant","content":""},"done":true,"done_reason":"length","prompt_eval_count":%d,"eval_count":8000}`+"\n", len(data)/4)
	}))
	t.Cleanup(olSrv.Close)
	ol := ollamaAccount("ol")
	ol.BaseURL = olSrv.URL
	d, store := summarizerDeps(t, mainSrv.URL, ol)
	if err := store.SetCompaction(taskmodels.Compaction{AccountID: "ol", Model: "qwen3:8b", ContextWindow: 32_768}); err != nil {
		t.Fatal(err)
	}
	events := compactBoth(t, d, "")
	mu.Lock()
	n := asked
	mu.Unlock()
	if n < 2 || mainRec.summaries() < 2 {
		t.Fatalf("ollama asked %d times, session model wrote %d summaries", n, mainRec.summaries())
	}
	fallbacks := 0
	for _, ev := range events {
		if ev.Type != "compact" {
			continue
		}
		if ev.CompactModel != "" || ev.CompactFallback != "yan iş modelinin özeti yarıda kesildi" {
			t.Fatalf("compact event %+v", ev)
		}
		fallbacks++
	}
	if fallbacks != 2 {
		t.Fatalf("%d compact events", fallbacks)
	}
	// The cut summary is in no request the session's model got afterwards.
	for _, body := range mainRec.all() {
		if strings.Contains(body, "YAN KESİK") {
			t.Fatal("the cut summary reached the conversation")
		}
	}
}

// engineRecorder keeps the request log's response records by account.
type engineRecorder struct {
	mu       sync.Mutex
	accounts []string
	resps    map[string]harness.ResponseRecord
}

func (r *engineRecorder) RecordRequest(_ context.Context, rec harness.RequestRecord) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.accounts = append(r.accounts, rec.AccountID)
	return fmt.Sprint(len(r.accounts)), nil
}

func (r *engineRecorder) RecordResponse(_ context.Context, id string, rec harness.ResponseRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.resps == nil {
		r.resps = map[string]harness.ResponseRecord{}
	}
	r.resps[id] = rec
	return nil
}

// An OpenAI-compatible summarizer whose 400 body echoes the conversation and
// a URL: that text is in none of the log, the receipts, the request log, the
// compact events. The status and class are.
func TestSummarizerErrorBodyStaysOut(t *testing.T) {
	const marker = "GİZLİ-İŞARET r.txt dosyasını düzelt https://ornek.invalid/gizli-yol"
	mainSrv, _ := newCountingServer(t, effortModels, false)
	sideSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			fmt.Fprint(w, sideModels)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, `{"error":{"message":"geçersiz istek: %s"}}`, marker)
	}))
	t.Cleanup(sideSrv.Close)
	d, store := summarizerDeps(t, mainSrv.URL, chatAccount("side", sideSrv.URL))
	rec := &engineRecorder{}
	d.RequestLog = rec
	receipts := t.TempDir()
	d.Receipts = receipt.NewWriter(receipts)
	if err := store.SetCompaction(taskmodels.Compaction{AccountID: "side", Model: "s"}); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)
	events := compactBoth(t, d, "")
	log.SetOutput(os.Stderr)

	leaks := func(s string) bool { return strings.Contains(s, "GİZLİ") || strings.Contains(s, "ornek.invalid") }
	if leaks(logs.String()) || !strings.Contains(logs.String(), "HTTP 400") {
		t.Fatalf("log:\n%s", logs.String())
	}
	entries, err := os.ReadDir(receipts)
	if err != nil {
		t.Fatal(err)
	}
	var all strings.Builder
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(receipts, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		all.Write(data)
	}
	if leaks(all.String()) || !strings.Contains(all.String(), "HTTP 400") {
		t.Fatalf("receipts:\n%s", all.String())
	}
	rec.mu.Lock()
	sides := 0
	for i, account := range rec.accounts {
		resp := rec.resps[fmt.Sprint(i+1)]
		if leaks(resp.Error) {
			t.Fatalf("request log response %d (%s): %+v", i+1, account, resp)
		}
		if account == "side" {
			sides++
			if resp.OK || resp.ErrorClass != "http_400" || !strings.Contains(resp.Error, "HTTP 400") {
				t.Fatalf("side response record %+v", resp)
			}
		}
	}
	rec.mu.Unlock()
	if sides < 2 {
		t.Fatalf("%d side requests recorded", sides)
	}
	compacts := 0
	for _, ev := range events {
		if ev.Type == "compact" {
			compacts++
			if leaks(ev.CompactFallback) || ev.CompactFallback != "yan iş modeli hata verdi (http_400)" {
				t.Fatalf("compact event %+v", ev)
			}
		}
	}
	if compacts != 2 {
		t.Fatalf("%d compact events", compacts)
	}
}
