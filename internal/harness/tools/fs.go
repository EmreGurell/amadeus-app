package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"amadeus/internal/harness/filechange"
)

// Output budgets. These are part of the tool contract (Amadeus#20's schema
// table), not tuning knobs: a model that gets an unbounded file back blows its
// context window on one call, and a model that gets a silent cut reasons about
// half a file as if it were whole. Truncate marks what it removed.
const (
	readFileMaxChars = 100_000
	globMaxPaths     = 1_000
)

// readFileTool reads a file as numbered lines, one page at a time. Each line
// carries its real line number (cat -n style) so the model can cite and jump to
// a line without counting or grepping. This reverses the earlier "raw content,
// no gutters" rule (H2.3b plan decision): Edit's old_string/new_string are the
// file's own text, and the Edit description says the gutter is not part of it,
// while paging (offset/limit plus a trailer naming the next offset) carries the
// navigation. The file is streamed, never loaded whole - see read_text.go.
type readFileTool struct{ wd *Workdir }

// NewReadFile builds the Read tool over wd.
func NewReadFile(wd *Workdir) Tool { return &readFileTool{wd: wd} }

func (t *readFileTool) Name() string { return ToolRead }

// ReadOnly implements ReadOnlyTool.
func (t *readFileTool) ReadOnly() bool { return true }

// ParallelSafe implements ParallelSafeTool (H2.6): streams one file; the H2.5a read record is a locked FileStateManager.
func (t *readFileTool) ParallelSafe() bool { return true }

func (t *readFileTool) Schema() Schema {
	return Schema{
		Name:        ToolRead,
		Description: "Dosyayı satır numaralı okur (varsayılan en çok 2000 satır; devamı için offset). İkili dosyada içerik yerine tür ve boyut özeti döner. PNG, JPEG, GIF ve WebP görseli görsel olarak döner (ReadMediaFile gibi). PDF'i sayfa sayfa metin olarak okur (poppler gerekir); metni olmayan sayfa görsel döner.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "path": {"type": "string", "description": "Çalışma dizinine göreli veya izin verilmiş mutlak dosya yolu"},
    "offset": {"type": "integer", "minimum": 1, "description": "Başlangıç satırı (1'den başlar)"},
    "limit": {"type": "integer", "minimum": 1, "maximum": 2000, "description": "Okunacak satır sayısı (varsayılan ve en çok 2000)"},
    "pages": {"type": "string", "description": "Yalnız PDF: sayfa ya da aralık, 1'den başlar (\"3\", \"1-5\"); 10 sayfadan uzun PDF'te zorunlu, bir çağrıda en çok 20 sayfa"}
  },
  "required": ["path"],
  "additionalProperties": false
}`),
	}
}

func (t *readFileTool) Execute(ctx context.Context, input json.RawMessage) Result {
	wd := t.wd.ForContext(ctx)
	var in struct {
		Path   string      `json:"path"`
		Offset int         `json:"offset"`
		Limit  int         `json:"limit"`
		Pages  pdfPagesArg `json:"pages"`
	}
	if res, ok := decode(input, &in); !ok {
		return res
	}
	if in.Path == "" {
		return Fail(ClassInvalidInput, "path zorunlu")
	}
	if in.Offset < 0 || in.Limit < 0 {
		return Fail(ClassInvalidInput, "offset ve limit negatif olamaz")
	}
	if in.Limit > 2000 {
		return Fail(ClassInvalidInput, "limit en fazla 2000 olabilir, %d verildi", in.Limit)
	}

	abs, info, res, ok := wd.resolveRegularFile(in.Path)
	if !ok {
		return res
	}
	return readFileLines(ctx, in.Path, abs, info.Size(), in.Offset, in.Limit, t.wd.Files(),
		readPDFOptions{pages: strings.TrimSpace(string(in.Pages)), spill: t.wd.Spill()})
}

// writeFileTool creates or overwrites a file. Parent directories are created,
// because a model that has to call bash("mkdir -p") first would trip the
// approval gate twice for what it thinks of as one action.
type writeFileTool struct{ wd *Workdir }

// NewWriteFile builds the Write tool over wd.
func NewWriteFile(wd *Workdir) Tool { return &writeFileTool{wd: wd} }

func (t *writeFileTool) Name() string { return ToolWrite }

func (t *writeFileTool) Schema() Schema {
	return Schema{
		Name:        ToolWrite,
		Description: "Bir dosya yazar (varsa üzerine yazar). Ara dizinler otomatik oluşturulur. Var olan dosyanın üzerine yazmadan önce onu Read ile okumuş olmalısın; dosya sonradan değiştiyse yeniden oku.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "path": {"type": "string", "description": "Çalışma dizinine göreli veya izin verilmiş mutlak dosya yolu"},
    "content": {"type": "string", "description": "Dosyanın tam içeriği"}
  },
  "required": ["path", "content"],
  "additionalProperties": false
}`),
	}
}

