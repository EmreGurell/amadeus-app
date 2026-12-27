package tools_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/tools"
	"amadeus/internal/memory/vaultread"
)

func writeVaultNote(t *testing.T, root, relativePath, content string) {
	t.Helper()
	fullPath := filepath.Join(root, filepath.FromSlash(relativePath))
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
		t.Fatalf("mkdir note directory: %v", err)
	}
	if err := os.WriteFile(fullPath, []byte(content), 0o644); err != nil {
		t.Fatalf("write vault note: %v", err)
	}
}

func executeTool(t *testing.T, tool tools.Tool, input string) tools.Result {
	t.Helper()
	return tool.Execute(context.Background(), json.RawMessage(input))
}

func TestVaultToolsFailClosedAndRevalidateScopes(t *testing.T) {
	root := filepath.Join(t.TempDir(), "vault")
	reader := vaultread.New(root, nil)
	search := tools.NewVaultSearchWithScopes(reader, []string{"allowed"})
	read := tools.NewVaultReadWithScopes(reader, []string{"allowed"})

	for _, item := range []struct {
		name  string
		tool  tools.Tool
		input string
	}{
		{"search", search, `{"query":"shared"}`},
		{"read", read, `{"path":"allowed/note.md"}`},
	} {
		result := executeTool(t, item.tool, item.input)
		if !result.IsError || !strings.Contains(result.Output, "vault kapsamları okunamadı") {
			t.Errorf("%s with an unreadable vault = %+v, want a short scope-listing error", item.name, result)
		}
	}

	writeVaultNote(t, root, "allowed/note.md", "shared allowed content")
	writeVaultNote(t, root, "public/note.md", "shared public content")
	searchResult := executeTool(t, search, `{"query":"shared"}`)
	if searchResult.IsError || !strings.Contains(searchResult.Output, "allowed/note.md") || strings.Contains(searchResult.Output, "public/note.md") {
		t.Fatalf("scoped search after vault recovery = %+v, want only the allowed folder", searchResult)
	}
	if result := executeTool(t, read, `{"path":"public/note.md"}`); !result.IsError {
		t.Fatalf("scoped read of an unallowed folder = %+v, want rejection", result)
	}
	if result := executeTool(t, read, `{"path":"allowed/note.md"}`); result.IsError || !strings.Contains(result.Output, "allowed content") {
		t.Fatalf("scoped read of an allowed folder = %+v, want the note", result)
	}

	unknownSearch := tools.NewVaultSearchWithScopes(reader, []string{"missing"})
	result := executeTool(t, unknownSearch, `{"query":"shared"}`)
	if result.IsError || !strings.Contains(result.Output, "allowed/note.md") || !strings.Contains(result.Output, "public/note.md") {
		t.Fatalf("search with an unknown scope after successful listing = %+v, want compatibility access", result)
	}
	unknownRead := tools.NewVaultReadWithScopes(reader, []string{"missing"})
	if result := executeTool(t, unknownRead, `{"path":"public/note.md"}`); result.IsError || !strings.Contains(result.Output, "public content") {
		t.Fatalf("read with an unknown scope after successful listing = %+v, want compatibility access", result)
	}
}

// The main chat's bridge (H4.4c): chosen folders hold though none is there, and
// what looks like a key is masked before the CLI gets it.
func TestChatNotesHoldTheirFoldersAndMask(t *testing.T) {
	root := t.TempDir()
	key := "sk-" + strings.Repeat("a1B2", 10)
	writeVaultNote(t, root, "public/note.md", "shared "+key)
	reader := vaultread.New(root, nil)
	for scope, open := range map[string]bool{"missing": false, "public": true} {
		both := tools.NewChatNotes(reader, []string{scope})
		found := executeTool(t, both[0], `{"query":"shared"}`)
		read := executeTool(t, both[1], `{"path":"public/note.md"}`)
		if strings.Contains(found.Output, "public/note.md") != open || read.IsError == open {
			t.Errorf("%s: %+v %+v", scope, found, read)
		}
		if strings.Contains(found.Output+read.Output, key) {
			t.Errorf("%s: the key is not masked", scope)
		}
	}
}

