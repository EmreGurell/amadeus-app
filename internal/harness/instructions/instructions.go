// Package instructions reads a project's instruction files (AGENTS.md, else
// CLAUDE.md) from the working directory's repository so the native loop can
// put them in its fixed system-prompt prefix.
//
// The bridge/CLI engines never need this: Claude Code and Codex read their own
// file. The native loop reads none, so without this package a native agent
// works in a repository ignorant of its rules (commands, do-not-touch list,
// language).
//
// This is NOT agents.UserProfile.ProjectInstructions. That is the Amadeus chat
// project's instruction text from the app; this is a file in the working
// directory.
//
// Load is a pure function of the file system: no clock, no environment beyond
// the home directory (a boundary the walk must not cross), deterministic output.
// The engine calls it once per Build and never re-reads inside a run, so the
// prompt prefix stays byte-stable for the whole run.
//
// Case: names are matched exactly (the directory is listed and compared), so
// `agents.md` is not read on macOS's case-insensitive file system either.
package instructions

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	// MaxBytes caps everything that comes from the files: content, imports,
	// "## path" section headers and import notes. A constant, not a setting.
	// Not counted: the wrapper tags, the preamble, the "\n\n" between sections,
	// the cut notes, and up to noteReserve bytes of "not read" sections.
	MaxBytes = 32 * 1024
	// MaxImportDepth is how many nested @-import levels are followed.
	MaxImportDepth = 3
	// noteReserve is the room, beyond MaxBytes, for sections that only name a
	// file the budget never reached. Past it they are left out (Files keeps
	// them), so the total stays bounded however deep the directory chain is.
	noteReserve = 2048

	preamble = "Bu talimatlar çalışma dizinindeki proje talimat dosyalarından okundu. " +
		"Projenin sahibi yazdı; kullanıcının bu konuşmadaki açık isteğiyle çelişmedikçe uy. " +
		"Dosyalar oturum başında okunur; sonradan değişirse yeni hali bir sonraki turda geçerli olur."
)

// File is one file that contributed to the text.
type File struct {
	// Path is relative to the repository root (the working directory when there
	// is no repository), slash-separated.
	Path string
	// Bytes is how many source bytes were read (0 for a file only noted as cut).
	Bytes int
	// Truncated reports that part of this file did not make it into the text.
	Truncated bool
	// Imported is true for a file pulled in through an @-import.
	Imported bool
}

// Result is the assembled block and what it was built from.
type Result struct {
	// Text is the <proje_talimatlari> block, or "" when no file contributed.
	Text  string
	Files []File
}

// Names lists the contributing files in order, for one-line diagnostics.
func (r Result) Names() []string {
	names := make([]string, 0, len(r.Files))
	for _, f := range r.Files {
		names = append(names, f.Path)
	}
	return names
}

// Load reads the instruction files that apply to workDir. It returns an error
// only for a programming mistake (empty workDir); an unreadable or odd file is
// logged and skipped so a run is never lost to a bad instruction file.
func Load(workDir string) (Result, error) {
	if strings.TrimSpace(workDir) == "" {
		return Result{}, fmt.Errorf("instructions: workdir zorunlu")
	}
	abs, err := filepath.Abs(workDir)
	if err != nil {
		return Result{}, fmt.Errorf("instructions: %w", err)
	}
	wd, err := filepath.EvalSymlinks(abs)
	if err != nil {
		log.Printf("instructions: çalışma dizini çözülemedi, talimat dosyası okunmadı: %v", err)
		return Result{}, nil
	}

	chain, boundary := dirChain(wd)
	l := &loader{boundary: boundary, budget: MaxBytes, reserve: noteReserve, cut: -1, seen: map[string]bool{}}

	var sections []string
	for _, dir := range chain {
		if sec, ok := l.section(dir); ok {
			sections = append(sections, sec)
		}
	}
	if len(sections) == 0 {
		return Result{}, nil
	}
	var sb strings.Builder
	sb.WriteString("<proje_talimatlari>\n")
	sb.WriteString(preamble)
	for _, sec := range sections {
		sb.WriteString("\n\n")
		sb.WriteString(sec)
	}
	sb.WriteString("\n</proje_talimatlari>")
	return Result{Text: sb.String(), Files: l.files}, nil
}