func (t *writeFileTool) Execute(ctx context.Context, input json.RawMessage) Result {
	wd := t.wd.ForContext(ctx)
	var in struct {
		Path    string  `json:"path"`
		Content *string `json:"content"`
	}
	if res, ok := decode(input, &in); !ok {
		return res
	}
	if in.Path == "" {
		return Fail(ClassInvalidInput, "path zorunlu")
	}
	// A pointer distinguishes "wrote an empty file on purpose" from "forgot
	// the field" - writing an empty file is legitimate, omitting content is not.
	if in.Content == nil {
		return Fail(ClassInvalidInput, "content zorunlu (boş dosya için \"\" gönder)")
	}

	abs, err := wd.ResolveForCreate(in.Path)
	if err != nil {
		return resolveFailure(in.Path, err)
	}
	// Check and write under the file's lock (file_commit.go fileLocks).
	defer lockFile(abs)()
	// Read-before-edit (H2.5a): overwriting an existing file needs a Read of
	// its current version; creating one does not (also when it was deleted
	// after being read). exclusive then guards the "does not exist" verdict
	// against a file that appears before the write.
	files := t.wd.Files()
	exclusive := false
	if files.Enabled() {
		res, ok, exists := guardExistingOnDisk(files, in.Path, abs)
		if !ok {
			return res
		}
		exclusive = !exists
	}
	before, measureChange := "", false
	if existing, readErr := filechange.ReadBounded(abs); readErr == nil {
		before, measureChange = string(existing), true
	} else if os.IsNotExist(readErr) {
		measureChange = true
	}
	if err := wd.commit(fileCommit{abs: abs, content: []byte(*in.Content), mkdirs: true, exclusive: exclusive}); err != nil {
		switch {
		case errors.Is(err, os.ErrExist) && exclusive:
			return Fail(ClassNotRead, "%s bu oturumda okunmadı; önce Read ile oku", in.Path)
		case isCommitDirError(err):
			return Fail(ClassInvalidInput, "%s: dizin oluşturulamadı: %v", in.Path, errors.Unwrap(err))
		}
		return Fail(ClassInvalidInput, "%s: yazılamadı: %v", in.Path, err)
	}

	n := strings.Count(*in.Content, "\n")
	if *in.Content != "" && !strings.HasSuffix(*in.Content, "\n") {
		n++
	}
	result := Ok(fmt.Sprintf("%s yazıldı (%d satır, %d karakter)", wd.Rel(abs), n, len(*in.Content)))
	if measureChange {
		if change, ok := filechange.Measure(wd.Rel(abs), before, *in.Content); ok && (change.Insertions > 0 || change.Deletions > 0) {
			result.FileChanges = []filechange.Change{change}
		}
	}
	return result
}

// editFileTool replaces an exact string. Exact-match editing (rather than
// line/offset editing) is what makes an edit verifiable: if old_string is not
// in the file exactly once, the model's mental model of the file is stale and
// the edit must fail loudly instead of landing somewhere plausible.
type editFileTool struct{ wd *Workdir }

// NewEditFile builds the Edit tool over wd.
func NewEditFile(wd *Workdir) Tool { return &editFileTool{wd: wd} }

func (t *editFileTool) Name() string { return ToolEdit }

