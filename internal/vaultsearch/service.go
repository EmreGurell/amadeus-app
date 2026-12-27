package vaultsearch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"amadeus/internal/accounts"
	"amadeus/internal/memory/vaultread"
	"amadeus/internal/sourceembedding"
)

const (
	RefreshInterval   = time.Minute
	maxIndexNotes     = 5000
	embedBatch        = 16
	roundBudget       = 3 * time.Minute
	queryEmbedTimeout = 4 * time.Second
	candidateLimit    = 50
	rrfK              = 60.0
	// A semantic hit counts when it is close to the best one: an embedding
	// model always ranks something, even for a query the vault knows nothing about.
	semanticFloor    = 0.2
	semanticRelative = 0.7
)

var (
	ErrUnavailable  = errors.New("vault_search_unavailable")
	ErrInvalidScope = errors.New("vault_search_invalid_scope")
)

// Reasons the status gives for how search is answered.
const (
	ReasonReady         = "ready"
	ReasonIndexing      = "indexing"
	ReasonNotConfigured = "not_configured"
	ReasonNotLocal      = "not_local"
	ReasonError         = "error"
)

type Request struct {
	Q     string
	Limit int
	Scope string
}

type Hit struct {
	Path    string  `json:"path"`
	Title   string  `json:"title"`
	Snippet string  `json:"snippet"`
	Score   float64 `json:"score"`
}

type Response struct {
	Mode    string `json:"mode"` // "keyword" | "hybrid"
	Results []Hit  `json:"results"`
}

type Status struct {
	Mode     string `json:"mode"` // what a search answers with right now
	Reason   string `json:"reason"`
	Indexed  int    `json:"indexed"`
	Total    int    `json:"total"`
	ModelKey string `json:"model_key,omitempty"`
}

// Service indexes the vault with the configured local embedding model and
// answers searches over it.
type Service struct {
	selector *sourceembedding.Selector
	embedder sourceembedding.Embedder
	dir      string
	logf     func(string, ...any)

	refreshMu sync.Mutex // one refresh at a time

	mu      sync.RWMutex
	reader  func() *vaultread.Reader
	idx     *index
	total   int
	lastErr bool
	dirty   bool // the index in memory is ahead of the saved file
	warned  bool // the unsafe index directory was already reported
}

func New(selector *sourceembedding.Selector, embedder sourceembedding.Embedder, dir string) *Service {
	return &Service{selector: selector, embedder: embedder, dir: dir, logf: log.Printf}
}

// persistDir is where the index may be saved: the configured directory, or ""
// (memory only) when it sits inside the vault clone or any git working tree.
// The refusal is logged once.
func (s *Service) persistDir(reader *vaultread.Reader) string {
	if s.dir == "" {
		return ""
	}
	vaultRoot := ""
	if reader != nil {
		vaultRoot = reader.ClonePath
	}
	reason := unsafeIndexDir(s.dir, vaultRoot)
	if reason == "" {
		return s.dir
	}
	s.mu.Lock()
	first := !s.warned
	s.warned = true
	s.mu.Unlock()
	if first {
		s.logf("vault search: %s; the index is kept in memory only (point -vault-index outside any repository)", reason)
	}
	return ""
}

// SetReaderSource says where the vault is read from. It is called once the
// handler is built; until then there is nothing to index or search.
func (s *Service) SetReaderSource(source func() *vaultread.Reader) {
	s.mu.Lock()
	s.reader = source
	s.mu.Unlock()
}

func (s *Service) currentReader() *vaultread.Reader {
	s.mu.RLock()
	source := s.reader
	s.mu.RUnlock()
	if source == nil {
		return nil
	}
	reader := source()
	if reader == nil || strings.TrimSpace(reader.ClonePath) == "" {
		return nil
	}
	if info, err := os.Stat(reader.ClonePath); err != nil || !info.IsDir() {
		return nil
	}
	return reader
}

