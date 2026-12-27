package lsp

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// H8.4b: the diagnostics of a file right after an edit.

func (e *fakeEnv) editIn(path, text string) Input {
	in := e.in(path, 0, "")
	in.Text, in.HaveText = text, true
	return in
}

// hot makes the server of path's project warm and idle.
func (e *fakeEnv) hot(t *testing.T, path string) {
	t.Helper()
	in := e.in(path, 0, "")
	if _, err := e.pool.Diagnostics(context.Background(), in); err != nil {
		t.Fatal(err)
	}
}

func TestEditDiagnosticsHotServerAnswers(t *testing.T) {
	e := newFakeEnv(t, "", nil)
	file := goProject(e, "p")
	e.hot(t, file)
	rep, ok := e.pool.EditDiagnostics(context.Background(), e.editIn(file, "package a\n// BAD\n"), 4*time.Second)
	if !ok || len(rep.Diagnostics) != 1 || rep.Diagnostics[0].Severity != 1 {
		t.Fatalf("report = %+v, ok = %v", rep, ok)
	}
	if e.startedCount() != 1 {
		t.Fatalf("started %d servers", e.startedCount())
	}
}

func TestEditDiagnosticsColdNeverWaitsAndWarmsOnce(t *testing.T) {
	e := newFakeEnv(t, "slowinit=300", nil)
	file := goProject(e, "p")
	in := e.editIn(file, "package a\n// BAD\n")
	start := time.Now()
	for i := 0; i < 5; i++ {
		if rep, ok := e.pool.EditDiagnostics(context.Background(), in, 4*time.Second); ok || len(rep.Diagnostics) != 0 {
			t.Fatalf("cold call %d answered: %+v", i, rep)
		}
	}
	if took := time.Since(start); took > 200*time.Millisecond {
		t.Fatalf("five cold calls took %v; the edit must not wait for the server", took)
	}
	// The warm-up ends with this file's diagnostics, so the server is hot.
	waitFor(t, func() bool {
		_, ok := e.pool.EditDiagnostics(context.Background(), in, 4*time.Second)
		return ok
	})
	if e.startedCount() != 1 {
		t.Fatalf("one server for all the calls, started %d", e.startedCount())
	}
}

func TestEditDiagnosticsBusyServerIsCold(t *testing.T) {
	e := newFakeEnv(t, "", nil)
	file := goProject(e, "p")
	e.hot(t, file)
	slow := e.editIn(file, "package a\n// SLOWDIAG\n")
	first := make(chan bool, 1)
	go func() {
		_, ok := e.pool.EditDiagnostics(context.Background(), slow, 4*time.Second)
		first <- ok
	}()
	waitFor(t, func() bool {
		e.pool.mu.Lock()
		defer e.pool.mu.Unlock()
		for _, s := range e.pool.servers {
			return s.busy > 0
		}
		return false
	})
	start := time.Now()
	if _, ok := e.pool.EditDiagnostics(context.Background(), e.editIn(file, "package a\n// BAD\n"), 4*time.Second); ok {
		t.Fatal("a second edit got an answer from a busy server")
	}
	if time.Since(start) > 200*time.Millisecond {
		t.Fatal("the second edit waited")
	}
	if !<-first {
		t.Fatal("the first edit got no answer")
	}
	if e.startedCount() != 1 {
		t.Fatalf("started %d", e.startedCount())
	}
}

func TestEditDiagnosticsWaitsAtMostTheGivenTime(t *testing.T) {
	e := newFakeEnv(t, "", nil)
	file := goProject(e, "p")
	e.hot(t, file)
	start := time.Now()
	_, ok := e.pool.EditDiagnostics(context.Background(), e.editIn(file, "package a\n// HANGDIAG\n"), 150*time.Millisecond)
	took := time.Since(start)
	if ok || took < 100*time.Millisecond || took > time.Second {
		t.Fatalf("ok=%v after %v", ok, took)
	}
	// The server is still the same one and answers the next call.
	if _, err := e.pool.Diagnostics(context.Background(), e.in(file, 0, "")); err != nil || e.startedCount() != 1 {
		t.Fatalf("err = %v, started %d", err, e.startedCount())
	}
}

