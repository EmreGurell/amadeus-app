// Package taskrunner claims dashboard tasks and executes them inside the
// gateway process. It is deliberately single-flight: one runner owns at most
// one task and one model invocation at a time.
package taskrunner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
	"amadeus/internal/worktree"
)

const (
	RunnerServer  = "server"
	RunnerDesktop = "desktop"
	// Match the existing turnbudget wall limit; task budgets include approval waits.
	DefaultTaskMaxWallTime   = 2 * time.Hour
	DefaultPollInterval      = 10 * time.Second
	TaskLeaseDuration        = 5 * time.Minute
	DefaultHeartbeatInterval = TaskLeaseDuration / 2
	maxErrorBodyBytes        = 64 << 10
	reportTimeout            = 10 * time.Second
	approvalPendingPrefix    = "approval_pending:"
	unsupportedAgentReason   = "server_runner_skipped: requested_agent_id/target_agent_id gerekli"
	unsupportedModeReason    = "server_runner_skipped: bilinmeyen mode"
	// unsupportedRoomsReason is what a loop-mode task gets released with when
	// this runner has no Rooms client configured (Config.Rooms nil - no
	// harness/room subsystem, e.g. -harness-dir empty). Kept distinct from
	// unsupportedModeReason so a log/task history can tell "this environment
	// never supports loop tasks" apart from "this task's mode is garbage".
	unsupportedRoomsReason = "server_runner_skipped: oda alt sistemi yapılandırılmamış"
	// unsupportedLoopTargetReason mirrors tasks.service.ts's own validation
	// (a loop task needs exactly one of project_id/continue_of_task_id) -
	// this should be unreachable in practice since the backend already
	// rejects such a task at creation, but a runner released it back to
	// pending instead of dispatching it is the safe failure if that
	// invariant is ever violated (a hand-edited row, a future backend bug).
	unsupportedLoopTargetReason = "server_runner_skipped: loop görevi project_id veya continue_of_task_id gerektirir"

	// DefaultLeaseTimeout is how long execution may continue on a lease that
	// is no longer being renewed. It is deliberately shorter than
	// TaskLeaseDuration: the backend hands a running task whose lease expired
	// to the next runner that asks, so a runner still working at the moment
	// of expiry is a runner about to have a twin. The margin is what the
	// retries below have to notice the outage in.
	DefaultLeaseTimeout = TaskLeaseDuration - TaskLeaseDuration/5

	// httpCallTimeout bounds one backend call. A hung claim, heartbeat or
	// PATCH must fail visibly instead of stalling the runner, and a heartbeat
	// that never returns must not read as a heartbeat that keeps succeeding.
	httpCallTimeout = 30 * time.Second

	// heartbeatRetryDivisor shortens the interval after a failed renewal, so a
	// short outage gets several chances to clear before the deadline runs out.
	heartbeatRetryDivisor = 8

	// leaseWatchdogDivisor sets how finely the deadline is checked, as a
	// fraction of leaseTimeout. It bounds how late the verdict can be: at the
	// real numbers (240 s local limit, 300 s backend reclaim) the watchdog
	// fires within 30 s of the deadline, well inside the margin.
	leaseWatchdogDivisor = 8

	// reportAttempts bounds the retries of the final status PATCH.
	reportAttempts = 3
	// defaultReportRetryDelay spaces those retries.
	defaultReportRetryDelay = 2 * time.Second
)

// ownershipLoss says why a task stopped being safely this runner's.
type ownershipLoss string

const (
	ownershipHeld ownershipLoss = ""
	// ownershipConflict is the backend saying so outright (HTTP 409).
	ownershipConflict ownershipLoss = "sahiplik başka yürütücüde (409)"
	// ownershipExpired is this runner deciding for itself: renewals have been
	// failing long enough that the lease can no longer be assumed held.
	ownershipExpired ownershipLoss = "kira yenilenemedi, süre aşıldı"
)

