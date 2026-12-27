package vaultread

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxBrowseNotes  = 1000
	maxBrowseHits   = 50
	maxSnippetRunes = 240
)

// Entry describes a safe vault folder or Markdown note.
type Entry struct {
	Path        string `json:"path"`
	Name        string `json:"name"`
	Type        string `json:"type"`
	Notes       int    `json:"notes,omitempty"`
	NotesCapped bool   `json:"notes_capped,omitempty"`
}

// SearchHit is a term-ranked note match under a folder prefix.
type SearchHit struct {
	Path    string `json:"path"`
	Snippet string `json:"snippet"`
	Score   int    `json:"score"`
}

// ResolveNoCount validates ref exactly like Resolve but never walks a folder to
// count its notes. Scope checks that run on every tool call use it so reading
// one note does not scan a large folder tree first.
func (r *Reader) ResolveNoCount(ref string) (Entry, error) {
	alias, full, canonical, err := r.resolveExisting(ref, true)
	if err != nil {
		return Entry{}, err
	}
	if hiddenPath(alias) || hiddenPath(canonical) {
		return Entry{}, ErrInvalidPath
	}
	info, err := os.Stat(full)
	if err != nil {
		return Entry{}, fmt.Errorf("vaultread: stat %s: %w", alias, err)
	}
	if info.IsDir() {
		name := path.Base(alias)
		if alias == "" {
			name = filepath.Base(filepath.Clean(r.ClonePath))
		}
		return Entry{Path: alias, Name: name, Type: "folder"}, nil
	}
	if !isMarkdown(alias) {
		return Entry{}, ErrInvalidPath
	}
	return Entry{Path: alias, Name: path.Base(alias), Type: "note"}, nil
}

// Resolve validates a vault-relative folder or Markdown note path.
func (r *Reader) Resolve(ref string) (Entry, error) {
	alias, full, canonical, err := r.resolveExisting(ref, true)
	if err != nil {
		return Entry{}, err
	}
	if hiddenPath(alias) || hiddenPath(canonical) {
		return Entry{}, ErrInvalidPath
	}
	info, err := os.Stat(full)
	if err != nil {
		return Entry{}, fmt.Errorf("vaultread: stat %s: %w", alias, err)
	}
	if info.IsDir() {
		count, capped, err := r.countNotes(alias, maxBrowseNotes)
		if err != nil {
			return Entry{}, err
		}
		name := path.Base(alias)
		if alias == "" {
			name = filepath.Base(filepath.Clean(r.ClonePath))
		}
		return Entry{Path: alias, Name: name, Type: "folder", Notes: count, NotesCapped: capped}, nil
	}
	if !isMarkdown(alias) {
		return Entry{}, ErrInvalidPath
	}
	return Entry{Path: alias, Name: path.Base(alias), Type: "note"}, nil
}

// Browse lists immediate folders and Markdown notes, or searches names and
// paths across the vault when query is non-empty.
func (r *Reader) Browse(relPath, query string) ([]Entry, error) {
	alias, full, canonical, err := r.resolveExisting(relPath, true)
	if err != nil {
		return nil, err
	}
	if hiddenPath(alias) || hiddenPath(canonical) {
		return nil, ErrInvalidPath
	}
	info, err := os.Stat(full)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, ErrInvalidPath
	}
	if strings.TrimSpace(query) != "" {
		return r.searchEntries(foldSearch(query))
	}

	children, err := os.ReadDir(full)
	if err != nil {
		return nil, err
	}
	entries := make([]Entry, 0, len(children))
	for _, child := range children {
		childAlias := joinVaultPath(alias, child.Name())
		childFull := filepath.Join(full, child.Name())
		if hiddenPath(childAlias) || r.isExcluded(childAlias) {
			continue
		}
		resolved, _, childCanonical, resolveErr := r.resolveExisting(childAlias, false)
		if resolveErr != nil || r.isExcluded(childCanonical) || hiddenPath(childCanonical) {
			continue
		}
		childInfo, statErr := os.Stat(childFull)
		if statErr != nil {
			continue
		}
		if childInfo.IsDir() {
			count, capped, countErr := r.countNotes(resolved, maxBrowseNotes)
			if countErr != nil {
				continue
			}
			entries = append(entries, Entry{Path: childAlias, Name: child.Name(), Type: "folder", Notes: count, NotesCapped: capped})
			continue
		}
		if isMarkdown(childAlias) {
			entries = append(entries, Entry{Path: childAlias, Name: child.Name(), Type: "note"})
		}
	}
	sortEntries(entries)
	return entries, nil
}

