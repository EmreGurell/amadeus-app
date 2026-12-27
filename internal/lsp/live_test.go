package lsp_test

// Live tests: the real gopls and typescript-language-server in the real cage.
// Off unless LSP_LIVE=1; LSP_LIVE_DIR is the probe directory with bin/gopls and
// ts/node_modules (typescript, typescript-language-server). They need a Mac
// with sandbox-exec, go and node on PATH (PATH is only used here, to write the
// test's manifest). Run with -v to see the measurements.

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"amadeus/internal/harness/sandbox"
	"amadeus/internal/harness/tools"
	"amadeus/internal/lsp"
)

func livePool(t *testing.T) (*lsp.Pool, string) {
	t.Helper()
	if os.Getenv("LSP_LIVE") != "1" {
		t.Skip("LSP_LIVE=1 is not set")
	}
	probe := os.Getenv("LSP_LIVE_DIR")
	if probe == "" {
		t.Skip("LSP_LIVE_DIR is not set")
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go on PATH")
	}
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node on PATH")
	}
	sandbox.Configure(sandbox.Config{Mode: sandbox.Off})
	if ok, why := sandbox.Available(); !ok {
		t.Skipf("no cage here: %s", why)
	}
	m := lsp.Manifest{Version: 1}
	m.Go.Gopls, m.Go.Go = filepath.Join(probe, "bin", "gopls"), goBin
	m.TypeScript.Node = nodeBin
	m.TypeScript.Server = filepath.Join(probe, "ts", "node_modules", "typescript-language-server", "lib", "cli.mjs")
	m.TypeScript.Tsserver = filepath.Join(probe, "ts", "node_modules", "typescript", "lib", "tsserver.js")
	dir := t.TempDir()
	data, _ := json.Marshal(m)
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	launcher := &lsp.Launcher{Cage: tools.LSPCagePolicy}
	pool := lsp.NewPool(lsp.Config{Dir: dir, Start: launcher.Start})
	t.Cleanup(pool.Close)
	return pool, dir
}