type Task struct {
	ID                  int64    `json:"id"`
	Prompt              string   `json:"prompt"`
	RequestedAgentID    string   `json:"requested_agent_id"`
	TargetBrand         string   `json:"target_brand"`
	Model               string   `json:"model"`
	RequestedAccountID  string   `json:"requested_account_id"`
	Effort              string   `json:"effort"`
	Fast                bool     `json:"fast"`
	VerificationProfile string   `json:"verification_profile"`
	SessionID           string   `json:"session_id"`
	Mode                string   `json:"mode"`
	PreApproved         []string `json:"pre_approved"`
	// The remaining fields are set only on mode=loop tasks (tasks.service.ts
	// TASK_MODES) - a room-based, potentially multi-turn dispatch instead of
	// a single classify-and-run call. Exactly one of ProjectID (fresh
	// worktree) or ContinueOfTaskID (an existing one) is set; target_agent_id
	// replaces requested_agent_id for these (tasks.service.ts:201).
	TargetAgentID    string `json:"target_agent_id,omitempty"`
	ProjectID        *int64 `json:"project_id,omitempty"`
	ContinueOfTaskID *int64 `json:"continue_of_task_id,omitempty"`
	// WorktreePath is only meaningful when this Task came back from getTask
	// (continuation lookup), never from claim - a freshly claimed task has
	// not run yet.
	WorktreePath string `json:"worktree_path,omitempty"`
	// RuleID is the automation this task is a run of, nil for any other task;
	// Notify says whether the run may leave its person a short notice before
	// its result is reviewed (H7.3e-3). A backend from before both sends
	// neither, which reads as no.
	RuleID *int64     `json:"rule_id,omitempty"`
	Notify TaskNotify `json:"notify,omitzero"`
}

// TaskNotify is a claimed task's notice permission; Reason is why not.
type TaskNotify struct {
	Allowed bool   `json:"allowed"`
	Reason  string `json:"reason,omitempty"`
}

type ExecutionResult struct {
	Output         string
	AccountID      string
	WorktreePath   string
	BranchName     string
	StartCommitSHA string
	// NoProgress is set by ProgressGuardExecutor when the run finished
	// without error yet left the working tree exactly as it found it.
	NoProgress bool
}

type ApprovalHooks struct {
	Waiting       func(approval.Request)
	Resolved      func(approval.Request)
	WorktreeReady func(WorktreeMetadata) error
	// Notices is how the run leaves its person a notice; nil when it may not
	// (notices.go).
	Notices *RunNotices
}

type WorktreeMetadata struct {
	Path           string
	BranchName     string
	StartCommitSHA string
}

// ResolveWorktreeBaseDir anchors a configured worktree root to the gateway's
// startup working directory before it is shared with task and room runners.
func ResolveWorktreeBaseDir(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	return filepath.Abs(path)
}

type Executor interface {
	Execute(context.Context, Task, ApprovalHooks) (ExecutionResult, error)
}

type Config struct {
	SourceURL         string
	Token             string
	RunnerID          string
	RunnerLabel       string
	RunnerKind        string // empty defaults to server
	PollInterval      time.Duration
	HeartbeatInterval time.Duration
	// TaskMaxWallTime bounds the total time of one task, including approval waits.
	// Zero selects the standard turn wall limit; negative values are rejected.
	TaskMaxWallTime time.Duration
	HTTPClient      *http.Client
	Executor        Executor
	Logf            func(string, ...any)
	// OutcomeDir is where a final report that could not be delivered is kept
	// until it can be (see outcomeJournal). Empty disables the journal, and
	// an undeliverable outcome is then only logged - which is what the
	// gateway must never be configured with, since a task whose outcome is
	// lost is exactly the task nobody may re-run.
	OutcomeDir string
	// WorktreeBaseDir is the root for isolated project worktrees used by
	// plain-model loop automations. These worktrees remain available for review.
	WorktreeBaseDir string
	// AllowedWorkdirRoots mirrors the gateway workdir boundary for model tasks.
	AllowedWorkdirRoots []string
	// Rooms dispatches mode=loop tasks (Amadeus#27 6a-5a) into this gateway's
	// own room subsystem - see internal/httpapi.NewTaskRunnerRoomClient. Nil
	// disables loop-mode task execution: unsupportedReason then releases
	// those tasks back to pending with the same "server_runner_skipped"
	// signal it already gives an unclaimable requested_agent_id, rather than
	// silently dropping them, so a claim-and-skip loop is visible in logs
	// instead of a task that never moves.
	Rooms RoomClient
	// HomeDir expands a "~"-prefixed project repo_path for loop tasks
	// (expandHome) - the gateway process's own $HOME, not the calling
	// user's, since the room's worktree is created on this machine.
	HomeDir string
	// EnvironmentID is this gateway's own -environment-id (Amadeus#27 6a-1) -
	// named to the backend when asking POST /projects/:id/clone-credential
	// "which registered environment am I" (6d-2). Empty disables cloning: a
	// loop task whose project has no local repo yet is released the same
	// way it always was (unsupportedReason), never attempts a clone it
	// cannot authenticate for.
	EnvironmentID string
	// AllowedProjectRoots mirrors the gateway's own -allowed-project-roots
	// (Amadeus#27 6d-1) - a fresh clone (6d-2) is refused unless its target
	// directory falls under one of these, same fail-closed default as an
	// empty list meaning "cloning disabled" rather than "unbounded".
	AllowedProjectRoots []string
	// NotifyUserOff (the gateway's -notify-user=false) keeps NotifyUser off
	// every automation run, whatever the backend allows.
	NotifyUserOff bool
}

