package taskrunner

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/harness/approval"
)

// QA-1. The backend hands a running task whose lease expired to the next
// runner that asks for work. Before this, a runner only logged its failed
// heartbeats - 409 included - and kept executing with the same context, so
// the old and the new owner could produce side effects for the same task at
// the same time.

// blockingExecutor runs until its context ends, which is how these tests
// observe whether losing the lease actually stops the work.
func blockingExecutor(started chan<- struct{}) executorFunc {
	var once sync.Once
	return func(ctx context.Context, _ Task, _ ApprovalHooks) (ExecutionResult, error) {
		once.Do(func() { close(started) })
		<-ctx.Done()
		return ExecutionResult{Output: "yarım iş"}, ctx.Err()
	}
}

func leaseRunner(t *testing.T, backend *fakeBackend, executor Executor, heartbeat, leaseTimeout time.Duration) *Runner {
	t.Helper()
	runner := newTestRunner(t, backend, executor, heartbeat)
	runner.leaseTimeout = leaseTimeout
	runner.reportRetryDelay = time.Millisecond
	return runner
}

func TestRunnerStopsExecutingWhenAnotherRunnerOwnsTheTask(t *testing.T) {
	backend := newFakeBackend(t, Task{ID: 1, Prompt: "uzun iş", RequestedAgentID: "hera", SessionID: "s1", Mode: "single"})
	started := make(chan struct{})
	runner := leaseRunner(t, backend, blockingExecutor(started), 5*time.Millisecond, time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	done := runAsync(runner, ctx)
	<-started

	// The lease expired somewhere the old runner could not see it and the
	// backend gave the task to a second runner.
	backend.takeOver(1, "runner-2")

	// Losing ownership has to end the execution - not merely be logged.
	backend.waitFor(t, func() bool { return backend.heartbeatCount > 0 && backend.tasks[1].owner == "runner-2" })
	// The new owner finishes the task. Whatever the old runner does next, this
	// result has to survive it.
	backend.recordNewOwnerResult(1, "done", "yeni sahibin sonucu")
	time.Sleep(30 * time.Millisecond)
	cancel()
	waitDone(t, done)

	task := backend.snapshot(1)
	if task.owner != "runner-2" || task.status != "done" || task.output != "yeni sahibin sonucu" {
		t.Fatalf("yeni sahibin sonucu değişti: %+v", task)
	}
	if task.errorMessage != "" {
		t.Fatalf("eski yürütücü yeni sahibin satırına yazdı: %+v", task)
	}
	if rejected := backend.rejected(); rejected != 0 {
		t.Fatalf("eski yürütücü %d kez sahipliği olmayan görevi güncellemeye çalıştı", rejected)
	}
}

func TestRunnerStopsWhenTheLeaseCannotBeRenewed(t *testing.T) {
	backend := newFakeBackend(t, Task{ID: 1, Prompt: "uzun iş", RequestedAgentID: "hera", SessionID: "s1", Mode: "single"})
	backend.failHeartbeats(-1) // the backend stays unreachable
	started := make(chan struct{})
	const leaseTimeout = 60 * time.Millisecond
	runner := leaseRunner(t, backend, blockingExecutor(started), 5*time.Millisecond, leaseTimeout)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	begin := time.Now()
	done := runAsync(runner, ctx)
	<-started
	backend.waitStatus(t, 1, "error")
	elapsed := time.Since(begin)
	cancel()
	waitDone(t, done)

	if elapsed < leaseTimeout {
		t.Fatalf("yürütme %s sonra durdu, kira süresi %s", elapsed, leaseTimeout)
	}
	if attempts := backend.heartbeatAttempts(); attempts < 3 {
		t.Fatalf("heartbeat denemesi = %d, tek bir hatada pes edilmemeli", attempts)
	}
	task := backend.snapshot(1)
	if !strings.Contains(task.errorMessage, "süre aşıldı") {
		t.Fatalf("hata mesajı = %q", task.errorMessage)
	}
	// The work that did happen before the stop is still reported, so the row
	// is not silently empty.
	if task.output != "yarım iş" {
		t.Fatalf("çıktı = %q", task.output)
	}
}

func TestRunnerSurvivesATransientHeartbeatFailure(t *testing.T) {
	backend := newFakeBackend(t, Task{ID: 1, Prompt: "iş", RequestedAgentID: "hera", SessionID: "s1", Mode: "single"})
	backend.failHeartbeats(2) // two lost requests, then the network is back
	executor := executorFunc(func(ctx context.Context, _ Task, _ ApprovalHooks) (ExecutionResult, error) {
		// Stay in flight until a renewal has actually succeeded again.
		backend.waitFor(t, func() bool { return backend.heartbeatSuccess > 0 })
		if err := ctx.Err(); err != nil {
			return ExecutionResult{}, err
		}
		return ExecutionResult{Output: "bitti", AccountID: "claude-1"}, nil
	})
	runner := leaseRunner(t, backend, executor, 5*time.Millisecond, 5*time.Second)

	ctx, cancel := context.WithCancel(context.Background())
	done := runAsync(runner, ctx)
	backend.waitStatus(t, 1, "done")
	cancel()
	waitDone(t, done)

	if task := backend.snapshot(1); task.output != "bitti" {
		t.Fatalf("geçici hatadan sonra görev = %+v", task)
	}
}

func TestRunnerKeepsRenewingWhenABackendCallHangs(t *testing.T) {
	backend := newFakeBackend(t, Task{ID: 1, Prompt: "iş", RequestedAgentID: "hera", SessionID: "s1", Mode: "single"})
	gate := backend.hangHeartbeats()
	defer close(gate)

	executor := executorFunc(func(ctx context.Context, _ Task, _ ApprovalHooks) (ExecutionResult, error) {
		// A hung call must not stall the renewal loop: without a bound on one
		// call, the first heartbeat would be the last thing it ever did.
		backend.waitFor(t, func() bool { return backend.heartbeatCount >= 3 })
		return ExecutionResult{Output: "bitti"}, nil
	})
	runner := leaseRunner(t, backend, executor, 5*time.Millisecond, 5*time.Second)
	runner.backend.timeout = 20 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	done := runAsync(runner, ctx)
	backend.waitStatus(t, 1, "done")
	cancel()
	waitDone(t, done)
}

// A result that cannot be delivered must not turn into a second execution:
// the work (and its side effects) already happened once.
func TestRunnerRetriesTheFinalReportWithoutRerunningTheTask(t *testing.T) {
	for name, tc := range map[string]struct {
		status       int
		wantAttempts int
	}{
		"geçici hata yeniden denenir": {status: 503, wantAttempts: reportAttempts},
		"sahiplik hatası denenmez":    {status: 409, wantAttempts: 1},
	} {
		t.Run(name, func(t *testing.T) {
			backend := newFakeBackend(t, Task{ID: 1, Prompt: "iş", RequestedAgentID: "hera", SessionID: "s1", Mode: "single"})
			// Atama PATCH'i geçiyor (sahiplik biliniyor), yalnız sonuç raporu
			// başarısız oluyor - açık 3'ten sonra 409'u en baştan vermek
			// yürütmenin hiç başlamamasına yol açardı, ki test edilen o değil.
			backend.failPatches(tc.status, 1)
			var executions int
			var mu sync.Mutex
			executor := executorFunc(func(context.Context, Task, ApprovalHooks) (ExecutionResult, error) {
				mu.Lock()
				executions++
				mu.Unlock()
				return ExecutionResult{Output: "bitti"}, nil
			})
			runner := leaseRunner(t, backend, executor, time.Hour, 5*time.Second)
			logs := newLogCapture()
			runner.logf = logs.logf

			ctx, cancel := context.WithCancel(context.Background())
			done := runAsync(runner, ctx)
			backend.waitFor(t, func() bool { return countPatches(backend.patchAttempts, "done") >= tc.wantAttempts })
			// Give a wrongly retried report the chance to show up.
			time.Sleep(20 * time.Millisecond)
			cancel()
			waitDone(t, done)

			if got := backend.donePatchAttempts(); got != tc.wantAttempts {
				t.Fatalf("done raporu denemesi = %d, istenen %d", got, tc.wantAttempts)
			}
			mu.Lock()
			defer mu.Unlock()
			if executions != 1 {
				t.Fatalf("görev %d kez çalıştırıldı, rapor hatası yeniden icra tetiklememeli", executions)
			}
			if !logs.contains("sonuç belirsiz") {
				t.Fatalf("belirsiz sonuç loglanmadı: %v", logs.lines())
			}
		})
	}
}

func countPatches(patches []taskPatch, status string) int {
	count := 0
	for _, patch := range patches {
		if patch.Status == status {
			count++
		}
	}
	return count
}

type logCapture struct {
	mu    sync.Mutex
	texts []string
}

func newLogCapture() *logCapture { return &logCapture{} }

func (c *logCapture) logf(format string, args ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.texts = append(c.texts, format)
	_ = args
}

func (c *logCapture) contains(needle string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, text := range c.texts {
		if strings.Contains(text, needle) {
			return true
		}
	}
	return false
}

func (c *logCapture) lines() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.texts...)
}

