package modelcatalog

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amadeus/internal/accounts"
)

// The vision cache is bounded (oldest dropped) and an expired entry is
// removed when read.
func TestOllamaImageInputCacheIsBounded(t *testing.T) {
	resetOllamaImageInputCache()
	t.Cleanup(resetOllamaImageInputCache)
	fail := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Write([]byte(`{"capabilities":["vision"]}`))
	}))
	defer srv.Close()
	ctx := context.Background()
	for i := 0; i < ollamaImageInputCacheSize+10; i++ {
		if _, err := CachedOllamaImageInput(ctx, srv.Client(), srv.URL, "m"+strings.Repeat("x", i)); err != nil {
			t.Fatal(err)
		}
	}
	if n := ollamaImageInputCache.Len(); n != ollamaImageInputCacheSize {
		t.Fatalf("cache holds %d entries, want %d", n, ollamaImageInputCacheSize)
	}
	oldest := ollamaImageInputKey{baseURL: srv.URL, model: "m"}
	if _, ok := ollamaImageInputCache.Get(oldest); ok {
		t.Fatal("the oldest entry was kept")
	}

	// Expired: removed when read, even if the refetch then fails.
	key := ollamaImageInputKey{baseURL: srv.URL, model: "stale"}
	ollamaImageInputCache.Put(key, ollamaImageInputEntry{vision: true, expires: time.Now().Add(-time.Minute)})
	fail = true
	if _, err := CachedOllamaImageInput(ctx, srv.Client(), srv.URL, "stale"); err == nil {
		t.Fatal("expected the refetch error")
	}
	if _, ok := ollamaImageInputCache.Get(key); ok {
		t.Fatal("expired entry not removed on read")
	}
}

func TestKnownImageInputTable(t *testing.T) {
	for model, want := range map[string]bool{
		"claude-opus-5-5": true, "claude-sonnet-4-6": true, "Claude-Haiku-5-5": true,
		"gpt-5.5": true, "gpt-5.4-mini": true, "gpt-6-astra": true, "gpt-6.2-astra": true, "o4-mini": true,
		// The vision guide's families (images-vision, read 2026-11-22).
		"gpt-4.1": true, "gpt-4.1-mini": true, "gpt-4.1-nano": true, "gpt-4.1-2025-04-14": true,
		"gpt-4o": true, "gpt-4o-mini": true, "gpt-4o-2024-08-06": true,
		"gpt-5": true, "gpt-5-mini": true, "gpt-5-nano": true, "gpt-5.1": true, "gpt-5.2": true,
		"gpt-5.6-sol": true, "gpt-5.6-terra": true, "gpt-5.6-luna": true,
		"o1": true, "o1-pro": true, "o3": true, "o3-2025-04-16": true, "o4-mini-2025-04-16": true,
		// Siblings outside the guide: text-only lines and audio/search variants.
		"o1-mini": false, "o3-mini": false, "o3-pro": false, "gpt-4o-audio-preview": false,
		"gpt-4o-realtime-preview": false, "gpt-4o-mini-tts": false, "gpt-4o-search-preview": false,
		"gpt-6-astrality": false,
		// Not named in the vendors' tables: unknown, so not seeing.
		"gpt-6-luna": false, "gpt-6-codex": false, "qwen3:8b": false, "llava:7b": false, "": false,
	} {
		if got := KnownImageInput(model); got != want {
			t.Errorf("KnownImageInput(%q) = %v, want %v", model, got, want)
		}
	}
}

func TestCatalogCarriesImageInput(t *testing.T) {
	models, err := parseCodexModels([]byte(`[
		{"slug":"gpt-6-luna","display_name":"L","visibility":"list","input_modalities":["text","image"]},
		{"slug":"gpt-5.5","display_name":"T","visibility":"list","input_modalities":["text"]},
		{"slug":"gpt-5.4","display_name":"N","visibility":"list"},
		{"slug":"gpt-6-codex","display_name":"C","visibility":"list"}]`))
	if err != nil {
		t.Fatal(err)
	}
	// The catalog's own statement wins over the name table, both ways.
	want := []*bool{ptr(true), ptr(false), ptr(true), nil}
	for i, m := range models {
		if (m.ImageInput == nil) != (want[i] == nil) || (m.ImageInput != nil && *m.ImageInput != *want[i]) {
			t.Errorf("%s ImageInput = %v", m.ID, m.ImageInput)
		}
	}
	claude, err := parseClaudeModels([]byte(`{"data":[{"id":"claude-opus-5-5","display_name":"Claude Opus 5.5"}]}`))
	if err != nil || claude[0].ImageInput == nil || !*claude[0].ImageInput {
		t.Fatalf("claude = %+v, %v", claude, err)
	}
	// JSON: present when known, absent when unknown; Capabilities untouched
	// (the desktop reads its presence as an authoritative Ollama list).
	data, _ := json.Marshal(claude[0])
	if !strings.Contains(string(data), `"image_input":true`) || strings.Contains(string(data), `"capabilities"`) {
		t.Fatalf("json = %s", data)
	}
	data, _ = json.Marshal(models[3])
	if strings.Contains(string(data), "image_input") {
		t.Fatalf("unknown model json = %s", data)
	}
	// Ollama: from a confirmed capability list only.
	m := Model{ID: "llava", Capabilities: []string{"completion", "vision"}}
	setOllamaImageInput(&m)
	if m.ImageInput == nil || !*m.ImageInput {
		t.Fatal("ollama vision not derived")
	}
	m = Model{ID: "x"}
	setOllamaImageInput(&m)
	if m.ImageInput != nil {
		t.Fatal("unknown ollama capabilities gave an answer")
	}
	cloned := cloneModels([]Model{claude[0]})
	*cloned[0].ImageInput = false
	if !*claude[0].ImageInput {
		t.Fatal("cloneModels shares ImageInput")
	}
}