func TestVaultSearchFoldsTurkishCase(t *testing.T) {
	root := t.TempDir()
	writeVaultNote(t, root, "istanbul.md", "İstanbul hakkında not")
	writeVaultNote(t, root, "isik.md", "IŞIK hakkında not")
	search := tools.NewVaultSearch(vaultread.New(root, nil))

	for _, query := range []string{"istanbul", "ışık"} {
		result := executeTool(t, search, fmt.Sprintf(`{"query":%q}`, query))
		if result.IsError || !strings.Contains(result.Output, "1 sonuç") {
			t.Fatalf("search %q = %+v, want one match", query, result)
		}
	}
}

func TestVaultSearchHonorsContextCancellation(t *testing.T) {
	root := t.TempDir()
	writeVaultNote(t, root, "notes/searchable.md", "search term")
	search := tools.NewVaultSearch(vaultread.New(root, nil))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	result := search.Execute(ctx, json.RawMessage(`{"query":"search"}`))
	if !result.IsError || !strings.HasPrefix(result.Output, tools.ClassTimeout+":") {
		t.Fatalf("search = %+v, want timeout on a cancelled context", result)
	}
	if !strings.Contains(result.Output, context.Canceled.Error()) {
		t.Fatalf("search error = %q, want the context cancellation error", result.Output)
	}
}

func TestVaultSearchSkipsBrokenAndEscapingSymlinks(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	writeVaultNote(t, root, "z-safe.md", "shared search term")
	writeVaultNote(t, outside, "outside.md", "shared search term outside")
	if err := os.Symlink(filepath.Join(root, "missing.md"), filepath.Join(root, "a-broken.md")); err != nil {
		t.Fatalf("create broken symlink: %v", err)
	}
	if err := os.Symlink(filepath.Join(outside, "outside.md"), filepath.Join(root, "b-escape.md")); err != nil {
		t.Fatalf("create escaping symlink: %v", err)
	}

	result := executeTool(t, tools.NewVaultSearch(vaultread.New(root, nil)), `{"query":"shared"}`)
	if result.IsError || !strings.HasPrefix(result.Output, "1 sonuç:") || !strings.Contains(result.Output, "z-safe.md") {
		t.Fatalf("search with invalid symlinks = %+v, want only the safe note", result)
	}
	if strings.Contains(result.Output, "b-escape.md") || strings.Contains(result.Output, "outside") {
		t.Fatalf("search exposed an escaping symlink target: %q", result.Output)
	}
}

func TestVaultSearchFollowsSymlinkedRoot(t *testing.T) {
	root := t.TempDir()
	writeVaultNote(t, root, "notes/visible.md", "root symlink search term")
	link := filepath.Join(t.TempDir(), "vault-link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatalf("create vault root symlink: %v", err)
	}

	result := executeTool(t, tools.NewVaultSearch(vaultread.New(link, nil)), `{"query":"search term"}`)
	if result.IsError || !strings.Contains(result.Output, "1 sonuç:") || !strings.Contains(result.Output, "notes/visible.md") {
		t.Fatalf("search through symlinked root = %+v, want the visible note", result)
	}
}

