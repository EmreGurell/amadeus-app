// Package namescan reads Go source for a decision taken on a model, brand or
// adapter name (H3.1a, H3.1d). What a model can do is decided in
// harness/modelcaps; the tests of the packages on the native path use this to
// keep such a condition (or a second table) out of their code.
//
// For tests only: no package outside a _test.go file imports it
// (TestOnlyTestsImportThis).
package namescan

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Finding is one place that reads like a decision on a name. Key is
// "<enclosing function>: <what>" ("" outside a function), which is what an
// exception names; Pos is file:line:column.
type Finding struct{ Key, Pos string }

var (
	// knownName is a literal that is or starts like a model, brand or
	// adapter name, or a pattern for one ("^gpt-5"). A space in it makes it
	// prose (an error text). Every preset name and every provider catalog id
	// must pass it (TestKnownNamesCoverPresetsAndCatalog).
	knownName = regexp.MustCompile(`(?i)^(\(\?i\))?\W*(claude|codex|openai|anthropic|ollama|gpt|chatgpt|gemini|deepseek|kimi|moonshot|qwen|llama|llava|mistral|grok|openrouter|lmstudio|lm-studio|antigravity|copilot|githubcopilot|cursor|o[134]($|-))[^\s]*$`)
	// nameOf is an expression that holds one.
	nameOf = regexp.MustCompile(`(?i)(^|\.)(model|modelid|modelname|brand|adapter|adaptername|slug)$`)
)

// File parses the Go file at path and returns its findings (Decisions). With
// funcs, only the findings inside those functions; each must exist in the
// file, so a rename cannot leave the scan reading nothing.
func File(path string, callsOnly bool, funcs ...string) ([]Finding, error) {
	return file(path, callsOnly, nil, funcs)
}

// FileHolding is File limited to funcs (at least one) where holders, written
// as the code writes them ("name", "p.Name"), also count as holding a model,
// brand or adapter name: a lookup whose parameter is called name is read like
// one called brand. Each holder must occur in those functions, so a rename
// cannot leave it reading nothing.
func FileHolding(path string, callsOnly bool, holders []string, funcs ...string) ([]Finding, error) {
	if len(funcs) == 0 {
		return nil, fmt.Errorf("%s: holders without a function to limit them to", path)
	}
	return file(path, callsOnly, holders, funcs)
}

func file(path string, callsOnly bool, holders, funcs []string) ([]Finding, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	extra := map[string]bool{}
	for _, h := range holders {
		extra[h] = true
	}
	all := decisions(fset, f, callsOnly, extra)
	if len(funcs) == 0 {
		return all, nil
	}
	declared := map[string]*ast.FuncDecl{}
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok {
			declared[fd.Name.Name] = fd
		}
	}
	keep := map[string]bool{}
	seen := map[string]bool{}
	for _, fn := range funcs {
		fd := declared[fn]
		if fd == nil {
			return nil, fmt.Errorf("%s: no function %s", path, fn)
		}
		keep[fn] = true
		ast.Inspect(fd, func(n ast.Node) bool {
			if e, ok := n.(ast.Expr); ok && extra[exprText(e)] {
				seen[exprText(e)] = true
			}
			return true
		})
	}
	for _, h := range holders {
		if !seen[h] {
			return nil, fmt.Errorf("%s: %s does not occur in %s", path, h, strings.Join(funcs, ", "))
		}
	}
	var out []Finding
	for _, n := range all {
		if keep[n.Key[:strings.Index(n.Key, ": ")]] {
			out = append(out, n)
		}
	}
	return out, nil
}

// Decisions is every place in f written the ways such a condition is:
//
//   - a string literal that is or starts like a model, brand or adapter name
//     (or "brand:");
//   - a strings/slices/regexp (or Match*) call on, a comparison with, a switch
//     on or an index by something called model, brand or adapter;
//   - an adapter name constant (AdapterName, OllamaAdapter) anywhere.
//
// callsOnly reads the calls alone (an adapter's own wire code).
func Decisions(fset *token.FileSet, f *ast.File, callsOnly bool) []Finding {
	return decisions(fset, f, callsOnly, nil)
}

