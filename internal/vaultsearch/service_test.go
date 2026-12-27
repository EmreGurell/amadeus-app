package vaultsearch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/memory/vaultread"
	"amadeus/internal/sourceembedding"
)

// topicEmbedder puts a text on one of three topic axes by its words, so a
// query and a note that share no word can still be close.
type topicEmbedder struct {
	mu    sync.Mutex
	calls int
	texts []string
	fail  bool
}

var topics = [][]string{
	{"car", "auto", "automobile", "vehicle", "engine"},
	{"recipe", "cooking", "kitchen", "food", "dinner"},
	{"budget", "money", "finance", "invoice"},
}

func (e *topicEmbedder) Embed(_ context.Context, _ accounts.Account, _ string, input []string) ([][]float64, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls++
	if e.fail {
		return nil, sourceembedding.ErrEmbeddingUnavailable
	}
	out := make([][]float64, len(input))
	for i, text := range input {
		e.texts = append(e.texts, text)
		vector := []float64{0, 0, 0, 0.01}
		lower := strings.ToLower(text)
		for axis, words := range topics {
			for _, word := range words {
				vector[axis] += float64(strings.Count(lower, word))
			}
		}
		out[i] = vector
	}
	return out, nil
}

type memStore struct{ setting *agents.SourceEmbeddingModel }

func (m *memStore) LoadEmbeddingModel() (*agents.SourceEmbeddingModel, error) { return m.setting, nil }
func (m *memStore) SaveEmbeddingModel(s *agents.SourceEmbeddingModel) error {
	m.setting = s
	return nil
}

type fixture struct {
	t        *testing.T
	vault    string
	index    string
	store    *memStore
	embedder *topicEmbedder
	service  *Service
	excluded []string
}

func newFixture(t *testing.T, baseURL string) *fixture {
	t.Helper()
	pool := accounts.New()
	if err := pool.Add(accounts.Account{ID: "ollama-1", Brand: "ollama", Command: "ollama", Active: true, BaseURL: baseURL}); err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, vault: t.TempDir(), index: filepath.Join(t.TempDir(), "idx"),
		store: &memStore{setting: &agents.SourceEmbeddingModel{AccountID: "ollama-1", Model: "nomic-embed-text"}}, embedder: &topicEmbedder{}}
	selector := &sourceembedding.Selector{Accounts: pool, Store: f.store}
	f.service = New(selector, f.embedder, f.index)
	f.service.logf = func(string, ...any) {}
	f.service.SetReaderSource(func() *vaultread.Reader { return vaultread.New(f.vault, f.excluded) })
	return f
}

