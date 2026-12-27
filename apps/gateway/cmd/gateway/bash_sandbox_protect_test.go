package main

import (
	"flag"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Every flag of the gateway is classified: a flag that names a path the
// gateway reads at run time is closed to the Bash cage; a flag that does not
// is listed so. A new flag fails this test until someone says which.
func TestEveryGatewayFlagIsClassifiedForTheBashSandbox(t *testing.T) {
	names := mainFlagNames(t)
	if len(names) < 40 {
		t.Fatalf("found only %d flags in main.go: the scan is broken", len(names))
	}
	var missing []string
	for _, n := range names {
		_, isPath := pathFlags[n]
		if !isPath && !notPathFlags[n] {
			missing = append(missing, "-"+n)
		}
		if isPath && notPathFlags[n] {
			t.Errorf("-%s is classified both ways", n)
		}
	}
	if len(missing) > 0 {
		t.Errorf("unclassified flags (add to pathFlags if the flag names a file or directory, else to notPathFlags): %v", missing)
	}
	known := map[string]bool{}
	for _, n := range names {
		known[n] = true
	}
	for n := range pathFlags {
		if !known[n] && n != "bash-sandbox-protect" {
			t.Errorf("pathFlags lists -%s, which main.go does not define", n)
		}
	}
	for n := range notPathFlags {
		if !known[n] {
			t.Errorf("notPathFlags lists -%s, which main.go does not define", n)
		}
	}
	for n, c := range pathFlags {
		if c.why == "" {
			t.Errorf("-%s has no reason", n)
		}
	}
}

func mainFlagNames(t *testing.T) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); !ok || id.Name != "flag" || sel.Sel.Name == "Parse" {
			return true
		}
		idx := 0
		if strings.HasSuffix(sel.Sel.Name, "Var") {
			idx = 1
		}
		if idx < len(call.Args) {
			if lit, ok := call.Args[idx].(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if s, err := strconv.Unquote(lit.Value); err == nil {
					names = append(names, s)
				}
			}
		}
		return true
	})
	sort.Strings(names)
	return names
}

func TestGatewayProtectionFollowsTheClassesAndResolvesRelativePaths(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.String("accounts", "accounts.yaml", "")
	fs.String("receipt-dir", "receipts", "")
	fs.String("accounts-config-base-dir", "accounts", "")
	fs.String("tls-key", "", "")
	fs.String("worktree-base-dir", "work", "")
	fs.String("allowed-workdir-roots", "/x", "")
	fs.String("addr", ":1", "")
	cwd := t.TempDir()
	got := gatewayProtection(fs, nil, func(string) string { return "" }, "", cwd)
	has := func(list []string, p string) bool {
		for _, v := range list {
			if v == p {
				return true
			}
		}
		return false
	}
	if !has(got.Write, filepath.Join(cwd, "accounts.yaml")) || !has(got.Write, filepath.Join(cwd, "receipts")) {
		t.Errorf("write-protected: %q", got.Write)
	}
	if !has(got.All, filepath.Join(cwd, "accounts")) {
		t.Errorf("credential directory is not closed to reads: all=%q", got.All)
	}
	for _, p := range append(append([]string{}, got.Write...), got.All...) {
		if strings.HasSuffix(p, "work") || p == "/x" || strings.Contains(p, "tls") {
			t.Errorf("%s must not be protected (open by design, a root, or unset)", p)
		}
	}
}

func TestGatewayProtectionTakesTheProtectFlagTheEnvironmentAndTheExecutable(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	cwd := t.TempDir()
	exeDir := t.TempDir()
	env := map[string]string{"AMADEUS_BASH_SANDBOX_PROTECT": "/launch/start.zsh:/backend/dist", "AMADEUS_HOME": "/ah"}
	got := gatewayProtection(fs, []string{"deploy/local", "/abs/file"}, func(k string) string { return env[k] }, filepath.Join(exeDir, "amadeus-gateway"), cwd)
	for _, want := range []string{filepath.Join(cwd, "deploy/local"), "/abs/file", "/launch/start.zsh", "/backend/dist"} {
		found := false
		for _, p := range got.Write {
			found = found || p == want
		}
		if !found {
			t.Errorf("write-protected lacks %s: %q", want, got.Write)
		}
	}
	realExe, _ := filepath.EvalSymlinks(exeDir)
	foundExe := false
	for _, p := range got.Write {
		foundExe = foundExe || p == exeDir || p == realExe
	}
	if !foundExe {
		t.Errorf("the executable's directory %s is not write-protected: %q", exeDir, got.Write)
	}
	foundHome := false
	for _, p := range got.All {
		foundHome = foundHome || p == "/ah"
	}
	if !foundHome {
		t.Errorf("AMADEUS_HOME is not closed to reads: %q", got.All)
	}
}

