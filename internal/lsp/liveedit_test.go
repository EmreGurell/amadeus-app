package lsp_test

// H8.4b live tests (LSP_LIVE=1, see live_test.go): the note after an edit with
// the real servers in the real cage. Run with -v for the measurements.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"amadeus/internal/harness/tools"
	"amadeus/internal/lsp"
)

type liveEdit struct {
	t     *testing.T
	pool  *lsp.Pool
	root  string
	hook  func(context.Context, tools.Call, tools.Result) string
	state *tools.LSPEditState
}

func newLiveEdit(t *testing.T) *liveEdit {
	pool, _ := livePool(t)
	root := t.TempDir()
	wd, err := tools.NewWorkdir(root)
	if err != nil {
		t.Fatal(err)
	}
	st := tools.NewLSPEditState()
	return &liveEdit{t: t, pool: pool, root: wd.Root(), state: st, hook: tools.NewLSPAfterEdit(wd, pool, st, "live")}
}

// edit writes the file the way Write would and asks for the note.
func (e *liveEdit) edit(rel, text string) string {
	e.t.Helper()
	write(e.t, e.root, rel, text)
	in, _ := json.Marshal(map[string]string{"path": rel, "content": text})
	return e.hook(context.Background(), tools.Call{ID: "w", Name: tools.ToolWrite, Input: in}, tools.Ok(rel+" yazıldı"))
}

// warm sends cold edits until the background warm-up has made the server hot.
func (e *liveEdit) warm(rel, text string) time.Duration {
	e.t.Helper()
	start := time.Now()
	first := e.edit(rel, text)
	cold := time.Since(start)
	if strings.Contains(first, "Dil sunucusu") {
		e.t.Logf("%s: the very first edit already had a hot server?", rel)
	}
	deadline := time.Now().Add(120 * time.Second)
	for time.Now().Before(deadline) {
		in := lsp.Input{WorkRoot: e.root, Path: e.root + "/" + rel, Text: text, HaveText: true}
		if _, ok := e.pool.EditDiagnostics(context.Background(), in, 4*time.Second); ok {
			return cold
		}
		time.Sleep(200 * time.Millisecond)
	}
	e.t.Fatal("the server never got hot")
	return cold
}

