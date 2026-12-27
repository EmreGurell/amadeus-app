package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"amadeus/internal/lsp"
)

type fakeLSP struct {
	missing   []string
	unchecked bool
	defs      []lsp.Location
	refs      []lsp.Location
	diags     []lsp.Diagnostic
	inferred  bool
	err       error
	roots     []string
	called    []lsp.Input
}

func (f *fakeLSP) Definition(_ context.Context, in lsp.Input) ([]lsp.Location, error) {
	f.called = append(f.called, in)
	return f.defs, f.err
}
func (f *fakeLSP) ReferencesReport(_ context.Context, in lsp.Input) (lsp.RefReport, error) {
	f.called = append(f.called, in)
	return lsp.RefReport{Locations: f.refs, Missing: f.missing, Unchecked: f.unchecked}, f.err
}
func (f *fakeLSP) DiagnosticsReport(_ context.Context, in lsp.Input) (lsp.Report, error) {
	f.called = append(f.called, in)
	return lsp.Report{Diagnostics: f.diags, Inferred: f.inferred}, f.err
}
func (f *fakeLSP) ReadRoots() []string { return f.roots }

type lspFixture struct {
	t    *testing.T
	root string
	wd   *Workdir
	be   *fakeLSP
	tool *LSP
}

func newLSPFixture(t *testing.T) *lspFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wd, err := NewWorkdir(root)
	if err != nil {
		t.Fatal(err)
	}
	be := &fakeLSP{}
	return &lspFixture{t: t, root: wd.Root(), wd: wd, be: be, tool: NewLSP(wd, be)}
}

func (f *lspFixture) write(rel, text string) string {
	f.t.Helper()
	p := filepath.Join(f.root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		f.t.Fatal(err)
	}
	return p
}

func (f *lspFixture) run(input string) Result {
	f.t.Helper()
	return f.tool.Execute(context.Background(), json.RawMessage(input))
}

func lspLines(n int) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	return b.String()
}

func TestLSPInputIsChecked(t *testing.T) {
	f := newLSPFixture(t)
	f.write("a.go", "package a\n")
	for _, c := range []struct{ in, want string }{
		{`{"operation":"definition","path":"a.go"}`, "line"},
		{`{"operation":"references","path":"a.go","line":0,"symbol":"x"}`, "line"},
		{`{"operation":"references","path":"a.go","line":1,"symbol":"  "}`, "symbol"},
		{`{"operation":"hover","path":"a.go"}`, "operation"},
		{`{"operation":"diagnostics","path":""}`, "path"},
		{`{"operation":"diagnostics","path":"a.py"}`, "desteklenmiyor"},
		{`{"operation":"diagnostics","path":"missing.go"}`, "not_found"},
		{`{"operation":"diagnostics","path":"a.go","column":3}`, ""},
	} {
		res := f.run(c.in)
		if !res.IsError || !strings.Contains(res.Output, c.want) {
			t.Errorf("%s -> %v %q, want an error with %q", c.in, res.IsError, res.Output, c.want)
		}
	}
	if len(f.be.called) != 0 {
		t.Fatalf("a bad request reached the server: %v", f.be.called)
	}
}

func TestLSPPassesTheResolvedFileAndTheWorkingDirectory(t *testing.T) {
	f := newLSPFixture(t)
	p := f.write("pkg/a.go", "package a\n")
	f.be.defs = []lsp.Location{{Path: p, Line: 1, Col: 1}}
	res := f.run(`{"operation":"definition","path":"pkg/a.go","line":1,"symbol":" a "}`)
	if res.IsError || len(f.be.called) != 1 {
		t.Fatalf("%+v", res)
	}
	in := f.be.called[0]
	if in.Path != p || in.WorkRoot != f.root || in.Line != 1 || in.Symbol != "a" {
		t.Fatalf("input = %+v", in)
	}
}

func TestLSPDefinitionShowsTwentyLinesAroundTheDefinition(t *testing.T) {
	f := newLSPFixture(t)
	p := f.write("a.go", lspLines(100))
	f.be.defs = []lsp.Location{{Path: p, Line: 50, Col: 1}}
	res := f.run(`{"operation":"definition","path":"a.go","line":1,"symbol":"line"}`)
	if res.IsError {
		t.Fatal(res.Output)
	}
	lines := strings.Split(res.Output, "\n")
	if lines[0] != "a.go:50: line 50" {
		t.Fatalf("first line = %q", lines[0])
	}
	if len(lines) != 21 || !strings.HasPrefix(lines[1], " ") || !strings.Contains(res.Output, ">   50| line 50") || !strings.Contains(lines[1], "47| line 47") || !strings.Contains(lines[20], "66| line 66") {
		t.Fatalf("excerpt:\n%s", res.Output)
	}
}