func (t *editFileTool) Schema() Schema {
	return Schema{
		Name:        ToolEdit,
		Description: "Dosyada birebir eşleşen bir metni değiştirir. old_string dosyada tam olarak bir kez geçmeli (replace_all verilmedikçe). old_string/new_string, Read çıktısındaki satır numarası önekini içermez; dosyadaki metnin kendisidir. Var olan dosyayı değiştirmeden önce Read ile okumuş olmalısın; dosya sonradan değiştiyse yeniden oku.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "path": {"type": "string", "description": "Çalışma dizinine göreli veya izin verilmiş mutlak dosya yolu"},
    "old_string": {"type": "string", "description": "Değiştirilecek metin, birebir"},
    "new_string": {"type": "string", "description": "Yerine yazılacak metin"},
    "replace_all": {"type": "boolean", "description": "Tüm eşleşmeleri değiştir"}
  },
  "required": ["path", "old_string", "new_string"],
  "additionalProperties": false
}`),
	}
}

func (t *editFileTool) Execute(ctx context.Context, input json.RawMessage) Result {
	wd := t.wd.ForContext(ctx)
	var in struct {
		Path       string  `json:"path"`
		OldString  *string `json:"old_string"`
		NewString  *string `json:"new_string"`
		ReplaceAll bool    `json:"replace_all"`
	}
	if res, ok := decode(input, &in); !ok {
		return res
	}
	switch {
	case in.Path == "":
		return Fail(ClassInvalidInput, "path zorunlu")
	case in.OldString == nil:
		return Fail(ClassInvalidInput, "old_string zorunlu")
	case in.NewString == nil:
		return Fail(ClassInvalidInput, "new_string zorunlu")
	case *in.OldString == "":
		return Fail(ClassInvalidInput, "old_string boş olamaz (yeni dosya için Write kullan)")
	case *in.OldString == *in.NewString:
		return Fail(ClassInvalidInput, "old_string ve new_string aynı, değişiklik yok")
	}

	abs, err := wd.ResolveForCreate(in.Path)
	if err != nil {
		return resolveFailure(in.Path, err)
	}
	// Read, check and write under the file's lock, so a second Edit of this
	// file waits and then sees this one's result (file_commit.go fileLocks).
	defer lockFile(abs)()
	// One open file serves the whole call: the bytes read here are what the
	// staleness check digests and what the new content is derived from, so a
	// change between "checked" and "edited" cannot be edited over unseen.
	f, err := os.Open(abs)
	if err != nil {
		return Fail(ClassNotFound, "%s: %v", in.Path, err)
	}
	info, err := f.Stat()
	var data []byte
	if err == nil {
		data, err = io.ReadAll(f)
	}
	f.Close()
	if err != nil {
		return Fail(ClassNotFound, "%s: %v", in.Path, err)
	}
	files := t.wd.Files()
	if files.Enabled() {
		if res, ok := guardExisting(files, in.Path, abs, info, snapshotBytes(data, info)); !ok {
			return res
		}
	}
	content := string(data)

	oldStr, newStr := *in.OldString, *in.NewString
	count := strings.Count(content, oldStr)
	if count == 0 && strings.Contains(content, "\r\n") && hasBareLF(oldStr) {
		// Read hides the \r of CRLF files, so the model writes line breaks as
		// bare \n. Retry once with CRLF line breaks; the file keeps its CRLF.
		crOld, crNew := toCRLF(oldStr), toCRLF(newStr)
		if n := strings.Count(content, crOld); n > 0 {
			oldStr, newStr, count = crOld, crNew, n
		}
	}
	switch {
	case count == 0:
		return Fail(ClassNoMatch, "%s içinde old_string bulunamadı; dosyayı Read ile tekrar oku", in.Path)
	case count > 1 && !in.ReplaceAll:
		return Fail(ClassMultipleMatches, "%s içinde old_string %d kez geçiyor; daha fazla bağlam ekle veya replace_all kullan", in.Path, count)
	}

	updated := content
	if in.ReplaceAll {
		updated = strings.ReplaceAll(content, oldStr, newStr)
	} else {
		updated = strings.Replace(content, oldStr, newStr, 1)
	}

	mode := info.Mode().Perm()
	if mode == 0 {
		mode = 0o644
	}
	if err := wd.commit(fileCommit{abs: abs, content: []byte(updated), mode: mode}); err != nil {
		return Fail(ClassInvalidInput, "%s: yazılamadı: %v", in.Path, err)
	}

	replaced := 1
	if in.ReplaceAll {
		replaced = count
	}
	summary := fmt.Sprintf("%s güncellendi (%d değişiklik)", wd.Rel(abs), replaced)
	result := Ok(summary + "\n" + renderEditDiff(updated, editSpans(content, oldStr, newStr, in.ReplaceAll), replaced))
	if change, ok := filechange.Measure(wd.Rel(abs), content, updated); ok && (change.Insertions > 0 || change.Deletions > 0) {
		result.FileChanges = []filechange.Change{change}
	}
	return result
}

// guardExistingOnDisk is the read-before-edit check for Write, which does not
// otherwise read the file: it digests the file as it is now. exists says
// whether there is a file to protect; a missing file is a creation and is
// allowed. A file that cannot be opened for reading or is not a regular file
// is let through - Read cannot read it either, so no Read could ever clear
// the check, and the write then fails or not on its own terms.
func guardExistingOnDisk(files FileScope, display, abs string) (res Result, ok, exists bool) {
	f, err := os.Open(abs)
	if err != nil {
		return Result{}, true, !os.IsNotExist(err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return Result{}, true, true
	}
	cur, err := snapshotOpenFile(f, info)
	if err != nil {
		return Result{}, true, true
	}
	res, ok = guardExisting(files, display, abs, info, cur)
	return res, ok, true
}

// hasBareLF reports whether s contains a \n not preceded by \r.
func hasBareLF(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' && (i == 0 || s[i-1] != '\r') {
			return true
		}
	}
	return false
}

// toCRLF turns every line break in s into \r\n without doubling the \r of
// ones that already are.
func toCRLF(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\n", "\r\n")
}

// globTool lists files by name pattern. filepath.Glob is not enough: it has no
// "**" (any depth), which is the pattern models reach for most
// ("**/*_test.go"). So this walks the tree and matches with matchGlob below.
type globTool struct{ wd *Workdir }

// NewGlob builds the glob tool over wd.
func NewGlob(wd *Workdir) Tool { return &globTool{wd: wd} }

func (t *globTool) Name() string { return ToolGlob }

// ReadOnly implements ReadOnlyTool.
func (t *globTool) ReadOnly() bool { return true }

// ParallelSafe implements ParallelSafeTool (H2.6): walks the tree, keeps nothing.
func (t *globTool) ParallelSafe() bool { return true }

func (t *globTool) Schema() Schema {
	return Schema{
		Name:        ToolGlob,
		Description: "Dosya adı desenine göre dosya arar. ** herhangi bir derinlik demektir, ör. \"**/*_test.go\".",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "pattern": {"type": "string", "description": "Glob deseni, ör. **/*.go"},
    "path": {"type": "string", "description": "Aramanın başlayacağı dizin (varsayılan: çalışma dizini; izin verilmiş mutlak ek kök olabilir)"}
  },
  "required": ["pattern"],
  "additionalProperties": false
}`),
	}
}