// Review round 2: the environment variable is colon separated, the flag is one
// path per use, so a path with a colon in it goes through the flag only.
func TestProtectFlagTakesOnePathPerUseAndTheEnvironmentSplitsOnColons(t *testing.T) {
	var l stringList
	for _, v := range []string{"/with:colon/dir", "/c"} {
		if err := l.Set(v); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Join(l, "|") != "/with:colon/dir|/c" {
		t.Errorf("flag values were split: %v", []string(l))
	}
	if got := splitProtectEnv("/a::/b: /c "); strings.Join(got, "|") != "/a|/b|/c" {
		t.Errorf("env split: %v", got)
	}
	got := gatewayProtection(flag.NewFlagSet("t", flag.ContinueOnError), l, func(k string) string {
		if k == bashSandboxProtectEnv {
			return "/e1:/e2"
		}
		return ""
	}, "", t.TempDir())
	want := map[string]bool{"/with:colon/dir": false, "/c": false, "/e1": false, "/e2": false}
	for _, p := range got.Write {
		if _, ok := want[p]; ok {
			want[p] = true
		}
	}
	for p, ok := range want {
		if !ok {
			t.Errorf("%s is not write-protected: %q", p, got.Write)
		}
	}
	for _, p := range got.Write {
		if p == "/with" || p == "colon/dir" {
			t.Errorf("a colon in a flag value was treated as a separator: %q", got.Write)
		}
	}
}

// Path-valued AMADEUS_ variables the gateway may be started with are
// classified; a new one in the code or the deploy files fails until it is.
func TestEveryPathValuedAmadeusVariableIsClassifiedForTheBashSandbox(t *testing.T) {
	pathName := regexp.MustCompile(`AMADEUS_[A-Z0-9_]*(_DIR|_PATH|_FILE|_HOME|_ROOT|_ROOTS|_POLICY)\b|AMADEUS_HOME\b`)
	seen := map[string]string{}
	root := filepath.Join("..", "..", "..", "..")
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			switch d.Name() {
			case "node_modules", ".git", "vendor", ".context", "target", "dist", "tests":
				return fs.SkipDir
			}
			return nil
		}
		slash := filepath.ToSlash(path)
		prodGo := strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go")
		deploy := strings.Contains(slash, "/deploy/")
		if !prodGo && !deploy {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil || len(b) > 2<<20 {
			return nil
		}
		for _, m := range pathName.FindAllString(string(b), -1) {
			seen[m] = path
		}
		return nil
	})
	for name, path := range seen {
		if _, ok := pathEnv[name]; !ok {
			t.Errorf("%s (in %s) names a path: add it to pathEnv in bash_sandbox_protect.go", name, path)
		}
	}
	for name, c := range pathEnv {
		if c.why == "" {
			t.Errorf("%s has no reason", name)
		}
	}
}

// The memory review's directory (its switch, counters and change log) is
// closed to commands under the harness directory, whatever folder that is in
// (H4.2a), as the sandbox setting file is.
func TestGatewayProtectionClosesTheMemoryReviewDirectory(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.String("harness-dir", "harness", "")
	cwd := t.TempDir()
	got := gatewayProtection(fs, nil, func(string) string { return "" }, "", cwd)
	// The old texts of notes (H4.4a) the same.
	for _, name := range []string{"memory-review", "notes-history"} {
		if !slices.Contains(got.All, filepath.Join(cwd, "harness", name)) {
			t.Errorf("%s is not closed to reads and writes: all=%q", name, got.All)
		}
	}
}

func TestMemoryReviewIsOnByDefaultAndTheEnvironmentTurnsItOff(t *testing.T) {
	env := func(v string) func(string) string { return func(string) string { return v } }
	cases := []struct {
		flag bool
		env  string
		want bool
	}{{true, "", true}, {true, "1", true}, {true, "0", false}, {true, "off", false}, {true, "false", false}, {false, "", false}, {false, "1", false}}
	for _, c := range cases {
		if got := memoryReviewEnabled(c.flag, env(c.env)); got != c.want {
			t.Errorf("flag=%v env=%q: got %v, want %v", c.flag, c.env, got, c.want)
		}
	}
	if memoryReviewHarnessDir(false, "h") != "" || memoryReviewHarnessDir(true, "h") != "h" {
		t.Error("the harness directory is passed only when the switch is on")
	}
}
