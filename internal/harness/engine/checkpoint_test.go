package engine

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/checkpoint"
	"amadeus/internal/harness/tools"
)

// checkpointFixture is a workdir with the files the H2.5 criterion turn
// touches, and their bytes and modes before the turn.
type checkpointFixture struct {
	work  string
	files map[string]fileState
}

type fileState struct {
	data []byte
	mode os.FileMode
}

func newCheckpointFixture(t *testing.T) *checkpointFixture {
	t.Helper()
	work := t.TempDir()
	f := &checkpointFixture{work: work, files: map[string]fileState{
		"edit.txt":  {[]byte("bir\niki\n"), 0o644},
		"twice.txt": {[]byte("a\nb\nc\n"), 0o600},
		"over.txt":  {[]byte("eski içerik\n"), 0o640},
		"run.sh":    {[]byte("#!/bin/sh\necho eski\n"), 0o755},
	}}
	for name, st := range f.files {
		p := filepath.Join(work, name)
		if err := os.WriteFile(p, st.data, st.mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, st.mode); err != nil { // umask
			t.Fatal(err)
		}
	}
	return f
}

func mustOK(t *testing.T, res tools.Result, what string) {
	t.Helper()
	if res.IsError {
		t.Fatalf("%s: %s", what, res.Output)
	}
}

// runCriterionTurn is the H2.5 criterion turn: a new file (Write, with a new
// directory), an Edit, two Edits of one file, a Write over an existing file
// and an Edit of a 0755 file. Read first where H2.5a asks for it.
func runCriterionTurn(t *testing.T, r *tools.Registry) {
	t.Helper()
	read := func(p string) { mustOK(t, dispatchJSONNoT(r, tools.ToolRead, map[string]any{"path": p}), "Read "+p) }
	mustOK(t, dispatchJSONNoT(r, tools.ToolWrite, map[string]any{"path": "yeni/dizin/new.txt", "content": "yepyeni\n"}), "Write new")
	read("edit.txt")
	mustOK(t, editCall(r, "edit.txt", "iki", "İKİ"), "Edit edit.txt")
	read("twice.txt")
	mustOK(t, editCall(r, "twice.txt", "a\n", "A\n"), "Edit twice 1")
	mustOK(t, editCall(r, "twice.txt", "c\n", "C\n"), "Edit twice 2")
	read("over.txt")
	mustOK(t, dispatchJSONNoT(r, tools.ToolWrite, map[string]any{"path": "over.txt", "content": "tamamen yeni\n"}), "Write over")
	read("run.sh")
	mustOK(t, editCall(r, "run.sh", "eski", "yeni"), "Edit run.sh")
}

func (f *checkpointFixture) assertBeforeTurn(t *testing.T) {
	t.Helper()
	for name, want := range f.files {
		p := filepath.Join(f.work, name)
		got, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !bytes.Equal(got, want.data) {
			t.Errorf("%s = %q, want %q", name, got, want.data)
		}
		info, _ := os.Stat(p)
		if info.Mode().Perm() != want.mode {
			t.Errorf("%s mode = %v, want %v", name, info.Mode().Perm(), want.mode)
		}
	}
	if _, err := os.Stat(filepath.Join(f.work, "yeni/dizin/new.txt")); !os.IsNotExist(err) {
		t.Errorf("new file still there: %v", err)
	}
	// Directories Write created are left behind (empty).
	if info, err := os.Stat(filepath.Join(f.work, "yeni/dizin")); err != nil || !info.IsDir() {
		t.Errorf("intermediate directory removed: %v", err)
	}
}

func (f *checkpointFixture) assertAfterTurn(t *testing.T) {
	t.Helper()
	for name, want := range map[string]string{
		"edit.txt": "bir\nİKİ\n", "twice.txt": "A\nb\nC\n", "over.txt": "tamamen yeni\n",
		"run.sh": "#!/bin/sh\necho yeni\n", "yeni/dizin/new.txt": "yepyeni\n",
	} {
		got, err := os.ReadFile(filepath.Join(f.work, name))
		if err != nil || string(got) != want {
			t.Errorf("after turn %s = %q (%v), want %q", name, got, err, want)
		}
	}
}

func openTestCheckpoints(t *testing.T) *checkpoint.Store {
	t.Helper()
	store, err := checkpoint.Open(filepath.Join(t.TempDir(), "checkpoints"))
	if err != nil {
		t.Fatal(err)
	}
	return store
}

