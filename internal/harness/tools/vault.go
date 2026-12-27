package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"amadeus/internal/memory/vaultread"
	"amadeus/internal/redact"
	"gopkg.in/yaml.v3"
)

const (
	vaultSearchDefaultLimit = 10
	vaultSearchMaxLimit     = 30
	vaultSearchMaxChars     = 20_000
	vaultSearchSnippetChars = 300
	vaultReadMaxChars       = 40_000
	vaultMaxSymlinkDepth    = 40
)

var (
	errVaultPathInvalid = errors.New("vault: geçersiz göreli yol")
	errVaultPathEscape  = errors.New("vault: yol vault dışına çıkıyor")
)

var unmatchedVaultScopesLog sync.Once

type vaultSearchTool struct {
	reader *vaultread.Reader
	scopes []string
	strict bool // see NewChatNotes
}

// NewChatNotes returns MemorySearch and MemoryRead for a bridge of the main
// chat (H4.4c). Chosen folders hold there even when none of them exists any
// more; the native tools open every folder then, as they always did.
func NewChatNotes(reader *vaultread.Reader, scopes []string) []Tool {
	scopes = append([]string(nil), scopes...)
	return []Tool{
		&vaultSearchTool{reader: reader, scopes: scopes, strict: true},
		&vaultReadTool{reader: reader, scopes: scopes, strict: true},
	}
}

// NewVaultSearch returns a Turkish-aware search tool over the configured vault.
func NewVaultSearch(reader *vaultread.Reader) Tool { return &vaultSearchTool{reader: reader} }

// NewVaultSearchWithScopes restricts searches to the agent's allowed vault folders.
func NewVaultSearchWithScopes(reader *vaultread.Reader, scopes []string) Tool {
	return &vaultSearchTool{reader: reader, scopes: append([]string(nil), scopes...)}
}

func (t *vaultSearchTool) Name() string { return ToolMemorySearch }

// ReadOnly implements ReadOnlyTool.
func (t *vaultSearchTool) ReadOnly() bool { return true }

// ParallelSafe implements ParallelSafeTool (H2.6): reads vault files, keeps nothing.
func (t *vaultSearchTool) ParallelSafe() bool { return true }