// dirChain returns the directories to read, repository root first and wd last,
// plus the boundary every file must stay inside. The nearest ancestor holding
// a .git entry (directory, or the file a worktree has) is the root. The home
// directory and the file system root are never a root, and the walk stops
// there; with no root found only wd counts.
func dirChain(wd string) ([]string, string) {
	home := ""
	if h, err := os.UserHomeDir(); err == nil {
		if real, err := filepath.EvalSymlinks(h); err == nil {
			home = real
		}
	}
	var up []string
	for dir := wd; ; {
		parent := filepath.Dir(dir)
		if dir == home || parent == dir {
			break
		}
		up = append(up, dir)
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			// up is wd .. root; reverse it.
			for i, j := 0, len(up)-1; i < j; i, j = i+1, j-1 {
				up[i], up[j] = up[j], up[i]
			}
			return up, dir
		}
		dir = parent
	}
	return []string{wd}, wd
}

type loader struct {
	boundary string
	budget   int // bytes of file-derived text still allowed
	reserve  int // room left for sections that only name an unread file
	files    []File
	// seen holds the resolved paths already opened: a file is never opened
	// twice, which also breaks import cycles.
	seen map[string]bool

	// exhausted turns on once the budget ran out; later files are only named.
	exhausted bool
	// cut is the index in files of the file the cut really happened in (-1:
	// none in the current section). lost lists the importers (innermost first)
	// whose own remainder was not read because an import was cut.
	cut  int
	lost []int
}

type loadStatus int

const (
	loaded   loadStatus = iota // the section was produced
	handled                    // nothing to add, and no fallback (already loaded, or named-only and out of room)
	unusable                   // not a usable file; the caller may try the next candidate
)

// section builds one directory's "## path" section. ok is false when the
// directory contributes nothing.
//
// AGENTS.md wins over CLAUDE.md. CLAUDE.md is only a fallback when AGENTS.md
// is unusable (empty, binary, unreadable, a directory, a symlink out of the
// repository); a file that was already loaded through an import counts as used.
func (l *loader) section(dir string) (string, bool) {
	names := exactNames(dir)
	for _, name := range []string{"AGENTS.md", "CLAUDE.md"} {
		if !names[name] {
			continue
		}
		sec, st := l.fileSection(filepath.Join(dir, name))
		switch st {
		case loaded:
			return sec, true
		case handled:
			return "", false
		}
	}
	return "", false
}

func exactNames(dir string) map[string]bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		log.Printf("instructions: dizin okunamadı %s: %v", dir, err)
		return nil
	}
	names := make(map[string]bool, len(entries))
	for _, e := range entries {
		names[e.Name()] = true
	}
	return names
}

func (l *loader) fileSection(path string) (string, loadStatus) {
	rel := l.rel(path)
	real, ok := l.resolve(path)
	if !ok {
		return "", unusable
	}
	if l.seen[real] {
		return "", handled
	}
	f, size, ok := openRegular(real, rel)
	if !ok {
		return "", unusable
	}
	defer f.Close()

	header := "## " + rel + "\n"
	if l.exhausted || len(header) > l.budget {
		// Budget gone: do not read, but do not hide the file either.
		l.seen[real] = true
		l.files = append(l.files, File{Path: rel, Truncated: true})
		sec := header + cutNote(rel)
		if len(sec) > l.reserve {
			return "", handled
		}
		l.reserve -= len(sec)
		return sec, loaded
	}

	data, capped, ok := l.read(f, size, rel)
	if !ok {
		return "", unusable
	}
	l.seen[real] = true
	l.budget -= len(header)
	idx := len(l.files)
	l.files = append(l.files, File{Path: rel, Bytes: len(data)})

	var sb strings.Builder
	l.expand(&sb, data, filepath.Dir(path), 0, idx, capped, false)
	body := strings.TrimRight(sb.String(), "\n")
	if l.cut >= 0 {
		body += "\n" + cutNote(l.files[l.cut].Path)
		for _, i := range l.lost {
			body += "\n" + restNote(l.files[i].Path)
		}
		l.cut, l.lost = -1, nil
	}
	return header + body, loaded
}

func cutNote(rel string) string {
	return fmt.Sprintf("… kırpıldı (%d KiB sınırı); tamamı dosyada: %s", MaxBytes/1024, rel)
}

func restNote(rel string) string {
	return fmt.Sprintf("… %s dosyasının kalanı da sınır nedeniyle okunmadı", rel)
}

