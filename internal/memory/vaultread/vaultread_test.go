package vaultread

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func writeFile(t *testing.T, root, relPath, content string) {
	t.Helper()
	full := filepath.Join(root, relPath)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir for %s: %v", relPath, err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", relPath, err)
	}
}

func TestGetReadsFrontmatterAndBody(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "Projects/Amadeus.md", "---\ntype: project\ntags:\n  - agent-gateway\n---\n\nBellek katmani icin plan.")

	r := New(root, nil)
	note, err := r.Get("Projects/Amadeus.md")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if note.Frontmatter["type"] != "project" {
		t.Fatalf("Frontmatter[type] = %v, want project", note.Frontmatter["type"])
	}
	if note.Body != "Bellek katmani icin plan." {
		t.Fatalf("Body = %q", note.Body)
	}
}

func TestGetNoFrontmatterYieldsWholeFileAsBody(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "notes/plain.md", "just a plain note, no frontmatter")

	r := New(root, nil)
	note, err := r.Get("notes/plain.md")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if note.Frontmatter != nil {
		t.Fatalf("Frontmatter = %v, want nil", note.Frontmatter)
	}
	if note.Body != "just a plain note, no frontmatter" {
		t.Fatalf("Body = %q", note.Body)
	}
}

func TestGetExcludedPathReturnsErrExcluded(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "Finances/2026-taxes.md", "hassas veri")

	r := New(root, []string{"Finances/"})
	_, err := r.Get("Finances/2026-taxes.md")
	if !errors.Is(err, ErrExcluded) {
		t.Fatalf("Get(excluded) err = %v, want ErrExcluded", err)
	}
}

func TestSearchFindsMatchesAndSkipsExcluded(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "Projects/Amadeus.md", "---\ntype: project\n---\n\nAgent gateway projesi.")
	writeFile(t, root, "Daily/2026-08-20.md", "---\ntype: daily\n---\n\nBugun agent gateway uzerinde calisildi.")
	writeFile(t, root, "Finances/private.md", "agent gateway maliyeti burada olmamali")

	r := New(root, []string{"Finances/"})
	results, err := r.Search("agent gateway")
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("Search results = %d, want 2 (Finances/ excluded): %+v", len(results), results)
	}
	for _, res := range results {
		if res.Path == "Finances/private.md" {
			t.Fatalf("excluded note leaked into search results: %+v", res)
		}
	}
}

func TestSearchIgnoresGitDir(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, ".git/some-internal-file.md", "agent gateway internals - should never surface")
	writeFile(t, root, "Projects/Amadeus.md", "agent gateway note")

	r := New(root, nil)
	results, err := r.Search("agent gateway")
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(results) != 1 || results[0].Path != "Projects/Amadeus.md" {
		t.Fatalf("Search results = %+v, want only Projects/Amadeus.md", results)
	}
}

func TestSearchMatchesFrontmatterValue(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "Projects/Amadeus.md", "---\ntype: project\ntags:\n  - agent-gateway\n---\n\nno keyword in body")

	r := New(root, nil)
	results, err := r.Search("agent-gateway")
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("Search results = %d, want 1 (frontmatter tag match)", len(results))
	}
}

func TestReadUnderRestrictsReadsToPrefixAndRejectsEscapes(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "Projects/Amadeus/allowed.md", "inside prefix")
	writeFile(t, root, "Projects/Other/blocked.md", "outside prefix")
	writeFile(t, root, "Private/secret.md", "excluded content")
	outside := t.TempDir()
	writeFile(t, outside, "escaped.md", "outside clone")
	if err := os.Symlink(filepath.Join(outside, "escaped.md"), filepath.Join(root, "Projects/Amadeus/escape.md")); err != nil {
		t.Fatal(err)
	}

	reader := New(root, []string{"Private/"})
	note, err := reader.ReadUnder("Projects/Amadeus", "allowed.md")
	if err != nil || note.Body != "inside prefix" {
		t.Fatalf("ReadUnder allowed note = %+v, %v", note, err)
	}
	for _, path := range []string{"../Other/blocked.md", "../../Private/secret.md", "/etc/passwd", "escape.md"} {
		if _, err := reader.ReadUnder("Projects/Amadeus", path); err == nil {
			t.Errorf("ReadUnder(%q) unexpectedly succeeded", path)
		}
	}
	if _, err := reader.ReadUnder("Private", "secret.md"); !errors.Is(err, ErrExcluded) {
		t.Fatalf("ReadUnder excluded prefix = %v, want ErrExcluded", err)
	}
	if _, err := reader.Get("Projects/Amadeus/escape.md"); !errors.Is(err, ErrOutsideRoot) {
		t.Fatalf("Get escaping symlink = %v, want ErrOutsideRoot", err)
	}
}