func (t *vaultSearchTool) Schema() Schema {
	return Schema{
		Name:        ToolMemorySearch,
		Description: "Kullanıcının kendi not klasöründe (Markdown, Obsidian vault) başlık, frontmatter ve not içeriğinde arama yapar; eşleşen notlardan kısa parçalar döndürür.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "query": {"type": "string", "description": "Vault'ta aranacak kelime veya ifade"},
    "limit": {"type": "integer", "minimum": 1, "maximum": 30, "description": "En fazla kaç not döndürülsün (varsayılan 10)"}
  },
  "required": ["query"],
  "additionalProperties": false
}`),
	}
}

func (t *vaultSearchTool) Execute(ctx context.Context, input json.RawMessage) Result {
	in, res, ok := parseVaultSearchInput(input)
	if !ok {
		return res
	}
	if t == nil || t.reader == nil {
		return Fail(ClassNotFound, "vault yapılandırılmamış")
	}
	allowedDirs, err := vaultAllowedDirs(t.reader, t.scopes, t.strict)
	if err != nil {
		return Fail(ClassNotFound, "vault kapsamları okunamadı")
	}
	hits, err := searchVaultNotesWithScopes(ctx, t.reader, in.Query, allowedDirs)
	if err != nil {
		if ctx.Err() != nil {
			return Fail(ClassTimeout, "arama iptal edildi: %v", ctx.Err())
		}
		return Fail(ClassNotFound, "vault aranamadı")
	}
	return formatVaultSearchResults(in.Query, normalizeVaultSearchLimit(in.Limit), hits)
}

type vaultSearchInput struct {
	Query string `json:"query"`
	Limit *int   `json:"limit"`
}

func parseVaultSearchInput(input json.RawMessage) (vaultSearchInput, Result, bool) {
	var in vaultSearchInput
	if res, ok := decode(input, &in); !ok {
		return in, res, false
	}
	if strings.TrimSpace(in.Query) == "" {
		return in, Fail(ClassInvalidInput, "query zorunlu"), false
	}
	if in.Limit != nil && (*in.Limit < 1 || *in.Limit > vaultSearchMaxLimit) {
		return in, Fail(ClassInvalidInput, "limit 1 ile %d arasında olmalı", vaultSearchMaxLimit), false
	}
	return in, Result{}, true
}

func normalizeVaultSearchLimit(limit *int) int {
	if limit == nil {
		return vaultSearchDefaultLimit
	}
	return *limit
}

func searchVaultNotes(ctx context.Context, reader *vaultread.Reader, rawQuery string) ([]vaultSearchHit, error) {
	return searchVaultNotesWithScopes(ctx, reader, rawQuery, nil)
}

func searchVaultNotesWithScopes(ctx context.Context, reader *vaultread.Reader, rawQuery string, allowedDirs map[string]struct{}) ([]vaultSearchHit, error) {
	root, err := resolveVaultRoot(reader)
	if err != nil {
		return nil, err
	}
	query := foldVaultTurkish(rawQuery)
	hits := make([]vaultSearchHit, 0)
	err = filepath.WalkDir(root, func(fullPath string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			if fullPath == root {
				return walkErr
			}
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		relativePath, err := filepath.Rel(root, fullPath)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == ".git" || vaultPathExcluded(reader, relativePath+"/") ||
				(relativePath != "." && !vaultScopeAllowsDirectory(allowedDirs, relativePath)) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.EqualFold(filepath.Ext(entry.Name()), ".md") {
			return nil
		}

		aliasPath := filepath.ToSlash(relativePath)
		if vaultPathExcluded(reader, aliasPath) || !vaultScopeAllowsPath(allowedDirs, aliasPath) {
			return nil
		}
		_, canonicalPath, err := resolveVaultReadPathAtRoot(root, aliasPath)
		if err != nil || vaultPathExcluded(reader, canonicalPath) || !vaultScopeAllowsPath(allowedDirs, canonicalPath) {
			return nil
		}
		note, err := reader.Get(canonicalPath)
		if err != nil {
			return nil
		}
		note.Path = aliasPath
		if hit, ok := vaultSearchHitFromNote(*note, query); ok {
			hits = append(hits, hit)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sortVaultSearchHits(hits)
	return hits, nil
}

func vaultSearchHitFromNote(note vaultread.Note, query string) (vaultSearchHit, bool) {
	if !vaultNoteMatches(note, query) {
		return vaultSearchHit{}, false
	}
	updated, dateField, updatedAt, hasUpdated := vaultNoteDate(note.Frontmatter)
	return vaultSearchHit{
		path: filepath.ToSlash(note.Path), title: vaultNoteTitle(note),
		updated: updated, dateField: dateField, updatedAt: updatedAt, hasDate: hasUpdated,
		snippet: vaultNoteSnippet(note, query),
	}, true
}

func sortVaultSearchHits(hits []vaultSearchHit) {
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].hasDate != hits[j].hasDate {
			return hits[i].hasDate
		}
		if hits[i].hasDate && !hits[i].updatedAt.Equal(hits[j].updatedAt) {
			return hits[i].updatedAt.After(hits[j].updatedAt)
		}
		return hits[i].path < hits[j].path
	})
}

func formatVaultSearchResults(query string, limit int, hits []vaultSearchHit) Result {
	if len(hits) > limit {
		hits = hits[:limit]
	}
	if len(hits) == 0 {
		return Ok(fmt.Sprintf("%q için vault'ta eşleşme bulunamadı", query))
	}
	var output strings.Builder
	fmt.Fprintf(&output, "%d sonuç:\n", len(hits))
	for _, hit := range hits {
		fmt.Fprintf(&output, "\n- Yol: %s\n  Başlık: %s\n", hit.path, hit.title)
		if hit.updated != "" {
			fmt.Fprintf(&output, "  %s: %s\n", hit.dateField, hit.updated)
		}
		fmt.Fprintf(&output, "  Parça: %s\n", hit.snippet)
	}
	// Masked here: a bridge hands the output to its CLI as it is.
	return Ok(capVaultOutput(redact.Text(output.String()), vaultSearchMaxChars, "[... arama çıktısı 20.000 karakterle sınırlandı ...]"))
}

type vaultSearchHit struct {
	path      string
	title     string
	updated   string
	dateField string
	updatedAt time.Time
	hasDate   bool
	snippet   string
}

type vaultReadTool struct {
	reader *vaultread.Reader
	scopes []string
	strict bool
}

// NewVaultRead returns a read-only tool for one markdown note in the vault.
func NewVaultRead(reader *vaultread.Reader) Tool { return &vaultReadTool{reader: reader} }

// NewVaultReadWithScopes restricts reads to the agent's allowed vault folders.
func NewVaultReadWithScopes(reader *vaultread.Reader, scopes []string) Tool {
	return &vaultReadTool{reader: reader, scopes: append([]string(nil), scopes...)}
}

func (t *vaultReadTool) Name() string { return ToolMemoryRead }

// ReadOnly implements ReadOnlyTool.
func (t *vaultReadTool) ReadOnly() bool { return true }

// ParallelSafe implements ParallelSafeTool (H2.6): reads one vault file, keeps nothing.
func (t *vaultReadTool) ParallelSafe() bool { return true }

func (t *vaultReadTool) Schema() Schema {
	return Schema{
		Name:        ToolMemoryRead,
		Description: "Kullanıcının not klasöründeki (vault) bir Markdown notunun frontmatter ve gövdesini okur. Yol vault köküne göreli olmalı ve .md ile bitmelidir.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "path": {"type": "string", "description": "Vault köküne göreli Markdown notu yolu"}
  },
  "required": ["path"],
  "additionalProperties": false
}`),
	}
}

