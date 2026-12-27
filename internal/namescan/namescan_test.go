package namescan

import (
	"bufio"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"amadeus/internal/harness/provider/openaicompat/preset"
	"amadeus/internal/providers"
)

func TestDecisions(t *testing.T) {
	const src = `package p

import "strings"

const brandPrefix = "brand:"

func pick(account Account, model string) bool {
	if account.Brand == "openrouter" {
		return true
	}
	if strings.HasPrefix(model, "x") {
		return true
	}
	switch brand := account.Brand; brand {
	}
	_ = table[model]
	_ = openai.AdapterName
	_ = "gpt-5"
	_ = "the gpt model said no" // prose
	return model == ""          // empty check
}
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, n := range Decisions(fset, f, false) {
		got = append(got, n.Key)
	}
	want := []string{
		`: literal "brand:"`,
		`pick: compare account.Brand`,
		`pick: literal "openrouter"`,
		`pick: call strings.HasPrefix(model)`,
		`pick: switch brand`,
		`pick: index by model`,
		`pick: adapter constant`,
		`pick: literal "gpt-5"`,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// Calls only: an adapter's wire code.
	got = nil
	for _, n := range Decisions(fset, f, true) {
		got = append(got, n.Key)
	}
	if !slices.Equal(got, []string{`pick: call strings.HasPrefix(model)`}) {
		t.Fatalf("calls only = %v", got)
	}
}

func TestFileFuncs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "p.go")
	src := "package p\n\nfunc a(brand string) bool { return brand == \"codex\" }\n\nfunc b(model string) bool { return model == \"gpt-5\" }\n"
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := File(path, false, "b")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range got {
		if !strings.HasPrefix(n.Key, "b: ") {
			t.Errorf("outside b: %+v", n)
		}
	}
	if len(got) != 2 {
		t.Errorf("b = %+v, want the comparison and the literal", got)
	}
	if _, err := File(path, false, "gone"); err == nil {
		t.Error("a function the file does not have was accepted")
	}
}

func TestFileHolding(t *testing.T) {
	path := filepath.Join(t.TempDir(), "p.go")
	src := "package p\n\nfunc a(name string) bool { return name == x }\n\nfunc b(p P) bool { return p.Name != y }\n\nfunc c(name string) bool { return name == z }\n"
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	// Default: name and p.Name hold nothing.
	if got, err := File(path, false, "a", "b"); err != nil || len(got) != 0 {
		t.Fatalf("File = %+v, %v; want nothing", got, err)
	}
	got, err := FileHolding(path, false, []string{"name", "p.Name"}, "a", "b")
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, n := range got {
		keys = append(keys, n.Key)
	}
	if want := []string{"a: compare name", "b: compare p.Name"}; !slices.Equal(keys, want) {
		t.Errorf("FileHolding = %v, want %v (c is outside the limit)", keys, want)
	}
	if _, err := FileHolding(path, false, []string{"name"}); err == nil {
		t.Error("holders without a function limit were accepted")
	}
	if _, err := FileHolding(path, false, []string{"p.Name"}, "a"); err == nil {
		t.Error("a holder the function does not have was accepted")
	}
}

// Every brand Amadeus knows reads as a name to the literal scan: a preset row
// (the OpenAI compatible table) and a provider catalog id. A new brand left
// out of knownName fails here, not silently in a scan that reads past it.
func TestKnownNamesCoverPresetsAndCatalog(t *testing.T) {
	var names []string
	for _, p := range preset.All() {
		names = append(names, p.Name)
	}
	for _, p := range providers.List() {
		names = append(names, p.ID)
	}
	// The registry's brand aliases (provider/registry brandAdapters).
	names = append(names, "ollama", "codex", "openai", "claude", "anthropic")
	if len(names) < 10 {
		t.Fatalf("read only %v", names)
	}
	for _, name := range names {
		src := "package p\n\nfunc f(name string) bool { return name == " + strconv.Quote(name) + " }\n"
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "p.go", src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		got := Decisions(fset, f, false)
		if len(got) != 1 || got[0].Key != "f: literal "+strconv.Quote(name) {
			t.Errorf("%q is not read as a name (add it to knownName): %+v", name, got)
		}
	}
}

// The scanner is for tests: no file a binary is built from imports it.
func TestOnlyTestsImportThis(t *testing.T) {
	root, module := moduleRoot(t)
	self := module + "/internal/namescan"
	err := filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() {
			switch e.Name() {
			case "node_modules", ".git", "testdata", "vendor":
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return nil // not this test's concern
		}
		for _, imp := range f.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); p == self {
				t.Errorf("%s imports the test scanner", path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// moduleRoot is the directory of go.mod above this package, and its module.
func moduleRoot(t *testing.T) (string, string) {
	t.Helper()
	dir, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	for {
		if f, err := os.Open(filepath.Join(dir, "go.mod")); err == nil {
			defer f.Close()
			s := bufio.NewScanner(f)
			for s.Scan() {
				if m, ok := strings.CutPrefix(strings.TrimSpace(s.Text()), "module "); ok {
					return dir, strings.TrimSpace(m)
				}
			}
			t.Fatal("go.mod names no module")
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod")
		}
		dir = parent
	}
}