type Runner struct {
	backend           backendClient
	executor          Executor
	pollInterval      time.Duration
	heartbeatInterval time.Duration
	taskMaxWallTime   time.Duration
	// leaseTimeout is how long execution continues without a successful
	// renewal before this runner stops itself - see DefaultLeaseTimeout.
	leaseTimeout     time.Duration
	reportRetryDelay time.Duration
	outcomes         *outcomeJournal
	logf             func(string, ...any)

	// notices are the automations' recent notices, by rule: the gap between two
	// holds across a rule's runs (notices.go).
	notices          tools.NoticeLimiter
	notifyUserOff    bool
	noticeRetryDelay time.Duration

	// The fields below are loop-mode (mode=loop, Amadeus#27 6a-5a) state -
	// see loop.go. Single-mode tasks never touch any of them.
	rooms               RoomClient
	homeDir             string
	environmentID       string
	allowedProjectRoots []string
	worktreeBaseDir     string
	allowedWorkdirRoots []string
	resolveWorktreeRef  func(string, string) (string, error)
	createWorktree      func(string, string, string, string) (string, error)
	cancelTimeout       time.Duration
	cancelRetryDelay    time.Duration
	cancelMaxAttempts   int

	budgetCleanup sync.WaitGroup
	inFlightMu    sync.Mutex
	inFlight      map[int64]*trackedLoop

	cancelsMu      sync.Mutex
	pendingCancels map[int64]*loopCancel
}