// The H2.5 criterion: every file change of one turn undone in one step, bytes
// and modes as before the turn, the new file gone - through the native
// registry (Build) and the bridge registry (BuildBridge) alike.
func TestCheckpointUndoesATurnThroughBuildAndBuildBridge(t *testing.T) {
	engines := map[string]func(d *Deps, req Request) (*tools.Registry, *checkpoint.Recorder, error){
		"Build": func(d *Deps, req Request) (*tools.Registry, *checkpoint.Recorder, error) {
			req.AgentID, req.SkipInstructionFiles = "hera", true
			b, err := d.Build(req)
			return b.Registry, b.Checkpoint, err
		},
		"BuildBridge": func(d *Deps, req Request) (*tools.Registry, *checkpoint.Recorder, error) {
			b, err := d.BuildBridge(req)
			return b.Registry, b.Checkpoint, err
		},
	}
	for name, build := range engines {
		t.Run(name, func(t *testing.T) {
			d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
			d.Files = tools.NewFileStateManager()
			d.Checkpoints = openTestCheckpoints(t)
			f := newCheckpointFixture(t)

			reg, rec, err := build(d, Request{SessionID: "sohbet-1", TurnID: "tur-1", WorkDir: f.work})
			if err != nil {
				t.Fatal(err)
			}
			if rec == nil || rec.TurnID() != "tur-1" {
				t.Fatalf("recorder = %+v", rec)
			}
			runCriterionTurn(t, reg)
			f.assertAfterTurn(t)

			list, err := d.Checkpoints.List("sohbet-1")
			if err != nil || len(list) != 1 || list[0].TurnID != "tur-1" || list[0].FileCount != 5 || list[0].MissingCount != 0 {
				t.Fatalf("list = %+v, %v", list, err)
			}

			rep, err := d.Checkpoints.Restore("sohbet-1", "tur-1", checkpoint.RestoreOptions{})
			if err != nil {
				t.Fatalf("Restore: %v (%+v)", err, rep)
			}
			if len(rep.Restored) != 4 || len(rep.Deleted) != 1 || len(rep.Conflicts) != 0 || len(rep.Skipped) != 0 {
				t.Fatalf("report = %+v", rep)
			}
			f.assertBeforeTurn(t)

			// H2.5a: the restore changed the files, so the session's read
			// record is stale: Edit is refused until a fresh Read.
			reg2, _, err := build(d, Request{SessionID: "sohbet-1", TurnID: "tur-2", WorkDir: f.work})
			if err != nil {
				t.Fatal(err)
			}
			if res := editCall(reg2, "edit.txt", "iki", "üç"); !res.IsError || !strings.HasPrefix(res.Output, tools.ClassStaleFile) {
				t.Fatalf("Edit after restore = %q, want stale_file", res.Output)
			}
			mustOK(t, dispatchJSONNoT(reg2, tools.ToolRead, map[string]any{"path": "edit.txt"}), "Read")
			mustOK(t, editCall(reg2, "edit.txt", "iki", "üç"), "Edit after Read")
		})
	}
}

// A Build without a TurnID is a turn of its own.
func TestCheckpointGeneratesATurnPerBuild(t *testing.T) {
	d := &Deps{Checkpoints: openTestCheckpoints(t)}
	work := t.TempDir()
	for i, content := range []string{"1", "2"} {
		b, err := d.BuildBridge(Request{SessionID: "s", WorkDir: work})
		if err != nil {
			t.Fatal(err)
		}
		mustOK(t, dispatchJSONNoT(b.Registry, tools.ToolWrite, map[string]any{"path": "f.txt", "content": content}), "Write")
		if list, _ := d.Checkpoints.List("s"); len(list) != i+1 {
			t.Fatalf("after Build %d: %d records", i+1, len(list))
		}
	}
}