func (f *fixture) write(rel, body string) {
	f.t.Helper()
	full := filepath.Join(f.vault, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) search(q, scope string) Response {
	f.t.Helper()
	response, err := f.service.Search(context.Background(), Request{Q: q, Limit: 10, Scope: scope})
	if err != nil {
		f.t.Fatalf("search %q: %v", q, err)
	}
	return response
}

func paths(response Response) []string {
	out := make([]string, 0, len(response.Results))
	for _, hit := range response.Results {
		out = append(out, hit.Path)
	}
	return out
}

func TestSemanticSearchFindsANoteThatSharesNoWordWithTheQuery(t *testing.T) {
	f := newFixture(t, "http://127.0.0.1:11434")
	f.write("Notes/cars.md", "# Garage\n\nThe engine of my vehicle needs a new part.")
	f.write("Notes/dinner.md", "# Dinner\n\nA recipe for the kitchen.")
	f.write("Notes/taxes.md", "# Taxes\n\nInvoice and budget for the year.")
	if err := f.service.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := f.search("automobile", "")
	if got.Mode != "hybrid" {
		t.Fatalf("mode = %q", got.Mode)
	}
	if len(got.Results) == 0 || got.Results[0].Path != "Notes/cars.md" || got.Results[0].Title != "Garage" {
		t.Fatalf("results = %+v", got.Results)
	}
	for _, hit := range got.Results {
		if hit.Path != "Notes/cars.md" {
			t.Fatalf("an unrelated note came back: %+v", got.Results)
		}
		if len([]rune(hit.Snippet)) > maxSnippetRunes || hit.Snippet == "" {
			t.Fatalf("snippet = %q", hit.Snippet)
		}
	}
	if status := f.service.Status(); status.Mode != "hybrid" || status.Reason != ReasonReady || status.Indexed != 3 || status.Total != 3 {
		t.Fatalf("status = %+v", status)
	}
}

func TestKeywordMatchesStayInTheAnswerAndScopeNarrowsIt(t *testing.T) {
	f := newFixture(t, "")
	f.write("Projects/Atlas.md", "# Atlas\n\nThe atlas project plan.")
	f.write("Journal/day.md", "# Day\n\nWorked on atlas docs and a vehicle.")
	if err := f.service.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	all := paths(f.search("atlas", ""))
	if len(all) != 2 {
		t.Fatalf("whole vault = %v", all)
	}
	if got := paths(f.search("atlas", "Projects")); len(got) != 1 || got[0] != "Projects/Atlas.md" {
		t.Fatalf("scoped = %v", got)
	}
	if _, err := f.service.Search(context.Background(), Request{Q: "atlas", Limit: 5, Scope: "../x"}); !errors.Is(err, ErrInvalidScope) {
		t.Fatalf("a scope outside the vault: %v", err)
	}
}

func TestAnEmbeddingAccountThatIsNotLocalNeverSeesANote(t *testing.T) {
	for _, base := range []string{"https://ollama.example.com", "http://10.0.0.5:11434", "http://localhost.evil.test:11434", "file:///x"} {
		f := newFixture(t, base)
		f.write("Notes/a.md", "# A\n\nprivate vehicle note")
		if err := f.service.Refresh(context.Background()); err != nil {
			t.Fatal(err)
		}
		got := f.search("vehicle", "")
		if got.Mode != "keyword" || len(got.Results) != 1 {
			t.Fatalf("%s: %+v", base, got)
		}
		if f.embedder.calls != 0 {
			t.Fatalf("%s: the embedding endpoint was called %d times", base, f.embedder.calls)
		}
		if _, err := os.Stat(filepath.Join(f.index, indexFile)); err == nil {
			t.Fatalf("%s: an index was written", base)
		}
		if status := f.service.Status(); status.Mode != "keyword" || status.Reason != ReasonNotLocal {
			t.Fatalf("%s: status = %+v", base, status)
		}
	}
}

func TestIsLocalAccount(t *testing.T) {
	for base, want := range map[string]bool{
		"": true, "http://localhost:11434": true, "http://127.0.0.1:11434": true, "http://[::1]:11434": true,
		"http://127.0.0.2:1": true, "https://ollama.com": false, "http://192.168.1.4:11434": false, "http://0.0.0.0:11434": false,
	} {
		if got := IsLocalAccount(accounts.Account{BaseURL: base}); got != want {
			t.Errorf("%q: %v, want %v", base, got, want)
		}
	}
}

func TestQueryFallsBackToKeywordWhenTheModelFails(t *testing.T) {
	f := newFixture(t, "")
	f.write("Notes/cars.md", "# Garage\n\nThe engine of my vehicle.")
	if err := f.service.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.embedder.fail = true
	got := f.search("vehicle", "")
	if got.Mode != "keyword" || len(got.Results) != 1 {
		t.Fatalf("%+v", got)
	}
}

func TestExcludedPathsNeverComeBackEvenFromAnIndexBuiltBeforeTheExclusion(t *testing.T) {
	f := newFixture(t, "")
	f.write("Finances/tax.md", "# Tax\n\nInvoice and budget and money.")
	f.write("Notes/ok.md", "# Ok\n\nBudget for the trip.")
	if err := f.service.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := paths(f.search("finance", "")); len(got) != 2 {
		t.Fatalf("before the exclusion = %v", got)
	}
	f.excluded = []string{"Finances/"}
	for _, q := range []string{"finance", "tax", "invoice"} {
		for _, p := range paths(f.search(q, "")) {
			if strings.HasPrefix(p, "Finances/") {
				t.Fatalf("%q returned an excluded path %s", q, p)
			}
		}
	}
	// The exclusion is also kept out of the next index.
	if err := f.service.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if status := f.service.Status(); status.Indexed != 1 {
		t.Fatalf("status = %+v", status)
	}
}

func TestRefreshEmbedsOnlyWhatChanged(t *testing.T) {
	f := newFixture(t, "")
	f.write("A.md", "# A\n\nvehicle")
	f.write("B.md", "# B\n\nrecipe")
	if err := f.service.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.embedder.mu.Lock()
	first := len(f.embedder.texts)
	f.embedder.mu.Unlock()
	if err := f.service.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.write("B.md", "# B\n\nrecipe and dinner")
	if err := f.service.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.embedder.mu.Lock()
	after := len(f.embedder.texts)
	f.embedder.mu.Unlock()
	if first != 2 || after != 3 {
		t.Fatalf("texts embedded: first round %d, in total %d", first, after)
	}
	if err := os.Remove(filepath.Join(f.vault, "A.md")); err != nil {
		t.Fatal(err)
	}
	if err := f.service.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if status := f.service.Status(); status.Indexed != 1 || status.Total != 1 {
		t.Fatalf("after a delete: %+v", status)
	}
}

func TestIndexSurvivesARestartAndIsDroppedWhenTheModelChanges(t *testing.T) {
	f := newFixture(t, "")
	f.write("A.md", "# A\n\nvehicle")
	if err := f.service.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	// A new service on the same directory reads the saved index instead of embedding again.
	again := New(f.service.selector, f.embedder, f.index)
	again.SetReaderSource(func() *vaultread.Reader { return vaultread.New(f.vault, nil) })
	calls := f.embedder.calls
	if err := again.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.embedder.calls != calls || again.Status().Indexed != 1 {
		t.Fatalf("a restart re-embedded: calls %d -> %d, status %+v", calls, f.embedder.calls, again.Status())
	}
	// Another model: the old vectors are not used and the note is embedded again.
	f.store.setting = &agents.SourceEmbeddingModel{AccountID: "ollama-1", Model: "bge-m3"}
	if err := again.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.embedder.calls == calls || again.Status().ModelKey != "ollama:ollama-1:bge-m3" || again.idx.ModelKey != "ollama:ollama-1:bge-m3" {
		t.Fatalf("the model changed but the index did not: %+v", again.Status())
	}
	// No embedding model at all: the index is removed.
	f.store.setting = nil
	if err := again.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.index, indexFile)); err == nil {
		t.Fatal("the saved index outlived the setting")
	}
	if got := again.Status(); got.Mode != "keyword" || got.Reason != ReasonNotConfigured {
		t.Fatalf("status = %+v", got)
	}
}