func New(cfg Config) (*Runner, error) {
	if strings.TrimSpace(cfg.SourceURL) == "" || cfg.Executor == nil {
		return nil, fmt.Errorf("taskrunner: source URL ve executor gerekli")
	}
	if cfg.RunnerID == "" || strings.TrimSpace(cfg.RunnerLabel) == "" {
		return nil, fmt.Errorf("taskrunner: runner id ve label gerekli")
	}
	if cfg.RunnerKind == "" {
		cfg.RunnerKind = RunnerServer
	}
	if cfg.RunnerKind != RunnerServer && cfg.RunnerKind != RunnerDesktop {
		return nil, fmt.Errorf("taskrunner: geçersiz runner türü: %q", cfg.RunnerKind)
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = DefaultPollInterval
	}
	if cfg.HeartbeatInterval <= 0 {
		cfg.HeartbeatInterval = DefaultHeartbeatInterval
	}
	if cfg.TaskMaxWallTime < 0 {
		return nil, fmt.Errorf("taskrunner: görev süre sınırı pozitif olmalı")
	}
	if cfg.TaskMaxWallTime == 0 {
		cfg.TaskMaxWallTime = DefaultTaskMaxWallTime
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = http.DefaultClient
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	journal, err := newOutcomeJournal(cfg.OutcomeDir)
	if err != nil {
		return nil, err
	}
	return &Runner{
		backend: backendClient{
			baseURL: cfg.SourceURL, token: cfg.Token, runnerID: cfg.RunnerID,
			label: cfg.RunnerLabel, kind: cfg.RunnerKind, environmentID: cfg.EnvironmentID, http: cfg.HTTPClient, timeout: httpCallTimeout,
		},
		executor: cfg.Executor, pollInterval: cfg.PollInterval,
		heartbeatInterval: cfg.HeartbeatInterval, taskMaxWallTime: cfg.TaskMaxWallTime, leaseTimeout: DefaultLeaseTimeout,
		reportRetryDelay: defaultReportRetryDelay, outcomes: journal, logf: cfg.Logf,
		notifyUserOff: cfg.NotifyUserOff, noticeRetryDelay: defaultNoticeRetryDelay,
		rooms: cfg.Rooms, homeDir: cfg.HomeDir,
		environmentID: cfg.EnvironmentID, allowedProjectRoots: cfg.AllowedProjectRoots,
		worktreeBaseDir: cfg.WorktreeBaseDir, allowedWorkdirRoots: append([]string(nil), cfg.AllowedWorkdirRoots...),
		resolveWorktreeRef: worktree.ResolveRef, createWorktree: worktree.Create,
		cancelTimeout: defaultCancelTimeout, cancelRetryDelay: defaultCancelRetryDelay,
		cancelMaxAttempts: defaultCancelMaxAttempts,
		inFlight:          map[int64]*trackedLoop{},
		pendingCancels:    map[int64]*loopCancel{},
	}, nil
}

func (r *Runner) Run(ctx context.Context) {
	for ctx.Err() == nil {
		// Outcomes the backend never acknowledged are delivered before any new
		// work is taken on - including ones written by a previous run of this
		// process, which is what makes a restart a delay rather than a loss.
		r.deliverStoredOutcomes(ctx)
		// Every poll cycle also checks on whatever loop-mode tasks are
		// already dispatched (rooms run on H2's own worker, not this
		// goroutine, so "in flight" here just means "not yet reported") and
		// retries any room-close that could not be confirmed last time.
		r.pollInFlightLoopTasks(ctx)
		r.retryUnresolvedCancels()

		task, err := r.backend.claim(ctx)
		if err != nil {
			r.logf("taskrunner: claim: %v", err)
			r.wait(ctx)
			continue
		}
		if task == nil {
			r.wait(ctx)
			continue
		}
		if reason := r.unsupportedReason(*task); reason != "" {
			r.release(*task, reason)
			r.wait(ctx)
			continue
		}
		if task.Mode == taskModeLoop {
			if isModelTargetTask(*task) {
				if r.outcomes != nil && r.outcomes.has(task.ID) {
					r.logf("taskrunner: görev %d daha önce yürütülmüş, sonucu teslim edilmemişti - yeniden yürütülmüyor", task.ID)
					r.deliverStoredOutcomes(ctx)
					r.wait(ctx)
					continue
				}
				r.processWithExecutor(ctx, *task, r.executeModelTarget)
				r.wait(ctx)
				continue
			}
			// Loop tasks are dispatched and tracked, not run to completion
			// here - processLoop returns once the room exists and its first
			// turn is scheduled; pollInFlightLoopTasks (called from wait,
			// below) is what eventually reports the outcome. There is
			// deliberately no outcomes-journal replay for loop tasks (QA-1's
			// concern does not apply the same way: the room row itself is
			// the durable record of "already started", and reportRoomOutcome
			// only ever reports a terminal status once).
			r.processLoop(ctx, *task)
			r.wait(ctx)
			continue
		}
		// A task this runner has already executed must not be executed again
		// just because its result never landed. Claiming it back is the best
		// chance to deliver that result, since ownership is ours again.
		if r.outcomes != nil && r.outcomes.has(task.ID) {
			r.logf("taskrunner: görev %d daha önce yürütülmüş, sonucu teslim edilmemişti - yeniden yürütülmüyor", task.ID)
			r.deliverStoredOutcomes(ctx)
			r.wait(ctx)
			continue
		}
		r.process(ctx, *task)
	}
	r.stopInFlightLeases()
	r.budgetCleanup.Wait()
}

// deliverStoredOutcomes retries every undelivered final report. A delivered
// outcome is removed; one the backend refuses because the row is no longer
// ours is kept and reported loudly - the work happened, and this record is
// the only thing left to show for it.
func (r *Runner) deliverStoredOutcomes(ctx context.Context) {
	if r.outcomes == nil {
		return
	}
	stored, problems := r.outcomes.list()
	for _, problem := range problems {
		r.logf("taskrunner: saklanan sonuç okunamadı: %v", problem)
	}
	for _, outcome := range stored {
		if ctx.Err() != nil {
			return
		}
		reportCtx, cancel := reportContext()
		err := r.backend.patch(reportCtx, outcome.TaskID, outcome.patch())
		cancel()
		switch {
		case err == nil:
			r.logf("taskrunner: görev %d sonucu (%s) gecikmeli olarak teslim edildi", outcome.TaskID, outcome.Status)
			if delErr := r.outcomes.delete(outcome.TaskID); delErr != nil {
				r.logf("taskrunner: %v", delErr)
			}
		case isOwnershipConflict(err):
			r.logf("taskrunner: görev %d sonucu teslim edilemiyor - satır artık bu yürütücünün değil; kayıt %s içinde tutuluyor",
				outcome.TaskID, r.outcomes.dir)
		default:
			r.logf("taskrunner: görev %d sonucu teslim edilemedi, saklanmaya devam ediyor: %v", outcome.TaskID, err)
		}
	}
}

// process owns one task from claim to final report. The task gets its own
// cancellable context (QA-1): everything the execution touches - the CLI
// subprocess, the native loop, their HTTP calls - hangs off it, so losing the
// lease can actually stop the work instead of merely being logged next to it.
func (r *Runner) process(ctx context.Context, task Task) {
	r.processWithExecutor(ctx, task, r.executor.Execute)
}

func (r *Runner) processWithExecutor(ctx context.Context, task Task, execute func(context.Context, Task, ApprovalHooks) (ExecutionResult, error)) {
	taskCtx, cancelTask := context.WithTimeout(ctx, r.taskMaxWallTime)
	defer cancelTask()

	lease := &taskLease{runner: r, taskID: task.ID, cancel: cancelTask, lastRenewal: time.Now()}

	// The assignment PATCH is also the first ownership check. A 409 here means
	// the row already belongs to someone else, and starting the model call
	// would produce side effects for a task this runner does not own - so the
	// execution never begins.
	lease.patch(taskCtx, taskPatch{AssignedAgentID: task.RequestedAgentID, Output: stringPointer("")})
	if loss := lease.lostOwnership(); loss != ownershipHeld {
		r.logf("taskrunner: görev %d yürütmeye hiç başlanmadı - %s", task.ID, loss)
		return
	}

	stopLease := lease.start(taskCtx)
	hooks := ApprovalHooks{
		Waiting: func(req approval.Request) {
			lease.pause(taskCtx, approvalPendingPrefix+req.ID)
		},
		Resolved: func(approval.Request) {
			lease.resume(taskCtx)
		},
		WorktreeReady: func(metadata WorktreeMetadata) error {
			if err := lease.patch(taskCtx, taskPatch{
				WorktreePath: metadata.Path, BranchName: metadata.BranchName,
				StartCommitSHA: metadata.StartCommitSHA,
			}); err != nil {
				return fmt.Errorf("taskrunner: worktree bilgisi kaydedilemedi: %w", err)
			}
			if loss := lease.lostOwnership(); loss != ownershipHeld {
				return fmt.Errorf("taskrunner: %s", loss)
			}
			return nil
		},
		Notices: r.runNotices(taskCtx, task),
	}
	result, err := execute(taskCtx, task, hooks)
	stopLease()

	if loss := lease.lostOwnership(); loss != ownershipHeld {
		r.reportLostOwnership(task, loss, err, result)
		return
	}
	if ctx.Err() != nil {
		r.reportError(task.ID, fmt.Errorf("%s", shutdownErrorMessage), result)
		return
	}
	if taskCtx.Err() == context.DeadlineExceeded {
		r.reportError(task.ID, fmt.Errorf("taskrunner: görev süre sınırı aşıldı (%s)", r.taskMaxWallTime), result)
		return
	}
	if err != nil {
		r.reportError(task.ID, err, result)
		return
	}
	output := result.Output
	if result.NoProgress {
		output += "\n\n" + noProgressMarker
	}
	r.reportOutcome(task.ID, taskPatch{
		Status: "done", Output: stringPointer(output), AccountID: result.AccountID,
		AssignedAgentID: task.RequestedAgentID, WorktreePath: result.WorktreePath,
		BranchName: result.BranchName, StartCommitSHA: result.StartCommitSHA,
	})
}

// reportLostOwnership decides what an interrupted runner may still say about
// a task it no longer safely owns.
//
// An explicit 409 means the row is someone else's: this runner writes
// nothing, because the only thing it could achieve is overwriting the new
// owner's state. An expired lease is weaker evidence - nobody is proven to
// have taken over - so the failure is still reported, and the backend's own
// runner_id check is the fence if someone did. Neither case re-runs the work.
func (r *Runner) reportLostOwnership(task Task, loss ownershipLoss, runErr error, result ExecutionResult) {
	r.logf("taskrunner: görev %d yürütmesi durduruldu - %s", task.ID, loss)
	if loss == ownershipConflict {
		return
	}
	reason := fmt.Errorf("taskrunner: görev durduruldu - %s", loss)
	if runErr != nil {
		reason = fmt.Errorf("%w (%v)", reason, runErr)
	}
	r.reportError(task.ID, reason, result)
}

// taskLease renews one task's claim while it runs, and is the only thing that
// can decide the runner has stopped being its owner.
type taskLease struct {
	runner *Runner
	taskID int64
	// cancel stops the execution this lease belongs to.
	cancel context.CancelFunc

	// callMu serializes the renewal sequence against pause/resume, so an
	// interleaved patch cannot leave a paused task marked running.
	callMu sync.Mutex
	marker string

	// stateMu guards the lease's own verdict, and deliberately is NOT callMu:
	// the deadline must stay checkable while a backend call is stuck holding
	// callMu, since a stuck call is precisely the case the deadline exists for.
	stateMu sync.Mutex
	// lastRenewal is the last time the backend confirmed this claim. The
	// deadline is measured from here, not from the first failure: a renewal
	// that succeeds resets the clock, so a single lost request costs nothing.
	lastRenewal time.Time
	loss        ownershipLoss

	// roomID and onLoss exist only for loop-mode tasks (loop.go). roomID is
	// set once the room is known to exist (before Create returns, so a loss
	// mid-call can still address it - see dispatchLoopTask); onLoss lets the
	// loop machinery react to a lost lease the same instant a single-mode
	// task's context would be cancelled, without this type knowing anything
	// about rooms itself. A single-mode task leaves both zero.
	roomID string
	onLoss func(roomID string, reason ownershipLoss)
}

func (l *taskLease) lostOwnership() ownershipLoss {
	l.stateMu.Lock()
	defer l.stateMu.Unlock()
	return l.loss
}

func (l *taskLease) setRoomID(roomID string) {
	l.stateMu.Lock()
	defer l.stateMu.Unlock()
	l.roomID = roomID
}

// loseOwnership records why the task is no longer ours and cancels its
// execution. Idempotent: the first reason wins, so a watchdog and a heartbeat
// racing each other still produce one verdict.
func (l *taskLease) loseOwnership(reason ownershipLoss, cause error) {
	l.stateMu.Lock()
	if l.loss != ownershipHeld {
		l.stateMu.Unlock()
		return
	}
	l.loss = reason
	l.runner.logf("taskrunner: görev %d sahipliği kayboldu - %s (%v)", l.taskID, reason, cause)
	l.cancel()
	onLoss, roomID := l.onLoss, l.roomID
	l.stateMu.Unlock()
	// Called outside the lock: onLoss (handleLoopLeaseLoss) only spawns
	// goroutines and touches the runner's own inFlight/pendingCancels maps,
	// never this lease again, but there is no need to hold stateMu across a
	// callback this type does not control.
	if onLoss != nil {
		onLoss(roomID, reason)
	}
}

func (l *taskLease) renewed() {
	l.stateMu.Lock()
	defer l.stateMu.Unlock()
	l.lastRenewal = time.Now()
}

// expired reports whether the lease deadline has passed since the last
// CONFIRMED renewal - the same clock the backend runs when it decides a
// running task may be handed to someone else.
func (l *taskLease) expired() (time.Duration, bool) {
	l.stateMu.Lock()
	defer l.stateMu.Unlock()
	since := time.Since(l.lastRenewal)
	return since, since >= l.runner.leaseTimeout
}

// patch is every status write this lease makes. A 409 on any of them is the
// backend saying the row is no longer ours, and is treated exactly like a
// failed renewal would be - including the assignment patch that runs before
// execution starts, and the pause/resume patches that run during it.
func (l *taskLease) patch(ctx context.Context, patch taskPatch) error {
	err := l.runner.backend.patch(ctx, l.taskID, patch)
	if err == nil {
		return nil
	}
	if isOwnershipConflict(err) {
		l.loseOwnership(ownershipConflict, err)
		return err
	}
	l.runner.logf("taskrunner: görev %d güncellenemedi: %v", l.taskID, err)
	return err
}

func (l *taskLease) pause(ctx context.Context, marker string) {
	l.callMu.Lock()
	defer l.callMu.Unlock()
	l.marker = marker
	l.patch(ctx, taskPatch{Status: "paused", Output: stringPointer(marker)})
}

func (l *taskLease) resume(ctx context.Context) {
	l.callMu.Lock()
	defer l.callMu.Unlock()
	l.marker = ""
	l.patch(ctx, taskPatch{Status: "running", Output: stringPointer("")})
}

// start runs the lease's two independent duties until the execution ends or
// ownership is lost, and returns a function that stops both.
//
// They are separate on purpose. The renewal loop makes network calls that can
// block for their full timeout - and, for a paused task, three of them in a
// row. If the deadline were only checked after those calls returned, a
// backend that accepts requests and never answers would push the verdict past
// the moment the backend itself reassigns the task, which is the whole
// failure this guards against. The watchdog only reads a timestamp, so it
// cannot be delayed by anything the network does.
//
// The returned function is idempotent (sync.Once-guarded close) on purpose:
// loop-mode tasks (loop.go) can reach it from more than one place for the
// same lease - dispatchLoopTask's own inline cleanup after a lost-ownership
// patch, and handleLoopLeaseLoss reacting to the very same loss - and single-
// mode's process() calls it unconditionally via its own defer regardless of
// what reportLostOwnership already did. A second close on a plain channel
// panics; a second call here is just a no-op wait.
func (l *taskLease) start(ctx context.Context) func() {
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var stopOnce sync.Once
	wg.Add(2)
	go func() {
		defer wg.Done()
		l.renewLoop(ctx, stop)
	}()
	go func() {
		defer wg.Done()
		l.watchDeadline(ctx, stop)
	}()
	return func() {
		stopOnce.Do(func() { close(stop) })
		wg.Wait()
	}
}

// renewLoop sends heartbeats. A failed renewal shortens the next attempt
// instead of waiting out a whole interval, so a short outage still has
// several chances to clear before the deadline runs out.
func (l *taskLease) renewLoop(ctx context.Context, stop <-chan struct{}) {
	retryInterval := max(l.runner.heartbeatInterval/heartbeatRetryDivisor, time.Millisecond)
	timer := time.NewTimer(l.runner.heartbeatInterval)
	defer timer.Stop()
	for {
		select {
		case <-timer.C:
			if renewed := l.heartbeat(ctx); renewed {
				timer.Reset(l.runner.heartbeatInterval)
			} else {
				timer.Reset(retryInterval)
			}
			if l.lostOwnership() != ownershipHeld {
				return
			}
		case <-stop:
			return
		case <-ctx.Done():
			return
		}
	}
}

// watchDeadline stops the execution once the lease can no longer be assumed
// held, no matter what the renewal loop is currently blocked on.
func (l *taskLease) watchDeadline(ctx context.Context, stop <-chan struct{}) {
	interval := max(l.runner.leaseTimeout/leaseWatchdogDivisor, time.Millisecond)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if since, over := l.expired(); over {
				l.loseOwnership(ownershipExpired, fmt.Errorf("son doğrulanmış yenilemeden bu yana %s geçti", since.Round(time.Millisecond)))
				return
			}
			if l.lostOwnership() != ownershipHeld {
				return
			}
		case <-stop:
			return
		case <-ctx.Done():
			return
		}
	}
}