func median(d []time.Duration) time.Duration {
	s := append([]time.Duration(nil), d...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	return s[len(s)/2]
}

func TestLiveAfterEditGo(t *testing.T) {
	e := newLiveEdit(t)
	defer e.pool.Close()
	write(t, e.root, "go.mod", "module live\n\ngo 1.22\n")
	good := "package live\n\nfunc One() int { return 1 }\n"
	bad := "package live\n\nfunc One() int { return \"x\" }\n"
	cold := e.warm("a.go", good)
	t.Logf("go: cold edit took %v (no wait)", cold)

	note := e.edit("a.go", bad)
	t.Logf("go broken:\n%s", note)
	if !strings.Contains(note, "a.go:3:") || !strings.Contains(note, "<lsp_diagnostics") {
		t.Fatalf("no error shown: %q", note)
	}
	if again := e.edit("a.go", bad+"\n"); !strings.Contains(again, "aynı 1 hata sürüyor") {
		t.Fatalf("repeat: %q", again)
	}
	if fixed := e.edit("a.go", good); !strings.Contains(fixed, "önceki hatalar giderildi") {
		t.Fatalf("fix: %q", fixed)
	}
	if clean := e.edit("a.go", good+"\n"); clean != "" {
		t.Fatalf("clean file said: %q", clean)
	}
	var times []time.Duration
	for i := 0; i < 10; i++ {
		text := good
		if i%2 == 0 {
			text = bad
		}
		text += fmt.Sprintf("// %d\n", i)
		write(t, e.root, "a.go", text)
		in := lsp.Input{WorkRoot: e.root, Path: e.root + "/a.go", Text: text, HaveText: true}
		start := time.Now()
		rep, ok := e.pool.EditDiagnostics(context.Background(), in, 4*time.Second)
		if !ok {
			t.Fatalf("hot call %d got no answer", i)
		}
		times = append(times, time.Since(start))
		// The timing counts only when the answer is the right one.
		if want := 1 - i%2; len(rep.Diagnostics) != want {
			t.Fatalf("hot call %d: %d diagnostics, want %d: %+v", i, len(rep.Diagnostics), want, rep.Diagnostics)
		}
	}
	t.Logf("go: hot extra time over 10 edits: median %v, longest %v (%v)", median(times), longest(times), times)
}

func longest(d []time.Duration) time.Duration {
	var m time.Duration
	for _, v := range d {
		m = max(m, v)
	}
	return m
}

func TestLiveAfterEditTypeScript(t *testing.T) {
	e := newLiveEdit(t)
	defer e.pool.Close()
	write(t, e.root, "tsconfig.json", `{"compilerOptions":{"strict":true,"target":"es2020","module":"esnext","moduleResolution":"bundler","noEmit":true},"include":["src"]}`)
	good := "export const n: number = 1\n"
	bad := "export const n: number = \"x\"\n"
	cold := e.warm("src/a.ts", good)
	t.Logf("ts: cold edit took %v (no wait)", cold)

	note := e.edit("src/a.ts", bad)
	t.Logf("ts broken:\n%s", note)
	if !strings.Contains(note, "src/a.ts:1:") || strings.Contains(note, "tsconfig") {
		t.Fatalf("no error shown: %q", note)
	}
	if fixed := e.edit("src/a.ts", good); !strings.Contains(fixed, "önceki hatalar giderildi") {
		t.Fatalf("fix: %q", fixed)
	}
	var times []time.Duration
	for i := 0; i < 10; i++ {
		text := good
		if i%2 == 0 {
			text = bad
		}
		text += fmt.Sprintf("// %d\n", i)
		write(t, e.root, "src/a.ts", text)
		in := lsp.Input{WorkRoot: e.root, Path: e.root + "/src/a.ts", Text: text, HaveText: true}
		start := time.Now()
		rep, ok := e.pool.EditDiagnostics(context.Background(), in, 4*time.Second)
		if !ok {
			t.Fatalf("hot call %d got no answer", i)
		}
		times = append(times, time.Since(start))
		// The timing counts only when the answer is the right one.
		if want := 1 - i%2; len(rep.Diagnostics) != want {
			t.Fatalf("hot call %d: %d diagnostics, want %d: %+v", i, len(rep.Diagnostics), want, rep.Diagnostics)
		}
	}
	t.Logf("ts: hot extra time over 10 edits: median %v, longest %v (%v)", median(times), longest(times), times)
}

func TestLiveAfterEditFileOutsideAnyTsconfig(t *testing.T) {
	e := newLiveEdit(t)
	defer e.pool.Close()
	write(t, e.root, "tsconfig.json", `{"compilerOptions":{"strict":true,"target":"es2020","module":"esnext","moduleResolution":"bundler","noEmit":true,"paths":{"@/*":["./src/*"]},"baseUrl":"."},"include":["src"]}`)
	write(t, e.root, "src/util.ts", "export const util = 1\n")
	e.warm("src/a.ts", "export const a = 1\n")

	// The tests/ folder is in no tsconfig: the alias is unknown there.
	body := "import { util } from \"@/util\"\nexport const v = util\n"
	path := write(t, e.root, "tests/a.test.ts", body)
	in := lsp.Input{WorkRoot: e.root, Path: path, Text: body, HaveText: true, WantScope: true}
	rep, err := e.pool.DiagnosticsReport(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("outside tsconfig: inferred=%v, %d diagnostics: %+v", rep.Inferred, len(rep.Diagnostics), rep.Diagnostics)
	if !rep.Inferred {
		t.Fatal("a file in no tsconfig was not seen as inferred")
	}
	if note := e.edit("tests/a.test.ts", body); strings.Contains(note, "Cannot find module") {
		t.Fatalf("a made-up module error was shown after the edit: %q", note)
	}
	broken := "import { util } from \"@/util\"\nexport const v = util +\n"
	note := e.edit("tests/a.test.ts", broken)
	t.Logf("outside tsconfig, syntax error:\n%s", note)
	if !strings.Contains(note, "tsconfig") || strings.Contains(note, "Cannot find module") || !strings.Contains(note, "tests/a.test.ts:") {
		t.Fatalf("%q", note)
	}
	// Inside the tsconfig the same server says it is covered.
	cin := lsp.Input{WorkRoot: e.root, Path: e.root + "/src/util.ts", WantScope: true}
	if rep, err = e.pool.DiagnosticsReport(context.Background(), cin); err != nil || rep.Inferred {
		t.Fatalf("covered file: %+v, %v", rep, err)
	}
}

// TestLiveAfterEditThisRepo measures on a real repository (LSP_LIVE_REPO is its
// directory). Nothing is written there: the edited text is given to the call,
// the disk stays as it is.
func TestLiveAfterEditThisRepo(t *testing.T) {
	repo := os.Getenv("LSP_LIVE_REPO")
	if repo == "" {
		t.Skip("LSP_LIVE_REPO is not set")
	}
	pool, _ := livePool(t)
	defer pool.Close()
	ctx := context.Background()
	run := func(rel, broken string) {
		path := filepath.Join(repo, rel)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		good := string(data)
		mk := func(text string) lsp.Input {
			return lsp.Input{WorkRoot: repo, Path: path, Text: text, HaveText: true, WantScope: true}
		}
		start := time.Now()
		if _, ok := pool.EditDiagnostics(ctx, mk(good), 4*time.Second); ok {
			t.Fatalf("%s: a cold server answered", rel)
		}
		t.Logf("%s: cold edit returned in %v", rel, time.Since(start))
		start = time.Now()
		deadline := time.Now().Add(240 * time.Second)
		for {
			if _, ok := pool.EditDiagnostics(ctx, mk(good), 4*time.Second); ok {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: never got hot", rel)
			}
			time.Sleep(500 * time.Millisecond)
		}
		t.Logf("%s: hot after %v", rel, time.Since(start))
		var times []time.Duration
		timeouts := 0
		for i := 0; i < 10; i++ {
			text := good
			if i%2 == 0 {
				text = good + broken
			}
			start := time.Now()
			rep, ok := pool.EditDiagnostics(ctx, mk(text), 4*time.Second)
			times = append(times, time.Since(start))
			if !ok {
				timeouts++
				continue
			}
			errs := 0
			for _, d := range rep.Diagnostics {
				if d.Severity == 1 {
					errs++
				}
			}
			t.Logf("%s: edit %d: %d errors, inferred=%v, %v", rel, i, errs, rep.Inferred, times[i])
		}
		t.Logf("%s: hot extra time over 10 edits: median %v, longest %v, no answer %d", rel, median(times), longest(times), timeouts)
	}
	run("internal/lsp/uri.go", "\nvar _ int = \"x\"\n")
	run("apps/dashboard-v2/tests/tool-activity.test.ts", "\nexport const broken: number = \"x\"\n")
}