// localTarget is the configured embedding model when its account is on this
// machine. The reason says why there is none.
func (s *Service) localTarget() (sourceembedding.Target, accounts.Account, string) {
	if s == nil || s.selector == nil || s.embedder == nil {
		return sourceembedding.Target{}, accounts.Account{}, ReasonNotConfigured
	}
	selection, err := s.selector.Resolve()
	if err != nil || selection.Effective.Source != "configured" {
		return sourceembedding.Target{}, accounts.Account{}, ReasonNotConfigured
	}
	account, err := s.selector.Account(selection.Effective.AccountID)
	if err != nil {
		return sourceembedding.Target{}, accounts.Account{}, ReasonNotConfigured
	}
	if !IsLocalAccount(account) {
		return sourceembedding.Target{}, accounts.Account{}, ReasonNotLocal
	}
	return selection.Effective, account, ""
}

// Run refreshes the index until ctx ends.
func (s *Service) Run(ctx context.Context) {
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		if err := s.Refresh(ctx); err != nil && ctx.Err() == nil {
			s.logf("vault search: index refresh failed: %v", err)
		}
		timer.Reset(RefreshInterval)
	}
}

// Refresh brings the index up to date with the vault: new and changed notes are
// embedded, removed ones dropped. With no local embedding model it removes
// whatever was indexed. A round that fails keeps what it embedded.
func (s *Service) Refresh(ctx context.Context) error {
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	// A settings file that cannot be read now says nothing about the model:
	// the saved vectors stay until it can.
	if s.selector != nil {
		if _, err := s.selector.Resolve(); err != nil {
			return err
		}
	}
	target, account, reason := s.localTarget()
	if reason != "" {
		s.mu.Lock()
		had := s.idx != nil
		s.idx, s.total, s.lastErr = nil, 0, false
		s.mu.Unlock()
		if had {
			// Deletion must also clean up unsafe indexes left by older versions.
			removeIndexFile(s.dir)
		}
		return nil
	}
	reader := s.currentReader()
	if reader == nil {
		return nil
	}
	notes, _, err := reader.ListUnder("", maxIndexNotes)
	if err != nil {
		return err
	}

	persistDir := s.persistDir(reader)
	s.mu.Lock()
	if s.idx == nil || s.idx.ModelKey != target.ModelKey {
		s.idx = loadIndex(persistDir, target.ModelKey)
	}
	idx := s.idx
	s.total = len(notes)
	s.mu.Unlock()

	live := make(map[string]string, len(notes))
	var pending []vaultread.Note
	s.mu.RLock()
	for _, note := range notes {
		hash := noteHash(note)
		live[note.Path] = hash
		if known, ok := idx.Notes[note.Path]; !ok || known.Hash != hash {
			pending = append(pending, note)
		}
	}
	s.mu.RUnlock()

	changed := false
	s.mu.Lock()
	for notePath := range idx.Notes {
		if _, ok := live[notePath]; !ok {
			delete(idx.Notes, notePath)
			changed = true
		}
	}
	s.mu.Unlock()

	deadline := time.Now().Add(roundBudget)
	var failure error
	for _, note := range pending {
		if ctx.Err() != nil || time.Now().After(deadline) {
			break
		}
		entry, err := s.embedNote(ctx, account, target.Model, note, live[note.Path])
		if err != nil {
			failure = err
			break
		}
		s.mu.Lock()
		idx.Notes[note.Path] = entry
		if idx.Dim == 0 && len(entry.Chunks) > 0 {
			idx.Dim = len(entry.Chunks[0].Vec)
		}
		s.mu.Unlock()
		changed = true
	}
	s.mu.Lock()
	s.dirty = s.dirty || changed
	needSave := s.dirty
	s.mu.Unlock()
	// A save that failed (a full disk) is tried again every round until it works.
	if needSave {
		s.mu.RLock()
		saveErr := idx.save(persistDir)
		s.mu.RUnlock()
		if saveErr == nil {
			s.mu.Lock()
			s.dirty = false
			s.mu.Unlock()
		} else if failure == nil {
			failure = saveErr
		}
	}
	s.mu.Lock()
	s.lastErr = failure != nil
	s.mu.Unlock()
	return failure
}

func noteHash(note vaultread.Note) string {
	// Everything that goes into the embedding input: path, title (which may come
	// from the frontmatter alone) and body.
	sum := sha256.Sum256([]byte(note.Path + "\x00" + titleOf(note) + "\x00" + note.Body))
	return hex.EncodeToString(sum[:])
}