func (t *vaultReadTool) Execute(_ context.Context, input json.RawMessage) Result {
	var in struct {
		Path string `json:"path"`
	}
	if res, ok := decode(input, &in); !ok {
		return res
	}
	if t == nil || t.reader == nil {
		return Fail(ClassNotFound, "vault yapılandırılmamış")
	}
	allowedDirs, err := vaultAllowedDirs(t.reader, t.scopes, t.strict)
	if err != nil {
		return Fail(ClassNotFound, "vault kapsamları okunamadı")
	}
	aliasPath, canonicalPath, err := resolveVaultReadPath(t.reader, in.Path)
	if errors.Is(err, errVaultPathEscape) {
		return Fail(ClassOutsideWorkdir, "symlink vault kökünün dışına çıkıyor")
	}
	if err != nil {
		return Fail(ClassInvalidInput, "path göreli bir .md vault yolu olmalı")
	}
	if !vaultScopeAllowsPath(allowedDirs, aliasPath) || !vaultScopeAllowsPath(allowedDirs, canonicalPath) {
		return vaultReadFailure(vaultread.ErrExcluded)
	}

	if vaultPathExcluded(t.reader, aliasPath) {
		return vaultReadFailure(vaultread.ErrExcluded)
	}
	// Reading the resolved in-vault path avoids following the checked symlink
	// a second time. Reader.Get still enforces configured exclusions on targets.
	note, err := t.reader.Get(canonicalPath)
	if err != nil {
		return vaultReadFailure(err)
	}
	frontmatter := "(yok)"
	if note.Frontmatter != nil {
		data, marshalErr := yaml.Marshal(note.Frontmatter)
		if marshalErr != nil {
			return Fail(ClassNotFound, "notun frontmatter bölümü biçimlendirilemedi")
		}
		frontmatter = strings.TrimSpace(string(data))
	}
	content := fmt.Sprintf("Yol: %s\nFrontmatter:\n%s\n\nGövde:\n%s", aliasPath, frontmatter, note.Body)
	return Ok(capVaultOutput(redact.Text(content), vaultReadMaxChars, "[... not 40.000 karakterle sınırlandı ...]"))
}

func vaultReadFailure(err error) Result {
	if errors.Is(err, vaultread.ErrExcluded) {
		return Fail(ClassNotFound, "not bulunamadı veya okumaya kapalı")
	}
	if errors.Is(err, os.ErrNotExist) {
		return Fail(ClassNotFound, "not bulunamadı")
	}
	return Fail(ClassNotFound, "not okunamadı")
}

func vaultPathExcluded(reader *vaultread.Reader, relativePath string) bool {
	return reader.Excludes(relativePath)
}

func vaultAllowedDirs(reader *vaultread.Reader, scopes []string, strict bool) (map[string]struct{}, error) {
	if len(scopes) == 0 {
		return nil, nil
	}

	available, err := listVaultScopeDirs(reader)
	if err != nil {
		return nil, err
	}
	allowed := make(map[string]struct{}, len(scopes))
	existing := make(map[string]struct{}, len(available))
	for _, name := range available {
		existing[name] = struct{}{}
	}
	for _, name := range scopes {
		if _, ok := existing[name]; ok {
			allowed[name] = struct{}{}
		}
	}
	if len(allowed) == 0 && strict {
		// No folder of these is there: nothing matches them.
		for _, name := range scopes {
			allowed[name] = struct{}{}
		}
	}
	if len(allowed) == 0 {
		unmatchedVaultScopesLog.Do(func() {
			log.Printf("native vault scopes: no configured scope matched a vault folder; allowing all folders")
		})
		return nil, nil
	}
	return allowed, nil
}

