package lsp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLocateCountsUTF16AndTakesTheFirstWholeWord(t *testing.T) {
	text := "package a\r\nvar ünlü😀 = foo(foobar, foo)\nlast"
	cases := []struct {
		line   int
		symbol string
		char   int
	}{
		{2, "foo", 13},    // "var ünlü😀 = " is 13 units; foobar and the second foo come later
		{2, "foobar", 17}, // after "foo("
		{2, "ünlü😀", 4},
		{3, "last", 0},
		{1, "package", 0},
	}
	for _, c := range cases {
		pos, err := Locate(text, c.line, c.symbol)
		if err != nil || pos.Line != c.line-1 || pos.Character != c.char {
			t.Errorf("Locate(%d, %q) = %+v, %v; want char %d", c.line, c.symbol, pos, err, c.char)
		}
	}
	// The same name at a word edge later on the line wins over a longer name first.
	pos, err := Locate("xfoo foo", 1, "foo")
	if err != nil || pos.Character != 5 {
		t.Errorf("whole word: %+v, %v", pos, err)
	}
}

func TestLocateErrors(t *testing.T) {
	text := "alpha beta\nbetamax"
	for _, c := range []struct {
		line   int
		symbol string
		sub    string
	}{
		{1, "gamma", "is not on line"},
		{2, "beta", "inside a longer name"},
		{3, "x", "has 2 lines"},
		{0, "x", "lines start at 1"},
		{1, "", "empty"},
	} {
		_, err := Locate(text, c.line, c.symbol)
		if err == nil || !strings.Contains(err.Error(), c.sub) {
			t.Errorf("Locate(%d, %q) = %v, want %q", c.line, c.symbol, err, c.sub)
		}
	}
	if _, err := Locate(text, 1, "gamma"); !errors.Is(err, ErrSymbolNotOnLine) {
		t.Errorf("not a typed error: %v", err)
	}
}

func TestLangFor(t *testing.T) {
	for path, want := range map[string]Lang{
		"a.go": LangGo, "a.ts": LangTS, "a.tsx": LangTS, "a.mts": LangTS, "a.cts": LangTS,
		"a.js": LangTS, "a.jsx": LangTS, "a.mjs": LangTS, "a.cjs": LangTS, "A.TS": LangTS,
	} {
		if got, _, ok := LangFor(path); !ok || got != want {
			t.Errorf("%s = %v, %v", path, got, ok)
		}
	}
	for _, path := range []string{"a.py", "a.json", "Makefile", "a.d.go.txt", "a.rs"} {
		if _, _, ok := LangFor(path); ok {
			t.Errorf("%s must not be supported", path)
		}
	}
}