func TestEditDiagnosticsCrashLeavesNothing(t *testing.T) {
	e := newFakeEnv(t, "", nil)
	file := goProject(e, "p")
	e.hot(t, file)
	if _, ok := e.pool.EditDiagnostics(context.Background(), e.editIn(file, "package a\n// CRASHDIAG\n"), 4*time.Second); ok {
		t.Fatal("a crashed server answered")
	}
	// The next call opens a new server (the crash is not held against it).
	waitFor(t, func() bool {
		_, err := e.pool.Diagnostics(context.Background(), e.in(file, 0, ""))
		return err == nil
	})
}

func TestEditDiagnosticsCancelled(t *testing.T) {
	e := newFakeEnv(t, "", nil)
	file := goProject(e, "p")
	e.hot(t, file)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(80 * time.Millisecond); cancel() }()
	start := time.Now()
	if _, ok := e.pool.EditDiagnostics(ctx, e.editIn(file, "package a\n// HANGDIAG\n"), 4*time.Second); ok {
		t.Fatal("cancelled call answered")
	}
	if time.Since(start) > time.Second {
		t.Fatal("cancel did not end the wait")
	}
}

func TestEditDiagnosticsNotInstalledOrNoCage(t *testing.T) {
	e := newFakeEnv(t, "", func(c *Config) { c.CageOK = func() (bool, string) { return false, "x" } })
	file := goProject(e, "p")
	if _, ok := e.pool.EditDiagnostics(context.Background(), e.editIn(file, "package a\n"), time.Second); ok {
		t.Fatal("answered without a cage")
	}
	time.Sleep(50 * time.Millisecond)
	if e.startedCount() != 0 {
		t.Fatal("a server was started without a cage")
	}
	md := e.file("README.md", "x")
	if _, ok := e.pool.EditDiagnostics(context.Background(), e.editIn(md, "x"), time.Second); ok {
		t.Fatal("answered for an unsupported file")
	}
}

func TestWarmUpNeverClosesAnotherProjectsServer(t *testing.T) {
	e := newFakeEnv(t, "", func(c *Config) { c.MaxServers = 1 })
	a := goProject(e, "a")
	e.hot(t, a)
	b := goProject(e, "b")
	for i := 0; i < 3; i++ {
		if _, ok := e.pool.EditDiagnostics(context.Background(), e.editIn(b, "package a\n"), time.Second); ok {
			t.Fatal("answered for a project without a server")
		}
	}
	time.Sleep(200 * time.Millisecond)
	if e.pool.Servers() != 1 || e.startedCount() != 1 {
		t.Fatalf("servers %d, started %d: the warm-up used the other project's place", e.pool.Servers(), e.startedCount())
	}
	e.mu.Lock()
	pid := e.pids[0]
	e.mu.Unlock()
	if !alive(pid) {
		t.Fatal("project a's server was closed")
	}
	// The A server is still hot.
	if _, ok := e.pool.EditDiagnostics(context.Background(), e.editIn(a, "package a\n"), time.Second); !ok {
		t.Fatal("project a's server is no longer hot")
	}
}

func TestWarmUpEndsWithCloseAndLeavesNoProcess(t *testing.T) {
	e := newFakeEnv(t, "slowinit=3000", nil)
	file := goProject(e, "p")
	if _, ok := e.pool.EditDiagnostics(context.Background(), e.editIn(file, "package a\n"), time.Second); ok {
		t.Fatal("answered cold")
	}
	waitFor(t, func() bool { return e.startedCount() == 1 })
	start := time.Now()
	e.pool.Close() // waits for the warm-up goroutine
	if time.Since(start) > 8*time.Second {
		t.Fatalf("Close took %v", time.Since(start))
	}
	e.mu.Lock()
	pids := append([]int(nil), e.pids...)
	e.mu.Unlock()
	for _, pid := range pids {
		waitFor(t, func() bool { return !alive(pid) })
	}
	// After Close nothing starts.
	if _, ok := e.pool.EditDiagnostics(context.Background(), e.editIn(file, "package a\n"), time.Second); ok {
		t.Fatal("answered after Close")
	}
	time.Sleep(50 * time.Millisecond)
	if e.startedCount() != 1 {
		t.Fatalf("a server started after Close (%d)", e.startedCount())
	}
}