// embedNote embeds one note. A note with no text still gets an entry, with no
// pieces, so it counts as indexed and is not looked at again until it changes.
func (s *Service) embedNote(ctx context.Context, account accounts.Account, model string, note vaultread.Note, hash string) (*noteIndex, error) {
	pieces := splitNote(note.Body)
	title := titleOf(note)
	entry := &noteIndex{Hash: hash, Title: title}
	for start := 0; start < len(pieces); start += embedBatch {
		end := min(start+embedBatch, len(pieces))
		inputs := make([]string, 0, end-start)
		for _, piece := range pieces[start:end] {
			// The title and path give a short piece the context its words lack.
			inputs = append(inputs, title+" ("+note.Path+")\n"+piece)
		}
		vectors, err := s.embedder.Embed(ctx, account, model, inputs)
		if err != nil {
			return nil, err
		}
		if len(vectors) != len(inputs) {
			return nil, sourceembedding.ErrInvalidEmbeddings
		}
		for i, vector := range vectors {
			normal, ok := unit(vector)
			if !ok {
				return nil, sourceembedding.ErrInvalidEmbeddings
			}
			if len(entry.Chunks) > 0 && len(normal) != len(entry.Chunks[0].Vec) {
				return nil, sourceembedding.ErrInvalidEmbeddings
			}
			entry.Chunks = append(entry.Chunks, chunk{Text: pieces[start+i], Vec: normal})
		}
	}
	return entry, nil
}

func titleOf(note vaultread.Note) string {
	if value, ok := note.Frontmatter["title"].(string); ok && strings.TrimSpace(value) != "" {
		return strings.TrimSpace(value)
	}
	for _, line := range strings.Split(note.Body, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "# ") {
			if heading := strings.TrimSpace(trimmed[2:]); heading != "" {
				return heading
			}
		}
	}
	base := path.Base(note.Path)
	return strings.TrimSuffix(base, path.Ext(base))
}

// Status says how a search is answered right now and how far the index is.
func (s *Service) Status() Status {
	target, _, reason := s.localTarget()
	status := Status{Mode: "keyword", Reason: reason}
	if reason != "" {
		return status
	}
	status.ModelKey = target.ModelKey
	s.mu.RLock()
	defer s.mu.RUnlock()
	status.Total = s.total
	if s.idx != nil && s.idx.ModelKey == target.ModelKey {
		status.Indexed = len(s.idx.Notes)
	}
	switch {
	case s.lastErr:
		status.Reason = ReasonError
	case status.Indexed < status.Total:
		status.Reason = ReasonIndexing
	default:
		status.Reason = ReasonReady
	}
	if status.Indexed > 0 {
		status.Mode = "hybrid"
	}
	return status
}