func TestVaultSearchRespectsLimitAndOutputCap(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 15; i++ {
		writeVaultNote(t, root, fmt.Sprintf("notes/%02d.md", i), "common search term")
	}
	search := tools.NewVaultSearch(vaultread.New(root, nil))
	defaultLimited := executeTool(t, search, `{"query":"common"}`)
	if defaultLimited.IsError || strings.Count(defaultLimited.Output, "- Yol:") != 10 {
		t.Fatalf("default search = %q, want ten hits", defaultLimited.Output)
	}
	limited := executeTool(t, search, `{"query":"common","limit":2}`)
	if limited.IsError || !strings.HasPrefix(limited.Output, "2 sonuç:") || strings.Count(limited.Output, "- Yol:") != 2 {
		t.Fatalf("limited search = %q, want exactly two hits", limited.Output)
	}
	invalidLimit := executeTool(t, search, `{"query":"common","limit":31}`)
	if !invalidLimit.IsError || !strings.HasPrefix(invalidLimit.Output, "invalid_input:") {
		t.Fatalf("limit 31 = %+v, want invalid_input", invalidLimit)
	}
	zeroLimit := executeTool(t, search, `{"query":"common","limit":0}`)
	if !zeroLimit.IsError || !strings.HasPrefix(zeroLimit.Output, "invalid_input:") {
		t.Fatalf("limit 0 = %+v, want invalid_input", zeroLimit)
	}

	longRoot := t.TempDir()
	longTitle := strings.Repeat("T", 1000)
	for i := 0; i < 30; i++ {
		writeVaultNote(t, longRoot, fmt.Sprintf("notes/%02d.md", i), fmt.Sprintf("---\ntitle: %s\n---\ncommon search term", longTitle))
	}
	capped := executeTool(t, tools.NewVaultSearch(vaultread.New(longRoot, nil)), `{"query":"common","limit":30}`)
	if capped.IsError || !strings.Contains(capped.Output, "çıktısı 20.000 karakterle sınırlandı") {
		t.Fatalf("large search output is not marked as truncated: %q", capped.Output[len(capped.Output)-min(len(capped.Output), 100):])
	}
	if got := len([]rune(capped.Output)); got > 20_000 {
		t.Fatalf("search output has %d characters, want at most 20000", got)
	}
}

func TestVaultSearchSnippetCentersOnFirstMatch(t *testing.T) {
	root := t.TempDir()
	writeVaultNote(t, root, "context.md", strings.Repeat("a", 400)+"NEEDLE"+strings.Repeat("b", 400))
	result := executeTool(t, tools.NewVaultSearch(vaultread.New(root, nil)), `{"query":"NEEDLE"}`)
	if result.IsError || !strings.Contains(result.Output, strings.Repeat("a", 50)+"NEEDLE"+strings.Repeat("b", 50)) {
		t.Fatalf("snippet = %q, want context around the match", result.Output)
	}
}

func TestVaultSearchSortsKnownDatesNewestFirst(t *testing.T) {
	root := t.TempDir()
	writeVaultNote(t, root, "older.md", "---\nupdated: 2025-01-02\n---\ncommon")
	writeVaultNote(t, root, "newer.md", "---\nupdated: 2026-03-04\n---\ncommon")
	writeVaultNote(t, root, "undated.md", "common")
	result := executeTool(t, tools.NewVaultSearch(vaultread.New(root, nil)), `{"query":"common"}`)
	newerAt := strings.Index(result.Output, "newer.md")
	olderAt := strings.Index(result.Output, "older.md")
	undatedAt := strings.Index(result.Output, "undated.md")
	if result.IsError || newerAt < 0 || olderAt < 0 || undatedAt < 0 || !(newerAt < olderAt && olderAt < undatedAt) {
		t.Fatalf("date order = %q, want newer, older, then undated", result.Output)
	}
}

func TestVaultReadRejectsUnsafePaths(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	writeVaultNote(t, root, "ok.md", "safe")
	writeVaultNote(t, outside, "secret.md", "outside")
	if err := os.Symlink(filepath.Join(outside, "secret.md"), filepath.Join(root, "escape.md")); err != nil {
		t.Fatalf("create escaping symlink: %v", err)
	}
	read := tools.NewVaultRead(vaultread.New(root, nil))
	unsafePaths := []string{"../x.md", filepath.Join(root, "ok.md"), "notes.txt", "escape.md"}
	for _, path := range unsafePaths {
		result := executeTool(t, read, fmt.Sprintf(`{"path":%q}`, path))
		if !result.IsError {
			t.Errorf("MemoryRead(%q) = %+v, want rejection", path, result)
		}
	}
	result := executeTool(t, read, `{"path":"escape.md"}`)
	if !strings.HasPrefix(result.Output, "outside_workdir:") {
		t.Fatalf("escaping symlink result = %+v, want outside_workdir", result)
	}
}