func write(t *testing.T, root, rel, text string) string {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func in(root, path string, line int, symbol string) lsp.Input {
	return lsp.Input{WorkRoot: root, Path: path, Line: line, Symbol: symbol}
}

// groupMemoryMB is the resident memory of the servers started by this process.
func groupMemoryMB() (mb int, names []string) {
	out, err := exec.Command("ps", "-axo", "pid,ppid,pgid,rss,comm").Output()
	if err != nil {
		return 0, nil
	}
	me := os.Getpid()
	groups := map[int]bool{}
	type row struct {
		pid, ppid, pgid, rss int
		comm                 string
	}
	var rows []row
	for _, l := range strings.Split(string(out), "\n")[1:] {
		f := strings.Fields(l)
		if len(f) < 5 {
			continue
		}
		n := func(s string) int { v, _ := strconv.Atoi(s); return v }
		r := row{n(f[0]), n(f[1]), n(f[2]), n(f[3]), filepath.Base(f[4])}
		rows = append(rows, r)
		if r.ppid == me && r.pgid == r.pid {
			groups[r.pgid] = true
		}
	}
	kb := 0
	for _, r := range rows {
		if groups[r.pgid] {
			kb += r.rss
			names = append(names, r.comm)
		}
	}
	return kb / 1024, names
}

func leftBehind() int {
	_, names := groupMemoryMB()
	return len(names)
}

func TestLiveGoProject(t *testing.T) {
	pool, _ := livePool(t)
	root := t.TempDir()
	write(t, root, "go.mod", "module live\n\ngo 1.22\n")
	a := write(t, root, "a.go", "package live\n\n// Greet says hi.\nfunc Greet(name string) string { return \"hi \" + name }\n")
	b := write(t, root, "b.go", "package live\n\nfunc Use() string {\n\treturn Greet(\"b\")\n}\n")
	ctx := context.Background()

	start := time.Now()
	defs, err := pool.Definition(ctx, in(root, b, 4, "Greet"))
	first := time.Since(start)
	if err != nil || len(defs) != 1 || defs[0].Path != a || defs[0].Line != 4 {
		t.Fatalf("definition = %v, %v", defs, err)
	}
	start = time.Now()
	refs, err := pool.References(ctx, in(root, b, 4, "Greet"))
	second := time.Since(start)
	if err != nil || len(refs) != 2 {
		t.Fatalf("references = %v, %v", refs, err)
	}
	mb, names := groupMemoryMB()
	t.Logf("go: first call %v, next %v, memory %d MB (%v)", first, second, mb, names)

	start = time.Now()
	diags, err := pool.Diagnostics(ctx, in(root, b, 0, ""))
	if err != nil || len(diags) != 0 {
		t.Fatalf("clean file: %v, %v", diags, err)
	}
	t.Logf("go: clean diagnostics in %v", time.Since(start))

	// A type error, written from outside after the server is up.
	bad := write(t, root, "c.go", "package live\n\nfunc Bad() int {\n\treturn \"x\"\n}\n")
	diags, err = pool.Diagnostics(ctx, in(root, bad, 0, ""))
	if err != nil || len(diags) == 0 || diags[0].Severity != 1 || diags[0].Line != 4 {
		t.Fatalf("type error: %v, %v", diags, err)
	}
	t.Logf("go: %s", diags[0].Message)

	// A new user of Greet appears on disk; the next answer must have it.
	write(t, root, "d.go", "package live\n\nfunc Again() string { return Greet(\"d\") }\n")
	refs, err = pool.References(ctx, in(root, b, 4, "Greet"))
	if err != nil || len(refs) != 3 {
		t.Fatalf("after an outside change: %v, %v (want 3)", refs, err)
	}
	// And an edit of the file itself: the call reads the disk, not a stale open.
	write(t, root, "b.go", "package live\n\nfunc Use() string {\n\t_ = 1\n\treturn Greet(\"b\")\n}\n")
	defs, err = pool.Definition(ctx, in(root, b, 5, "Greet"))
	if err != nil || len(defs) != 1 || defs[0].Line != 4 {
		t.Fatalf("after editing the file: %v, %v", defs, err)
	}
	pool.Close()
	if n := leftBehind(); n != 0 {
		t.Fatalf("%d processes left after Close", n)
	}
}

func TestLiveTypeScriptProject(t *testing.T) {
	pool, _ := livePool(t)
	root := t.TempDir()
	write(t, root, "tsconfig.json", `{"compilerOptions":{"strict":true,"target":"es2020","module":"esnext","moduleResolution":"bundler","noEmit":true},"include":["src"]}`)
	a := write(t, root, "src/a.ts", "export function greet(name: string): string { return \"hi \" + name }\n")
	b := write(t, root, "src/b.ts", "import { greet } from \"./a\"\nexport const x = greet(\"b\")\n")
	ctx := context.Background()

	start := time.Now()
	refs, err := pool.References(ctx, in(root, a, 1, "greet"))
	first := time.Since(start)
	if err != nil || len(refs) != 3 {
		t.Fatalf("first references = %v, %v (a partial answer must never come back)", refs, err)
	}
	defs, err := pool.Definition(ctx, in(root, b, 2, "greet"))
	if err != nil || len(defs) != 1 || defs[0].Path != a {
		t.Fatalf("definition = %v, %v", defs, err)
	}
	mb, names := groupMemoryMB()
	t.Logf("ts: first references %v, memory %d MB (%v)", first, mb, names)

	bad := write(t, root, "src/c.ts", "export const n: number = \"x\"\n")
	diags, err := pool.Diagnostics(ctx, in(root, bad, 0, ""))
	if err != nil || len(diags) == 0 || diags[0].Severity != 1 {
		t.Fatalf("type error: %v, %v", diags, err)
	}
	t.Logf("ts: %s", diags[0].Message)

	write(t, root, "src/d.ts", "import { greet } from \"./a\"\nexport const y = greet(\"d\")\n")
	refs, err = pool.References(ctx, in(root, a, 1, "greet"))
	if err != nil || len(refs) != 5 {
		t.Fatalf("after an outside change: %v, %v (want 5: declaration, 2 imports, 2 calls)", refs, err)
	}
	pool.Close()
	if n := leftBehind(); n != 0 {
		t.Fatalf("%d processes left after Close", n)
	}
}

// This repository: the first TypeScript answer must be the whole answer.
func TestLiveThisRepository(t *testing.T) {
	pool, _ := livePool(t)
	repo := os.Getenv("LSP_LIVE_REPO")
	if repo == "" {
		wd, _ := os.Getwd()
		repo = filepath.Join(wd, "..", "..")
	}
	repo, _ = filepath.EvalSymlinks(repo)
	ctx := context.Background()
	graph := filepath.Join(repo, "internal", "harness", "tools", "graph.go")
	ts := filepath.Join(repo, "apps", "dashboard-v2", "src", "lib", "tool-activity.ts")
	if _, err := os.Stat(ts); err != nil {
		t.Skip("no dashboard-v2 here")
	}

	lineOf := func(path, prefix string) int {
		data, _ := os.ReadFile(path)
		for i, l := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(l, prefix) {
				return i + 1
			}
		}
		return 0
	}
	decl := lineOf(graph, "type GraphQuerier ")
	if decl == 0 {
		t.Skip("GraphQuerier not found")
	}
	start := time.Now()
	whole, err := pool.ReferencesReport(ctx, in(repo, graph, decl, "GraphQuerier"))
	refs := whole.Locations
	if len(whole.Missing) > 0 || whole.Unchecked {
		t.Errorf("not whole: %v %v", whole.Missing, whole.Unchecked)
	}
	t.Logf("go: GraphQuerier references: %d in %v, err %v", len(refs), time.Since(start), err)
	if err != nil || len(refs) < 3 {
		t.Fatalf("%v, %v", refs, err)
	}
	for _, r := range refs {
		t.Logf("  %s:%d", strings.TrimPrefix(r.Path, repo+"/"), r.Line)
	}
	use := lineOf(graph, "\tgraph   GraphQuerier")
	defs, err := pool.Definition(ctx, in(repo, graph, use, "GraphQuerier"))
	t.Logf("go: definition of the use on line %d: %v %v", use, defs, err)

	line := lineOf(ts, "export function toolActivity")
	if line == 0 {
		t.Skip("toolActivity not found")
	}
	dash := filepath.Join(repo, "apps", "dashboard-v2")
	start = time.Now()
	firstRefs, err := pool.References(ctx, in(dash, ts, line, "toolActivity"))
	firstDur := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	if len(firstRefs) != 9 {
		t.Fatalf("the first TypeScript answer has %d locations, want 9 (a partial answer?)", len(firstRefs))
	}
	// Every document is closed after a call; a minute later the answer is the same.
	wait := 60 * time.Second
	if v := os.Getenv("LSP_LIVE_IDLE"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			wait = d
		}
	}
	time.Sleep(wait)
	start = time.Now()
	again, err := pool.References(ctx, in(dash, ts, line, "toolActivity"))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("ts: toolActivity references: first call %d in %v, %v after every document was closed: %d in %v", len(firstRefs), firstDur, wait, len(again), time.Since(start))
	for _, r := range again {
		t.Logf("  %s:%d", strings.TrimPrefix(r.Path, repo+"/"), r.Line)
	}
	if len(again) != 9 {
		t.Fatalf("after the idle minute: %d locations, want 9", len(again))
	}
	// A file the project's tsconfig does not include (tests/) is answered too.
	outside := filepath.Join(dash, "tests", "tool-activity.test.ts")
	if _, err := os.Stat(outside); err == nil {
		defs, err := pool.Definition(ctx, in(dash, outside, lineOf(outside, "import { toolActivity }"), "toolActivity"))
		// Outside every tsconfig the file is an inferred project that does not know
		// the "@/" alias: the answer is the import binding itself (measured), not
		// src/lib/tool-activity.ts. It is an answer, not an error.
		if err != nil || len(defs) != 1 {
			t.Fatalf("definition from a file outside tsconfig: %v, %v", defs, err)
		}
		t.Logf("ts: definition from tests/tool-activity.test.ts: %v", defs)
		diags, err := pool.Diagnostics(ctx, in(dash, outside, 0, ""))
		t.Logf("ts: tests/tool-activity.test.ts diagnostics: %d, %v", len(diags), err)
		if err != nil {
			t.Fatal(err)
		}
	}
	mb, names := groupMemoryMB()
	t.Logf("memory of both servers: %d MB (%v)", mb, names)
}

