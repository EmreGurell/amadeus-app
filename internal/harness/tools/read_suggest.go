package tools

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	readMaxSuggestions = 3
	// A directory with tens of thousands of entries is not worth listing in
	// full for a typo hint.
	readSuggestScanLimit = 5000
)

// notFoundWithSuggestions is the not_found result for a missing Read path. When
// the same directory holds a similarly named file the model most likely meant
// (case slip, one-character typo, same stem with another extension) the hint
// saves a Glob round trip. Candidates go through Workdir.Resolve, so a file the
// model may not read (outside the roots, secret) is never named; any listing
// failure silently yields the plain error.
func (w *Workdir) notFoundWithSuggestions(path string) Result {
	msg := fmt.Sprintf("%s bulunamadı", path)
	if names := w.similarFiles(path); len(names) > 0 {
		msg += " (benzer: " + strings.Join(names, ", ") + ")"
	}
	return Fail(ClassNotFound, "%s", msg)
}

func (w *Workdir) similarFiles(path string) []string {
	joined, err := w.join(path)
	if err != nil {
		return nil
	}
	dir := filepath.Dir(joined)
	realDir, err := w.Resolve(dir)
	if err != nil {
		return nil
	}
	f, err := os.Open(realDir)
	if err != nil {
		return nil
	}
	defer f.Close()
	entries, err := f.ReadDir(readSuggestScanLimit)
	if err != nil && len(entries) == 0 {
		return nil
	}

	base := filepath.Base(joined)
	type scored struct {
		name string
		rank int
	}
	var found []scored
	for _, e := range entries {
		if e.IsDir() || e.Name() == base || secretFileName(e.Name()) {
			continue
		}
		rank := similarityRank(base, e.Name())
		if rank < 0 {
			continue
		}
		if _, err := w.Resolve(filepath.Join(dir, e.Name())); err != nil {
			continue
		}
		found = append(found, scored{e.Name(), rank})
	}
	sort.Slice(found, func(i, j int) bool {
		if found[i].rank != found[j].rank {
			return found[i].rank < found[j].rank
		}
		return found[i].name < found[j].name
	})
	if len(found) > readMaxSuggestions {
		found = found[:readMaxSuggestions]
	}
	shown := filepath.Dir(path)
	out := make([]string, 0, len(found))
	for _, s := range found {
		if shown == "." {
			out = append(out, s.name)
		} else {
			out = append(out, filepath.Join(shown, s.name))
		}
	}
	return out
}

// similarityRank is 0 for a case-only difference, 1 for a single-character
// edit, 2 for the same stem under another extension or a suffixed sibling
// (foo.go / foo_test.go); -1 when the names are unrelated.
func similarityRank(want, have string) int {
	w, h := strings.ToLower(want), strings.ToLower(have)
	if w == h {
		return 0
	}
	if utf8.RuneCountInString(w) >= 5 && withinOneEdit(w, h) {
		return 1
	}
	stem := strings.TrimSuffix(w, filepath.Ext(w))
	if utf8.RuneCountInString(stem) < 2 {
		return -1
	}
	if strings.TrimSuffix(h, filepath.Ext(h)) == stem {
		return 2
	}
	if rest, ok := strings.CutPrefix(h, stem); ok && rest != "" && strings.ContainsRune("._-", rune(rest[0])) {
		return 2
	}
	return -1
}

// withinOneEdit reports whether a and b differ by at most one inserted,
// deleted or substituted character.
func withinOneEdit(a, b string) bool {
	ra, rb := []rune(a), []rune(b)
	if len(ra) < len(rb) {
		ra, rb = rb, ra
	}
	if len(ra)-len(rb) > 1 {
		return false
	}
	i := 0
	for i < len(rb) && ra[i] == rb[i] {
		i++
	}
	if i == len(rb) {
		return true // equal, or one trailing extra character
	}
	if len(ra) == len(rb) {
		return string(ra[i+1:]) == string(rb[i+1:])
	}
	return string(ra[i+1:]) == string(rb[i:])
}
