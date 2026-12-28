package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func goProject(e *fakeEnv, name string) string {
	e.file(name+"/go.mod", "module x\n")
	return e.file(name+"/a.go", "package a\n\nfunc çğ😀Name() {}\nvar ünlü😀 = çğ😀Name\n")
}

func readLog(t *testing.T, f string) string {
	t.Helper()
	b, _ := os.ReadFile(f)
	return string(b)
}

func TestDefinitionAndReferencesAnswerWithComputedColumns(t *testing.T) {
	logf := filepath.Join(t.TempDir(), "log")
	e := newFakeEnv(t, "log="+logf, nil)
	file := goProject(e, "p")
	locs, err := e.pool.Definition(context.Background(), e.in(file, 4, "çğ😀Name"))
	if err != nil || len(locs) != 1 || locs[0].Path != file || locs[0].Line != 3 || locs[0].Col != 5 {
		t.Fatalf("definition = %v, %v", locs, err)
	}
	// "var ünlü😀 = " is 13 UTF-16 units; the symbol starts right after it.
	if log := readLog(t, logf); !strings.Contains(log, `"position":{"line":3,"character":13}`) {
		t.Fatalf("column was not counted in UTF-16 units:\n%s", log)
	}
	refs, err := e.pool.References(context.Background(), e.in(file, 3, "çğ😀Name"))
	if err != nil || len(refs) != 3 {
		t.Fatalf("references = %v, %v (duplicates must be dropped)", refs, err)
	}
	for i := 1; i < len(refs); i++ {
		if refs[i-1].Line > refs[i].Line {
			t.Fatalf("not sorted: %v", refs)
		}
	}
	waitFor(t, func() bool { return strings.Count(readLog(t, logf), "textDocument/didClose") == 2 })
	log := readLog(t, logf)
	if !strings.Contains(log, `"includeDeclaration":true`) || strings.Count(log, "textDocument/didOpen") != 2 {
		t.Fatalf("every call must open and close the file:\n%s", log)
	}
	if e.startedCount() != 1 {
		t.Fatalf("one server for both calls, started %d", e.startedCount())
	}
}

func TestSymbolNotOnTheLineIsAnError(t *testing.T) {
	e := newFakeEnv(t, "", nil)
	file := goProject(e, "p")
	if _, err := e.pool.Definition(context.Background(), e.in(file, 1, "nope")); !errors.Is(err, ErrSymbolNotOnLine) {
		t.Fatalf("err = %v", err)
	}
	if e.startedCount() != 0 {
		t.Fatal("a bad request must not start a server")
	}
}

func TestUnsupportedFileTypeAndMissingInstall(t *testing.T) {
	e := newFakeEnv(t, "", nil)
	md := e.file("README.md", "x")
	if _, err := e.pool.Definition(context.Background(), e.in(md, 1, "x")); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("err = %v", err)
	}
	if err := os.Remove(e.dir + "/manifest.json"); err != nil {
		t.Fatal(err)
	}
	file := goProject(e, "p")
	if _, err := e.pool.Definition(context.Background(), e.in(file, 3, "func")); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("err = %v", err)
	}
}

func TestNoCageNoServer(t *testing.T) {
	e := newFakeEnv(t, "", func(c *Config) { c.CageOK = func() (bool, string) { return false, "only macOS" } })
	file := goProject(e, "p")
	_, err := e.pool.Definition(context.Background(), e.in(file, 3, "func"))
	if err == nil || !strings.Contains(err.Error(), "kafessiz çalışma yolu yok") || e.startedCount() != 0 {
		t.Fatalf("err = %v, started %d", err, e.startedCount())
	}
}