// Projects of other shapes: no tsconfig at all, a second tsconfig in a folder.
func TestLiveTypeScriptProjectShapes(t *testing.T) {
	pool, _ := livePool(t)
	ctx := context.Background()

	loose := t.TempDir()
	a := write(t, loose, "hi.ts", "export function hi(a: string) { return a }\nhi(\"x\")\n")
	refs, err := pool.References(ctx, in(loose, a, 1, "hi"))
	if err != nil || len(refs) != 2 {
		t.Fatalf("a folder with no tsconfig: %v, %v", refs, err)
	}
	diags, err := pool.Diagnostics(ctx, in(loose, write(t, loose, "bad.ts", "const n: number = \"x\"\n"), 0, ""))
	if err != nil || len(diags) != 1 {
		t.Fatalf("diagnostics without a tsconfig: %v, %v", diags, err)
	}

	nested := t.TempDir()
	write(t, nested, "tsconfig.json", `{"compilerOptions":{"strict":true},"include":["*.ts"]}`)
	top := write(t, nested, "a.ts", "export function hello(a: string) { return a }\n")
	write(t, nested, "sub/tsconfig.json", `{"compilerOptions":{"strict":true},"include":["*.ts"]}`)
	sub := write(t, nested, "sub/b.ts", "import { hello } from \"../a\"\nhello(\"x\")\n")
	refs, err = pool.References(ctx, in(nested, top, 1, "hello"))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("ts: the outer project sees %d locations of hello (the inner project's file %s is its own project)", len(refs), filepath.Base(sub))
	defs, err := pool.Definition(ctx, in(nested, sub, 2, "hello"))
	if err != nil || len(defs) != 1 || defs[0].Path != top {
		t.Fatalf("definition across the two projects: %v, %v", defs, err)
	}
	diags, err = pool.Diagnostics(ctx, in(nested, sub, 0, ""))
	if err != nil {
		t.Fatalf("the inner project's diagnostics: %v", err)
	}
	t.Logf("ts: inner project diagnostics: %d", len(diags))
	pool.Close()
	if n := leftBehind(); n != 0 {
		t.Fatalf("%d processes left after Close", n)
	}
}