func ptr(v bool) *bool { return &v }

func TestOllamaImageInput(t *testing.T) {
	resetOllamaImageInputCache()
	t.Cleanup(resetOllamaImageInputCache)
	var (
		calls atomic.Int32
		mu    sync.Mutex
		caps  = `["completion","vision"]`
		fail  bool
	)
	set := func(c string, f bool) { mu.Lock(); caps, fail = c, f; mu.Unlock() }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/api/show" || r.Method != http.MethodPost {
			t.Errorf("request %s %s", r.Method, r.URL.Path)
		}
		mu.Lock()
		c, f := caps, fail
		mu.Unlock()
		if f {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Write([]byte(`{"capabilities":` + c + `}`))
	}))
	defer srv.Close()
	ctx := context.Background()

	if v, err := OllamaImageInput(ctx, srv.Client(), srv.URL+"/", "llava"); err != nil || !v {
		t.Fatalf("vision model: %v %v", v, err)
	}
	set(`["completion"]`, false)
	if v, err := OllamaImageInput(ctx, srv.Client(), srv.URL, "llava"); err != nil || v {
		t.Fatalf("uncached answer must follow the server: %v %v", v, err)
	}
	// Cached: the second call does not reach the server.
	if v, err := CachedOllamaImageInput(ctx, srv.Client(), srv.URL, "qwen"); err != nil || v {
		t.Fatalf("text model: %v %v", v, err)
	}
	before := calls.Load()
	set(`["vision"]`, false)
	if v, _ := CachedOllamaImageInput(ctx, srv.Client(), srv.URL+"/", "qwen"); v || calls.Load() != before {
		t.Fatal("cached answer not reused")
	}
	// An error is reported and not cached.
	set(`["vision"]`, true)
	if _, err := CachedOllamaImageInput(ctx, srv.Client(), srv.URL, "other"); err == nil {
		t.Fatal("server error not reported")
	}
	set(`["vision"]`, false)
	if v, err := CachedOllamaImageInput(ctx, srv.Client(), srv.URL, "other"); err != nil || !v {
		t.Fatalf("error was cached: %v %v", v, err)
	}
}

// The catalog's own statement (Codex input_modalities) is what
// Catalog.ImageInput reports, so a model the name table does not know can
// still be known to see; brands without such a statement say nothing.
func TestCatalogImageInputOverride(t *testing.T) {
	calls := 0
	catalog := New(Dependencies{
		ResolveConfigDir: func(accounts.Account) (accounts.ConfigDir, error) { return accounts.ConfigDir{}, nil },
		LookPath:         func(string) (string, error) { return "/fake/codex", nil },
		Exec: func(context.Context, string, []string, []string) ([]byte, error) {
			calls++
			return []byte(`[
				{"slug":"gpt-6-luna","display_name":"L","visibility":"list","input_modalities":["text","image"]},
				{"slug":"gpt-5.5","display_name":"T","visibility":"list","input_modalities":["text"]},
				{"slug":"gpt-6-codex","display_name":"C","visibility":"list"}]`), nil
		},
	})
	codex := accounts.Account{ID: "codex-a", Brand: "codex"}
	ctx := context.Background()
	if v := catalog.ImageInput(ctx, codex, "gpt-6-luna"); v == nil || !*v {
		t.Fatalf("gpt-6-luna = %v, want true from input_modalities", v)
	}
	if v := catalog.ImageInput(ctx, codex, "gpt-5.5"); v == nil || *v {
		t.Fatalf("gpt-5.5 = %v, want false from input_modalities", v)
	}
	for _, m := range []string{"gpt-6-codex", "not-listed"} {
		if v := catalog.ImageInput(ctx, codex, m); v != nil {
			t.Fatalf("%s = %v, want unknown", m, *v)
		}
	}
	if calls != 1 {
		t.Fatalf("catalog command ran %d times, want 1 (cached)", calls)
	}
	if v := catalog.ImageInput(ctx, accounts.Account{ID: "c", Brand: "claude"}, "claude-opus-5-5"); v != nil {
		t.Fatalf("claude brand = %v, want nil (the name table answers)", *v)
	}
	var nilCatalog *Catalog
	if nilCatalog.ImageInput(ctx, codex, "gpt-6-luna") != nil {
		t.Fatal("nil catalog answered")
	}
}
