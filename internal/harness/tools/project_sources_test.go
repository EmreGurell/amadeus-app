package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/memory/vaultread"
)

type fakeProjectSourcesClient struct {
	searchHits   []agents.ProjectSourceSearchHit
	searchErr    error
	readPage     agents.ProjectSourceReadResult
	readErr      error
	sources      []agents.ProjectSource
	sourcesErr   error
	sourcesCalls int
	query        string
	searchLimit  int
	projectID    int
	sourceID     int
	offset       int
	readLimit    int
}

func (f *fakeProjectSourcesClient) Sources(_ context.Context, projectID int) ([]agents.ProjectSource, error) {
	f.projectID = projectID
	f.sourcesCalls++
	return f.sources, f.sourcesErr
}

func (f *fakeProjectSourcesClient) Search(_ context.Context, projectID int, query string, limit int) ([]agents.ProjectSourceSearchHit, error) {
	f.projectID, f.query, f.searchLimit = projectID, query, limit
	return f.searchHits, f.searchErr
}

func (f *fakeProjectSourcesClient) Read(_ context.Context, projectID, sourceID, offset, limit int) (agents.ProjectSourceReadResult, error) {
	f.projectID, f.sourceID, f.offset, f.readLimit = projectID, sourceID, offset, limit
	return f.readPage, f.readErr
}

