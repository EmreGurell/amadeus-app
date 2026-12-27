package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	grepMaxChars      = 30_000
	grepDefaultLimit  = 100
	grepMaxLimit      = 500
	grepMaxLineLength = 500 // a minified bundle line would drown the output
)

// grepTool searches file contents by regexp. It walks and scans in Go rather
// than shelling out to ripgrep or grep: the point of this package is that the
// tool set does not depend on what happens to be installed on the machine, and
// a bash-backed grep would also route every search through the approval gate.
type grepTool struct{ wd *Workdir }

// NewGrep builds the grep tool over wd.
func NewGrep(wd *Workdir) Tool { return &grepTool{wd: wd} }

func (t *grepTool) Name() string { return ToolGrep }

// ReadOnly implements ReadOnlyTool.
func (t *grepTool) ReadOnly() bool { return true }

// ParallelSafe implements ParallelSafeTool (H2.6): walks the tree, keeps nothing.
func (t *grepTool) ParallelSafe() bool { return true }

func (t *grepTool) Schema() Schema {
	return Schema{
		Name: ToolGrep,
		Description: "Dosya içeriklerinde düzenli ifadeyle arama yapar. Varsayılan output_mode \"files_with_matches\": yalnız eşleşen dosya yolları döner. " +
			"Eşleşen satırları görmek için output_mode \"content\" ver (dosya:satır: içerik); \"count\" dosya başına eşleşen satır sayısını verir.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "pattern": {"type": "string", "description": "Go regexp deseni"},
    "path": {"type": "string", "description": "Aramanın başlayacağı dizin veya dosya (varsayılan: çalışma dizini; izin verilmiş mutlak ek kök olabilir)"},
    "glob": {"type": "string", "description": "Sadece bu desene uyan dosyalarda ara, ör. **/*.go"},
    "output_mode": {"type": "string", "enum": ["files_with_matches", "content", "count"], "description": "files_with_matches (varsayılan): dosya yolları; content: eşleşen satırlar; count: dosya başına sayı"},
    "context": {"type": "integer", "minimum": 0, "maximum": 10, "description": "Yalnız content modunda: her eşleşmenin önündeki ve arkasındaki satır sayısı"},
    "case_insensitive": {"type": "boolean", "description": "Büyük/küçük harf ayrımı yapma"},
    "max_results": {"type": "integer", "minimum": 1, "maximum": 500, "description": "En fazla kaç sonuç: dosya sayısı (files_with_matches, count) ya da eşleşme sayısı (content); varsayılan 100"}
  },
  "required": ["pattern"],
  "additionalProperties": false
}`),
	}
}

// Grep output modes. files_with_matches is the default: "which files mention
// this symbol" is the commonest question and the matching lines are the
// expensive part of the answer. A call without output_mode (a recorded or
// pending call from before H2.3b) therefore now returns file paths only.
const (
	grepModeFiles   = "files_with_matches"
	grepModeContent = "content"
	grepModeCount   = "count"
	grepMaxContext  = 10
)

// grepLine is one output line; result marks lines that count as a result
// (a match, a file, a count row) as opposed to context and separators.
type grepLine struct {
	text   string
	result bool
}

func (t *grepTool) Execute(ctx context.Context, input json.RawMessage) Result {
	wd := t.wd.ForContext(ctx)
	var in struct {
		Pattern         string `json:"pattern"`
		Path            string `json:"path"`
		Glob            string `json:"glob"`
		OutputMode      string `json:"output_mode"`
		Context         int    `json:"context"`
		CaseInsensitive bool   `json:"case_insensitive"`
		MaxResults      int    `json:"max_results"`
	}
	if res, ok := decode(input, &in); !ok {
		return res
	}
	if in.Pattern == "" {
		return Fail(ClassInvalidInput, "pattern zorunlu")
	}
	if in.MaxResults < 0 || in.MaxResults > grepMaxLimit {
		return Fail(ClassInvalidInput, "max_results 1 ile %d arasında olmalı, %d verildi", grepMaxLimit, in.MaxResults)
	}
	if in.Context < 0 || in.Context > grepMaxContext {
		return Fail(ClassInvalidInput, "context 0 ile %d arasında olmalı, %d verildi", grepMaxContext, in.Context)
	}
	mode := in.OutputMode
	if mode == "" {
		mode = grepModeFiles
	}
	switch mode {
	case grepModeFiles, grepModeContent, grepModeCount:
	default:
		return Fail(ClassInvalidInput, "output_mode %q geçersiz: %s, %s veya %s olmalı", mode, grepModeFiles, grepModeContent, grepModeCount)
	}
	limit := in.MaxResults
	if limit == 0 {
		limit = grepDefaultLimit
	}

	re, err := regexp.Compile(in.Pattern)
	if err != nil {
		// A bad regexp is the model's mistake to fix, so hand back the
		// compiler's own message rather than a generic failure.
		return Fail(ClassInvalidInput, "geçersiz regexp %q: %v", in.Pattern, err)
	}
	if in.CaseInsensitive {
		// Compiled from the original first so the error above quotes the
		// model's own pattern, not one with our flag prefix.
		re = regexp.MustCompile("(?i)" + in.Pattern)
	}

	root := wd.Root()
	if in.Path != "" {
		abs, res, ok := wd.resolveRead(in.Path)
		if !ok {
			return res
		}
		root = abs
	}

	contextLines := 0
	if mode == grepModeContent {
		contextLines = in.Context
	}

	var (
		out       []grepLine
		results   int // files for files/count, matches for content
		matches   int // matching lines overall (count mode total)
		countedIn int // files that had at least one match
		scanned   int
		skipped   int // environment files left out (readAskPath)
		hitLimit  bool
	)

	// Order: filepath.WalkDir visits entries of a directory in lexical filename
	// order, so results are deterministic for an unchanged tree. Output keeps
	// that walk order; it is not re-sorted.
	walkErr := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		// Context cancellation matters here: a grep over a large tree is the
		// one file tool that can run long enough for a cancelled turn to
		// still be walking.
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() {
			if path != root && (skipDir(d.Name()) || wd.checkSecretPath(path, path) != nil) {
				return filepath.SkipDir
			}
			return nil
		}
		if hitLimit {
			return filepath.SkipAll
		}
		if in.Glob != "" {
			rel, relErr := filepath.Rel(root, path)
			if relErr != nil || !matchGlob(in.Glob, filepath.ToSlash(rel)) {
				return nil
			}
		}

		resolved, resolveErr := wd.Resolve(path)
		if resolveErr != nil {
			return nil
		}
		if wd.readAskPath(path, resolved) {
			// An environment file in the root (K4): reading it asks, and
			// Grep asks nothing - its lines, and even whether it matches,
			// stay out of the result.
			skipped++
			return nil
		}
		name := wd.Rel(path)
		scan := grepFile(resolved, name, re, grepScan{mode: mode, budget: limit - results, context: contextLines})
		if !scan.ok {
			return nil // unreadable or binary: skip, do not fail the search
		}
		scanned++
		if scan.matches == 0 {
			return nil
		}
		countedIn++
		matches += scan.matches
		switch mode {
		case grepModeFiles:
			out = append(out, grepLine{name, true})
			results++
		case grepModeCount:
			out = append(out, grepLine{fmt.Sprintf("%s: %d", name, scan.matches), true})
			results++
		default:
			if contextLines > 0 && len(out) > 0 {
				out = append(out, grepLine{"--", false})
			}
			out = append(out, scan.lines...)
			results += scan.matches
		}
		if results >= limit {
			hitLimit = true
			return filepath.SkipAll
		}
		return nil
	})
	if walkErr != nil && ctx.Err() != nil {
		return Fail(ClassTimeout, "arama iptal edildi: %v", ctx.Err())
	}

	skippedNote := ""
	if skipped > 0 {
		skippedNote = fmt.Sprintf("[%d korunan dosya atlandı: çalışma dizinindeki ortam dosyası (.env) Grep ile aranmaz; gerekirse Read ile oku, onay kartı açılır]", skipped)
	}
	if len(out) == 0 {
		msg := fmt.Sprintf("%q ile eşleşme yok (%d dosya tarandı)", in.Pattern, scanned)
		if skippedNote != "" {
			msg += "\n" + skippedNote
		}
		return Ok(msg)
	}

	// The output budget is applied on line boundaries: a cut in the middle of
	// a "file:line:" record would leave the model a path it cannot trust.
	shown, size := 0, 0
	for _, l := range out {
		add := len(l.text)
		if shown > 0 {
			add++
		}
		if shown > 0 && size+add > grepMaxChars {
			break
		}
		size += add
		shown++
	}
	hidden := 0
	for _, l := range out[shown:] {
		if l.result {
			hidden++
		}
	}
	lines := make([]string, 0, shown+3)
	for _, l := range out[:shown] {
		lines = append(lines, l.text)
	}
	if mode == grepModeCount {
		lines = append(lines, fmt.Sprintf("toplam: %d eşleşme, %d dosya", matches, countedIn))
	}
	if hitLimit {
		lines = append(lines, fmt.Sprintf("[... %d sonuç sınırına ulaşıldı, daha dar bir desen dene]", limit))
	}
	if shown < len(out) {
		lines = append(lines, fmt.Sprintf("[... %d sonuç gösterilmedi (çıktı %d karakter bütçesini aştı), daha dar bir desen dene]", hidden, grepMaxChars))
	}
	if skippedNote != "" {
		lines = append(lines, skippedNote)
	}
	return Ok(strings.Join(lines, "\n"))
}

// grepScan configures one file scan.
type grepScan struct {
	mode    string
	budget  int // content mode: matches still allowed; other modes ignore it
	context int
}

// grepResult is what scanning one file produced. ok is false for a file that
// could not be opened or looks binary.
type grepResult struct {
	ok      bool
	matches int // matching lines (files mode stops at the first)
	lines   []grepLine
}

// grepFile scans one file. Binary files are skipped by looking for a NUL byte
// in the first chunk, the same cheap heuristic grep itself uses - reading a
// binary into the model's context is worse than missing a match in it.
//
// files_with_matches stops reading at the first match; count reads the whole
// file; content collects matching lines (and context) until the match budget is
// spent, then finishes the trailing context of the last match.
func grepFile(path, display string, re *regexp.Regexp, cfg grepScan) grepResult {
	f, err := os.Open(path)
	if err != nil {
		return grepResult{}
	}
	defer f.Close()

	head := make([]byte, 512)
	n, _ := f.Read(head)
	for _, b := range head[:n] {
		if b == 0 {
			return grepResult{}
		}
	}
	if _, err := f.Seek(0, 0); err != nil {
		return grepResult{}
	}

	return grepReader(f, display, re, cfg)
}

// grepReader is the scanning half of grepFile, split out so a test can feed it
// a reader that records how much was consumed.
func grepReader(r io.Reader, display string, re *regexp.Regexp, cfg grepScan) grepResult {
	res := grepResult{ok: true}
	type numbered struct {
		no   int
		text string
	}
	var (
		before      []numbered // up to cfg.context lines preceding the cursor
		afterLeft   int
		lastPrinted int
		spent       bool // match budget used: only trailing context remains
	)
	format := func(no int, text string, match bool) string {
		sep := "-"
		if match {
			sep = ":"
		}
		return fmt.Sprintf("%s%s%d%s%s", display, sep, no, sep, text)
	}

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for lineNo := 1; sc.Scan(); lineNo++ {
		line := sc.Text()
		isMatch := !spent && re.MatchString(line)
		switch {
		case isMatch && cfg.mode == grepModeFiles:
			res.matches = 1
			return res
		case isMatch && cfg.mode == grepModeCount:
			res.matches++
		case isMatch:
			res.matches++
			first := lineNo
			if len(before) > 0 {
				first = before[0].no
			}
			if cfg.context > 0 && lastPrinted > 0 && first > lastPrinted+1 {
				res.lines = append(res.lines, grepLine{"--", false})
			}
			for _, b := range before {
				res.lines = append(res.lines, grepLine{format(b.no, b.text, false), false})
			}
			before = before[:0]
			res.lines = append(res.lines, grepLine{format(lineNo, Truncate(strings.TrimSpace(line), grepMaxLineLength), true), true})
			lastPrinted = lineNo
			afterLeft = cfg.context
			if res.matches >= cfg.budget {
				spent = true
				if afterLeft == 0 {
					return res
				}
			}
		case cfg.mode == grepModeContent && afterLeft > 0:
			res.lines = append(res.lines, grepLine{format(lineNo, Truncate(strings.TrimSpace(line), grepMaxLineLength), false), false})
			lastPrinted = lineNo
			afterLeft--
			if spent && afterLeft == 0 {
				return res
			}
		case cfg.mode == grepModeContent && cfg.context > 0:
			before = append(before, numbered{lineNo, Truncate(strings.TrimSpace(line), grepMaxLineLength)})
			if len(before) > cfg.context {
				before = before[1:]
			}
		}
	}
	// A scan error (a line past the scanner's 1 MiB cap) keeps what was found:
	// partial results beat none.
	return res
}
