package taskrunner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/agents"
)

// These tests drive the guard through the same real chain executor_test.go
// uses (fake CLI subprocess, real Router, real Runner); only the wrapper is
// new. workDir is a throwaway git repository so "progress" means what it does
// in production: a change git can see.

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.test"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func newGitWorkDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "seed.txt"), []byte("seed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", ".")
	gitIn(t, dir, "commit", "-q", "-m", "seed")
	return dir
}

func runGuarded(t *testing.T, script, workDir string) fakeTask {
	t.Helper()
	fixture := newGatewayFixture(t, fakeCLI(t, script), workDir)
	guard := &ProgressGuardExecutor{Base: fixture.executor, WorkDir: workDir, Agents: fixture.executor.Engine.Agents}
	backend := newFakeBackend(t, Task{ID: 1, Prompt: "işi yap", RequestedAgentID: "hera", SessionID: "s1", Mode: "single"})
	runner := newTestRunner(t, backend, guard, time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	done := runAsync(runner, ctx)
	backend.waitStatus(t, 1, "done")
	cancel()
	waitDone(t, done)
	return backend.snapshot(1)
}

func TestProgressGuardFlagsCLIThatWritesNothing(t *testing.T) {
	task := runGuarded(t, `echo "bitirdim"`, newGitWorkDir(t))
	if task.status != "done" {
		t.Fatalf("durum = %q, done kalmalı", task.status)
	}
	if !strings.Contains(task.output, "bitirdim") || !strings.Contains(task.output, "[no-progress]") {
		t.Fatalf("[no-progress] işareti yok: %q", task.output)
	}
}

func TestProgressGuardQuietWhenCLIWritesFile(t *testing.T) {
	task := runGuarded(t, `echo "kod" > yeni.txt; echo "bitirdim"`, newGitWorkDir(t))
	if strings.Contains(task.output, "[no-progress]") {
		t.Fatalf("dosya yazıldı, işaret olmamalı: %q", task.output)
	}
}

func TestProgressGuardQuietOutsideGit(t *testing.T) {
	task := runGuarded(t, `echo "bitirdim"`, t.TempDir())
	if strings.Contains(task.output, "[no-progress]") {
		t.Fatalf("git yok, işaret olmamalı: %q", task.output)
	}
}

func TestProgressGuardFlagsUnchangedDirtyTree(t *testing.T) {
	dir := newGitWorkDir(t)
	if err := os.WriteFile(filepath.Join(dir, "seed.txt"), []byte("kirli\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "untracked.txt"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	task := runGuarded(t, `echo "bitirdim"`, dir)
	if !strings.Contains(task.output, "[no-progress]") {
		t.Fatalf("kirli ağaç değişmedi, işaret olmalı: %q", task.output)
	}
}

func TestProgressGuardQuietWhenCLICommits(t *testing.T) {
	task := runGuarded(t, `echo "kod" > c.txt
git add c.txt
git -c user.name=t -c user.email=t@example.test commit -q -m agent
echo "bitirdim"`, newGitWorkDir(t))
	if strings.Contains(task.output, "[no-progress]") {
		t.Fatalf("commit atıldı, işaret olmamalı: %q", task.output)
	}
}

// A file that was already dirty and is edited again has the same porcelain
// line before and after; only the diff content tells the runs apart.
func TestProgressGuardQuietWhenDirtyFileEditedAgain(t *testing.T) {
	dir := newGitWorkDir(t)
	if err := os.WriteFile(filepath.Join(dir, "seed.txt"), []byte("kirli\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	task := runGuarded(t, `echo "daha kirli" > seed.txt; echo "bitirdim"`, dir)
	if strings.Contains(task.output, "[no-progress]") {
		t.Fatalf("zaten kirli dosya yeniden değişti, işaret olmamalı: %q", task.output)
	}
}

type stubExecutor struct{ calls int }

func (s *stubExecutor) Execute(context.Context, Task, ApprovalHooks) (ExecutionResult, error) {
	s.calls++
	return ExecutionResult{Output: "tamam"}, nil
}

func TestProgressGuardSkipsReadOnlyAgentAndModelTarget(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "agents.yaml")
	yaml := "agents:\n  - id: gozcu\n    name: Gozcu\n    brand: claude\n    filesystem_access: read_only\n"
	if err := os.WriteFile(cfg, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	table, err := agents.Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	base := &stubExecutor{}
	guard := &ProgressGuardExecutor{Base: base, WorkDir: newGitWorkDir(t), Agents: table}

	cases := []struct {
		name string
		task Task
	}{
		{"salt-okunur ajan", Task{ID: 1, RequestedAgentID: "gozcu"}},
		{"model hedefi", Task{ID: 2, TargetBrand: "claude", Model: "claude-opus-4-1-20250805"}},
	}
	for _, tc := range cases {
		result, err := guard.Execute(context.Background(), tc.task, ApprovalHooks{})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if result.NoProgress {
			t.Fatalf("%s atlanmalıydı: %+v", tc.name, result)
		}
	}
	if base.calls != len(cases) {
		t.Fatalf("taban çağrı sayısı = %d", base.calls)
	}
}
