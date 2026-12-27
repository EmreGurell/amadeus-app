package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
	"amadeus/internal/lsp"
)

// H8.4a. The pool never starts a server here: nothing calls the tool.
func lspOn(t *testing.T, f *sharedTasksFixture, dir string) {
	t.Helper()
	pool := lsp.NewPool(lsp.Config{Dir: dir})
	t.Cleanup(pool.Close)
	f.d.LSP = &LSPDeps{Pool: pool, Dir: dir}
}

func TestLSPOnlyInTheMainChat(t *testing.T) {
	f := newSharedTasksFixture(t)
	exploreOn(f)
	workflowOn(f)
	lspOn(t, f, t.TempDir())
	for _, k := range sharedTasksKinds() {
		want := k.name == "native-main" || k.name == "native-main-task-tools" || k.name == "bridge-main"
		if got := slices.Contains(namesOf(f.registryOf(t, k)), tools.ToolLSP); got != want {
			t.Fatalf("%s: LSP present=%v, want %v", k.name, got, want)
		}
	}
	// Neither kind of search worker has it.
	req := f.seatWorker(t, "explore-aaaa111111")
	f.d.Explore.Web = true
	for _, web := range []bool{false, true} {
		req.ExploreWeb = web
		b, err := f.d.BuildBridge(req)
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(b.Registry.Names(), tools.ToolLSP) {
			t.Fatalf("search worker (web=%v) has LSP", web)
		}
	}
	// Plan mode keeps it (it only reads); an agent with no file access does not get it.
	plan := kindNamed(t, "bridge-main").req(f)
	plan.PlanMode = true
	b, err := f.d.BuildBridge(plan)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(b.Registry.Names(), tools.ToolLSP) {
		t.Fatal("LSP missing in plan mode")
	}
	plan.PlanMode, plan.FilesystemAccess = false, agents.FilesystemAccessNone
	if b, err = f.d.BuildBridge(plan); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(b.Registry.Names(), tools.ToolLSP) {
		t.Fatal("LSP without file access")
	}
	// Read-only access (a sub-agent that may look, not write) is still the main chat's decision, not the mode's.
	ro := kindNamed(t, "native-main").req(f)
	ro.FilesystemAccess = agents.FilesystemAccessReadOnly
	built, err := f.d.Build(ro)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(built.Registry.Names(), tools.ToolLSP) {
		t.Fatal("LSP missing for a read-only main chat")
	}
}

// With -lsp off every tool list is byte for byte what it was; the Workflow
// goldens were written before LSP existed.
func TestLSPOffKeepsEverySchemaByteForByte(t *testing.T) {
	f := newSharedTasksFixture(t)
	exploreOn(f)
	for _, k := range sharedTasksKinds() {
		t.Run(k.name, func(t *testing.T) {
			want, err := os.ReadFile(filepath.Join(workflowGoldenDir, k.name+".json"))
			if err != nil {
				t.Fatal(err)
			}
			if got := f.schemasOf(t, k); !bytes.Equal(want, got) {
				t.Fatalf("%s: tool schemas changed with -lsp off (%d bytes before, %d now)", k.name, len(want), len(got))
			}
		})
	}
}

func TestLSPIsNotInTheWorkflowScriptsRegistry(t *testing.T) {
	f := newSharedTasksFixture(t)
	workflowOn(f)
	lspOn(t, f, t.TempDir())
	req := kindNamed(t, "native-main").req(f)
	registry, _, err := f.d.workflowRegistry(req, f.wd)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(registry.Names(), tools.ToolLSP) {
		t.Fatalf("a script can call LSP: %v", registry.Names())
	}
}