// ReadUnder reads one Markdown note located inside prefix. relPath is relative
// to prefix; the returned Note.Path remains relative to the vault clone.
func (r *Reader) ReadUnder(prefix, relPath string) (*Note, error) {
	prefixAlias, prefixFull, prefixCanonical, err := r.resolveExisting(prefix, true)
	if err != nil {
		return nil, err
	}
	if hiddenPath(prefixAlias) || hiddenPath(prefixCanonical) {
		return nil, ErrInvalidPath
	}
	prefixInfo, err := os.Stat(prefixFull)
	if err != nil {
		return nil, err
	}
	if !prefixInfo.IsDir() {
		return nil, ErrInvalidPath
	}
	cleanRel, err := normalizeRelative(relPath, false)
	if err != nil || !isMarkdown(cleanRel) {
		return nil, ErrInvalidPath
	}
	alias := joinVaultPath(prefixAlias, cleanRel)
	if hiddenPath(alias) || r.isExcluded(alias) {
		return nil, ErrExcluded
	}
	canonicalAlias, full, canonical, err := r.resolveExisting(alias, false)
	if err != nil {
		return nil, err
	}
	if r.isExcluded(canonical) || hiddenPath(canonical) {
		return nil, ErrExcluded
	}
	if !pathWithin(prefixCanonical, canonical) {
		return nil, ErrOutsideRoot
	}
	info, err := os.Stat(full)
	if err != nil {
		return nil, err
	}
	if info.IsDir() || !isMarkdown(canonicalAlias) {
		return nil, ErrInvalidPath
	}
	return r.Get(canonicalAlias)
}

// ListUnder returns up to limit notes under prefix in vault-relative order.
func (r *Reader) ListUnder(prefix string, limit int) ([]Note, bool, error) {
	if limit <= 0 {
		return nil, false, ErrInvalidPath
	}
	aliases, truncated, err := r.noteAliasesUnder(prefix, limit)
	if err != nil {
		return nil, false, err
	}
	notes := make([]Note, 0, len(aliases))
	for _, alias := range aliases {
		note, readErr := r.Get(alias)
		if readErr != nil {
			if errors.Is(readErr, ErrExcluded) || errors.Is(readErr, os.ErrNotExist) {
				continue
			}
			return nil, false, readErr
		}
		notes = append(notes, *note)
	}
	return notes, truncated, nil
}

// SearchUnder performs plain term matching within prefix. A path match weighs
// three points and a body match one point for each distinct query term.
func (r *Reader) SearchUnder(prefix, query string, limit int) ([]SearchHit, error) {
	if limit <= 0 {
		return nil, ErrInvalidPath
	}
	terms := searchTerms(query)
	if len(terms) == 0 {
		return []SearchHit{}, nil
	}
	var aliases []string
	// An empty prefix is the whole vault.
	prefixAlias, prefixFull, prefixCanonical, err := r.resolveExisting(prefix, strings.TrimSpace(prefix) == "")
	if err != nil {
		return nil, err
	}
	if hiddenPath(prefixAlias) || hiddenPath(prefixCanonical) || r.isExcluded(prefixAlias) || r.isExcluded(prefixCanonical) {
		return nil, ErrExcluded
	}
	prefixInfo, err := os.Stat(prefixFull)
	if err != nil {
		return nil, err
	}
	if prefixInfo.IsDir() {
		aliases, _, err = r.noteAliasesUnder(prefixAlias, 0)
	} else if isMarkdown(prefixAlias) {
		aliases = []string{prefixAlias}
	} else {
		return nil, ErrInvalidPath
	}
	if err != nil {
		return nil, err
	}
	hits := make([]SearchHit, 0)
	for _, alias := range aliases {
		note, readErr := r.Get(alias)
		if readErr != nil {
			if errors.Is(readErr, ErrExcluded) || errors.Is(readErr, os.ErrNotExist) {
				continue
			}
			return nil, readErr
		}
		foldedPath := foldSearch(note.Path)
		foldedBody := foldSearch(note.Body)
		score := 0
		bestTerm := ""
		bestPathMatch := false
		bestScore := 0
		for _, term := range terms {
			pathMatch := strings.Contains(foldedPath, term)
			bodyMatch := strings.Contains(foldedBody, term)
			if pathMatch {
				score += 3
			}
			if bodyMatch {
				score++
			}
			candidateScore := 0
			if pathMatch {
				candidateScore += 3
			}
			if bodyMatch {
				candidateScore++
			}
			if candidateScore > bestScore {
				bestTerm = term
				bestPathMatch = pathMatch && !bodyMatch
				bestScore = candidateScore
			}
		}
		if score == 0 {
			continue
		}
		snippetSource := note.Body
		if bestPathMatch {
			snippetSource = note.Path
		}
		hits = append(hits, SearchHit{
			Path:    note.Path,
			Snippet: makeSnippet(snippetSource, bestTerm),
			Score:   score,
		})
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].Path < hits[j].Path
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, nil
}