func TestManifestInsideTheWorkingDirectoryIsRefused(t *testing.T) {
	e := newFakeEnv(t, "", nil)
	file := goProject(e, "p")
	// A planted program in the project.
	planted := e.file("bin/gopls", "x")
	self, _ := os.Executable()
	m := Manifest{Version: 1}
	m.Go.Gopls, m.Go.Go = planted, self
	if err := m.Check(LangGo, e.dir, e.work); err == nil || !strings.Contains(err.Error(), "çalışma dizini") {
		t.Fatalf("planted program accepted: %v", err)
	}
	// A symlink out of the project into the project is still inside.
	link := filepath.Join(e.dir, "link")
	if err := os.Symlink(planted, link); err != nil {
		t.Fatal(err)
	}
	m.Go.Gopls = link
	if err := m.Check(LangGo, e.dir, e.work); err == nil {
		t.Fatal("a symlink to a planted program was accepted")
	}
	// A relative path, an empty one and the managed directory inside the work dir.
	m.Go.Gopls = "gopls"
	if err := m.Check(LangGo, e.dir, e.work); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("relative path: %v", err)
	}
	m.Go.Gopls = self
	if err := m.Check(LangGo, e.work+"/lsp", e.work); err == nil {
		t.Fatal("managed directory inside the working directory accepted")
	}
	_ = file
}

// typescript-language-server's separate syntax server answered from a half
// loaded project; the server is asked for none (measured: 1 reference with it,
// 9 without, on the first call). Nothing waits for a load either: tsserver
// answers a request after the open it follows.
func TestTypeScriptRunsWithoutTheSeparateSyntaxServer(t *testing.T) {
	logf := filepath.Join(t.TempDir(), "log")
	e := newFakeEnv(t, "log="+logf, nil)
	e.file("p/tsconfig.json", "{}")
	file := e.file("p/a.ts", "export function greet() {}\ngreet()\n")
	refs, err := e.pool.References(context.Background(), e.in(file, 1, "greet"))
	if err != nil || len(refs) != 3 {
		t.Fatalf("%v, %v", refs, err)
	}
	var init string
	for _, l := range strings.Split(readLog(t, logf), "\n") {
		if strings.HasPrefix(l, "initialize ") {
			init = l
		}
	}
	if !strings.Contains(init, `"useSyntaxServer":"never"`) {
		t.Fatalf("initialize does not turn the syntax server off:\n%s", init)
	}
	goInit, err := json.Marshal(initOptions(StartSpec{Lang: LangGo, Root: e.work}))
	if err != nil || strings.Contains(string(goInit), "useSyntaxServer") {
		t.Fatalf("go options: %s %v", goInit, err)
	}
}

func TestCancelReturnsAtOnceAndKeepsTheServer(t *testing.T) {
	logf := filepath.Join(t.TempDir(), "log")
	e := newFakeEnv(t, "hang,log="+logf, nil)
	file := goProject(e, "p")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := e.pool.Definition(ctx, e.in(file, 3, "func")); done <- err }()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(readLog(t, logf), "textDocument/definition") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	start := time.Now()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || time.Since(start) > time.Second {
			t.Fatalf("err = %v after %v", err, time.Since(start))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the call did not return after the turn stopped")
	}
	if e.pool.Servers() != 1 {
		t.Fatal("the server must stay open")
	}
	waitFor(t, func() bool {
		l := readLog(t, logf)
		return strings.Contains(l, "$/cancelRequest") && strings.Contains(l, "textDocument/didClose")
	})
	if log := readLog(t, logf); !strings.Contains(log, "$/cancelRequest") || !strings.Contains(log, "textDocument/didClose") {
		t.Fatalf("the server was not told to drop the request and close the file:\n%s", log)
	}
}

func TestCrashedServerOpensAgainOnTheNextCall(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "crashed")
	e := newFakeEnv(t, "crash="+marker, nil)
	file := goProject(e, "p")
	if _, err := e.pool.Definition(context.Background(), e.in(file, 3, "func")); !errors.Is(err, ErrCrashed) {
		t.Fatalf("first call: %v", err)
	}
	locs, err := e.pool.Definition(context.Background(), e.in(file, 3, "func"))
	if err != nil || len(locs) != 1 {
		t.Fatalf("second call: %v, %v", locs, err)
	}
	if e.startedCount() != 2 {
		t.Fatalf("started %d", e.startedCount())
	}
}