// A broken file, fixed, broken again: twenty calls in a row and not one of them
// may say "no errors" for a file that has one, nor invent one for a clean file.
func TestLiveDiagnosticsAreNeverFalselyClean(t *testing.T) {
	pool, _ := livePool(t)
	ctx := context.Background()

	goRoot := t.TempDir()
	write(t, goRoot, "go.mod", "module live\n\ngo 1.22\n")
	goFile := filepath.Join(goRoot, "a.go")
	goCases := []struct {
		name, text string
		want       int
	}{
		{"type error", "package live\n\nfunc A() int { return \"s\" }\n", 1},
		{"clean", "package live\n\nfunc A() int { return 1 }\n", 0},
		// Only the printf analyzer sees this one; gopls published an empty list
		// first and the analyzer's report 400 ms later.
		{"analyzer only", "package live\n\nimport \"fmt\"\n\nfunc A() { fmt.Printf(\"%d\\n\", \"s\") }\n", 1},
		{"syntax error", "package live\n\nfunc A( {\n", -1},
	}
	tsRoot := t.TempDir()
	write(t, tsRoot, "tsconfig.json", `{"compilerOptions":{"strict":true,"noEmit":true},"include":["*.ts"]}`)
	tsFile := filepath.Join(tsRoot, "a.ts")
	tsCases := []struct {
		name, text string
		want       int
	}{
		{"type error", "export const n: number = \"x\"\n", 1},
		{"clean", "export const n: number = 1\n", 0},
		{"syntax error", "export const n: number = ;\n", -1},
	}
	run := func(lang string, root, file string, cases []struct {
		name, text string
		want       int
	}) {
		for i := 0; i < 20; i++ {
			c := cases[i%len(cases)]
			write(t, root, filepath.Base(file), c.text)
			diags, err := pool.Diagnostics(ctx, in(root, file, 0, ""))
			if err != nil {
				t.Fatalf("%s call %d (%s): %v", lang, i, c.name, err)
			}
			if (c.want == 0) != (len(diags) == 0) || (c.want > 0 && len(diags) != c.want) {
				t.Fatalf("%s call %d (%s): %d diagnostics, want %d: %+v", lang, i, c.name, len(diags), c.want, diags)
			}
		}
		t.Logf("%s: 20 calls, every answer matched the file on disk", lang)
	}
	write(t, goRoot, "a.go", goCases[0].text)
	write(t, tsRoot, "a.ts", tsCases[0].text)
	run("go", goRoot, goFile, goCases)
	run("ts", tsRoot, tsFile, tsCases)
	pool.Close()
	if n := leftBehind(); n != 0 {
		t.Fatalf("%d processes left after Close", n)
	}
}

// A closed directory in the project (the gateway's accounts/ in this very
// repository) once stopped gopls's first load half way, with no word about it.
func TestLiveClosedDirectoryDoesNotHidePackages(t *testing.T) {
	pool, _ := livePool(t)
	root, _ := filepath.EvalSymlinks(t.TempDir())
	write(t, root, "go.mod", "module ex\n\ngo 1.26\n")
	write(t, root, "accounts/x/secret", "s")
	write(t, root, "accounts/x/z.go", "package z\n")
	a := write(t, root, "a/a.go", "package a\n\ntype T int\n")
	write(t, root, "b/b.go", "package b\n\nimport \"ex/a\"\n\nvar V a.T\n")
	old := sandbox.CurrentProtection()
	sandbox.SetProtection(sandbox.Protection{All: []string{filepath.Join(root, "accounts")}})
	t.Cleanup(func() { sandbox.SetProtection(old) })
	rep, err := pool.ReferencesReport(context.Background(), in(root, a, 3, "T"))
	t.Logf("%+v, %v", rep, err)
	if err != nil || len(rep.Locations) != 2 || rep.Unchecked {
		t.Fatalf("%+v, %v", rep, err)
	}
	for _, m := range rep.Missing {
		if !strings.Contains(m, "accounts") {
			t.Fatalf("missing %v", rep.Missing)
		}
	}
}