// decisions is Decisions where the expressions in extra hold a name too.
func decisions(fset *token.FileSet, f *ast.File, callsOnly bool, extra map[string]bool) []Finding {
	var out []Finding
	fn := ""
	add := func(n ast.Node, format string, args ...any) {
		out = append(out, Finding{fn + ": " + fmt.Sprintf(format, args...), fset.Position(n.Pos()).String()})
	}
	holder := func(e ast.Expr) (string, bool) {
		s := exprText(e)
		return s, nameOf.MatchString(s) || (s != "" && extra[s])
	}
	empty := func(e ast.Expr) bool {
		lit, ok := e.(*ast.BasicLit)
		return ok && lit.Value == `""`
	}
	visit := func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.ImportSpec:
			return false
		case *ast.BasicLit:
			if callsOnly || n.Kind != token.STRING {
				return true
			}
			if s, err := strconv.Unquote(n.Value); err == nil && (knownName.MatchString(s) || s == "brand:") {
				add(n, "literal %q", s)
			}
		case *ast.CallExpr:
			pkg, ok := n.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			switch recv := exprText(pkg.X); {
			case recv == "strings" || recv == "slices" || recv == "regexp" || strings.HasPrefix(pkg.Sel.Name, "Match"):
				for _, a := range n.Args {
					if s, ok := holder(a); ok {
						add(n, "call %s.%s(%s)", recv, pkg.Sel.Name, s)
					}
				}
			}
		case *ast.BinaryExpr:
			if callsOnly || (n.Op != token.EQL && n.Op != token.NEQ) || empty(n.X) || empty(n.Y) {
				return true
			}
			for _, e := range []ast.Expr{n.X, n.Y} {
				if s, ok := holder(e); ok {
					add(n, "compare %s", s)
					break
				}
			}
		case *ast.SwitchStmt:
			if n.Tag != nil && !callsOnly {
				if s, ok := holder(n.Tag); ok {
					add(n, "switch %s", s)
				}
			}
		case *ast.IndexExpr:
			if !callsOnly {
				if s, ok := holder(n.Index); ok {
					add(n, "index by %s", s)
				}
			}
		case *ast.SelectorExpr:
			if !callsOnly && (n.Sel.Name == "AdapterName" || n.Sel.Name == "OllamaAdapter") {
				add(n, "adapter constant")
			}
		}
		return true
	}
	for _, d := range f.Decls {
		fn = ""
		if fd, ok := d.(*ast.FuncDecl); ok {
			fn = fd.Name.Name
		}
		ast.Inspect(d, visit)
	}
	return out
}

// exprText is a, a.b or a.b.c as written; strings.ToLower(x) and
// strings.TrimSpace(x) are read as x, so folding a name does not hide it.
func exprText(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return exprText(e.X) + "." + e.Sel.Name
	case *ast.ParenExpr:
		return exprText(e.X)
	case *ast.CallExpr:
		if f, ok := e.Fun.(*ast.SelectorExpr); ok && exprText(f.X) == "strings" && len(e.Args) == 1 {
			return exprText(e.Args[0])
		}
	}
	return ""
}

// Found is the findings of a scan by file and key, with every position.
type Found map[string]map[string][]string

// Add records findings for file.
func (f Found) Add(file string, findings []Finding) {
	for _, n := range findings {
		if f[file] == nil {
			f[file] = map[string][]string{}
		}
		f[file][n.Key] = append(f[file][n.Key], n.Pos)
	}
}

// Check fails t for a finding allowed (file -> key -> reason) does not name,
// and for an exception nothing matches any more: it would hide the next one.
// where is where the fact belongs, for the message.
func Check(t testing.TB, found Found, allowed map[string]map[string]string, where string) {
	t.Helper()
	var bad []string
	for path, keys := range found {
		for key, at := range keys {
			if _, ok := allowed[path][key]; !ok {
				bad = append(bad, fmt.Sprintf("%s: %s", strings.Join(at, ", "), key))
			}
		}
	}
	sort.Strings(bad)
	if len(bad) > 0 {
		t.Errorf("decided on a model, brand or adapter name; put the fact in %s (or the list above, with a reason):\n%s", where, strings.Join(bad, "\n"))
	}
	for path, keys := range allowed {
		for key := range keys {
			if len(found[path][key]) == 0 {
				t.Errorf("%s: exception %q matches nothing", path, key)
			}
		}
	}
}