// Without a store, and without a session id, Write and Edit behave as on
// main and nothing is written under the store.
func TestCheckpointOffWithoutStoreOrSessionID(t *testing.T) {
	work := t.TempDir()
	d := &Deps{}
	b, err := d.BuildBridge(Request{SessionID: "s", WorkDir: work})
	if err != nil {
		t.Fatal(err)
	}
	if b.Checkpoint != nil {
		t.Fatal("recorder without a store")
	}
	mustOK(t, dispatchJSONNoT(b.Registry, tools.ToolWrite, map[string]any{"path": "a.txt", "content": "x"}), "Write without store")

	root := filepath.Join(t.TempDir(), "checkpoints")
	store, err := checkpoint.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	d = &Deps{Checkpoints: store}
	b, err = d.BuildBridge(Request{WorkDir: work})
	if err != nil {
		t.Fatal(err)
	}
	if b.Checkpoint != nil {
		t.Fatal("recorder for a session without an id")
	}
	mustOK(t, dispatchJSONNoT(b.Registry, tools.ToolWrite, map[string]any{"path": "a.txt", "content": "y"}), "Write without id")
	mustOK(t, editCall(b.Registry, "a.txt", "y", "z"), "Edit without id")
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		t.Fatalf("store has entries for an id-less session: %v", entries)
	}
	// Read-only and no-filesystem agents get no recorder either.
	for _, access := range []agents.FilesystemAccess{agents.FilesystemAccessReadOnly, agents.FilesystemAccessNone} {
		b, err := d.BuildBridge(Request{SessionID: "s", WorkDir: work, FilesystemAccess: access})
		if err != nil {
			t.Fatal(err)
		}
		if b.Checkpoint != nil {
			t.Fatalf("%s: recorder", access)
		}
	}
}

// The store is out of every file tool's reach, even when the workdir holds
// the harness state directory (deploy/local runs the gateway with
// -harness-dir inside the repository).
func TestCheckpointRootIsProtectedFromFileTools(t *testing.T) {
	work := t.TempDir()
	root := filepath.Join(work, "harness", "checkpoints")
	store, err := checkpoint.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	d := &Deps{Checkpoints: store}
	b, err := d.BuildBridge(Request{SessionID: "s", TurnID: "t", WorkDir: work})
	if err != nil {
		t.Fatal(err)
	}
	mustOK(t, dispatchJSONNoT(b.Registry, tools.ToolWrite, map[string]any{"path": "a.txt", "content": "x"}), "Write a")
	mustOK(t, dispatchJSONNoT(b.Registry, tools.ToolWrite, map[string]any{"path": "a.txt", "content": "y"}), "Write a again")

	var manifest string
	_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err == nil && info.Name() == "manifest.json" {
			manifest = p
		}
		return nil
	})
	if manifest == "" {
		t.Fatal("no manifest written")
	}
	rel, _ := filepath.Rel(work, manifest)
	for _, abs := range []bool{false, true} {
		p := rel
		if abs {
			p = manifest
		}
		for _, call := range []struct {
			tool string
			args map[string]any
		}{
			{tools.ToolRead, map[string]any{"path": p}},
			{tools.ToolWrite, map[string]any{"path": p, "content": "{}"}},
			{tools.ToolEdit, map[string]any{"path": p, "old_string": "turn", "new_string": "x"}},
			{tools.ToolGrep, map[string]any{"pattern": "turn_id", "path": filepath.Dir(p)}},
			{tools.ToolGlob, map[string]any{"pattern": "**/*.json", "path": filepath.Dir(p)}},
		} {
			res := dispatchJSONNoT(b.Registry, call.tool, call.args)
			if !res.IsError || !strings.Contains(res.Output, "harness durum dizini") {
				t.Errorf("%s %s = %q, want refused", call.tool, p, res.Output)
			}
		}
	}
	// Searches from the workdir skip the store.
	if res := dispatchJSONNoT(b.Registry, tools.ToolGrep, map[string]any{"pattern": "turn_id"}); strings.Contains(res.Output, "manifest") {
		t.Errorf("Grep from the workdir reached the store: %q", res.Output)
	}
	if res := dispatchJSONNoT(b.Registry, tools.ToolGlob, map[string]any{"pattern": "**/*"}); strings.Contains(res.Output, "checkpoints") {
		t.Errorf("Glob from the workdir reached the store: %q", res.Output)
	}
	// A symlink in the workdir pointing into the store is refused too.
	if err := os.Symlink(filepath.Dir(manifest), filepath.Join(work, "link")); err != nil {
		t.Fatal(err)
	}
	if res := dispatchJSONNoT(b.Registry, tools.ToolRead, map[string]any{"path": "link/manifest.json"}); !res.IsError {
		t.Errorf("Read through a symlink into the store = %q", res.Output)
	}
	data, _ := os.ReadFile(manifest)
	if !strings.Contains(string(data), `"turn_id": "t"`) {
		t.Fatalf("manifest changed by a tool: %s", data)
	}
}

