package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"amadeus/internal/harness/tools"
)

const (
	// planFileMaxBytes bounds both a plan file and the plan text handed to an
	// approval card.
	planFileMaxBytes = 1 << 20
	planFileTextMax  = 256 << 10
)

// PlanFiles lets a plan-mode turn write its plan where the Claude CLI asks for
// it: <config dir>/plans/<slug>.md (measured against claude 2.1.310, whose plan
// mode prompt tells the model to write the plan to that file and then call
// ExitPlanMode with no arguments). Nothing else is writable before the plan is
// approved: only Write and Edit, only a visible *.md name directly
// inside the plans directory. Every access goes through an os.Root held on that
// directory, so a symlink swapped in later cannot lead out of it, and a file
// with more than one hard link is refused because it may be someone else's.
type PlanFiles struct {
	dir string // absolute, symlink-resolved
	// root is the plans directory itself, held open from the start: renaming
	// the directory or putting a link in its place cannot move what it means.
	root *os.Root

	mu      sync.Mutex
	last    string          // name of the plan file this turn wrote last
	written map[string]bool // every plan file this turn wrote
}

// NewPlanFiles prepares dir (created when missing) as the only place plan
// files may be written.
func NewPlanFiles(dir string) (*PlanFiles, error) {
	if !planFilesSupported {
		return nil, errors.New("plan dosyaları bu platformda desteklenmiyor")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(real)
	if err != nil {
		return nil, err
	}
	return &PlanFiles{dir: real, root: root}, nil
}

// Close releases the directory; later calls fail. It is safe to call twice.
func (p *PlanFiles) Close() {
	if p != nil {
		_ = p.root.Close()
	}
}

// Dir is the resolved plans directory.
func (p *PlanFiles) Dir() string { return p.dir }

// name maps a model-supplied path to the name of the plan file it means, or
// reports that it means anything else. A relative path must be a bare name.
func (p *PlanFiles) name(path string) (string, bool) {
	if p == nil || strings.TrimSpace(path) == "" {
		return "", false
	}
	base := filepath.Base(path)
	if filepath.IsAbs(path) {
		parent, err := filepath.EvalSymlinks(filepath.Dir(filepath.Clean(path)))
		if err != nil || parent != p.dir {
			return "", false
		}
	} else if base != path {
		return "", false
	}
	if !strings.EqualFold(filepath.Ext(base), ".md") || strings.HasPrefix(base, ".") {
		return "", false
	}
	return base, true
}

// open opens a plan file through the os.Root on the plans directory. The
// returned function closes the file.
func (p *PlanFiles) open(name string, flag int) (*os.File, func(), error) {
	if info, err := p.root.Lstat(name); err == nil && !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s düz bir dosya değil", name)
	}
	f, err := p.root.OpenFile(name, flag|noFollow, 0o644)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err == nil && (!info.Mode().IsRegular() || linkCount(info) > 1) {
		err = fmt.Errorf("%s başka bir dosyaya bağlı", name)
	}
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, func() { f.Close() }, nil
}

// Allows reports whether the tool call writes a plan file and nothing else.
func (p *PlanFiles) Allows(tool string, args json.RawMessage) bool {
	if tool = tools.CanonicalToolName(tool); p == nil || (tool != tools.ToolWrite && tool != tools.ToolEdit) {
		return false
	}
	var in struct {
		Path string `json:"path"`
	}
	if json.Unmarshal(args, &in) != nil {
		return false
	}
	_, ok := p.name(in.Path)
	return ok
}

// Write runs an allowed Write/Edit call on the plans directory and
// remembers the file it touched.
func (p *PlanFiles) Write(_ context.Context, call tools.Call) tools.Result {
	var in struct {
		Path       string  `json:"path"`
		Content    *string `json:"content"`
		OldString  *string `json:"old_string"`
		NewString  *string `json:"new_string"`
		ReplaceAll bool    `json:"replace_all"`
	}
	if err := json.Unmarshal(call.Input, &in); err != nil {
		return tools.Fail(tools.ClassInvalidInput, "girdi çözümlenemedi: %v", err)
	}
	name, ok := p.name(in.Path)
	if !ok {
		return tools.Fail(tools.ClassDenied, "plan modunda yalnız plans/*.md dosyası yazılabilir")
	}
	var res tools.Result
	switch tools.CanonicalToolName(call.Name) {
	case tools.ToolWrite:
		res = p.writeFile(name, in.Content)
	case tools.ToolEdit:
		res = p.editFile(name, in.OldString, in.NewString, in.ReplaceAll)
	default:
		return tools.Fail(tools.ClassDenied, "plan modunda yalnız plans/*.md dosyası yazılabilir")
	}
	if !res.IsError {
		p.mu.Lock()
		p.last = name
		if p.written == nil {
			p.written = map[string]bool{}
		}
		p.written[name] = true
		p.mu.Unlock()
	}
	return res
}