func projectSourcesToolInput(t *testing.T, value any) json.RawMessage {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func writeProjectVaultNote(t *testing.T, root, relativePath, content string) {
	t.Helper()
	fullPath := filepath.Join(root, filepath.FromSlash(relativePath))
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fullPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestProjectSourcesSearchReturnsReferenceHitsAndDefaultsLimit(t *testing.T) {
	client := &fakeProjectSourcesClient{searchHits: []agents.ProjectSourceSearchHit{{
		SourceID: 12, Title: "Guide\nsecond line", Seq: 3, Snippet: "matching source text",
	}}}
	tool := NewProjectSourcesSearch(client, 77)
	result := tool.Execute(context.Background(), projectSourcesToolInput(t, map[string]any{"query": "root word"}))
	if result.IsError || client.projectID != 77 || client.query != "root word" || client.searchLimit != projectSourcesSearchDefault {
		t.Fatalf("search result=%+v client=%+v", result, client)
	}
	if !strings.HasPrefix(result.Output, projectSourcesReferenceNotice+"\n\n[12] Guide second line · parça #3\nmatching source text") {
		t.Fatalf("search output = %q", result.Output)
	}
}

func TestProjectSourcesSearchMixesBackendAndVaultHitsWithinLimit(t *testing.T) {
	root := t.TempDir()
	writeProjectVaultNote(t, root, "Projects/Amadeus/needle.md", "# Vault note\nneedle from the live vault")
	client := &fakeProjectSourcesClient{
		searchHits: []agents.ProjectSourceSearchHit{
			{SourceID: 1, Title: "Backend one", Seq: 0, Snippet: "backend match one"},
			{SourceID: 2, Title: "Backend two", Seq: 0, Snippet: "backend match two"},
		},
		sources: []agents.ProjectSource{{
			ID: 7, Kind: "vault", Status: "ready", VaultRef: "Projects/Amadeus", RefKind: "folder",
		}},
	}
	tool := NewProjectSourcesSearchWithVault(client, 77, vaultread.New(root, nil), nil)
	result := tool.Execute(context.Background(), projectSourcesToolInput(t, map[string]any{"query": "needle", "limit": 3}))
	if result.IsError || client.searchLimit != 3 {
		t.Fatalf("combined search = %+v, client=%+v", result, client)
	}
	backendAt := strings.Index(result.Output, "[1] Backend one")
	vaultAt := strings.Index(result.Output, "[7] <Projects/Amadeus> · Projects/Amadeus/needle.md")
	secondBackendAt := strings.Index(result.Output, "[2] Backend two")
	if backendAt < 0 || vaultAt <= backendAt || secondBackendAt <= vaultAt {
		t.Fatalf("search results are not interleaved: %s", result.Output)
	}
	if strings.Contains(result.Output, "vault match beyond limit") {
		t.Fatalf("combined results exceeded the requested limit: %s", result.Output)
	}
}

func TestProjectSourcesReadListsFolderNotesAndReadsAllowedFrontmatter(t *testing.T) {
	root := t.TempDir()
	writeProjectVaultNote(t, root, "Projects/Amadeus/notes/plan.md", "---\ntitle: Plan\ntags: [work, source]\ndate: 2026-10-12\nsecret: private\n---\n# Plan heading\nabcdef")
	client := &fakeProjectSourcesClient{sources: []agents.ProjectSource{{
		ID: 8, Kind: "vault", Status: "ready", VaultRef: "Projects/Amadeus", RefKind: "folder",
	}}}
	tool := NewProjectSourcesReadWithVault(client, 77, vaultread.New(root, nil), nil)
	listed := tool.Execute(context.Background(), projectSourcesToolInput(t, map[string]any{"source_id": 8}))
	if listed.IsError || !strings.Contains(listed.Output, "Projects/Amadeus/notes/plan.md — Plan heading") {
		t.Fatalf("folder list = %+v", listed)
	}
	page := tool.Execute(context.Background(), projectSourcesToolInput(t, map[string]any{
		"source_id": 8, "path": "notes/plan.md", "offset": 15, "limit": 3,
	}))
	if page.IsError || !strings.Contains(page.Output, "title: Plan · tags: [work source] · date: 2026-10-12") || !strings.Contains(page.Output, "abc") || strings.Contains(page.Output, "secret") {
		t.Fatalf("vault note page = %+v", page)
	}
	if !strings.Contains(page.Output, "ProjectSourcesRead offset=18") {
		t.Fatalf("vault page has no continuation hint: %s", page.Output)
	}
}

func TestProjectSourcesReadRejectsVaultPathEscapesAndExcludedNotes(t *testing.T) {
	root := t.TempDir()
	writeProjectVaultNote(t, root, "Projects/Amadeus/allowed.md", "allowed")
	writeProjectVaultNote(t, root, "Private/secret.md", "secret")
	reader := vaultread.New(root, []string{"Private/"})
	client := &fakeProjectSourcesClient{sources: []agents.ProjectSource{{
		ID: 9, Kind: "vault", Status: "ready", VaultRef: "Projects/Amadeus", RefKind: "folder",
	}}}
	tool := NewProjectSourcesReadWithVault(client, 77, reader, nil)
	for _, requestedPath := range []string{"../../Private/secret.md", "../allowed.md"} {
		result := tool.Execute(context.Background(), projectSourcesToolInput(t, map[string]any{
			"source_id": 9, "path": requestedPath,
		}))
		if !result.IsError || !strings.HasPrefix(result.Output, ClassInvalidInput+":") || strings.Contains(result.Output, "secret") {
			t.Errorf("path %q result = %+v", requestedPath, result)
		}
	}
	client.sources[0].VaultRef = "Private/secret.md"
	client.sources[0].RefKind = "note"
	result := tool.Execute(context.Background(), projectSourcesToolInput(t, map[string]any{"source_id": 9}))
	if !result.IsError || !strings.HasPrefix(result.Output, ClassInvalidInput+":") || strings.Contains(result.Output, "secret") {
		t.Fatalf("excluded note result = %+v", result)
	}
}

func TestProjectSourcesEnforceVaultScopesOnCanonicalSymlinkTargets(t *testing.T) {
	root := t.TempDir()
	writeProjectVaultNote(t, root, "Projects/allowed.md", "allowed needle")
	writeProjectVaultNote(t, root, "Personal/secret.md", "confidential needle")
	writeProjectVaultNote(t, root, "Personal/folder/inside.md", "confidential folder needle")
	if err := os.Symlink(filepath.Join(root, "Personal/secret.md"), filepath.Join(root, "Projects/linked.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "Personal/folder"), filepath.Join(root, "Projects/linked-folder")); err != nil {
		t.Fatal(err)
	}

	client := &fakeProjectSourcesClient{sources: []agents.ProjectSource{
		{ID: 41, Kind: "vault", Status: "ready", VaultRef: "Projects/linked.md", RefKind: "note"},
		{ID: 42, Kind: "vault", Status: "ready", VaultRef: "Projects/linked-folder", RefKind: "folder"},
	}}
	reader := vaultread.New(root, nil)
	search := NewProjectSourcesSearchWithVault(client, 77, reader, []string{"Projects"}).Execute(
		context.Background(), projectSourcesToolInput(t, map[string]any{"query": "needle", "limit": 10}),
	)
	if search.IsError || strings.Contains(search.Output, "confidential") || strings.Contains(search.Output, "Personal/") || strings.Contains(search.Output, "linked") {
		t.Fatalf("scoped search exposed a canonical symlink target: %+v", search)
	}

	read := NewProjectSourcesReadWithVault(client, 77, reader, []string{"Projects"})
	for _, input := range []map[string]any{
		{"source_id": 41},
		{"source_id": 42},
		{"source_id": 42, "path": "inside.md"},
	} {
		result := read.Execute(context.Background(), projectSourcesToolInput(t, input))
		if !result.IsError || strings.Contains(result.Output, "confidential") || strings.Contains(result.Output, "Personal/") {
			t.Errorf("scoped read for %#v exposed a canonical symlink target: %+v", input, result)
		}
	}
}

func TestProjectSourceToolsIgnoreVaultWithoutReaderAndExplainVaultReadConflict(t *testing.T) {
	client := &fakeProjectSourcesClient{
		sources: []agents.ProjectSource{{ID: 10, Kind: "vault", Status: "ready", VaultRef: "Projects/Amadeus", RefKind: "folder"}},
		readErr: agents.ErrProjectSourceVault,
	}
	search := NewProjectSourcesSearch(client, 77).Execute(context.Background(), projectSourcesToolInput(t, map[string]any{"query": "needle"}))
	if search.IsError || strings.Contains(search.Output, "Projects/Amadeus") || client.sourcesCalls != 0 {
		t.Fatalf("vault source without reader was not ignored: %+v, sources=%d", search, client.sourcesCalls)
	}
	read := NewProjectSourcesRead(client, 77).Execute(context.Background(), projectSourcesToolInput(t, map[string]any{"source_id": 10}))
	if !read.IsError || !strings.Contains(read.Output, "Vault kaynağı gateway üzerinden okunur") {
		t.Fatalf("vault read conflict = %+v", read)
	}
}

func TestProjectSourcesSearchNoMatchIsNotAnError(t *testing.T) {
	result := NewProjectSourcesSearch(&fakeProjectSourcesClient{}, 8).Execute(
		context.Background(), projectSourcesToolInput(t, map[string]any{"query": "not found"}),
	)
	if result.IsError || !strings.Contains(result.Output, "Eşleşme yok; farklı sözcüklerle ya da kaynak adıyla dene") {
		t.Fatalf("no-match output = %+v", result)
	}
}

func TestProjectSourcesSearchValidatesQueryAndLimit(t *testing.T) {
	tool := NewProjectSourcesSearch(&fakeProjectSourcesClient{}, 9)
	for _, input := range []map[string]any{
		{"query": ""}, {"query": "a"}, {"query": "word", "limit": 0},
		{"query": "word", "limit": 11},
	} {
		result := tool.Execute(context.Background(), projectSourcesToolInput(t, input))
		if !result.IsError || !strings.HasPrefix(result.Output, ClassInvalidInput+":") {
			t.Errorf("input %#v result = %+v, want invalid_input", input, result)
		}
	}
	client := &fakeProjectSourcesClient{}
	result := NewProjectSourcesSearch(client, 9).Execute(context.Background(), projectSourcesToolInput(t, map[string]any{"query": "terms", "limit": 10}))
	if result.IsError || client.searchLimit != 10 {
		t.Fatalf("limit 10 result=%+v sent=%d", result, client.searchLimit)
	}
}

func TestProjectSourcesReadFormatsPageAndTruncationHint(t *testing.T) {
	client := &fakeProjectSourcesClient{readPage: agents.ProjectSourceReadResult{
		SourceID: 6, Title: "Book\nname", Offset: 5, Text: "çok", TotalChars: 42, Truncated: true,
	}}
	result := NewProjectSourcesRead(client, 81).Execute(context.Background(), projectSourcesToolInput(t, map[string]any{
		"source_id": 6, "offset": 5, "limit": 8,
	}))
	if result.IsError || client.projectID != 81 || client.sourceID != 6 || client.offset != 5 || client.readLimit != 8 {
		t.Fatalf("read result=%+v client=%+v", result, client)
	}
	for _, want := range []string{
		projectSourcesReferenceNotice,
		"[6] Book name\nçok",
		"chars 6-8 / 42",
		"ProjectSourcesRead offset=8",
	} {
		if !strings.Contains(result.Output, want) {
			t.Errorf("read output missing %q: %q", want, result.Output)
		}
	}
}

func TestProjectSourcesReadValidatesIDOffsetAndLimit(t *testing.T) {
	tool := NewProjectSourcesRead(&fakeProjectSourcesClient{}, 82)
	for _, input := range []map[string]any{
		{}, {"source_id": 0}, {"source_id": projectSourcesMaxSafeInt + 1},
		{"source_id": 1, "offset": -1}, {"source_id": 1, "offset": projectSourcesMaxSafeInt + 1},
		{"source_id": 1, "limit": 0}, {"source_id": 1, "limit": projectSourcesReadLimit + 1},
	} {
		result := tool.Execute(context.Background(), projectSourcesToolInput(t, input))
		if !result.IsError || !strings.HasPrefix(result.Output, ClassInvalidInput+":") {
			t.Errorf("input %#v result = %+v, want invalid_input", input, result)
		}
	}
}

func TestProjectSourcesToolsMapNotFoundAndTransientFailures(t *testing.T) {
	for _, tool := range []Tool{
		NewProjectSourcesSearch(&fakeProjectSourcesClient{searchErr: agents.ErrProjectSourceNotFound}, 1),
		NewProjectSourcesRead(&fakeProjectSourcesClient{readErr: agents.ErrProjectSourceNotFound}, 1),
	} {
		input := map[string]any{"query": "words"}
		if tool.Name() == "ProjectSourcesRead" {
			input = map[string]any{"source_id": 1}
		}
		result := tool.Execute(context.Background(), projectSourcesToolInput(t, input))
		if !result.IsError || !strings.HasPrefix(result.Output, ClassInvalidInput+":") || !strings.Contains(result.Output, "Proje veya kaynak bulunamadı") {
			t.Errorf("not-found result = %+v", result)
		}
	}
	result := NewProjectSourcesSearch(&fakeProjectSourcesClient{searchErr: errors.New("offline")}, 1).Execute(
		context.Background(), projectSourcesToolInput(t, map[string]any{"query": "words"}),
	)
	if !result.IsError || !strings.HasPrefix(result.Output, ClassNetwork+":") {
		t.Fatalf("transient error result = %+v", result)
	}
	result = NewProjectSourcesRead(&fakeProjectSourcesClient{readErr: context.DeadlineExceeded}, 1).Execute(
		context.Background(), projectSourcesToolInput(t, map[string]any{"source_id": 1}),
	)
	if !result.IsError || !strings.HasPrefix(result.Output, ClassTimeout+":") {
		t.Fatalf("timeout result = %+v", result)
	}
}

func TestProjectSourcesOutputIsCappedAtThirtyThousandCodePoints(t *testing.T) {
	client := &fakeProjectSourcesClient{searchHits: []agents.ProjectSourceSearchHit{{
		SourceID: 1, Title: "Huge", Snippet: strings.Repeat("界", projectSourcesOutputLimit),
	}}}
	result := NewProjectSourcesSearch(client, 1).Execute(context.Background(), projectSourcesToolInput(t, map[string]any{"query": "huge"}))
	if result.IsError || len([]rune(result.Output)) > projectSourcesOutputLimit {
		t.Fatalf("output length = %d, error=%v", len([]rune(result.Output)), result.IsError)
	}
	if !strings.Contains(result.Output, "sonuç 30000 karakterle sınırlandı") {
		t.Fatalf("truncated output is missing marker: %q", result.Output[len(result.Output)-100:])
	}
}

func TestProjectSourcesReadOutputIsCappedAtThirtyThousandCodePoints(t *testing.T) {
	client := &fakeProjectSourcesClient{readPage: agents.ProjectSourceReadResult{
		SourceID: 2, Title: "Large", Text: strings.Repeat("界", projectSourcesOutputLimit), TotalChars: projectSourcesOutputLimit,
	}}
	result := NewProjectSourcesRead(client, 1).Execute(context.Background(), projectSourcesToolInput(t, map[string]any{"source_id": 2}))
	if result.IsError || len([]rune(result.Output)) > projectSourcesOutputLimit {
		t.Fatalf("output length = %d, error=%v", len([]rune(result.Output)), result.IsError)
	}
	if !strings.Contains(result.Output, "sonuç 30000 karakterle sınırlandı") {
		t.Fatalf("truncated output is missing marker")
	}
}