// Scaled 1/250 from the real numbers this runs at: the backend reclaims a
// running task after 300 s, the local limit is 240 s, a renewal is attempted
// every 150 s and one backend call is bounded at 30 s. Keeping the ratios
// means these tests exercise the same relationship between the four clocks,
// not an artificially comfortable one.
const (
	testBackendReclaim = 1200 * time.Millisecond
	testLeaseTimeout   = 960 * time.Millisecond
	testHeartbeat      = 600 * time.Millisecond
	testCallTimeout    = 120 * time.Millisecond
)

// Açık 1. The deadline used to be checked only after a renewal came back. With
// a backend that accepts requests and never answers - and a paused task, whose
// renewal is three calls, not one - the verdict landed after the backend had
// already handed the task to someone else. The watchdog reads a timestamp and
// nothing else, so nothing on the network can delay it.
func TestRunnerStopsBeforeBackendReclaimWhenEveryCallHangs(t *testing.T) {
	backend := newFakeBackend(t, Task{ID: 1, Prompt: "uzun iş", RequestedAgentID: "hera", SessionID: "s1", Mode: "single"})
	gate := backend.hangEverything()
	defer close(gate)

	stopped := make(chan time.Time, 1)
	executor := executorFunc(func(ctx context.Context, _ Task, hooks ApprovalHooks) (ExecutionResult, error) {
		// Paused: every renewal is now running-patch + heartbeat + paused-patch,
		// three stalled calls instead of one.
		hooks.Waiting(approval.Request{ID: "ap-1", SessionID: "s1"})
		<-ctx.Done()
		stopped <- time.Now()
		return ExecutionResult{}, ctx.Err()
	})
	runner := leaseRunner(t, backend, executor, testHeartbeat, testLeaseTimeout)
	runner.backend.timeout = testCallTimeout

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	begin := time.Now()
	done := runAsync(runner, ctx)

	var stoppedAt time.Time
	select {
	case stoppedAt = <-stopped:
	case <-time.After(testBackendReclaim):
		t.Fatalf("yürütme backend devir anına (%s) kadar durmadı", testBackendReclaim)
	}
	cancel()
	waitDone(t, done)

	elapsed := stoppedAt.Sub(begin)
	if elapsed < testLeaseTimeout {
		t.Fatalf("kira süresi (%s) dolmadan durduruldu: %s", testLeaseTimeout, elapsed)
	}
	if elapsed >= testBackendReclaim {
		t.Fatalf("durdurma %s sürdü, backend %s sonra görevi devredebiliyor", elapsed, testBackendReclaim)
	}
}