func listVaultScopeDirs(reader *vaultread.Reader) ([]string, error) {
	root, err := resolveVaultRoot(reader)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	scopes := make([]string, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || strings.HasPrefix(name, ".") || name == "_trash" || vaultPathExcluded(reader, name+"/") {
			continue
		}
		scopes = append(scopes, name)
	}
	sort.Strings(scopes)
	return scopes, nil
}

func vaultScopeAllowsDirectory(allowedDirs map[string]struct{}, relativePath string) bool {
	if len(allowedDirs) == 0 {
		return true
	}
	first := strings.SplitN(filepath.ToSlash(relativePath), "/", 2)[0]
	_, ok := allowedDirs[first]
	return ok
}

func vaultScopeAllowsPath(allowedDirs map[string]struct{}, relativePath string) bool {
	if len(allowedDirs) == 0 {
		return true
	}
	parts := strings.SplitN(filepath.ToSlash(relativePath), "/", 2)
	if len(parts) != 2 {
		return false
	}
	_, ok := allowedDirs[parts[0]]
	return ok
}

func resolveVaultReadPath(reader *vaultread.Reader, rawPath string) (string, string, error) {
	if reader == nil {
		return "", "", errVaultPathInvalid
	}
	root, err := resolveVaultRoot(reader)
	if err != nil {
		return "", "", err
	}
	return resolveVaultReadPathAtRoot(root, rawPath)
}

func resolveVaultRoot(reader *vaultread.Reader) (string, error) {
	if reader == nil {
		return "", errVaultPathInvalid
	}
	root, err := filepath.Abs(reader.ClonePath)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(root)
}

func resolveVaultReadPathAtRoot(root, rawPath string) (string, string, error) {
	cleanPath, err := normalizeVaultReadPath(rawPath)
	if err != nil {
		return "", "", err
	}
	aliasPath := cleanPath
	target := filepath.Join(root, filepath.FromSlash(cleanPath))
	resolved, err := resolveVaultFilesystemPath(root, target, 0)
	if errors.Is(err, errVaultPathEscape) {
		return "", "", err
	}
	if err == nil {
		canonical, relErr := filepath.Rel(root, resolved)
		if relErr == nil {
			cleanPath = filepath.ToSlash(canonical)
		}
	}
	// A missing leaf is left for Reader.Get to report as not found. Existing
	// parents have still been resolved above so an escaping symlink is rejected.
	return aliasPath, cleanPath, nil
}

func normalizeVaultReadPath(rawPath string) (string, error) {
	slashPath := strings.ReplaceAll(strings.TrimSpace(rawPath), "\\", "/")
	if slashPath == "" || path.IsAbs(slashPath) || filepath.IsAbs(filepath.FromSlash(slashPath)) || hasWindowsVolume(slashPath) {
		return "", errVaultPathInvalid
	}
	for _, part := range strings.Split(slashPath, "/") {
		if part == ".." {
			return "", errVaultPathInvalid
		}
	}
	cleanPath := path.Clean(slashPath)
	if cleanPath == "." || !strings.EqualFold(path.Ext(cleanPath), ".md") {
		return "", errVaultPathInvalid
	}
	return cleanPath, nil
}

func resolveVaultFilesystemPath(root, target string, depth int) (string, error) {
	if depth > vaultMaxSymlinkDepth {
		return "", errVaultPathInvalid
	}
	relative, err := filepath.Rel(root, target)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return "", errVaultPathEscape
	}
	if relative == "." {
		return root, nil
	}

	current := root
	parts := strings.Split(relative, string(filepath.Separator))
	for i, part := range parts {
		candidate := filepath.Join(current, part)
		info, err := os.Lstat(candidate)
		if errors.Is(err, os.ErrNotExist) {
			return filepath.Join(append([]string{current}, parts[i:]...)...), nil
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink == 0 {
			current = candidate
			continue
		}
		current, err = resolveVaultSymlink(root, current, candidate, depth)
		if err != nil {
			return "", err
		}
	}
	return current, nil
}

func resolveVaultSymlink(root, parent, symlink string, depth int) (string, error) {
	linkTarget, err := os.Readlink(symlink)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(linkTarget) {
		linkTarget = filepath.Join(parent, linkTarget)
	}
	return resolveVaultFilesystemPath(root, filepath.Clean(linkTarget), depth+1)
}