func TestSearchWithoutAVaultIsUnavailable(t *testing.T) {
	service := New(nil, nil, "")
	if _, err := service.Search(context.Background(), Request{Q: "x", Limit: 5}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
	service.SetReaderSource(func() *vaultread.Reader { return vaultread.New(filepath.Join(t.TempDir(), "missing"), nil) })
	if _, err := service.Search(context.Background(), Request{Q: "x", Limit: 5}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a clone that is not there: %v", err)
	}
}

func TestSplitNote(t *testing.T) {
	long := strings.Repeat("word ", 600)
	chunks := splitNote("# One\n\nfirst\n\n## Two\n\nsecond\n\n" + long)
	if len(chunks) < 3 {
		t.Fatalf("chunks = %d", len(chunks))
	}
	for _, c := range chunks {
		if len([]rune(c)) > maxChunkRunes {
			t.Fatalf("a chunk of %d runes", len([]rune(c)))
		}
	}
	if len(splitNote("   \n\n")) != 0 {
		t.Fatal("an empty note has no chunks")
	}
	if len(splitNote(strings.Repeat("a\n\n", 500))) > maxChunksPerNote {
		t.Fatal("too many chunks")
	}
}

func TestAChangedNoteNeverShowsItsOldIndexedText(t *testing.T) {
	f := newFixture(t, "")
	f.write("Notes/cars.md", "# Garage\n\nThe engine of my vehicle needs a part. SECRET-OLD-LINE")
	if err := f.service.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The note is rewritten and not indexed again (the embedding model is down).
	f.write("Notes/cars.md", "# Garage\n\nNothing about it any more.")
	f.embedder.fail = true
	got := f.search("automobile", "")
	for _, hit := range got.Results {
		if strings.Contains(hit.Snippet, "SECRET-OLD-LINE") {
			t.Fatalf("an old snippet came back: %+v", hit)
		}
	}
	// With the model back and the note still stale in the index, a purely semantic
	// hit is skipped and a keyword hit keeps its current snippet.
	f.embedder.fail = false
	semanticOnly := f.search("automobile", "")
	for _, hit := range semanticOnly.Results {
		if strings.Contains(hit.Snippet, "SECRET-OLD-LINE") {
			t.Fatalf("a semantic hit showed old text: %+v", hit)
		}
	}
	viaKeyword := f.search("Nothing", "")
	if len(viaKeyword.Results) != 1 || !strings.Contains(viaKeyword.Results[0].Snippet, "Nothing about it") {
		t.Fatalf("keyword results = %+v", viaKeyword.Results)
	}
}

func TestChangingOnlyTheFrontmatterTitleIndexesTheNoteAgain(t *testing.T) {
	f := newFixture(t, "")
	f.write("A.md", "---\ntitle: Old title\n---\nvehicle")
	if err := f.service.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	calls := f.embedder.calls
	f.write("A.md", "---\ntitle: New title\n---\nvehicle")
	if err := f.service.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.embedder.calls == calls {
		t.Fatal("a new title did not re-embed the note")
	}
}

func TestANoteWithNoTextCountsAsIndexedAndIsNotRedoneEveryRound(t *testing.T) {
	f := newFixture(t, "")
	f.write("Empty.md", "   \n\n")
	f.write("OnlyFrontmatter.md", "---\ntags: [a]\n---\n")
	f.write("A.md", "# A\n\nvehicle")
	if err := f.service.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if status := f.service.Status(); status.Reason != ReasonReady || status.Indexed != 3 || status.Total != 3 {
		t.Fatalf("status = %+v", status)
	}
	info, err := os.Stat(filepath.Join(f.index, indexFile))
	if err != nil {
		t.Fatal(err)
	}
	calls := f.embedder.calls
	if err := f.service.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	again, _ := os.Stat(filepath.Join(f.index, indexFile))
	if f.embedder.calls != calls || !again.ModTime().Equal(info.ModTime()) {
		t.Fatal("an unchanged vault made the next round embed or rewrite the index")
	}
}

func TestTheIndexIsNeverSavedInsideARepositoryOrTheVaultClone(t *testing.T) {
	cases := map[string]func(f *fixture) string{
		"git working tree": func(f *fixture) string {
			repo := t.TempDir()
			if err := os.Mkdir(filepath.Join(repo, ".git"), 0o755); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(repo, "vault-index")
		},
		"git worktree file": func(f *fixture) string {
			repo := t.TempDir()
			if err := os.WriteFile(filepath.Join(repo, ".git"), []byte("gitdir: /unused"), 0o600); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(repo, "vault-index")
		},
		"symlink into vault": func(f *fixture) string {
			link := filepath.Join(t.TempDir(), "vault-link")
			if err := os.Symlink(f.vault, link); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(link, "index")
		},
		"vault clone": func(f *fixture) string { return filepath.Join(f.vault, "sub", "index") },
		"empty path":  func(f *fixture) string { return "" },
	}
	for name, pick := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, "")
			dir := pick(f)
			var logged []string
			f.service.dir = dir
			f.service.logf = func(format string, _ ...any) { logged = append(logged, format) }
			f.write("A.md", "# A\n\nvehicle")
			for i := 0; i < 2; i++ {
				// Force another save on the second round as well as the initial load.
				if i == 1 {
					f.write("A.md", "# A\n\nvehicle car")
				}
				if err := f.service.Refresh(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			if dir != "" {
				if _, err := os.Stat(dir); err == nil {
					t.Fatalf("%s was created", dir)
				}
				if len(logged) != 1 {
					t.Fatalf("the refusal was logged %d times, want once", len(logged))
				}
			}
			if f.service.Status().Indexed != 1 {
				t.Fatalf("search must still work from memory: %+v", f.service.Status())
			}
		})
	}
}