// Açık 3. A 409 on the assignment patch is already proof the row is someone
// else's - the model call must never start.
func TestRunnerNeverStartsWhenTheAssignmentPatchConflicts(t *testing.T) {
	backend := newFakeBackend(t, Task{ID: 1, Prompt: "iş", RequestedAgentID: "hera", SessionID: "s1", Mode: "single"})
	backend.failPatches(409, 0)
	var executions int
	var mu sync.Mutex
	executor := executorFunc(func(context.Context, Task, ApprovalHooks) (ExecutionResult, error) {
		mu.Lock()
		executions++
		mu.Unlock()
		return ExecutionResult{Output: "çalışmamalıydı"}, nil
	})
	runner := leaseRunner(t, backend, executor, testHeartbeat, testLeaseTimeout)
	logs := newLogCapture()
	runner.logf = logs.logf
	runner.pollInterval = 5 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	done := runAsync(runner, ctx)
	backend.waitFor(t, func() bool { return len(backend.patchAttempts) > 0 })
	time.Sleep(30 * time.Millisecond)
	cancel()
	waitDone(t, done)

	mu.Lock()
	defer mu.Unlock()
	if executions != 0 {
		t.Fatalf("sahiplik kaybı bilinirken %d kez yürütüldü", executions)
	}
	if backend.patchStatusAttempts("done")+backend.patchStatusAttempts("error") != 0 {
		t.Fatalf("sonuç yazma denendi: %v", backend.stats().statusPatches)
	}
	if !logs.contains("hiç başlanmadı") {
		t.Fatalf("başlamama gerekçesi loglanmadı: %v", logs.lines())
	}
}

// Açık 3. The same rule during execution: a 409 on the pause patch means the
// approval this task is waiting for belongs to another owner now.
func TestRunnerStopsWhenThePausePatchConflicts(t *testing.T) {
	backend := newFakeBackend(t, Task{ID: 1, Prompt: "onay bekleyen iş", RequestedAgentID: "hera", SessionID: "s1", Mode: "single"})
	backend.failPatches(409, 1) // assignment goes through, the pause patch does not

	stopped := make(chan struct{})
	executor := executorFunc(func(ctx context.Context, _ Task, hooks ApprovalHooks) (ExecutionResult, error) {
		hooks.Waiting(approval.Request{ID: "ap-1", SessionID: "s1"})
		<-ctx.Done()
		close(stopped)
		return ExecutionResult{Output: "yarım"}, ctx.Err()
	})
	// The heartbeat interval is long enough that only the pause patch can be
	// what stops this task.
	runner := leaseRunner(t, backend, executor, time.Hour, time.Hour)

	ctx, cancel := context.WithCancel(context.Background())
	done := runAsync(runner, ctx)
	select {
	case <-stopped:
	case <-time.After(waitForDeadline):
		t.Fatal("pause 409'una rağmen yürütme durmadı")
	}
	cancel()
	waitDone(t, done)

	if backend.patchStatusAttempts("done")+backend.patchStatusAttempts("error") != 0 {
		t.Fatalf("sahipliği kaybeden yürütücü sonuç yazmaya çalıştı: %v", backend.stats().statusPatches)
	}
}