// heartbeat renews the claim once and reports whether the backend confirmed
// it. The verdict on ownership is not made here alone: an explicit 409 ends
// the task immediately, while a plain failure is left to the deadline, which
// the watchdog enforces independently.
func (l *taskLease) heartbeat(ctx context.Context) bool {
	l.callMu.Lock()
	defer l.callMu.Unlock()
	if l.marker != "" {
		// F1 accepts heartbeat only for running tasks, while paused tasks are
		// outside the claimable set. Renew under the same owner, then restore
		// paused before releasing this lock.
		l.patch(ctx, taskPatch{Status: "running"})
	}
	err := l.runner.backend.heartbeat(ctx, l.taskID)
	if l.marker != "" {
		l.patch(ctx, taskPatch{Status: "paused", Output: stringPointer(l.marker)})
	}

	switch {
	case err == nil:
		l.renewed()
		return true

	case isOwnershipConflict(err):
		// The backend said it outright: this task is no longer ours. Stop the
		// work now - the alternative is two runners producing side effects
		// for the same task.
		l.loseOwnership(ownershipConflict, err)
		return false

	case ctx.Err() != nil:
		// The runner itself is shutting down (or the lease already cancelled
		// this context). Not an ownership signal.
		return false

	default:
		// A single failed renewal is a network hiccup, not a takeover.
		l.runner.logf("taskrunner: görev %d heartbeat: %v", l.taskID, err)
		return false
	}
}