func TestSearchUnderRanksPathMatchesAndFoldsTurkishText(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "Projects/Amadeus/IŞIK.md", "only needle in the body")
	writeFile(t, root, "Projects/Amadeus/other.md", "needle in another note")
	writeFile(t, root, "Projects/Other/hidden-from-prefix.md", "needle Işık")

	hits, err := New(root, nil).SearchUnder("Projects/Amadeus", "ışık needle", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 || hits[0].Path != "Projects/Amadeus/IŞIK.md" || hits[0].Score <= hits[1].Score {
		t.Fatalf("SearchUnder ranked hits = %+v", hits)
	}
	if !strings.Contains(hits[0].Snippet, "IŞIK.md") || len([]rune(hits[0].Snippet)) > maxSnippetRunes {
		t.Fatalf("SearchUnder snippet = %q", hits[0].Snippet)
	}

	noteHits, err := New(root, nil).SearchUnder("Projects/Amadeus/IŞIK.md", "needle", 2)
	if err != nil || len(noteHits) != 1 || noteHits[0].Path != "Projects/Amadeus/IŞIK.md" {
		t.Fatalf("SearchUnder note prefix = %+v, %v", noteHits, err)
	}
}

func TestUnderScansStayWithinCanonicalPrefixAcrossSymlinks(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "Projects/A/allowed.md", "needle in the allowed note")
	writeFile(t, root, "Projects/A/nested/child.md", "needle in a normal child")
	writeFile(t, root, "Projects/B/secret.md", "needle in the other folder")
	writeFile(t, root, "Projects/Away/nearby.md", "needle outside the prefix")
	outside := t.TempDir()
	writeFile(t, outside, "outside.md", "needle outside the vault")
	if err := os.Symlink(filepath.Join(root, "Projects/B"), filepath.Join(root, "Projects/A/link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "outside.md"), filepath.Join(root, "Projects/A/external.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "Projects/A"), filepath.Join(root, "Projects/A/loop")); err != nil {
		t.Fatal(err)
	}

	reader := New(root, nil)
	hits, err := reader.SearchUnder("Projects/A", "needle", 10)
	if err != nil {
		t.Fatalf("SearchUnder: %v", err)
	}
	for _, hit := range hits {
		if strings.Contains(hit.Path, "Projects/B") || strings.Contains(hit.Path, "external") || strings.Contains(hit.Snippet, "other folder") || strings.Contains(hit.Snippet, "outside") {
			t.Fatalf("SearchUnder leaked content outside its prefix: %+v", hit)
		}
	}
	if len(hits) != 2 {
		t.Fatalf("SearchUnder hits = %+v, want the two regular notes", hits)
	}

	notes, truncated, err := reader.ListUnder("Projects/A", 10)
	if err != nil {
		t.Fatalf("ListUnder: %v", err)
	}
	paths := make([]string, len(notes))
	for index, note := range notes {
		paths[index] = note.Path
	}
	sort.Strings(paths)
	if truncated || !reflect.DeepEqual(paths, []string{"Projects/A/allowed.md", "Projects/A/nested/child.md"}) {
		t.Fatalf("ListUnder paths = %v, truncated=%v", paths, truncated)
	}
}