func TestLSPDefinitionNearTheStartAndTheEnd(t *testing.T) {
	f := newLSPFixture(t)
	p := f.write("a.go", lspLines(5))
	f.be.defs = []lsp.Location{{Path: p, Line: 2, Col: 1}, {Path: p, Line: 5, Col: 1}}
	res := f.run(`{"operation":"definition","path":"a.go","line":1,"symbol":"line"}`)
	if res.IsError || !strings.Contains(res.Output, "    1| line 1") || !strings.Contains(res.Output, "a.go:5: line 5") {
		t.Fatalf("%s", res.Output)
	}
	f.be.defs = nil
	if res := f.run(`{"operation":"definition","path":"a.go","line":1,"symbol":"line"}`); res.IsError || res.Output != "Tanım bulunamadı." {
		t.Fatalf("%+v", res)
	}
}

func TestLSPReferencesAreSortedCappedAndCounted(t *testing.T) {
	f := newLSPFixture(t)
	b := f.write("b.go", lspLines(300))
	a := f.write("a.go", lspLines(300))
	for i := 300; i >= 1; i-- {
		f.be.refs = append(f.be.refs, lsp.Location{Path: b, Line: i, Col: 1})
	}
	f.be.refs = append(f.be.refs, lsp.Location{Path: a, Line: 7, Col: 1})
	res := f.run(`{"operation":"references","path":"a.go","line":1,"symbol":"line"}`)
	if res.IsError {
		t.Fatal(res.Output)
	}
	lines := strings.Split(res.Output, "\n")
	if lines[0] != "301 konum bulundu, ilk 200 gösteriliyor." || lines[1] != "a.go:7: line 7" || lines[2] != "b.go:1: line 1" {
		t.Fatalf("head:\n%s", strings.Join(lines[:4], "\n"))
	}
	if len(lines) != 201 || strings.Contains(res.Output, "TypeScript") || strings.Contains(res.Output, "tsconfig") {
		t.Fatalf("%d lines", len(lines))
	}
}

func TestLSPReferencesInTypeScriptSayTheProjectMayMissFiles(t *testing.T) {
	f := newLSPFixture(t)
	p := f.write("src/a.ts", "export const x = 1\n")
	f.be.refs = []lsp.Location{{Path: p, Line: 1, Col: 14}}
	res := f.run(`{"operation":"references","path":"src/a.ts","line":1,"symbol":"x"}`)
	if res.IsError || !strings.Contains(res.Output, "tests/") || strings.Count(res.Output, "tsconfig") != 1 {
		t.Fatalf("%s", res.Output)
	}
}

func TestLSPLongSourceLinesAreCutAtThreeHundred(t *testing.T) {
	f := newLSPFixture(t)
	p := f.write("a.go", "x := \""+strings.Repeat("ş", 500)+"\"\n")
	f.be.refs = []lsp.Location{{Path: p, Line: 1, Col: 1}}
	res := f.run(`{"operation":"references","path":"a.go","line":1,"symbol":"x"}`)
	line := strings.Split(res.Output, "\n")[1]
	if got := len([]rune(strings.TrimPrefix(line, "a.go:1: "))); got != 301 {
		t.Fatalf("source cut at %d runes: %q", got, line)
	}
}

func TestLSPNeverShowsLinesOfSecretOrProtectedFiles(t *testing.T) {
	f := newLSPFixture(t)
	a := f.write("a.go", "package a\n")
	env := f.write(".env", "TOKEN=sk-live-123456789012345678901234\n")
	aws := f.write("conf/.aws/creds.go", "var k = \"AKIAIOSFODNN7EXAMPLE\"\n")
	f.be.refs = []lsp.Location{{Path: a, Line: 1}, {Path: env, Line: 1}, {Path: aws, Line: 1}}
	res := f.run(`{"operation":"references","path":"a.go","line":1,"symbol":"package"}`)
	if res.IsError {
		t.Fatal(res.Output)
	}
	for _, leak := range []string{"sk-live", "AKIA", "TOKEN"} {
		if strings.Contains(res.Output, leak) {
			t.Fatalf("a secret line was shown:\n%s", res.Output)
		}
	}
	if want := "3 konum bulundu.\n.env:1\na.go:1: package a\nconf/.aws/creds.go:1"; res.Output != want {
		t.Fatalf("output:\n%s\nwant:\n%s", res.Output, want)
	}
}