func TestTheIndexIsSavedOutsideAnyRepository(t *testing.T) {
	f := newFixture(t, "")
	f.write("A.md", "# A\n\nvehicle")
	if err := f.service.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.index, indexFile)); err != nil {
		t.Fatalf("the index was not saved: %v", err)
	}
}

func TestDisablingEmbeddingRemovesLegacyIndexInUnsafeDirectory(t *testing.T) {
	for _, location := range []string{"repository", "vault"} {
		t.Run(location, func(t *testing.T) {
			f := newFixture(t, "")
			dir := filepath.Join(f.vault, "index")
			if location == "repository" {
				repo := t.TempDir()
				if err := os.Mkdir(filepath.Join(repo, ".git"), 0o700); err != nil {
					t.Fatal(err)
				}
				dir = filepath.Join(repo, "index")
			}
			f.service.dir = dir
			f.write("A.md", "# A\n\nvehicle")
			if err := f.service.Refresh(context.Background()); err != nil {
				t.Fatal(err)
			}
			// Simulate an index left on disk by a version without the path guard.
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			legacy := filepath.Join(dir, indexFile)
			if err := os.WriteFile(legacy, []byte("legacy private note text"), 0o600); err != nil {
				t.Fatal(err)
			}
			f.store.setting = nil
			if err := f.service.Refresh(context.Background()); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(legacy); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("legacy index was not removed: %v", err)
			}
		})
	}
}