func TestThreeCrashesInARowWaitFiveMinutes(t *testing.T) {
	var offset atomic.Int64
	e := newFakeEnv(t, "crashalways", func(c *Config) { c.Now = func() time.Time { return time.Now().Add(time.Duration(offset.Load())) } })
	file := goProject(e, "p")
	for i := 0; i < 3; i++ {
		if _, err := e.pool.Definition(context.Background(), e.in(file, 3, "func")); !errors.Is(err, ErrCrashed) {
			t.Fatalf("call %d: %v", i, err)
		}
		waitFor(t, func() bool { return e.pool.Servers() == 0 })
	}
	_, err := e.pool.Definition(context.Background(), e.in(file, 3, "func"))
	if err == nil || !strings.Contains(err.Error(), "5m0s") || e.startedCount() != 3 {
		t.Fatalf("err = %v, started %d", err, e.startedCount())
	}
	offset.Store(int64(5*time.Minute + time.Second))
	e.setOpts("")
	if locs, err := e.pool.Definition(context.Background(), e.in(file, 3, "func")); err != nil || len(locs) != 1 {
		t.Fatalf("after the wait: %v, %v", locs, err)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestIdleServerCloses(t *testing.T) {
	e := newFakeEnv(t, "", func(c *Config) { c.IdleTimeout = 80 * time.Millisecond })
	file := goProject(e, "p")
	if _, err := e.pool.Definition(context.Background(), e.in(file, 3, "func")); err != nil {
		t.Fatal(err)
	}
	if e.pool.Servers() != 1 {
		t.Fatal("no server after a call")
	}
	waitFor(t, func() bool { return e.pool.Servers() == 0 })
	e.mu.Lock()
	pid := e.pids[0]
	e.mu.Unlock()
	waitFor(t, func() bool { return !alive(pid) })
}

func TestAtMostTwoServersAndTheIdlestMakesRoom(t *testing.T) {
	e := newFakeEnv(t, "", func(c *Config) { c.IdleTimeout = time.Hour })
	a, b, c := goProject(e, "a"), goProject(e, "b"), goProject(e, "c")
	for _, f := range []string{a, b, c} {
		if _, err := e.pool.Definition(context.Background(), e.in(f, 3, "func")); err != nil {
			t.Fatal(err)
		}
		if n := e.pool.Servers(); n > 2 {
			t.Fatalf("%d servers", n)
		}
	}
	if e.pool.Servers() != 2 || e.startedCount() != 3 {
		t.Fatalf("servers %d, started %d", e.pool.Servers(), e.startedCount())
	}
	e.mu.Lock()
	first := e.pids[0]
	e.mu.Unlock()
	waitFor(t, func() bool { return !alive(first) })
}

func TestBothBusyMeansAnOpenError(t *testing.T) {
	logf := filepath.Join(t.TempDir(), "log")
	e := newFakeEnv(t, "hang,log="+logf, nil)
	a, b, c := goProject(e, "a"), goProject(e, "b"), goProject(e, "c")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, f := range []string{a, b} {
		go func(f string) { _, _ = e.pool.Definition(ctx, e.in(f, 3, "func")) }(f)
	}
	waitFor(t, func() bool { return strings.Count(readLog(t, logf), "textDocument/definition") == 2 })
	if _, err := e.pool.Definition(context.Background(), e.in(c, 3, "func")); !errors.Is(err, ErrBusy) {
		t.Fatalf("err = %v", err)
	}
}

func TestCloseKillsTheWholeProcessGroup(t *testing.T) {
	pidf := filepath.Join(t.TempDir(), "child.pid")
	e := newFakeEnv(t, "child="+pidf, nil)
	file := goProject(e, "p")
	if _, err := e.pool.Definition(context.Background(), e.in(file, 3, "func")); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(pidf)
	if err != nil {
		t.Fatal(err)
	}
	child, _ := strconv.Atoi(string(b))
	e.mu.Lock()
	leader := e.pids[0]
	e.mu.Unlock()
	if !alive(child) || !alive(leader) {
		t.Fatalf("setup: child %v leader %v", alive(child), alive(leader))
	}
	e.pool.Close()
	// The kill is sent; the system may take a moment to clear the child away.
	waitFor(t, func() bool { return !alive(child) && !alive(leader) })
	if _, err := e.pool.Definition(context.Background(), e.in(file, 3, "func")); !errors.Is(err, ErrPoolClosed) {
		t.Fatalf("after Close: %v", err)
	}
}

func TestServerRequestsAreAnsweredAndApplyEditRefused(t *testing.T) {
	logf := filepath.Join(t.TempDir(), "log")
	e := newFakeEnv(t, "applyedit,log="+logf, nil)
	file := goProject(e, "p")
	if _, err := e.pool.Definition(context.Background(), e.in(file, 3, "func")); err != nil {
		t.Fatal(err)
	}
	// The server logs the client's answers as it reads them, after the call returned.
	for _, want := range []string{`"applied":false`, "response [null,null]"} {
		waitFor(t, func() bool { return strings.Contains(readLog(t, logf), want) })
	}
}

func TestBrokenFrameEndsTheServer(t *testing.T) {
	e := newFakeEnv(t, "badframe", nil)
	file := goProject(e, "p")
	_, err := e.pool.References(context.Background(), e.in(file, 3, "func"))
	if !errors.Is(err, ErrCrashed) {
		t.Fatalf("err = %v", err)
	}
}

func TestGoDiagnosticsAreThePulledReport(t *testing.T) {
	e := newFakeEnv(t, "diag=3", nil)
	file := goProject(e, "p")
	list, err := e.pool.Diagnostics(context.Background(), e.in(file, 0, ""))
	if err != nil || len(list) != 3 || list[0].Line != 1 || list[0].Col != 3 || list[0].Severity != 1 {
		t.Fatalf("diagnostics = %+v, %v", list, err)
	}
	if list[0].Path != file || list[0].Code != "2322" {
		t.Fatalf("%+v", list[0])
	}
}

func TestTypeScriptDiagnosticsJoinTheSyntacticAndSemanticRequests(t *testing.T) {
	logf := filepath.Join(t.TempDir(), "log")
	e := newFakeEnv(t, "log="+logf, nil)
	e.file("p/tsconfig.json", "{}")
	file := e.file("p/a.ts", "SYNTAX BAD\n")
	list, err := e.pool.Diagnostics(context.Background(), e.in(file, 0, ""))
	if err != nil || len(list) != 2 {
		t.Fatalf("%+v, %v", list, err)
	}
	// tsserver positions are 1-based already: line 1, offset 1 is line 1, column 1.
	var syn, sem Diagnostic
	for _, d := range list {
		if d.Code == "1005" {
			syn = d
		} else {
			sem = d
		}
	}
	if syn.Line != 1 || syn.Col != 1 || syn.Severity != 1 || syn.Message != "';' expected." || syn.Path != file {
		t.Fatalf("syntactic = %+v", syn)
	}
	if sem.Line != 1 || sem.Col != 3 || sem.Severity != 1 || sem.Code != "2322" {
		t.Fatalf("semantic = %+v", sem)
	}
	log := readLog(t, logf)
	if !strings.Contains(log, "typescript.tsserverRequest") || !strings.Contains(log, "syntacticDiagnosticsSync") || !strings.Contains(log, "semanticDiagnosticsSync") {
		t.Fatalf("the two tsserver requests were not sent:\n%s", log)
	}
}

// One of the two requests failing is not "no errors", whichever it is.
func TestADiagnosticsRequestThatFailsIsNeverNoErrors(t *testing.T) {
	for _, opts := range []string{"synfail", "semfail"} {
		e := newFakeEnv(t, opts, nil)
		e.file("p/tsconfig.json", "{}")
		file := e.file("p/a.ts", "export const x = 1\n")
		list, err := e.pool.Diagnostics(context.Background(), e.in(file, 0, ""))
		if !errors.Is(err, ErrNoDiag) || list != nil {
			t.Fatalf("%s: %+v, %v", opts, list, err)
		}
	}
	for _, opts := range []string{"nopull", "pullnull", "pullunchanged"} {
		e := newFakeEnv(t, opts, nil)
		file := goProject(e, "p")
		if list, err := e.pool.Diagnostics(context.Background(), e.in(file, 0, "")); !errors.Is(err, ErrNoDiag) || list != nil {
			t.Fatalf("go with %s: %+v, %v", opts, list, err)
		}
	}
}

// An empty report is an answer (the file is clean); stale empty publishes,
// which a server sends when it opens and closes a file, are not.
func TestStalePublishesNeitherHideErrorsNorInventThem(t *testing.T) {
	for _, c := range []struct{ name, file, tsconfig string }{
		{"go", "p/a.go", ""}, {"ts", "p/a.ts", "p/tsconfig.json"},
	} {
		e := newFakeEnv(t, "stalepub", nil)
		e.file("p/go.mod", "module x\n")
		if c.tsconfig != "" {
			e.file(c.tsconfig, "{}")
		}
		file := e.file(c.file, "package a\n")
		bad := false
		// Twenty calls in a row, the file broken and fixed in turn.
		for i := 0; i < 20; i++ {
			bad = !bad
			text := "package a\n"
			if bad {
				text = "package a BAD\n"
			}
			e.file(c.file, text)
			list, err := e.pool.Diagnostics(context.Background(), e.in(file, 0, ""))
			if err != nil || (len(list) == 1) != bad || len(list) > 1 {
				t.Fatalf("%s call %d (bad=%v): %+v, %v", c.name, i, bad, list, err)
			}
		}
	}
}

func TestGoFilesChangedOnDiskAreReportedBeforeTheNextCall(t *testing.T) {
	logf := filepath.Join(t.TempDir(), "log")
	e := newFakeEnv(t, "log="+logf, nil)
	file := goProject(e, "p")
	if _, err := e.pool.Definition(context.Background(), e.in(file, 3, "func")); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(readLog(t, logf), "workspace/didChangeWatchedFiles") {
		t.Fatal("the first call has nothing to report")
	}
	other := e.file("p/b.go", "package a\n")
	e.file("p/go.mod", "module y\n\ngo 1.22\n")
	e.file("p/.hidden/c.go", "package c\n")
	e.file("p/node_modules/d.go", "package d\n")
	if _, err := e.pool.Definition(context.Background(), e.in(file, 3, "func")); err != nil {
		t.Fatal(err)
	}
	var log string
	for _, l := range strings.Split(readLog(t, logf), "\n") {
		if strings.HasPrefix(l, "workspace/didChangeWatchedFiles") {
			log += l
		}
	}
	if !strings.Contains(log, "workspace/didChangeWatchedFiles") || !strings.Contains(log, fileURI(other)) || !strings.Contains(log, fileURI(e.work+"/p/go.mod")) {
		t.Fatalf("changes not sent:\n%s", log)
	}
	if strings.Contains(log, ".hidden") || strings.Contains(log, "node_modules") {
		t.Fatalf("hidden or node_modules files were watched:\n%s", log)
	}
	if err := os.Remove(other); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Definition(context.Background(), e.in(file, 3, "func")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readLog(t, logf), `"type":3`) {
		t.Fatalf("a deleted file was not reported:\n%s", readLog(t, logf))
	}
}

func TestTypeScriptGetsNoWatchedFilesMessage(t *testing.T) {
	logf := filepath.Join(t.TempDir(), "log")
	e := newFakeEnv(t, "log="+logf, nil)
	e.file("p/tsconfig.json", "{}")
	file := e.file("p/a.ts", "export const x = 1\n")
	for i := 0; i < 2; i++ {
		if _, err := e.pool.Definition(context.Background(), e.in(file, 1, "x")); err != nil {
			t.Fatal(err)
		}
		e.file("p/new"+strconv.Itoa(i)+".ts", "export {}\n")
	}
	if strings.Contains(readLog(t, logf), "workspace/didChangeWatchedFiles") {
		t.Fatal("typescript sees disk changes itself")
	}
}