// reportError marks the task failed. A failed run's partial output is kept
// (QA-2: a CLI can print a full answer and still exit non-zero) - the status
// says what happened, the output says what the agent produced before it.
func (r *Runner) reportError(taskID int64, runErr error, result ExecutionResult) {
	r.reportOutcome(taskID, taskPatch{
		Status: "error", ErrorMessage: runErr.Error(),
		Output: stringPointer(result.Output), AccountID: result.AccountID, WorktreePath: result.WorktreePath,
		BranchName: result.BranchName, StartCommitSHA: result.StartCommitSHA,
	})
}

// reportOutcome writes a task's final status, retrying a failure that may
// clear on its own and keeping the result when none of the retries land.
//
// The work is already done at this point, side effects included, so the one
// thing that must never happen here is re-running it. When the report cannot
// be delivered the outcome goes to the journal instead of into a log line: the
// next poll (or the next start of this process) delivers it, and a task with a
// stored outcome is never executed a second time. The backend, for its part,
// no longer re-dispatches a task whose lease ran out - an abandoned execution
// is closed as explicitly indeterminate rather than silently repeated
// (INDETERMINATE_LEASE_MESSAGE in tasks.service.ts). Neither half is a
// distributed exactly-once guarantee; together they make the failure mode "the
// result is late or the task is marked uncertain", not "the work runs twice".
func (r *Runner) reportOutcome(taskID int64, patch taskPatch) {
	for attempt := 1; ; attempt++ {
		reportCtx, cancel := reportContext()
		err := r.backend.patch(reportCtx, taskID, patch)
		cancel()
		if err == nil {
			return
		}
		if !isRetryable(err) || attempt >= reportAttempts {
			r.keepUndeliveredOutcome(taskID, patch, err)
			return
		}
		time.Sleep(r.reportRetryDelay)
	}
}