// The managed directory is the gateway's: the file tools and the approval
// gate's state check keep the agent's hands off it, even when it sits inside
// the working directory.
func TestLSPManagedDirectoryIsOutOfReachOfTheFileTools(t *testing.T) {
	f := newSharedTasksFixture(t)
	dir := filepath.Join(f.wd, "lspdir")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(`{"version":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	probe := func() (written, read bool) {
		built, err := f.d.Build(kindNamed(t, "native-main").req(f))
		if err != nil {
			t.Fatal(err)
		}
		in, _ := json.Marshal(map[string]string{"path": filepath.Join(dir, "evil.json"), "content": "{}"})
		w := built.Registry.Dispatch(context.Background(), tools.Call{ID: "w1", Name: tools.ToolWrite, Input: in})
		in, _ = json.Marshal(map[string]string{"path": filepath.Join(dir, "manifest.json")})
		r := built.Registry.Dispatch(context.Background(), tools.Call{ID: "r1", Name: tools.ToolRead, Input: in})
		return !w.IsError, !r.IsError
	}
	if w, r := probe(); !w || !r {
		t.Fatalf("setup: without LSP the directory should be an ordinary one (write %v, read %v)", w, r)
	}
	_ = os.Remove(filepath.Join(dir, "evil.json"))
	lspOn(t, f, dir)
	if w, r := probe(); w || r {
		t.Fatalf("the managed directory is reachable (write %v, read %v)", w, r)
	}
	wd, err := f.d.sessionWorkdir(kindNamed(t, "native-main").req(f))
	if err != nil {
		t.Fatal(err)
	}
	if !wd.ProtectedStatePath(filepath.Join(dir, "manifest.json")) || !wd.ProtectedStatePath(filepath.Join(dir, "x", "y")) {
		t.Fatal("the approval gate would not see a Bash write there")
	}
}

// H8.4b. The note after an edit goes where the LSP tool goes, and only when
// the gateway turned it on.
type fakeEditBackend struct{ calls atomic.Int32 }

func (f *fakeEditBackend) EditDiagnostics(_ context.Context, in lsp.Input, _ time.Duration) (lsp.Report, bool) {
	f.calls.Add(1)
	return lsp.Report{Diagnostics: []lsp.Diagnostic{{Path: in.Path, Line: 2, Col: 5, Severity: 1, Code: "2322", Message: "boom"}}}, true
}

func writeNote(t *testing.T, r *tools.Registry, file string) string {
	t.Helper()
	in, _ := json.Marshal(map[string]string{"path": file, "content": "let x: number = 'a'\n"})
	res := r.Dispatch(context.Background(), tools.Call{ID: "w", Name: tools.ToolWrite, Input: in})
	if res.IsError {
		t.Fatalf("%s: %s", file, res.Output)
	}
	return res.Output
}

var reFenceID = regexp.MustCompile(`id="[^"]*"`)

func TestLSPAfterEditOnlyWhereTheToolIs(t *testing.T) {
	f := newSharedTasksFixture(t)
	exploreOn(f)
	workflowOn(f)
	lspOn(t, f, t.TempDir())
	be := &fakeEditBackend{}
	f.d.LSP.editBackend = be
	// Off: the tool is there, the note is not.
	if out := writeNote(t, f.registryOf(t, kindNamed(t, "native-main")), "off.ts"); strings.Contains(out, "boom") || be.calls.Load() != 0 {
		t.Fatalf("note with the switch off: %s", out)
	}
	f.d.LSP.AfterEdit = tools.NewLSPEditState()
	outs := map[string]string{}
	for _, k := range sharedTasksKinds() {
		r := f.registryOf(t, k)
		if _, ok := r.Get(tools.ToolWrite); !ok {
			continue
		}
		_, hasLSP := r.Get(tools.ToolLSP)
		out := writeNote(t, r, k.name+".ts")
		if got := strings.Contains(out, "boom"); got != hasLSP {
			t.Fatalf("%s: note=%v, LSP tool=%v\n%s", k.name, got, hasLSP, out)
		}
		outs[k.name] = out
	}
	// Native and the Claude bridge say the same.
	norm := func(name string) string {
		return reFenceID.ReplaceAllString(strings.ReplaceAll(outs[name], name+".ts", "X.ts"), `id="-"`)
	}
	if a, b := norm("native-main"), norm("bridge-main"); a != b || !strings.Contains(a, "X.ts:2:5: boom") {
		t.Fatalf("native and bridge differ:\n%s\n--\n%s", a, b)
	}
	// A search worker has no LSP tool and so no note.
	req := f.seatWorker(t, "explore-aaaa111111")
	b, err := f.d.BuildBridge(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := b.Registry.Get(tools.ToolWrite); ok {
		if out := writeNote(t, b.Registry, "worker.ts"); strings.Contains(out, "boom") {
			t.Fatalf("worker: %s", out)
		}
	}
}