func (r *Reader) searchEntries(query string) ([]Entry, error) {
	root, err := r.rootPath()
	if err != nil {
		return nil, err
	}
	items, err := r.walkItems("", root)
	if err != nil {
		return nil, err
	}
	entries := make([]Entry, 0)
	for _, item := range items {
		name := path.Base(item.alias)
		if item.alias == "" {
			continue
		}
		if !strings.Contains(foldSearch(name), query) && !strings.Contains(foldSearch(item.alias), query) {
			continue
		}
		if item.isDir {
			entries = append(entries, Entry{Path: item.alias, Name: name, Type: "folder"})
		} else if isMarkdown(item.alias) {
			entries = append(entries, Entry{Path: item.alias, Name: name, Type: "note"})
		}
	}
	sortEntries(entries)
	if len(entries) > maxBrowseHits {
		entries = entries[:maxBrowseHits]
	}
	return entries, nil
}

func (r *Reader) countNotes(prefix string, limit int) (int, bool, error) {
	aliases, truncated, err := r.noteAliasesUnder(prefix, limit)
	if err != nil {
		return 0, false, err
	}
	return len(aliases), truncated, nil
}

func (r *Reader) noteAliasesUnder(prefix string, limit int) ([]string, bool, error) {
	alias, full, canonical, err := r.resolveExisting(prefix, true)
	if err != nil {
		return nil, false, err
	}
	if hiddenPath(alias) || hiddenPath(canonical) || r.isExcluded(alias) || r.isExcluded(canonical) {
		return nil, false, ErrExcluded
	}
	info, err := os.Stat(full)
	if err != nil {
		return nil, false, err
	}
	if !info.IsDir() {
		return nil, false, ErrInvalidPath
	}
	items, err := r.walkItems(alias, full)
	if err != nil {
		return nil, false, err
	}
	notes := make([]string, 0)
	for _, item := range items {
		if !item.isDir && isMarkdown(item.alias) {
			notes = append(notes, item.alias)
			if limit > 0 && len(notes) > limit {
				return notes[:limit], true, nil
			}
		}
	}
	sort.Strings(notes)
	return notes, false, nil
}

type walkedItem struct {
	alias string
	full  string
	isDir bool
}

func (r *Reader) walkItems(startAlias, startFull string) ([]walkedItem, error) {
	root, err := r.rootPath()
	if err != nil {
		return nil, err
	}
	_, startCanonical, err := resolveWithin(root, startFull)
	if err != nil {
		return nil, err
	}
	type pendingDir struct{ alias, full string }
	stack := []pendingDir{{alias: startAlias, full: startFull}}
	seen := make(map[string]struct{})
	items := make([]walkedItem, 0)
	for len(stack) > 0 {
		last := len(stack) - 1
		directory := stack[last]
		stack = stack[:last]
		realDir, canonicalDir, resolveErr := resolveWithin(root, directory.full)
		if resolveErr != nil || !pathWithin(startCanonical, canonicalDir) || hiddenPath(directory.alias) || hiddenPath(canonicalDir) || r.isExcluded(directory.alias) || r.isExcluded(canonicalDir) {
			continue
		}
		if _, exists := seen[realDir]; exists {
			continue
		}
		seen[realDir] = struct{}{}
		entries, readErr := os.ReadDir(realDir)
		if readErr != nil {
			if directory.alias == startAlias {
				return nil, readErr
			}
			continue
		}
		for index := len(entries) - 1; index >= 0; index-- {
			child := entries[index]
			alias := joinVaultPath(directory.alias, child.Name())
			if hiddenPath(alias) || r.isExcluded(alias) {
				continue
			}
			candidate := filepath.Join(realDir, child.Name())
			real, canonical, childErr := resolveWithin(root, candidate)
			if childErr != nil || !pathWithin(startCanonical, canonical) || hiddenPath(canonical) || r.isExcluded(canonical) {
				continue
			}
			info, statErr := os.Stat(real)
			if statErr != nil {
				continue
			}
			item := walkedItem{alias: alias, full: real, isDir: info.IsDir()}
			items = append(items, item)
			if item.isDir {
				stack = append(stack, pendingDir{alias: alias, full: real})
			}
		}
	}
	return items, nil
}

