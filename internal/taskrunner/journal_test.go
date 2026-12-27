package taskrunner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Açık 2. A finished task whose report never reached the backend used to be a
// log line and nothing else. The queue row stayed "running", its lease ran
// out, and the same work could be dispatched again - to this runner after a
// restart, or to another one - repeating every side effect it already had.

func journalRunner(t *testing.T, backend *fakeBackend, executor Executor, outcomeDir string) *Runner {
	t.Helper()
	runner, err := New(Config{
		SourceURL: "http://tasks.test", Token: "task-token", RunnerID: "runner-1", RunnerLabel: "sunucu",
		PollInterval: 5 * time.Millisecond, HeartbeatInterval: time.Hour,
		Executor: executor, HTTPClient: backend.client, OutcomeDir: outcomeDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	runner.leaseTimeout = time.Hour
	runner.reportRetryDelay = time.Millisecond
	return runner
}

func countingExecutor(output string) (Executor, func() int) {
	var mu sync.Mutex
	var runs int
	exec := executorFunc(func(context.Context, Task, ApprovalHooks) (ExecutionResult, error) {
		mu.Lock()
		runs++
		mu.Unlock()
		return ExecutionResult{Output: output, AccountID: "claude-1", WorktreePath: "/srv/amadeus/work/verified-task-7"}, nil
	})
	return exec, func() int {
		mu.Lock()
		defer mu.Unlock()
		return runs
	}
}

func waitForFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(waitForDeadline)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("dosya zamanında oluşmadı: %s", path)
}

func TestRunnerKeepsAnUndeliverableOutcomeOnDisk(t *testing.T) {
	backend := newFakeBackend(t, Task{ID: 7, Prompt: "iş", RequestedAgentID: "hera", SessionID: "s1", Mode: "single"})
	backend.failPatches(503, 1) // assignment lands, the result never does
	outcomeDir := t.TempDir()
	executor, runs := countingExecutor("bitti")
	runner := journalRunner(t, backend, executor, outcomeDir)

	ctx, cancel := context.WithCancel(context.Background())
	done := runAsync(runner, ctx)
	waitForFile(t, filepath.Join(outcomeDir, "7.json"))
	cancel()
	waitDone(t, done)

	if runs() != 1 {
		t.Fatalf("yürütme sayısı = %d", runs())
	}
	stored, problems := runner.outcomes.list()
	if len(problems) != 0 || len(stored) != 1 {
		t.Fatalf("saklanan sonuç = %+v, sorunlar = %v", stored, problems)
	}
	if stored[0].Status != "done" || stored[0].Output != "bitti" || stored[0].RunnerID != "runner-1" || stored[0].WorktreePath != "/srv/amadeus/work/verified-task-7" {
		t.Fatalf("saklanan sonuç = %+v", stored[0])
	}
}

// The whole scenario the brief asks for: the result is lost, the lease
// expires, the task is offered again, and the runner has meanwhile restarted.
// The work must not run a second time, and the real result must still land.
func TestRunnerDeliversStoredOutcomeAfterRestartInsteadOfRerunning(t *testing.T) {
	backend := newFakeBackend(t, Task{ID: 7, Prompt: "iş", RequestedAgentID: "hera", SessionID: "s1", Mode: "single"})
	backend.failPatches(503, 1)
	outcomeDir := t.TempDir()

	firstExecutor, firstRuns := countingExecutor("gerçek sonuç")
	first := journalRunner(t, backend, firstExecutor, outcomeDir)
	firstCtx, stopFirst := context.WithCancel(context.Background())
	firstDone := runAsync(first, firstCtx)
	waitForFile(t, filepath.Join(outcomeDir, "7.json"))
	// The runner process goes away with the outcome still undelivered.
	stopFirst()
	waitDone(t, firstDone)

	// A backend that still hands an expired running task back (the behavior
	// this runner must survive on its own, independently of the queue-side
	// fix in tasks.service.ts) offers the very same task again.
	backend.expireLease(7)
	backend.failPatches(0, 0)

	secondExecutor, secondRuns := countingExecutor("ikinci kez çalıştı")
	second := journalRunner(t, backend, secondExecutor, outcomeDir)
	logs := newLogCapture()
	second.logf = logs.logf
	secondCtx, stopSecond := context.WithCancel(context.Background())
	secondDone := runAsync(second, secondCtx)
	backend.waitStatus(t, 7, "done")
	time.Sleep(20 * time.Millisecond) // room for a wrong re-execution to appear
	stopSecond()
	waitDone(t, secondDone)

	if firstRuns() != 1 || secondRuns() != 0 {
		t.Fatalf("yürütme sayıları: ilk=%d ikinci=%d - iş yalnız bir kez çalışmalıydı", firstRuns(), secondRuns())
	}
	task := backend.snapshot(7)
	if task.status != "done" || task.output != "gerçek sonuç" {
		t.Fatalf("görev = %+v, saklanan gerçek sonuç teslim edilmeliydi", task)
	}
	if _, err := os.Stat(filepath.Join(outcomeDir, "7.json")); !os.IsNotExist(err) {
		t.Fatalf("teslim edilen sonuç günlükten silinmedi: %v", err)
	}
	if !logs.contains("gecikmeli olarak teslim edildi") {
		t.Fatalf("gecikmeli teslim loglanmadı: %v", logs.lines())
	}
}

// A stored outcome the backend refuses because the row belongs to someone
// else is kept, not dropped, and never turns into a re-execution.
func TestRunnerKeepsAStoredOutcomeItCannotDeliver(t *testing.T) {
	backend := newFakeBackend(t, Task{ID: 7, Prompt: "iş", RequestedAgentID: "hera", SessionID: "s1", Mode: "single"})
	outcomeDir := t.TempDir()
	executor, runs := countingExecutor("bitti")
	runner := journalRunner(t, backend, executor, outcomeDir)
	logs := newLogCapture()
	runner.logf = logs.logf

	if err := runner.outcomes.save(storedOutcome{
		TaskID: 7, RunnerID: "runner-1", Status: "done", Output: "gerçek sonuç",
	}); err != nil {
		t.Fatal(err)
	}
	backend.takeOver(7, "runner-2") // the row is another runner's now
	backend.recordNewOwnerResult(7, "done", "yeni sahibin sonucu")

	ctx, cancel := context.WithCancel(context.Background())
	done := runAsync(runner, ctx)
	backend.waitFor(t, func() bool { return countPatches(backend.patchAttempts, "done") > 0 })
	time.Sleep(20 * time.Millisecond)
	cancel()
	waitDone(t, done)

	if runs() != 0 {
		t.Fatalf("saklanan sonucu olan görev %d kez yeniden yürütüldü", runs())
	}
	if task := backend.snapshot(7); task.output != "yeni sahibin sonucu" {
		t.Fatalf("yeni sahibin sonucu değişti: %+v", task)
	}
	if _, err := os.Stat(filepath.Join(outcomeDir, "7.json")); err != nil {
		t.Fatalf("teslim edilemeyen sonuç kaybedildi: %v", err)
	}
	if !logs.contains("teslim edilemiyor") {
		t.Fatalf("teslim edilemeyen sonuç loglanmadı: %v", logs.lines())
	}
}

func TestOutcomeJournalReportsUnreadableEntries(t *testing.T) {
	dir := t.TempDir()
	journal, err := newOutcomeJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "9.json"), []byte("{bozuk"), 0o600); err != nil {
		t.Fatal(err)
	}
	stored, problems := journal.list()
	if len(stored) != 0 || len(problems) != 1 || !strings.Contains(problems[0].Error(), "çözümlenemedi") {
		t.Fatalf("bozuk kayıt sessizce atlandı: stored=%v problems=%v", stored, problems)
	}
}