func (t *globTool) Execute(ctx context.Context, input json.RawMessage) Result {
	wd := t.wd.ForContext(ctx)
	var in struct {
		Pattern string `json:"pattern"`
		Path    string `json:"path"`
	}
	if res, ok := decode(input, &in); !ok {
		return res
	}
	if in.Pattern == "" {
		return Fail(ClassInvalidInput, "pattern zorunlu")
	}

	root := wd.Root()
	if in.Path != "" {
		abs, res, ok := wd.resolveRead(in.Path)
		if !ok {
			return res
		}
		root = abs
	}

	var matches []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		// A cancelled call stops walking: a large tree would otherwise keep
		// this goroutine busy long after its caller is gone.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err != nil {
			// An unreadable subtree should not abort the whole search - the
			// model still wants whatever else matched.
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if path != root && (skipDir(d.Name()) || wd.checkSecretPath(path, path) != nil) {
				return filepath.SkipDir
			}
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return nil
		}
		if matchGlob(in.Pattern, filepath.ToSlash(rel)) {
			if _, err := wd.Resolve(path); err != nil {
				return nil
			}
			matches = append(matches, wd.Rel(path))
		}
		return nil
	})
	if ctx.Err() != nil {
		return Fail(ClassTimeout, "%s: arama iptal edildi", in.Pattern)
	}
	if err != nil {
		return Fail(ClassNotFound, "%s: %v", in.Pattern, err)
	}

	if len(matches) == 0 {
		return Ok(fmt.Sprintf("%q ile eşleşen dosya yok", in.Pattern))
	}
	sort.Strings(matches)
	truncatedNote := ""
	if len(matches) > globMaxPaths {
		truncatedNote = fmt.Sprintf("\n[... %d yol daha, toplam %d]", len(matches)-globMaxPaths, len(matches))
		matches = matches[:globMaxPaths]
	}
	return Ok(strings.Join(matches, "\n") + truncatedNote)
}