func TestVaultReadTruncatesLongNotes(t *testing.T) {
	root := t.TempDir()
	writeVaultNote(t, root, "long.md", "---\ntitle: Long note\n---\n"+strings.Repeat("body ", 9000))
	result := executeTool(t, tools.NewVaultRead(vaultread.New(root, nil)), `{"path":"long.md"}`)
	if result.IsError || !strings.Contains(result.Output, "40.000 karakterle sınırlandı") {
		t.Fatalf("long note result = %+v, want truncation note", result)
	}
	if got := len([]rune(result.Output)); got > 40_000 {
		t.Fatalf("read output has %d characters, want at most 40000", got)
	}
}

func TestVaultToolsRegisterOnlyWithReader(t *testing.T) {
	workdir, err := tools.NewWorkdir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	without := []struct {
		name string
		reg  *tools.Registry
	}{
		{"full", tools.NewFullRegistry(workdir, nil, nil, nil)},
		{"read-only", tools.NewReadOnlyRegistry(workdir, nil, nil, nil)},
		{"no-filesystem", tools.NewNoFilesystemRegistry(workdir, nil, nil, nil)},
	}
	for _, item := range without {
		for _, name := range []string{"MemorySearch", "MemoryRead"} {
			if _, ok := item.reg.Get(name); ok {
				t.Errorf("%s registry includes %s without a reader", item.name, name)
			}
		}
	}

	reader := vaultread.New(t.TempDir(), nil)
	with := []struct {
		name string
		reg  *tools.Registry
	}{
		{"full", tools.NewFullRegistry(workdir, nil, nil, nil, reader)},
		{"read-only", tools.NewReadOnlyRegistry(workdir, nil, nil, nil, reader)},
		{"no-filesystem", tools.NewNoFilesystemRegistry(workdir, nil, nil, nil, reader)},
	}
	for _, item := range with {
		for _, name := range []string{"MemorySearch", "MemoryRead"} {
			if _, ok := item.reg.Get(name); !ok {
				t.Errorf("%s registry omits %s with a reader", item.name, name)
			}
		}
	}
	if _, ok := tools.NewNoFilesystemRegistry(workdir, nil, nil, nil, (*vaultread.Reader)(nil)).Get("MemoryRead"); ok {
		t.Fatal("no-filesystem registry includes a typed nil vault reader")
	}
}

func TestEngineVaultToolsNeedNoApproval(t *testing.T) {
	root := t.TempDir()
	deps := &engine.Deps{VaultReader: vaultread.New(root, nil)}
	bridge, err := deps.BuildBridge(engine.Request{
		WorkDir:          root,
		FilesystemAccess: agents.FilesystemAccessReadOnly,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"MemorySearch", "MemoryRead"} {
		_, needsApproval := bridge.Gate.WouldAsk(tools.Call{Name: name, Input: json.RawMessage(`{"path":"note.md","query":"x"}`)})
		if needsApproval {
			t.Errorf("%s unexpectedly needs approval", name)
		}
	}
}

func TestVaultReadHonorsExcludedPaths(t *testing.T) {
	root := t.TempDir()
	writeVaultNote(t, root, "private/note.md", "hidden")
	read := tools.NewVaultRead(vaultread.New(root, []string{"private/"}))
	result := executeTool(t, read, `{"path":"private/note.md"}`)
	if !result.IsError {
		t.Fatalf("excluded note result = %+v, want rejection", result)
	}
}