func TestLSPOutsideLocationsAreReadOnlyUnderTheLibraryRoots(t *testing.T) {
	f := newLSPFixture(t)
	a := f.write("a.go", "package a\n")
	lib := t.TempDir()
	lib, _ = filepath.EvalSymlinks(lib)
	other, _ := filepath.EvalSymlinks(t.TempDir())
	std := filepath.Join(lib, "src", "fmt", "print.go")
	mustWrite := func(p, text string) {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(std, "package fmt\n\nfunc Println() {}\n")
	mustWrite(filepath.Join(other, "secret.go"), "var hidden = 1\n")
	mustWrite(filepath.Join(lib, ".ssh", "k.go"), "var ssh = 1\n")
	mustWrite(filepath.Join(other, "elsewhere.go"), "var elsewhere = 1\n")
	if err := os.Symlink(filepath.Join(other, "secret.go"), filepath.Join(lib, "link.go")); err != nil {
		t.Fatal(err)
	}
	big := filepath.Join(lib, "big.go")
	mustWrite(big, strings.Repeat("x\n", 600_000))
	f.be.roots = []string{lib}
	f.be.refs = []lsp.Location{
		{Path: std, Line: 3}, {Path: filepath.Join(lib, "link.go"), Line: 1}, {Path: filepath.Join(other, "elsewhere.go"), Line: 1},
		{Path: filepath.Join(lib, ".ssh", "k.go"), Line: 1}, {Path: big, Line: 2}, {Path: a, Line: 1},
	}
	res := f.run(`{"operation":"references","path":"a.go","line":1,"symbol":"package"}`)
	if res.IsError {
		t.Fatal(res.Output)
	}
	if !strings.Contains(res.Output, std+":3: func Println() {}") {
		t.Fatalf("a library line is missing:\n%s", res.Output)
	}
	for _, leak := range []string{"hidden", "elsewhere = 1", "ssh = 1"} {
		if strings.Contains(res.Output, leak) {
			t.Fatalf("%q was shown:\n%s", leak, res.Output)
		}
	}
	for _, only := range []string{filepath.Join(lib, "link.go") + ":1\n", filepath.Join(other, "elsewhere.go") + ":1\n", big + ":2\n"} {
		if !strings.Contains(res.Output+"\n", only) {
			t.Fatalf("expected path only %q in:\n%s", only, res.Output)
		}
	}
}

func TestLSPDiagnosticsAreMaskedOneLineSortedAndCapped(t *testing.T) {
	f := newLSPFixture(t)
	p := f.write("a.go", "package a\n")
	for i := 0; i < 60; i++ {
		sev := 2
		if i%10 == 0 {
			sev = 1
		}
		f.be.diags = append(f.be.diags, lsp.Diagnostic{Path: p, Line: 60 - i, Col: 2, Severity: sev, Source: "compiler", Code: "X1",
			Message: "bad\nthing token=sk-abcdefghijklmnopqrstuvwx and\n\n  more"})
	}
	res := f.run(`{"operation":"diagnostics","path":"a.go"}`)
	if res.IsError {
		t.Fatal(res.Output)
	}
	lines := strings.Split(res.Output, "\n")
	if !strings.HasPrefix(lines[0], "60 sorun (6 hata, 54 uyarı)") {
		t.Fatalf("head = %q", lines[0])
	}
	if len(lines) != 1+50+1 || !strings.HasPrefix(lines[len(lines)-1], "(10 sorun daha var") {
		t.Fatalf("%d lines:\n%s", len(lines), res.Output)
	}
	for _, l := range lines[1:7] {
		if !strings.Contains(l, ": hata [compiler X1]: ") {
			t.Fatalf("errors must come first: %q", l)
		}
	}
	if strings.Contains(res.Output, "sk-abcdef") || !strings.Contains(lines[1], "bad thing") {
		t.Fatalf("not masked or not one line:\n%s", lines[1])
	}
}

func TestLSPNoDiagnosticsOnlyWhenTheServerPublished(t *testing.T) {
	f := newLSPFixture(t)
	f.write("a.go", "package a\n")
	if res := f.run(`{"operation":"diagnostics","path":"a.go"}`); res.IsError || !strings.Contains(res.Output, "yayınlamadı") {
		t.Fatalf("%+v", res)
	}
	f.be.err = lsp.ErrNoDiag
	res := f.run(`{"operation":"diagnostics","path":"a.go"}`)
	if !res.IsError || strings.Contains(res.Output, "hata ya da uyarı yayınlamadı") || !strings.Contains(res.Output, "hata olmadığı söylenemez") {
		t.Fatalf("a missing publish must not read as no errors: %+v", res)
	}
}

func TestLSPFailuresKeepTheirMeaning(t *testing.T) {
	f := newLSPFixture(t)
	f.write("a.go", "package a\n")
	for _, c := range []struct {
		err  error
		want string
	}{
		{lsp.ErrNotInstalled, "not_found: Dil desteği kurulu değil."},
		{lsp.ErrNotReady, "henüz hazır değil"},
		{lsp.ErrBusy, "meşgul"},
		{lsp.ErrSymbolNotOnLine, "invalid_input"},
		{lsp.ErrCrashed, "command_failed"},
		{errors.New("kafes kurulamıyor token=sk-abcdefghijklmnopqrstuvwx"), "kafes kurulamıyor"},
	} {
		f.be.err = c.err
		res := f.run(`{"operation":"definition","path":"a.go","line":1,"symbol":"package"}`)
		if !res.IsError || !strings.Contains(res.Output, c.want) || strings.Contains(res.Output, "sk-abcdef") {
			t.Errorf("%v -> %q, want %q", c.err, res.Output, c.want)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f.be.err = context.Canceled
	if res := f.tool.Execute(ctx, json.RawMessage(`{"operation":"diagnostics","path":"a.go"}`)); !res.IsError || !strings.Contains(res.Output, "iptal") {
		t.Fatalf("%+v", res)
	}
}

func TestLSPWithoutABackendRefuses(t *testing.T) {
	wd, _ := NewWorkdir(t.TempDir())
	if res := NewLSP(wd, nil).Execute(context.Background(), json.RawMessage(`{"operation":"diagnostics","path":"a.go"}`)); !res.IsError {
		t.Fatal("must refuse")
	}
}

func TestLSPIsReadOnlyAndNotParallelSafe(t *testing.T) {
	tool := NewLSP(nil, nil)
	if !IsReadOnly(tool) || IsParallelSafe(tool) || tool.Name() != "LSP" {
		t.Fatal("LSP must be read-only and sequential")
	}
	var s struct {
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	}
	if err := json.Unmarshal(tool.Schema().Parameters, &s); err != nil || len(s.Properties) != 4 || len(s.Required) != 2 {
		t.Fatalf("schema: %v %+v", err, s)
	}
}

// A file Read would ask a card for (an environment file) is not opened by the
// language server: no card would be shown for it, so the tool refuses it.
func TestLSPRefusesFilesThatNeedAReadApproval(t *testing.T) {
	f := newLSPFixture(t)
	f.write(".env.production.ts", "export const key = \"sk-live-123456789012345678901234\"\n")
	for _, op := range []string{
		`{"operation":"diagnostics","path":".env.production.ts"}`,
		`{"operation":"definition","path":".env.production.ts","line":1,"symbol":"key"}`,
		`{"operation":"references","path":".env.production.ts","line":1,"symbol":"key"}`,
	} {
		res := f.run(op)
		if !res.IsError || !strings.Contains(res.Output, ToolRead) || strings.Contains(res.Output, "sk-live") {
			t.Fatalf("%s -> %+v", op, res)
		}
	}
	if len(f.be.called) != 0 {
		t.Fatalf("the file reached the server: %v", f.be.called)
	}
}

func TestLSPNeverShowsLinesOfAReadApprovalFile(t *testing.T) {
	f := newLSPFixture(t)
	a := f.write("a.ts", "export const key = 1\n")
	env := f.write(".env.production.ts", "export const key = \"sk-live-123456789012345678901234\"\n")
	f.be.refs = []lsp.Location{{Path: a, Line: 1}, {Path: env, Line: 1}}
	f.be.defs = []lsp.Location{{Path: env, Line: 1}}
	for _, in := range []string{
		`{"operation":"references","path":"a.ts","line":1,"symbol":"key"}`,
		`{"operation":"definition","path":"a.ts","line":1,"symbol":"key"}`,
	} {
		res := f.run(in)
		if res.IsError || strings.Contains(res.Output, "sk-live") || !strings.Contains(res.Output, ".env.production.ts:1") {
			t.Fatalf("%s -> %+v", in, res)
		}
	}
}

// The tool reads the text once and hands it to the pool: the path it resolved
// and the text it read cannot come apart.
func TestLSPHandsTheTextItReadToTheBackend(t *testing.T) {
	f := newLSPFixture(t)
	p := f.write("a.go", "package a\n// ünlü\n")
	res := f.run(`{"operation":"diagnostics","path":"a.go"}`)
	if res.IsError || len(f.be.called) != 1 {
		t.Fatalf("%+v", res)
	}
	in := f.be.called[0]
	if in.Path != p || !in.HaveText || in.Text != "package a\n// ünlü\n" {
		t.Fatalf("input = %+v", in)
	}
}

func TestLSPRefusesAFifoWithoutBlocking(t *testing.T) {
	f := newLSPFixture(t)
	fifo := filepath.Join(f.root, "p.go")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skip(err)
	}
	done := make(chan Result, 1)
	go func() { done <- f.run(`{"operation":"diagnostics","path":"p.go"}`) }()
	select {
	case res := <-done:
		if !res.IsError || len(f.be.called) != 0 {
			t.Fatalf("%+v", res)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("blocked on a FIFO")
	}
}

// A file in an extra root is searched for its project up to that root, not up
// to the working directory it is not under.
func TestLSPNamesTheRootThatHoldsTheFileAsTheCeiling(t *testing.T) {
	extra, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := newLSPFixture(t)
	wd, err := NewWorkdirWithReadOnlyRoots(f.root, []string{extra})
	if err != nil {
		t.Fatal(err)
	}
	f.tool = NewLSP(wd, f.be)
	p := filepath.Join(extra, "pkg", "a.go")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.write("b.go", "package b\n")
	for path, want := range map[string]string{p: extra, "b.go": f.root} {
		f.be.called = nil
		res := f.run(fmt.Sprintf(`{"operation":"diagnostics","path":%q}`, path))
		if res.IsError || len(f.be.called) != 1 || f.be.called[0].Ceiling != want {
			t.Fatalf("%s -> %+v %+v", path, res, f.be.called)
		}
	}
}

func TestLSPDefinitionThatStopsAtTheImportSaysSo(t *testing.T) {
	f := newLSPFixture(t)
	p := f.write("t/a.test.ts", "import {\n  foo,\n} from \"@/lib/foo\"\n\nfunction own() {}\nown(foo)\n")
	const note = "asıl tanım değil"
	f.be.defs = []lsp.Location{{Path: p, Line: 2, Col: 3}}
	if res := f.run(`{"operation":"definition","path":"t/a.test.ts","line":6,"symbol":"foo"}`); res.IsError || !strings.Contains(res.Output, note) {
		t.Fatalf("%s", res.Output)
	}
	f.be.defs = []lsp.Location{{Path: p, Line: 5, Col: 10}}
	if res := f.run(`{"operation":"definition","path":"t/a.test.ts","line":6,"symbol":"own"}`); res.IsError || strings.Contains(res.Output, note) {
		t.Fatalf("%s", res.Output)
	}
}

func TestLSPReferencesSayWhenTheProjectWasNotLoadedWhole(t *testing.T) {
	f := newLSPFixture(t)
	p := f.write("a.go", "package a\n")
	f.be.refs = []lsp.Location{{Path: p, Line: 1, Col: 1}}
	const ask = `{"operation":"references","path":"a.go","line":1,"symbol":"a"}`
	if res := f.run(ask); strings.Contains(res.Output, "EKSİK") {
		t.Fatalf("%s", res.Output)
	}
	f.be.missing = []string{filepath.Join(f.root, "internal", "b")}
	if res := f.run(ask); !strings.HasPrefix(res.Output, "Dikkat: liste EKSİK") || !strings.Contains(res.Output, "internal/b") || !strings.Contains(res.Output, "a.go:1") {
		t.Fatalf("%s", res.Output)
	}
	f.be.refs, f.be.missing, f.be.unchecked = nil, nil, true
	if res := f.run(ask); !strings.Contains(res.Output, "doğrulanamadı") || !strings.Contains(res.Output, "Kullanım bulunamadı") {
		t.Fatalf("%s", res.Output)
	}
}