// matchGlob matches a slash-separated path against a pattern where "**" spans
// any number of directories and every other segment uses filepath.Match rules.
// Written by hand because the standard library has no "**" and pulling a glob
// dependency for one operator is not worth it (go.mod is deliberately thin).
func matchGlob(pattern, name string) bool {
	// A pattern with no separator matches the basename, which is what a model
	// means by glob("*.go") - it is not asking only for root-level files.
	if !strings.Contains(pattern, "/") {
		ok, err := filepath.Match(pattern, filepath.Base(name))
		return err == nil && ok
	}
	return matchSegments(strings.Split(pattern, "/"), strings.Split(name, "/"))
}

func matchSegments(pat, name []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			// "**" at the end matches everything below.
			if len(pat) == 1 {
				return true
			}
			// Otherwise try to consume 0..n path segments.
			for i := 0; i <= len(name); i++ {
				if matchSegments(pat[1:], name[i:]) {
					return true
				}
			}
			return false
		}
		if len(name) == 0 {
			return false
		}
		ok, err := filepath.Match(pat[0], name[0])
		if err != nil || !ok {
			return false
		}
		pat, name = pat[1:], name[1:]
	}
	return len(name) == 0
}

// skipDir lists directories never worth walking. Keeping this shared between
// glob and grep means the two tools agree on what "the project" is - a model
// that greps a match it cannot glob would be confusing.
func skipDir(name string) bool {
	switch name {
	case ".git", "node_modules", "vendor", "dist", "build", ".next", "target", "__pycache__", ".venv":
		return true
	}
	return false
}

// decode unmarshals tool input, turning malformed JSON or an unknown field
// into a ClassInvalidInput Result. DisallowUnknownFields backs the schemas'
// "additionalProperties": false - without it the flag would be a promise the
// runtime never keeps, and a model misspelling "path" as "file_path" would
// silently read the wrong thing.
func decode(input json.RawMessage, dst any) (Result, bool) {
	dec := json.NewDecoder(strings.NewReader(string(input)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return Fail(ClassInvalidInput, "girdi çözümlenemedi: %v", err), false
	}
	return Result{}, true
}

// resolveRead adapts Workdir.Resolve to the tool error contract.
func (w *Workdir) resolveRead(path string) (string, Result, bool) {
	abs, err := w.Resolve(path)
	if err != nil {
		return "", resolveFailure(path, err), false
	}
	return abs, Result{}, true
}

// resolveFailure maps a path-resolution error onto its error class: a typo is
// not_found, an escape attempt is outside_workdir. Blurring the two would
// train the model to retry a path it must never be given.
func resolveFailure(path string, err error) Result {
	if errors.Is(err, ErrProtectedPath) {
		return FailWithCode(CodeApprovalDenied, ClassDenied, "%s: harness durum dizini: erişim verilmez", path)
	}
	if errors.Is(err, ErrSecretPath) {
		return FailWithCode(CodeApprovalDenied, ClassDenied, "%s: gizli dosya: erişim verilmez", path)
	}
	if os.IsNotExist(err) {
		return Fail(ClassNotFound, "%s bulunamadı", path)
	}
	return Fail(ClassOutsideWorkdir, "%s çalışma dizininin dışında", path)
}