func TestFindRoot(t *testing.T) {
	work := t.TempDir()
	mk := func(rel string) string {
		p := filepath.Join(work, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	goFile := mk("svc/internal/x/a.go")
	mk("go.mod")
	mk("svc/go.work")
	tsFile := mk("web/app/src/a.ts")
	mk("web/package.json")
	mk("web/app/tsconfig.json")
	jsOnly := mk("lib/src/b.js")
	mk("lib/package.json")
	bare := mk("loose/c.ts")

	check := func(lang Lang, file, want string) {
		t.Helper()
		if got := FindRoot(lang, file, work); got != want {
			t.Errorf("FindRoot(%s) = %s, want %s", file, got, want)
		}
	}
	check(LangGo, goFile, filepath.Join(work, "svc"))     // nearest go.work/go.mod
	check(LangTS, tsFile, filepath.Join(work, "web/app")) // tsconfig before package.json
	check(LangTS, jsOnly, filepath.Join(work, "lib"))     // package.json when there is no tsconfig
	check(LangTS, bare, work)                             // nothing: the working directory
	check(LangGo, mk("other/d.go"), work)                 // go.mod at the root of the work dir? no: work/go.mod
	if got := FindRoot(LangGo, filepath.Join(work, "svc/internal/x/a.go"), filepath.Join(work, "svc/internal")); got != filepath.Join(work, "svc/internal") {
		t.Errorf("the walk left the working directory: %s", got)
	}
}

func TestFindRootStopsAtGitBoundary(t *testing.T) {
	outer := t.TempDir()
	mod := filepath.Join(outer, "mod")
	inner := filepath.Join(mod, "wt")
	if err := os.MkdirAll(filepath.Join(inner, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mod, "go.mod"), []byte("module outer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A worktree's .git is a file.
	if err := os.WriteFile(filepath.Join(inner, ".git"), []byte("gitdir: /elsewhere\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(inner, "pkg", "a.go")
	if err := os.WriteFile(file, []byte("package pkg\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The go.mod above the worktree's .git is another repository's: not used.
	if got := FindRoot(LangGo, file, outer); got != outer {
		t.Fatalf("climbed past the .git boundary: %s", got)
	}
	// A go.mod in the worktree itself is found (the boundary directory is checked first).
	if err := os.WriteFile(filepath.Join(inner, "go.mod"), []byte("module wt\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := FindRoot(LangGo, file, outer); got != inner {
		t.Fatalf("root = %s, want %s", got, inner)
	}
}

func TestServerEnvIsBuiltFromNothing(t *testing.T) {
	t.Setenv("AMADEUS_GATEWAY_TOKEN", "super-secret-token")
	t.Setenv("OPENAI_API_KEY", "sk-leak")
	spec := StartSpec{Lang: LangGo, Root: "/p", CacheDir: "/c/go-1"}
	spec.Manifest.Go.Go, spec.Manifest.Go.Gopls = "/m/bin/go", "/m/bin/gopls"
	env := strings.Join(serverEnv(spec, func(k string) string { return map[string]string{"GOPATH": "/home/u/go"}[k] }), "\n")
	for _, want := range []string{
		"GOTOOLCHAIN=local", "GOPROXY=off", "GOFLAGS=-mod=readonly", "GOENV=off", "CGO_ENABLED=0", "GOPACKAGESDRIVER=off",
		"GOTELEMETRY=off", "GOMEMLIMIT=1GiB", "GOGC=50", "GOCACHE=/c/go-1/gocache", "GOPLSCACHE=/c/go-1/gopls",
		"GOMODCACHE=/home/u/go/pkg/mod", "PATH=/m/bin:/usr/bin:/bin", "HOME=/c/go-1/home", "TMPDIR=/c/go-1/tmp",
	} {
		if !strings.Contains(env, want) {
			t.Errorf("missing %s in\n%s", want, env)
		}
	}
	if strings.Contains(env, "secret") || strings.Contains(env, "sk-leak") || strings.Contains(env, "AMADEUS") {
		t.Errorf("the gateway's environment leaked:\n%s", env)
	}
	spec.Lang = LangTS
	spec.Manifest.TypeScript.Node = "/n/bin/node"
	if env := strings.Join(serverEnv(spec, os.Getenv), "\n"); !strings.Contains(env, "PATH=/n/bin:/usr/bin:/bin") || strings.Contains(env, "GOFLAGS") {
		t.Errorf("typescript env:\n%s", env)
	}
}

func TestGoModCache(t *testing.T) {
	get := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	for _, c := range []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{"GOMODCACHE": "/x/mod"}, "/x/mod"},
		{map[string]string{"GOPATH": "/a/go:/b/go"}, "/a/go/pkg/mod"},
		{map[string]string{"HOME": "/h"}, "/h/go/pkg/mod"},
	} {
		if got := goModCache(get(c.env)); got != c.want {
			t.Errorf("%v = %s, want %s", c.env, got, c.want)
		}
	}
}

func TestPruneCacheDeletesTheOldestNotInUse(t *testing.T) {
	dir := t.TempDir()
	mk := func(name string, size int, age time.Duration) string {
		p := filepath.Join(dir, "cache", name)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "blob"), make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
		touchUsed(p, time.Now().Add(-age))
		return p
	}
	oldest := mk("go-old", 400, 3*time.Hour)
	inUse := mk("go-busy", 400, 2*time.Hour)
	mid := mk("ts-mid", 400, time.Hour)
	newest := mk("ts-new", 400, time.Minute)
	pruneCache(dir, 900, func(path string) (func(), bool) {
		if path == inUse {
			return nil, false
		}
		return func() {}, true
	}, os.RemoveAll)
	for _, p := range []string{oldest, mid} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s survived", p)
		}
	}
	for _, p := range []string{inUse, newest} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s was deleted: %v", p, err)
		}
	}
}

func TestCacheDirNamesLanguageAndRoot(t *testing.T) {
	a := cacheDirFor("/d", LangGo, "/p/one")
	b := cacheDirFor("/d", LangGo, "/p/two")
	if a == b || !strings.HasPrefix(a, "/d/cache/go-") || !strings.HasPrefix(cacheDirFor("/d", LangTS, "/p/one"), "/d/cache/typescript-") {
		t.Fatalf("%s %s", a, b)
	}
}

func TestURIRoundTrip(t *testing.T) {
	for _, p := range []string{"/a/b c/çğ😀.go", "/tmp/x#y/z%20.ts", "/plain.go"} {
		got, ok := pathOfURI(fileURI(p))
		if !ok || got != p {
			t.Errorf("%q -> %q, %v", p, got, ok)
		}
	}
	for _, bad := range []string{"https://x/y.go", "jar:file:///a.jar!/B.class", "file://remote/x.go", ""} {
		if _, ok := pathOfURI(bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestParseLocationsAcceptsEveryShape(t *testing.T) {
	one := `{"uri":"file:///a.go","range":{"start":{"line":1,"character":2}}}`
	list := `[` + one + `,{"targetUri":"file:///b.go","targetSelectionRange":{"start":{"line":4,"character":0}},"targetRange":{"start":{"line":3,"character":0}}},{"uri":"https://x/y"}]`
	if got := parseLocations([]byte(one)); len(got) != 1 || got[0].Line != 2 || got[0].Col != 3 {
		t.Errorf("single: %v", got)
	}
	got := parseLocations([]byte(list))
	if len(got) != 2 || got[1].Path != "/b.go" || got[1].Line != 5 {
		t.Errorf("list: %v", got)
	}
	for _, empty := range []string{"null", "", "[]", "{", "42"} {
		if got := parseLocations([]byte(empty)); len(got) != 0 {
			t.Errorf("%q gave %v", empty, got)
		}
	}
}

// A file in an extra root (outside the working directory) is walked up like any
// other, and the ceiling is that extra root itself, never the working directory
// and never something above the extra root.
func TestFindRootInAnExtraRootWalksUpToTheRootItself(t *testing.T) {
	top := t.TempDir()
	extra := filepath.Join(top, "extra")
	file := filepath.Join(extra, "svc", "pkg", "a.go")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{file, filepath.Join(top, "go.mod"), filepath.Join(extra, "svc", "go.mod")} {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := FindRoot(LangGo, file, extra); got != filepath.Join(extra, "svc") {
		t.Fatalf("root = %s, want the module inside the extra root", got)
	}
	if err := os.Remove(filepath.Join(extra, "svc", "go.mod")); err != nil {
		t.Fatal(err)
	}
	if got := FindRoot(LangGo, file, extra); got != extra {
		t.Fatalf("root = %s: the walk left the extra root for the go.mod above it", got)
	}
}

func TestThePoolUsesTheCeilingOfTheRootThatHoldsTheFile(t *testing.T) {
	logf := filepath.Join(t.TempDir(), "log")
	e := newFakeEnv(t, "log="+logf, nil)
	extra := t.TempDir()
	if err := os.MkdirAll(filepath.Join(extra, "pkg", "deep"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extra, "go.mod"), []byte("module x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(extra, "pkg", "deep", "a.go")
	if err := os.WriteFile(file, []byte("package a\n\nfunc F() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	in := Input{WorkRoot: e.work, Ceiling: extra, Path: file, Line: 3, Symbol: "F"}
	if _, err := e.pool.Definition(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if log := readLog(t, logf); !strings.Contains(log, `"rootUri":"`+fileURI(extra)+`"`) {
		t.Fatalf("the server did not start at the extra root's go.mod:\n%s", log)
	}
}