func (r *Reader) resolveExisting(rawPath string, allowEmpty bool) (alias, full, canonical string, err error) {
	alias, err = normalizeRelative(rawPath, allowEmpty)
	if err != nil {
		return "", "", "", err
	}
	if alias != "" && r.isExcluded(alias) {
		return "", "", "", ErrExcluded
	}
	root, err := r.rootPath()
	if err != nil {
		return "", "", "", err
	}
	target := root
	if alias != "" {
		target = filepath.Join(root, filepath.FromSlash(alias))
	}
	full, canonical, err = resolveWithin(root, target)
	if err != nil {
		return "", "", "", err
	}
	if r.isExcluded(canonical) {
		return "", "", "", ErrExcluded
	}
	return alias, full, canonical, nil
}

func (r *Reader) rootPath() (string, error) {
	if r == nil || strings.TrimSpace(r.ClonePath) == "" {
		return "", os.ErrNotExist
	}
	root, err := filepath.Abs(r.ClonePath)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(root)
}

func resolveWithin(root, target string) (string, string, error) {
	real, err := filepath.EvalSymlinks(target)
	if err != nil {
		return "", "", fmt.Errorf("vaultread: resolve path: %w", err)
	}
	relative, err := filepath.Rel(root, real)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return "", "", ErrOutsideRoot
	}
	canonical := ""
	if relative != "." {
		canonical = filepath.ToSlash(relative)
	}
	return real, canonical, nil
}

func normalizeRelative(rawPath string, allowEmpty bool) (string, error) {
	slashPath := strings.ReplaceAll(rawPath, "\\", "/")
	if slashPath == "" {
		if allowEmpty {
			return "", nil
		}
		return "", ErrInvalidPath

	}
	if path.IsAbs(slashPath) || filepath.IsAbs(filepath.FromSlash(slashPath)) || hasWindowsVolume(slashPath) {
		return "", ErrInvalidPath
	}
	for _, part := range strings.Split(slashPath, "/") {
		if part == ".." {
			return "", ErrInvalidPath
		}
	}
	clean := path.Clean(slashPath)
	if clean == "." {
		if allowEmpty {
			return "", nil
		}
		return "", ErrInvalidPath
	}
	return clean, nil
}

func hasWindowsVolume(value string) bool {
	return len(value) >= 2 && ((value[0] >= 'a' && value[0] <= 'z') || (value[0] >= 'A' && value[0] <= 'Z')) && value[1] == ':'
}

func hiddenPath(value string) bool {
	for _, part := range strings.Split(filepath.ToSlash(value), "/") {
		if part == "" {
			continue
		}
		if strings.HasPrefix(part, ".") || SameName(part) == "_trash" {
			return true
		}
	}
	return false
}

func isMarkdown(value string) bool {
	return strings.EqualFold(path.Ext(value), ".md")
}

func joinVaultPath(base, name string) string {
	if base == "" {
		return name
	}
	return path.Join(base, name)
}

func pathWithin(base, target string) bool {
	if base == "" {
		return !filepath.IsAbs(target) && target != ".." && !strings.HasPrefix(target, ".."+string(filepath.Separator))
	}
	relative, err := filepath.Rel(base, target)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && !filepath.IsAbs(relative)
}