func TestListUnderCapsResultsAndExcludesHiddenAndConfiguredPaths(t *testing.T) {
	root := t.TempDir()
	for _, path := range []string{
		"Projects/Amadeus/one.md",
		"Projects/Amadeus/nested/two.md",
		"Projects/Amadeus/.hidden/secret.md",
		"Projects/Amadeus/_trash/removed.md",
		"Projects/Amadeus/Excluded/private.md",
	} {
		writeFile(t, root, path, "# Title\nbody")
	}

	reader := New(root, []string{"Projects/Amadeus/Excluded/"})
	notes, truncated, err := reader.ListUnder("Projects/Amadeus", 1)
	if err != nil {
		t.Fatal(err)
	}
	if !truncated || len(notes) != 1 {
		t.Fatalf("ListUnder cap = %d, truncated %v", len(notes), truncated)
	}
	all, truncated, err := reader.ListUnder("Projects/Amadeus", 10)
	if err != nil {
		t.Fatal(err)
	}
	paths := make([]string, len(all))
	for index := range all {
		paths[index] = all[index].Path
	}
	if truncated || !reflect.DeepEqual(paths, []string{"Projects/Amadeus/nested/two.md", "Projects/Amadeus/one.md"}) {
		t.Fatalf("ListUnder paths = %v, truncated=%v", paths, truncated)
	}
}

func TestBrowseAndResolveValidatePathsCountNotesAndFoldTurkishNames(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "Istanbul/İstanbul.md", "# İstanbul")
	writeFile(t, root, "Projects/Amadeus.md", "# Project")
	writeFile(t, root, "Projects/Amadeus.txt", "not markdown")
	writeFile(t, root, ".hidden/private.md", "hidden")
	writeFile(t, root, ".git/internal.md", "git")
	writeFile(t, root, "_trash/deleted.md", "trash")
	writeFile(t, root, "Excluded/secret.md", "excluded")
	writeFile(t, root, "Folder/nested/deep.md", "deep")
	outside := t.TempDir()
	writeFile(t, outside, "outside.md", "not in clone")
	if err := os.Symlink(outside, filepath.Join(root, "Folder", "outside-link")); err != nil {
		t.Fatal(err)
	}

	reader := New(root, []string{"Excluded/"})
	entries, err := reader.Browse("", "")
	if err != nil {
		t.Fatal(err)
	}
	paths := make([]string, len(entries))
	for index, entry := range entries {
		paths[index] = entry.Path
	}
	if !reflect.DeepEqual(paths, []string{"Folder", "Istanbul", "Projects"}) {
		t.Fatalf("root browse paths = %v", paths)
	}
	folder, err := reader.Resolve("Folder")
	if err != nil || folder.Type != "folder" || folder.Notes != 1 {
		t.Fatalf("Resolve Folder = %+v, %v", folder, err)
	}
	notes, err := reader.Browse("Istanbul", "")
	if err != nil || len(notes) != 1 || notes[0].Type != "note" {
		t.Fatalf("Istanbul browse = %+v, %v", notes, err)
	}
	matches, err := reader.Browse("", "istanbul")
	if err != nil || len(matches) != 2 {
		t.Fatalf("Turkish insensitive browse = %+v, %v", matches, err)
	}
	for _, bad := range []string{"../outside", "/tmp", "Excluded", "Folder/outside-link"} {
		if _, err := reader.Resolve(bad); err == nil {
			t.Errorf("Resolve(%q) unexpectedly succeeded", bad)
		}
	}
	if _, err := reader.Resolve("Projects/Amadeus.md"); err != nil {
		t.Fatalf("Resolve note = %v", err)
	}
	if _, err := reader.Resolve("Projects/Amadeus.txt"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("Resolve non-Markdown path = %v", err)
	}
}

func TestBrowseCapsFolderNoteCountsAndSearchResults(t *testing.T) {
	root := t.TempDir()
	for index := 0; index < maxBrowseNotes+1; index++ {
		writeFile(t, root, filepath.Join("Large", fmt.Sprintf("%04d.md", index)), "note")
	}
	reader := New(root, nil)
	entries, err := reader.Browse("", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Notes != maxBrowseNotes || !entries[0].NotesCapped {
		t.Fatalf("capped folder count = %+v", entries)
	}
	searchRoot := t.TempDir()
	for index := 0; index < maxBrowseHits+1; index++ {
		writeFile(t, searchRoot, fmt.Sprintf("match-%02d.md", index), "note")
	}
	search, err := New(searchRoot, nil).Browse("", "match")
	if err != nil || len(search) != maxBrowseHits {
		t.Fatalf("capped search result count = %d, %v", len(search), err)
	}
}