// Search answers a query: keyword matches, joined by the semantic ones when a
// local model and an index are there. Whatever goes wrong with the semantic
// half, the keyword half is still the answer.
func (s *Service) Search(ctx context.Context, request Request) (Response, error) {
	reader := s.currentReader()
	if reader == nil {
		return Response{}, ErrUnavailable
	}
	scope := strings.TrimSpace(request.Scope)
	if scope != "" {
		entry, err := reader.ResolveNoCount(scope)
		if err != nil {
			return Response{}, ErrInvalidScope
		}
		scope = entry.Path
	}
	keyword, err := reader.SearchUnder(scope, request.Q, candidateLimit)
	if err != nil {
		if errors.Is(err, vaultread.ErrInvalidPath) || errors.Is(err, vaultread.ErrExcluded) || errors.Is(err, vaultread.ErrOutsideRoot) {
			return Response{}, ErrInvalidScope
		}
		return Response{}, ErrUnavailable
	}
	semantic, semanticRan := s.semanticHits(ctx, request.Q, scope)

	type fused struct {
		score       float64
		snippet     string
		fromKeyword bool   // the snippet is from the note as it is now
		indexedHash string // what the semantic side saw; "" when it did not match this note
	}
	merged := map[string]*fused{}
	for rank, hit := range keyword {
		merged[hit.Path] = &fused{score: 1 / (rrfK + float64(rank+1)), snippet: hit.Snippet, fromKeyword: true}
	}
	for rank, hit := range semantic {
		entry, ok := merged[hit.path]
		if !ok {
			entry = &fused{snippet: snippetOf(hit.text)}
			merged[hit.path] = entry
		}
		entry.score += 1 / (rrfK + float64(rank+1))
		entry.indexedHash = hit.hash
	}
	paths := make([]string, 0, len(merged))
	for p := range merged {
		paths = append(paths, p)
	}
	sort.Slice(paths, func(i, j int) bool {
		if merged[paths[i]].score != merged[paths[j]].score {
			return merged[paths[i]].score > merged[paths[j]].score
		}
		return paths[i] < paths[j]
	})
	results := make([]Hit, 0, request.Limit)
	for _, p := range paths {
		if len(results) == request.Limit {
			break
		}
		// Read through the reader: a path that is excluded now, or gone since it
		// was indexed, never reaches the answer.
		note, err := reader.Get(p)
		if err != nil {
			continue
		}
		snippet := merged[p].snippet
		// What the index holds is from when the note was last embedded. If the
		// note has changed since (or is another file at that path), the indexed
		// text is no longer in it and must not be shown.
		if merged[p].indexedHash != "" && merged[p].indexedHash != noteHash(*note) {
			if !merged[p].fromKeyword {
				continue
			}
		}
		if utf8.RuneCountInString(snippet) > maxSnippetRunes {
			snippet = snippetOf(snippet)
		}
		results = append(results, Hit{Path: note.Path, Title: titleOf(*note), Snippet: snippet, Score: merged[p].score})
	}
	mode := "keyword"
	if semanticRan {
		mode = "hybrid"
	}
	return Response{Mode: mode, Results: results}, nil
}

type semanticHit struct {
	path string
	text string
	hash string // the note's hash when it was embedded
}

// semanticHits ranks notes by their best-matching piece. The second value says
// whether the semantic half ran at all (a query that matches nothing still ran).
func (s *Service) semanticHits(ctx context.Context, query, scope string) ([]semanticHit, bool) {
	target, account, reason := s.localTarget()
	if reason != "" {
		return nil, false
	}
	s.mu.RLock()
	idx := s.idx
	usable := idx != nil && idx.ModelKey == target.ModelKey && len(idx.Notes) > 0
	s.mu.RUnlock()
	if !usable {
		return nil, false
	}
	embedCtx, cancel := context.WithTimeout(ctx, queryEmbedTimeout)
	defer cancel()
	vectors, err := s.embedder.Embed(embedCtx, account, target.Model, []string{query})
	if err != nil || len(vectors) != 1 {
		return nil, false
	}
	vector, ok := unit(vectors[0])
	if !ok {
		return nil, false
	}
	type scored struct {
		path  string
		text  string
		hash  string
		score float32
	}
	var best []scored
	prefix := strings.TrimSuffix(scope, "/")
	s.mu.RLock()
	for notePath, entry := range idx.Notes {
		if prefix != "" && notePath != prefix && !strings.HasPrefix(notePath, prefix+"/") {
			continue
		}
		var top *scored
		for _, c := range entry.Chunks {
			if len(c.Vec) != len(vector) {
				continue
			}
			if score := dot(vector, c.Vec); top == nil || score > top.score {
				top = &scored{path: notePath, text: c.Text, hash: entry.Hash, score: score}
			}
		}
		if top != nil {
			best = append(best, *top)
		}
	}
	s.mu.RUnlock()
	sort.Slice(best, func(i, j int) bool {
		if best[i].score != best[j].score {
			return best[i].score > best[j].score
		}
		return best[i].path < best[j].path
	})
	var hits []semanticHit
	for _, item := range best {
		if len(hits) == candidateLimit {
			break
		}
		if float64(item.score) < semanticFloor || float64(item.score) < semanticRelative*float64(best[0].score) {
			break
		}
		hits = append(hits, semanticHit{path: item.path, text: item.text, hash: item.hash})
	}
	return hits, true
}