func (p *PlanFiles) writeFile(name string, content *string) tools.Result {
	if content == nil {
		return tools.Fail(tools.ClassInvalidInput, "content zorunlu")
	}
	if len(*content) > planFileMaxBytes {
		return tools.Fail(tools.ClassInvalidInput, "plan dosyası en fazla %d bayt olabilir", planFileMaxBytes)
	}
	// Opened without truncation: the file is checked before anything is lost.
	f, closeAll, err := p.open(name, os.O_RDWR|os.O_CREATE)
	if err != nil {
		return tools.Fail(tools.ClassDenied, "%s: yazılamadı: %v", name, err)
	}
	defer closeAll()
	if err := f.Truncate(0); err != nil {
		return tools.Fail(tools.ClassInvalidInput, "%s: yazılamadı: %v", name, err)
	}
	if _, err := f.WriteAt([]byte(*content), 0); err != nil {
		return tools.Fail(tools.ClassInvalidInput, "%s: yazılamadı: %v", name, err)
	}
	return tools.Ok(fmt.Sprintf("%s yazıldı", name))
}

func (p *PlanFiles) editFile(name string, oldString, newString *string, replaceAll bool) tools.Result {
	switch {
	case oldString == nil:
		return tools.Fail(tools.ClassInvalidInput, "old_string zorunlu")
	case newString == nil:
		return tools.Fail(tools.ClassInvalidInput, "new_string zorunlu")
	case *oldString == "":
		return tools.Fail(tools.ClassInvalidInput, "old_string boş olamaz (yeni dosya için %s kullan)", tools.ToolWrite)
	case *oldString == *newString:
		return tools.Fail(tools.ClassInvalidInput, "old_string ve new_string aynı, değişiklik yok")
	}
	f, closeAll, err := p.open(name, os.O_RDWR)
	if err != nil {
		if os.IsNotExist(err) {
			return tools.Fail(tools.ClassNotFound, "%s bulunamadı", name)
		}
		return tools.Fail(tools.ClassDenied, "%s: düzenlenemedi: %v", name, err)
	}
	defer closeAll()
	data, err := io.ReadAll(io.LimitReader(f, planFileMaxBytes+1))
	if err != nil || len(data) > planFileMaxBytes {
		return tools.Fail(tools.ClassInvalidInput, "%s okunamadı ya da çok büyük", name)
	}
	content := string(data)
	count := strings.Count(content, *oldString)
	switch {
	case count == 0:
		return tools.Fail(tools.ClassNoMatch, "%s içinde old_string bulunamadı; dosyayı yeniden yaz", name)
	case count > 1 && !replaceAll:
		return tools.Fail(tools.ClassMultipleMatches, "%s içinde old_string %d kez geçiyor; daha fazla bağlam ekle veya replace_all kullan", name, count)
	}
	updated := strings.Replace(content, *oldString, *newString, 1)
	if replaceAll {
		updated = strings.ReplaceAll(content, *oldString, *newString)
	}
	if len(updated) > planFileMaxBytes {
		return tools.Fail(tools.ClassInvalidInput, "plan dosyası en fazla %d bayt olabilir", planFileMaxBytes)
	}
	if err := f.Truncate(0); err != nil {
		return tools.Fail(tools.ClassInvalidInput, "%s: yazılamadı: %v", name, err)
	}
	if _, err := f.WriteAt([]byte(updated), 0); err != nil {
		return tools.Fail(tools.ClassInvalidInput, "%s: yazılamadı: %v", name, err)
	}
	return tools.Ok(fmt.Sprintf("%s güncellendi", name))
}

// Text reads a plan file of this turn for an approval card: planFilePath when
// the CLI named one this turn wrote, else the file this turn wrote last. A plan
// file left by an earlier turn is never read. It returns "" when there is none.
func (p *PlanFiles) Text(named string) string {
	if p == nil {
		return ""
	}
	name, ok := p.name(named)
	p.mu.Lock()
	if !ok || !p.written[name] {
		name = p.last
	}
	p.mu.Unlock()
	if name == "" {
		return ""
	}
	f, closeAll, err := p.open(name, os.O_RDONLY)
	if err != nil {
		return ""
	}
	defer closeAll()
	buf, _ := io.ReadAll(io.LimitReader(f, planFileTextMax))
	return strings.ToValidUTF8(string(buf), "")
}

// WithPlanFiles lets this plan-mode bridge write plan files (see PlanFiles).
func WithPlanFiles(files *PlanFiles) Option {
	return func(s *Server) { s.planFiles = files }
}

// planText is the plan field of an ExitPlanMode input, "" when absent.
func planText(input json.RawMessage) string {
	var fields struct {
		Plan string `json:"plan"`
	}
	_ = json.Unmarshal(input, &fields)
	return fields.Plan
}

// withPlan returns input with its plan field set to text (input unchanged when
// it is not an object).
func withPlan(input json.RawMessage, text string) json.RawMessage {
	var fields map[string]json.RawMessage
	if json.Unmarshal(input, &fields) != nil || fields == nil {
		return input
	}
	fields["plan"], _ = json.Marshal(text)
	out, err := json.Marshal(fields)
	if err != nil {
		return input
	}
	return out
}

// planFileText is the text of this turn's plan file for an input that has no
// plan: the file planFilePath names, else the last one written.
func (p *PlanFiles) planFileText(input json.RawMessage) string {
	if p == nil {
		return ""
	}
	var fields struct {
		PlanFilePath string `json:"planFilePath"`
	}
	_ = json.Unmarshal(input, &fields)
	return p.Text(fields.PlanFilePath)
}