// A pre-image that cannot be taken never fails the write: the tool's answer
// is the same as without checkpoints, the record says "missing".
func TestCheckpointPreImageFailureDoesNotBlockTheWrite(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("needs unix permissions, not root")
	}
	d := &Deps{Checkpoints: openTestCheckpoints(t)}
	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, "y.txt"), []byte("eski"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := d.BuildBridge(Request{SessionID: "s", TurnID: "t", WorkDir: work})
	if err != nil {
		t.Fatal(err)
	}
	mustOK(t, dispatchJSONNoT(b.Registry, tools.ToolWrite, map[string]any{"path": "x.txt", "content": "x"}), "Write x")
	var files string
	_ = filepath.Walk(d.Checkpoints.Dir(), func(p string, info os.FileInfo, err error) error {
		if err == nil && info.IsDir() && info.Name() == "files" {
			files = p
		}
		return nil
	})
	if err := os.Chmod(files, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(files, 0o700) })

	res := dispatchJSONNoT(b.Registry, tools.ToolWrite, map[string]any{"path": "y.txt", "content": "yeni"})
	plain, _ := (&Deps{}).BuildBridge(Request{SessionID: "p", WorkDir: t.TempDir()})
	want := dispatchJSONNoT(plain.Registry, tools.ToolWrite, map[string]any{"path": "y.txt", "content": "yeni"})
	if res.IsError || res.Output != want.Output {
		t.Fatalf("Write = %q, want %q", res.Output, want.Output)
	}
	if got, _ := os.ReadFile(filepath.Join(work, "y.txt")); string(got) != "yeni" {
		t.Fatalf("y.txt = %q", got)
	}
	list, _ := d.Checkpoints.List("s")
	if len(list) != 1 || list[0].MissingCount != 1 {
		t.Fatalf("list = %+v", list)
	}
	rep, err := d.Checkpoints.Restore("s", "t", checkpoint.RestoreOptions{})
	if err != nil || len(rep.Skipped) != 1 || len(rep.Deleted) != 1 {
		t.Fatalf("restore = %+v, %v", rep, err)
	}
}

// Parallel tool calls (a bridge client may send them) and a restore of the
// same session: every write is recorded, nothing interleaves (-race).
func TestCheckpointParallelWritesAndRestore(t *testing.T) {
	d := &Deps{Files: tools.NewFileStateManager(), Checkpoints: openTestCheckpoints(t)}
	work := t.TempDir()
	first, err := d.BuildBridge(Request{SessionID: "s", TurnID: "t1", WorkDir: work})
	if err != nil {
		t.Fatal(err)
	}
	mustOK(t, dispatchJSONNoT(first.Registry, tools.ToolWrite, map[string]any{"path": "ilk.txt", "content": "1"}), "Write")
	second, err := d.BuildBridge(Request{SessionID: "s", TurnID: "t2", WorkDir: work})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			p := fmt.Sprintf("p%d.txt", i)
			dispatchJSONNoT(second.Registry, tools.ToolWrite, map[string]any{"path": p, "content": "a"})
			dispatchJSONNoT(second.Registry, tools.ToolEdit, map[string]any{"path": p, "old_string": "a", "new_string": "b"})
		}(i)
	}
	restored := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err := d.Checkpoints.Restore("s", "t1", checkpoint.RestoreOptions{Force: true})
		restored <- err
	}()
	wg.Wait()
	if err := <-restored; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(work, "ilk.txt")); !os.IsNotExist(err) {
		t.Fatal("t1 not undone")
	}
	// Whatever t2 wrote after the restore is recorded under t2 or under a
	// fresh record; every p*.txt on disk is in some active record.
	list, _ := d.Checkpoints.List("s")
	recorded := map[string]bool{}
	for _, r := range list {
		if r.Status != checkpoint.StatusActive {
			continue
		}
		for _, f := range r.Files {
			recorded[filepath.Base(f.Path)] = true
		}
	}
	for i := 0; i < 8; i++ {
		p := fmt.Sprintf("p%d.txt", i)
		if _, err := os.Stat(filepath.Join(work, p)); err == nil && !recorded[p] {
			t.Errorf("%s on disk but in no active record: %+v", p, list)
		}
	}
}