func sortEntries(entries []Entry) {
	sort.Slice(entries, func(i, j int) bool {
		left := foldSearch(entries[i].Name)
		right := foldSearch(entries[j].Name)
		if left != right {
			return left < right
		}
		return entries[i].Path < entries[j].Path
	})
}

func foldSearch(value string) string {
	var b strings.Builder
	for _, r := range value {
		switch r {
		case 'İ', 'ı', 'I', 'i':
			b.WriteByte('i')
		case 'ç', 'Ç':
			b.WriteByte('c')
		case 'ğ', 'Ğ':
			b.WriteByte('g')
		case 'ö', 'Ö':
			b.WriteByte('o')
		case 'ş', 'Ş':
			b.WriteByte('s')
		case 'ü', 'Ü':
			b.WriteByte('u')
		default:
			lowered := unicode.ToLower(r)
			b.WriteRune(lowered)
		}
	}
	return b.String()
}

func searchTerms(query string) []string {
	folded := foldSearch(query)
	terms := make([]string, 0)
	var term strings.Builder
	for _, r := range folded {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			term.WriteRune(r)
			continue
		}
		if term.Len() > 0 {
			terms = append(terms, term.String())
			term.Reset()
		}
	}
	if term.Len() > 0 {
		terms = append(terms, term.String())
	}
	return terms
}

func makeSnippet(value, term string) string {
	runes := []rune(value)
	if len(runes) <= maxSnippetRunes {
		return value
	}
	folded := foldSearch(value)
	match := strings.Index(folded, term)
	if match < 0 {
		return string(runes[:maxSnippetRunes])
	}
	matchRune := utf8.RuneCountInString(folded[:match])
	start := matchRune - (maxSnippetRunes-len([]rune(term)))/2
	if start < 0 {
		start = 0
	}
	if start+maxSnippetRunes > len(runes) {
		start = len(runes) - maxSnippetRunes
	}
	return string(runes[start : start+maxSnippetRunes])
}

// ResolveNew is where a note that does not exist yet would stand: its cleaned
// relative path and its full path below the folder's real location. The rules
// are those of reading (no excluded, hidden or outside path), judged on the
// nearest folder that exists, so a symlink above it cannot lead out.
func (r *Reader) ResolveNew(rawPath string) (alias, full string, err error) {
	alias, err = normalizeRelative(rawPath, false)
	if err != nil {
		return "", "", err
	}
	if !isMarkdown(alias) || strings.TrimSuffix(path.Base(alias), path.Ext(alias)) == "" || strings.ContainsFunc(alias, unicode.IsControl) {
		return "", "", ErrInvalidPath
	}
	if hiddenPath(alias) || r.isExcluded(alias) {
		return "", "", ErrExcluded
	}
	root, err := r.rootPath()
	if err != nil {
		return "", "", err
	}
	parent, rest := path.Dir(alias), path.Base(alias)
	for {
		if parent == "." {
			parent = ""
		}
		target := filepath.Join(root, filepath.FromSlash(parent))
		if _, statErr := os.Lstat(target); statErr == nil {
			real, canonical, resolveErr := resolveWithin(root, target)
			if resolveErr != nil {
				return "", "", resolveErr
			}
			if info, dirErr := os.Stat(real); dirErr != nil || !info.IsDir() {
				return "", "", ErrInvalidPath
			}
			final := joinVaultPath(canonical, rest)
			if hiddenPath(final) || r.isExcluded(final) {
				return "", "", ErrExcluded
			}
			return alias, filepath.Join(real, filepath.FromSlash(rest)), nil
		} else if !errors.Is(statErr, os.ErrNotExist) || parent == "" {
			return "", "", statErr
		}
		parent, rest = path.Dir(parent), path.Join(path.Base(parent), rest)
	}
}

// ResolveNote is an existing note's cleaned relative path and the real file
// behind it, under the rules of Get.
func (r *Reader) ResolveNote(rawPath string) (alias, full string, err error) {
	alias, full, canonical, err := r.resolveExisting(rawPath, false)
	if err != nil {
		return "", "", err
	}
	if hiddenPath(alias) || hiddenPath(canonical) {
		return "", "", ErrExcluded
	}
	if !isMarkdown(alias) || !isMarkdown(full) {
		return "", "", ErrInvalidPath
	}
	return alias, full, nil
}