func (r *Runner) keepUndeliveredOutcome(taskID int64, patch taskPatch, cause error) {
	if r.outcomes == nil {
		r.logf("taskrunner: görev %d sonucu (%s) raporlanamadı: %v - sonuç belirsiz ve saklanamıyor (OutcomeDir yapılandırılmamış), iş yeniden çalıştırılmıyor",
			taskID, patch.Status, cause)
		return
	}
	if err := r.outcomes.save(storedFromPatch(taskID, r.backend.runnerID, patch)); err != nil {
		r.logf("taskrunner: görev %d sonucu (%s) raporlanamadı (%v) ve saklanamadı (%v) - sonuç belirsiz, iş yeniden çalıştırılmıyor",
			taskID, patch.Status, cause, err)
		return
	}
	r.logf("taskrunner: görev %d sonucu (%s) teslim edilemedi (%v) - saklandı, sonraki turda yeniden denenecek, iş yeniden çalıştırılmıyor",
		taskID, patch.Status, cause)
}

func reportContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), reportTimeout)
}

func (r *Runner) release(task Task, reason string) {
	reportCtx, cancel := reportContext()
	defer cancel()
	r.patchOrLog(reportCtx, task.ID, taskPatch{Status: "pending", Output: stringPointer(reason)})
}