func hasWindowsVolume(value string) bool {
	return len(value) >= 2 && ((value[0] >= 'a' && value[0] <= 'z') || (value[0] >= 'A' && value[0] <= 'Z')) && value[1] == ':'
}

func vaultNoteMatches(note vaultread.Note, query string) bool {
	if strings.Contains(foldVaultTurkish(note.Path), query) || strings.Contains(foldVaultTurkish(note.Body), query) {
		return true
	}
	for key, value := range note.Frontmatter {
		if strings.Contains(foldVaultTurkish(key), query) || strings.Contains(foldVaultTurkish(fmt.Sprint(value)), query) {
			return true
		}
	}
	return false
}

func foldVaultTurkish(value string) string {
	return strings.ToLowerSpecial(unicode.TurkishCase, value)
}

func vaultNoteTitle(note vaultread.Note) string {
	if title, ok := note.Frontmatter["title"]; ok {
		if value := strings.TrimSpace(vaultFrontmatterText(title)); value != "" {
			return value
		}
	}
	return path.Base(filepath.ToSlash(note.Path))
}

func vaultNoteDate(frontmatter map[string]any) (string, string, time.Time, bool) {
	var fallbackText, fallbackKey string
	for _, key := range []string{"updated", "date"} {
		value, ok := frontmatter[key]
		if !ok {
			continue
		}
		text := strings.TrimSpace(vaultFrontmatterText(value))
		if text == "" {
			continue
		}
		if fallbackText == "" {
			fallbackText, fallbackKey = text, key
		}
		if parsed, ok := parseVaultDate(value, text); ok {
			return text, key, parsed, true
		}
	}
	return fallbackText, fallbackKey, time.Time{}, false
}

func vaultFrontmatterText(value any) string {
	if date, ok := value.(time.Time); ok {
		_, offset := date.Zone()
		if date.Hour() == 0 && date.Minute() == 0 && date.Second() == 0 && date.Nanosecond() == 0 && offset == 0 {
			return date.Format("2006-01-02")
		}
		return date.Format(time.RFC3339Nano)
	}
	return fmt.Sprint(value)
}

func parseVaultDate(value any, text string) (time.Time, bool) {
	if date, ok := value.(time.Time); ok {
		return date, true
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02", "2006-01-02 15:04:05", "2006-01-02 15:04:05 -0700 MST"} {
		if parsed, err := time.Parse(layout, text); err == nil {
			return parsed, true
		}
	}
	return time.Time{}, false
}

func vaultNoteSnippet(note vaultread.Note, query string) string {
	if note.Frontmatter != nil {
		if data, err := yaml.Marshal(note.Frontmatter); err == nil {
			if snippet := snippetAroundVaultMatch(string(data), query); snippet != "" {
				return snippet
			}
		}
	}
	if snippet := snippetAroundVaultMatch(note.Body, query); snippet != "" {
		return snippet
	}
	return snippetAroundVaultMatch(note.Path, query)
}

func snippetAroundVaultMatch(value, query string) string {
	textRunes := []rune(value)
	foldedText := foldVaultTurkish(value)
	queryRunes := []rune(foldVaultTurkish(query))
	if len(queryRunes) == 0 || foldedText == "" {
		return ""
	}
	matchByte := strings.Index(foldedText, string(queryRunes))
	if matchByte < 0 {
		return ""
	}
	matchAt := utf8.RuneCountInString(foldedText[:matchByte])
	start := matchAt
	if len(queryRunes) < vaultSearchSnippetChars {
		start -= (vaultSearchSnippetChars - len(queryRunes)) / 2
	}
	if start < 0 {
		start = 0
	}
	end := start + vaultSearchSnippetChars
	if end > len(textRunes) {
		end = len(textRunes)
		start = end - vaultSearchSnippetChars
		if start < 0 {
			start = 0
		}
	}
	var snippet strings.Builder
	if start > 0 {
		snippet.WriteRune('…')
	}
	snippet.WriteString(string(textRunes[start:end]))
	if end < len(textRunes) {
		snippet.WriteRune('…')
	}
	return snippet.String()
}

func capVaultOutput(value string, max int, marker string) string {
	runes := []rune(value)
	if len(runes) <= max {
		return value
	}
	markerRunes := []rune(marker)
	contentLimit := max - len(markerRunes)
	if contentLimit < 0 {
		return string(markerRunes[:max])
	}
	return string(runes[:contentLimit]) + marker
}