func TestWarmUpHasItsOwnTimeLimit(t *testing.T) {
	e := newFakeEnv(t, "slowinit=5000", func(c *Config) { c.InitTimeout = 150 * time.Millisecond; c.CallTimeout = 150 * time.Millisecond })
	file := goProject(e, "p")
	e.pool.EditDiagnostics(context.Background(), e.editIn(file, "package a\n"), time.Second)
	waitFor(t, func() bool { return e.startedCount() == 1 })
	// The warm-up ends by itself at its limit (Close would hide a leak).
	time.Sleep(600 * time.Millisecond)
	e.pool.mu.Lock()
	var warming bool
	for _, s := range e.pool.servers {
		warming = s.busy > 0
	}
	e.pool.mu.Unlock()
	if warming {
		t.Fatal("the warm-up still holds the server after its time limit")
	}
}

func tsProject(e *fakeEnv, name string) string {
	e.file(name+"/tsconfig.json", "{}")
	return e.file(name+"/a.ts", "export const a = 1\n")
}

func TestScopeIsAskedOnlyWhenWanted(t *testing.T) {
	logf := filepath.Join(t.TempDir(), "log")
	e := newFakeEnv(t, "log="+logf, nil)
	file := tsProject(e, "t")
	rep, err := e.pool.DiagnosticsReport(context.Background(), e.in(file, 0, ""))
	if err != nil || rep.Inferred {
		t.Fatalf("rep = %+v, err = %v", rep, err)
	}
	if strings.Contains(readLog(t, logf), "projectInfo") {
		t.Fatal("projectInfo was asked without WantScope")
	}
	in := e.in(file, 0, "")
	in.WantScope = true
	if rep, err = e.pool.DiagnosticsReport(context.Background(), in); err != nil || rep.Inferred {
		t.Fatalf("a tsconfig file reported inferred: %+v, %v", rep, err)
	}
	if !strings.Contains(readLog(t, logf), "projectInfo") {
		t.Fatal("projectInfo was not asked")
	}
}

func TestInferredProjectAndSyntaxFlag(t *testing.T) {
	e := newFakeEnv(t, "inferred,diag=2", nil)
	file := e.file("loose/a.ts", "SYNTAX\n")
	in := e.in(file, 0, "")
	in.WantScope = true
	rep, err := e.pool.DiagnosticsReport(context.Background(), in)
	if err != nil || !rep.Inferred {
		t.Fatalf("rep = %+v, err = %v", rep, err)
	}
	var syntax, other int
	for _, d := range rep.Diagnostics {
		if d.Syntax {
			syntax++
		} else {
			other++
		}
	}
	if syntax != 1 || other != 2 {
		t.Fatalf("syntax %d, other %d: %+v", syntax, other, rep.Diagnostics)
	}
	// A Go file is never "inferred".
	g := goProject(e, "g")
	gin := e.in(g, 0, "")
	gin.WantScope = true
	if rep, err = e.pool.DiagnosticsReport(context.Background(), gin); err != nil || rep.Inferred {
		t.Fatalf("go rep = %+v, err = %v", rep, err)
	}
}

func TestScopeFailureKeepsTheToolsAnswerAndSilencesTheEditNote(t *testing.T) {
	e := newFakeEnv(t, "infofail", nil)
	file := tsProject(e, "t")
	in := e.in(file, 0, "")
	in.WantScope = true
	if rep, err := e.pool.DiagnosticsReport(context.Background(), in); err != nil || rep.Inferred {
		t.Fatalf("rep = %+v, err = %v", rep, err)
	}
	// After an edit an unknown scope could pass a made up error on: nothing then.
	ein := e.editIn(file, "export const a = 1\n")
	ein.WantScope = true
	if _, ok := e.pool.EditDiagnostics(context.Background(), ein, 4*time.Second); ok {
		t.Fatal("answered without knowing the scope")
	}
	// Without WantScope the same server answers as before.
	if _, err := e.pool.Diagnostics(context.Background(), e.in(file, 0, "")); err != nil {
		t.Fatal(err)
	}
}

func TestWarmUpCrashesDoNotBlockTheTool(t *testing.T) {
	e := newFakeEnv(t, "", nil)
	file := goProject(e, "p")
	in := e.editIn(file, "package a\n// CRASHDIAG\n")
	for i := 0; i < 5; i++ {
		e.pool.EditDiagnostics(context.Background(), in, time.Second)
		waitFor(t, func() bool { return e.startedCount() == 1 && e.pool.Servers() == 0 })
	}
	if _, err := e.pool.Diagnostics(context.Background(), e.in(file, 0, "")); err != nil {
		t.Fatalf("the crashes of the warm-ups were held against the tool: %v", err)
	}
	if e.startedCount() != 2 {
		t.Fatalf("started %d servers", e.startedCount())
	}
}