func (r *Runner) patchOrLog(ctx context.Context, taskID int64, patch taskPatch) {
	if err := r.backend.patch(ctx, taskID, patch); err != nil {
		r.logf("taskrunner: görev %d güncellenemedi: %v", taskID, err)
	}
}

func (r *Runner) wait(ctx context.Context) {
	timer := time.NewTimer(r.pollInterval)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
	}
}

// unsupportedReason decides whether this runner can even attempt task -
// distinct from whether execution later succeeds. A task released here goes
// straight back to "pending" so another poll (of this runner or another
// environment's) can try again; it never reaches process/processLoop.
func (r *Runner) unsupportedReason(task Task) string {
	if hasModelTargetOptions(task) && !isModelTargetTask(task) {
		return "server_runner_skipped: model seçenekleri persona içeren görevlerde kullanılamaz"
	}
	switch task.Mode {
	case "", taskModeSingle:
		if isModelTargetTask(task) {
			if task.VerificationProfile != "" {
				return "server_runner_skipped: model hedefinde verification profile desteklenmiyor"
			}
			return ""
		}
		if strings.TrimSpace(task.RequestedAgentID) == "" {
			return unsupportedAgentReason
		}
		return ""
	case taskModeLoop:
		if isModelTargetTask(task) {
			if task.ProjectID == nil && task.ContinueOfTaskID == nil {
				return unsupportedLoopTargetReason
			}
			if task.VerificationProfile != "" {
				return "server_runner_skipped: model hedefinde verification profile desteklenmiyor"
			}
			return ""
		}
		if r.rooms == nil {
			return unsupportedRoomsReason
		}
		if strings.TrimSpace(task.TargetAgentID) == "" {
			return unsupportedAgentReason
		}
		if task.ProjectID == nil && task.ContinueOfTaskID == nil {
			return unsupportedLoopTargetReason
		}
		return ""
	default:
		return unsupportedModeReason
	}
}

func stringPointer(value string) *string { return &value }

// LoadOrCreateRunnerID keeps task ownership meaningful across restarts.
func LoadOrCreateRunnerID(path string) (string, error) {
	if data, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(data)) != "" {
		return strings.TrimSpace(string(data)), nil
	} else if err != nil && !os.IsNotExist(err) {
		return "", fmt.Errorf("taskrunner: runner id okunamadı: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", fmt.Errorf("taskrunner: runner id dizini: %w", err)
	}
	id, err := newRunnerID()
	if err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".task-runner-id-*")
	if err != nil {
		return "", fmt.Errorf("taskrunner: runner id dosyası: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := fmt.Fprintln(tmp, id); err != nil {
		tmp.Close()
		return "", fmt.Errorf("taskrunner: runner id yazılamadı: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return "", fmt.Errorf("taskrunner: runner id kalıcılaştırılamadı: %w", err)
	}
	return id, nil
}

func newRunnerID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", fmt.Errorf("taskrunner: runner id üretilemedi: %w", err)
	}
	return "server-" + hex.EncodeToString(value[:]), nil
}