// resolve resolves symlinks and checks the result is inside the boundary. A
// symlinked file pointing outside is refused: content from beyond the working
// tree must not leak into the system prompt.
func (l *loader) resolve(path string) (string, bool) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", false
	}
	if !within(real, l.boundary) {
		log.Printf("instructions: %s depo dışına çıkıyor, okunmadı", l.rel(path))
		return "", false
	}
	return real, true
}

// testHookBeforeOpen lets a test swap the file between the checks and the open.
var testHookBeforeOpen func(path string)

// openRegular opens path for reading without following a final symlink and
// without blocking on a FIFO, then checks the opened handle is a regular file.
// The check is on the handle (f.Stat), so the file cannot be swapped after it.
func openRegular(path, rel string) (*os.File, int64, bool) {
	if testHookBeforeOpen != nil {
		testHookBeforeOpen(path)
	}
	f, err := openNoFollow(path)
	if err != nil {
		log.Printf("instructions: %s açılamadı: %v", rel, err)
		return nil, 0, false
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		f.Close()
		return nil, 0, false
	}
	return f, st.Size(), true
}

// tagRe matches the block's own opening and closing tag in any case and with
// inner spaces, so file content cannot close the block early.
var tagRe = regexp.MustCompile(`(?i)<\s*(/?)\s*proje_talimatlari(?:\s[^<>]{0,64})?>`)

// read returns the text of a file: LimitReader-capped, normalized, and only if
// it is non-empty valid UTF-8 without NULs. capped reports that the file is
// bigger than what was read.
func (l *loader) read(f *os.File, size int64, rel string) (data []byte, capped bool, ok bool) {
	raw, err := io.ReadAll(io.LimitReader(f, MaxBytes+1))
	if err != nil {
		log.Printf("instructions: %s okunamadı: %v", rel, err)
		return nil, false, false
	}
	capped = size > int64(len(raw))
	if capped {
		// The cap may have split a rune; drop that partial tail.
		for i := 0; i < utf8.UTFMax-1 && !utf8.Valid(raw); i++ {
			raw = raw[:len(raw)-1]
		}
	}
	if !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 {
		return nil, false, false
	}
	text := strings.TrimPrefix(string(raw), "\uFEFF")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if strings.TrimSpace(text) == "" {
		return nil, false, false
	}
	text = tagRe.ReplaceAllString(text, `<\${1}proje_talimatlari>`)
	return []byte(text), capped, true
}

// expand writes the text of file idx into sb, replacing standalone @-import
// lines. trailNL ends the last line with a newline (an import replaces a whole
// line). capped says the file had more bytes than were read.
func (l *loader) expand(sb *strings.Builder, data []byte, dir string, depth, idx int, capped, trailNL bool) {
	lines := strings.Split(string(data), "\n")
	var fence fenceState
	for i, line := range lines {
		if l.exhausted {
			return
		}
		nl := "\n"
		if i == len(lines)-1 && !trailNL {
			nl = ""
		}
		switch {
		case fence.open():
			if fence.closedBy(line) {
				fence = fenceState{}
			}
		default:
			if f, ok := openingFence(line); ok {
				fence = f
			} else if isImportLine(line) {
				if l.importLine(sb, strings.TrimSpace(line)[1:], dir, depth, idx) {
					if l.exhausted && (capped || hasContent(lines[i+1:])) {
						// The cut happened inside the import; what this file
						// still had after the line is lost too.
						l.files[idx].Truncated = true
						l.lost = append(l.lost, idx)
					}
					continue
				}
			}
		}
		l.emit(sb, line+nl, idx)
	}
	if capped && !l.exhausted {
		// The read was capped but the expansion still fit (imports can shrink a
		// file); the unread tail is still missing.
		l.exhausted, l.cut = true, idx
		l.files[idx].Truncated = true
	}
}

func hasContent(lines []string) bool {
	for _, s := range lines {
		if strings.TrimSpace(s) != "" {
			return true
		}
	}
	return false
}

// importLine handles one "@path" line. It returns false when the line should
// be kept as written (a missing or unusable target: it may be a plain mention).
func (l *loader) importLine(sb *strings.Builder, target, dir string, depth, parent int) bool {
	note := func(why string) bool {
		l.emit(sb, fmt.Sprintf("(içe aktarma okunmadı: @%s - %s)\n", target, why), parent)
		return true
	}
	if filepath.IsAbs(target) || strings.HasPrefix(target, "~") || strings.ContainsRune(target, 0) {
		return note("yalnız göreli yol okunur")
	}
	if depth >= MaxImportDepth {
		return note(fmt.Sprintf("en çok %d düzey içe aktarma", MaxImportDepth))
	}
	path := filepath.Join(dir, filepath.FromSlash(target))
	if !within(path, l.boundary) {
		// Lexical check first: an escaping path is refused whether or not the
		// target exists, so the note is the same and nothing is probed.
		return note("depo dışına çıkıyor")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	if !within(resolved, l.boundary) {
		return note("depo dışına çıkıyor")
	}
	if l.seen[resolved] {
		return note("bu dosya zaten yüklendi")
	}
	f, size, ok := openRegular(resolved, l.rel(resolved))
	if !ok {
		return false
	}
	defer f.Close()
	data, capped, ok := l.read(f, size, l.rel(resolved))
	if !ok {
		return false
	}
	l.seen[resolved] = true
	child := len(l.files)
	l.files = append(l.files, File{Path: l.rel(resolved), Bytes: len(data), Imported: true})
	l.expand(sb, bytes.TrimRight(data, "\n"), filepath.Dir(path), depth+1, child, capped, true)
	return true
}

// emit appends s within the budget, cutting on a UTF-8 boundary. On a cut it
// switches the loader to exhausted and records the file (idx) it happened in.
func (l *loader) emit(sb *strings.Builder, s string, idx int) {
	if len(s) <= l.budget {
		sb.WriteString(s)
		l.budget -= len(s)
		return
	}
	fit := l.budget
	for fit > 0 && !utf8.RuneStart(s[fit]) {
		fit--
	}
	sb.WriteString(s[:fit])
	l.budget = 0
	l.exhausted, l.cut = true, idx
	l.files[idx].Truncated = true
}

func (l *loader) rel(path string) string {
	r, err := filepath.Rel(l.boundary, path)
	if err != nil {
		return filepath.ToSlash(path)
	}
	return filepath.ToSlash(r)
}

func within(path, root string) bool {
	r, err := filepath.Rel(root, path)
	if err != nil || filepath.IsAbs(r) {
		return false
	}
	return r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator))
}

// indentOf is the visual indentation of a line (a tab goes to the next
// multiple of 4), and the line without it.
func indentOf(line string) (int, string) {
	n := 0
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case ' ':
			n++
		case '\t':
			n = (n/4 + 1) * 4
		default:
			return n, line[i:]
		}
	}
	return n, ""
}

// isImportLine reports whether a line is exactly "@path": one token, no inline
// text, and not indented 4+ columns (that is an indented code block).
// "mail me @ada" or "ada@example.com" are not imports.
func isImportLine(line string) bool {
	ind, rest := indentOf(line)
	rest = strings.TrimSpace(rest)
	return ind < 4 && len(rest) > 1 && rest[0] == '@' && !strings.ContainsAny(rest, " \t")
}

// fenceState is an open fenced code block: its character and run length.
type fenceState struct {
	ch byte
	n  int
}

func (f fenceState) open() bool { return f.n > 0 }

// openingFence parses a CommonMark-style opening fence: at most 3 spaces of
// indent, a run of 3+ backticks or tildes (a backtick fence's info string may
// not contain a backtick).
func openingFence(line string) (fenceState, bool) {
	ind, rest := indentOf(line)
	if ind > 3 || len(rest) < 3 || (rest[0] != '`' && rest[0] != '~') {
		return fenceState{}, false
	}
	n := runLen(rest, rest[0])
	if n < 3 || (rest[0] == '`' && strings.IndexByte(rest[n:], '`') >= 0) {
		return fenceState{}, false
	}
	return fenceState{ch: rest[0], n: n}, true
}

// closedBy reports whether line closes the block: same character, at least as
// long, at most 3 spaces of indent, nothing after it but spaces.
func (f fenceState) closedBy(line string) bool {
	ind, rest := indentOf(line)
	if ind > 3 || rest == "" || rest[0] != f.ch {
		return false
	}
	n := runLen(rest, f.ch)
	return n >= f.n && strings.TrimSpace(rest[n:]) == ""
}

func runLen(s string, c byte) int {
	n := 0
	for n < len(s) && s[n] == c {
		n++
	}
	return n
}
