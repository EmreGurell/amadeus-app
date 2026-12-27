package taskrunner

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"amadeus/internal/projectenv"
	"amadeus/internal/worktree"
)

const (
	taskModeSingle = "single"
	taskModeLoop   = "loop"

	defaultCancelTimeout     = 15 * time.Second
	defaultCancelRetryDelay  = 5 * time.Second
	defaultCancelMaxAttempts = 5

	loopRoomIDPrefix = "room-"

	// shutdownRoomCloseTimeout bounds the best-effort room close
	// stopInFlightLeases attempts before reporting - a fixed, short budget
	// (unlike attemptLoopCancel's own cancelTimeout/retry loop, which this
	// deliberately does not reuse: a graceful shutdown has one shot within
	// the process's own remaining lifetime, not multiple retries over
	// minutes).
	shutdownRoomCloseTimeout = 3 * time.Second

	// shutdownReportTimeout bounds the single PATCH attempt
	// reportOutcomeOnce makes - deliberately its OWN, separate budget from
	// shutdownRoomCloseTimeout (a slow/stuck room Close must never eat into
	// the time left for the actually-important part, the task's status
	// report) and deliberately NOT reportOutcome's own reportAttempts=3 ×
	// reportTimeout=10s retry loop (≈34s worst case, once retry delays are
	// counted) - a review finding on this exact slice: main.go only waits
	// taskRunnerStopTimeout (~11s) for Run() to return before the process
	// exits regardless, so reportOutcome's full retry budget would silently
	// blow through it on a slow/unreachable backend - precisely the
	// scenario a VPS-wide restart (backend restarting too) makes likely,
	// not a corner case.
	shutdownReportTimeout = 4 * time.Second

	shutdownErrorMessage = "gateway kapanıyor veya yeniden başlıyor - görev güvenli şekilde durduruldu, yeniden denenmedi"
)

// RoomClient is the gateway-side room API that loop tasks dispatch into.
// Production talks to the in-process room store (the same work POST /v1/rooms
// does); tests inject a fake. A lost Create response is not proof the room
// never started, which is why callers pick RoomID before Create and Close it
// on any uncertain failure.
type RoomClient interface {
	Create(context.Context, RoomCreate) (RoomSnapshot, error)
	Status(context.Context, string) (RoomSnapshot, error)
	Close(context.Context, string) error
}

type RoomCreate struct {
	TargetAgentID string
	Task          string
	RoomID        string
	RepoDir       string
	WorkDir       string
	// Notices is how the room's turns leave the run's person a notice, until
	// its Context is done; nil when they may not (notices.go).
	Notices *RunNotices
}

type RoomSnapshot struct {
	ID           string
	Status       string
	WorkDir      string
	LastMessage  string
	TotalTurns   int
	TotalCostUSD float64
	// StartCommitSHA is Amadeus#27 6e-1 - only set by Create() on a FRESH
	// worktree (empty on a continuation, and on every Status() call after
	// the first, since room.Store itself carries no such field - this is
	// the one-time value dispatchLoopTask persists onto its task row).
	StartCommitSHA string
}

const (
	roomStatusOpen           = "open"
	roomStatusHardClosed     = "hard_closed"
	roomStatusBudgetExceeded = "budget_exceeded"
)

// RoomOpError is a room-API failure with an HTTP status, so a definite 4xx
// (the room was not created) is told apart from a 5xx or transport failure
// (it might have been) - the distinction the retired Electron poller made.
type RoomOpError struct {
	Status  int
	Message string
}

func (e *RoomOpError) Error() string { return e.Message }

func isRoomNotFound(err error) bool {
	var op *RoomOpError
	return errors.As(err, &op) && op.Status == http.StatusNotFound
}

func isDefiniteClientError(err error) bool {
	var op *RoomOpError
	if !errors.As(err, &op) {
		return false
	}
	return op.Status >= 400 && op.Status < 500
}

type trackedLoop struct {
	roomID     string
	lease      *taskLease
	stopLease  func()
	cancelTask context.CancelFunc
}

type loopCancel struct {
	roomID     string
	reason     string
	attempts   int
	unresolved bool
	inFlight   bool
}

func (r *Runner) processLoop(ctx context.Context, task Task) {
	taskCtx, cancelTask := context.WithTimeout(ctx, r.taskMaxWallTime)
	defer func() {
		if r.trackedLoop(task.ID) == nil {
			cancelTask()
		}
	}()

	lease := &taskLease{runner: r, taskID: task.ID, cancel: cancelTask, lastRenewal: time.Now()}
	lease.onLoss = func(roomID string, reason ownershipLoss) {
		r.handleLoopLeaseLoss(task.ID, roomID, reason)
	}
	stopLease := lease.start(taskCtx)
	if err := r.dispatchLoopTask(taskCtx, task, lease, stopLease, cancelTask); err != nil {
		if tracked := r.untrackLoop(task.ID); tracked != nil {
			tracked.stopLease()
			r.requestLoopCancel(task.ID, tracked.roomID, "dispatch hatası: "+err.Error())
		} else {
			stopLease()
		}
		if lease.lostOwnership() != ownershipHeld {
			return
		}
		if ctx.Err() != nil {
			err = fmt.Errorf("%s", shutdownErrorMessage)
		} else if taskCtx.Err() == context.DeadlineExceeded {
			err = fmt.Errorf("taskrunner: görev süre sınırı aşıldı (%s); oda durdurma istendi", r.taskMaxWallTime)
		}
		r.reportError(task.ID, err, ExecutionResult{})
		return
	}
	r.budgetCleanup.Add(1)
	go func() {
		defer r.budgetCleanup.Done()
		<-taskCtx.Done()
		if taskCtx.Err() != context.DeadlineExceeded {
			return
		}
		tracked := r.untrackLoop(task.ID)
		if tracked == nil {
			return
		}
		tracked.stopLease()
		if tracked.lease.lostOwnership() != ownershipHeld {
			return
		}
		// The room may have finished before the deadline but after the last poll.
		// Preserve its terminal outcome rather than turning a success into a timeout.
		statusCtx, cancelStatus := context.WithTimeout(context.Background(), shutdownRoomCloseTimeout)
		snap, statusErr := r.rooms.Status(statusCtx, tracked.roomID)
		cancelStatus()
		if tracked.lease.lostOwnership() != ownershipHeld {
			return
		}
		if statusErr == nil && snap.Status != "" && snap.Status != roomStatusOpen {
			reportCtx, cancel := context.WithTimeout(context.Background(), shutdownReportTimeout)
			r.reportOutcomeOnce(reportCtx, task.ID, roomOutcomePatch(snap))
			cancel()
			return
		}
		closeCtx, cancelClose := context.WithTimeout(context.Background(), shutdownRoomCloseTimeout)
		closeErr := r.rooms.Close(closeCtx, tracked.roomID)
		cancelClose()
		if closeErr != nil && !isRoomNotFound(closeErr) {
			r.requestLoopCancel(task.ID, tracked.roomID, "görev süre sınırı")
		}
		reportCtx, cancelReport := context.WithTimeout(context.Background(), shutdownReportTimeout)
		r.reportOutcomeOnce(reportCtx, task.ID, taskPatch{Status: "error", ErrorMessage: fmt.Sprintf("taskrunner: görev süre sınırı aşıldı (%s); oda durdurma istendi, henüz doğrulanmadı", r.taskMaxWallTime)})
		cancelReport()
	}()
}

func (r *Runner) dispatchLoopTask(ctx context.Context, task Task, lease *taskLease, stopLease func(), cancelTask context.CancelFunc) error {
	// The same ownership check process() opens with (runner.go): a 409 here
	// means the row is already someone else's, so nothing past this point -
	// project/continuation lookup included - is allowed to have a side
	// effect. Without it, a task handed to another runner between claim()
	// and here would still reach Create and start a second, conflicting room.
	lease.patch(ctx, taskPatch{Status: "running"})
	if loss := lease.lostOwnership(); loss != ownershipHeld {
		return fmt.Errorf("taskrunner: %s", loss)
	}

	req, err := r.loopCreateRequest(ctx, task)
	if err != nil {
		return err
	}
	if loss := lease.lostOwnership(); loss != ownershipHeld {
		return fmt.Errorf("taskrunner: %s", loss)
	}

	// RoomID is chosen before Create so a lease loss during the call can still
	// address whatever room might have been created (QA-1).
	lease.setRoomID(req.RoomID)
	if loss := lease.lostOwnership(); loss != ownershipHeld {
		if loss != ownershipConflict {
			r.requestLoopCancel(task.ID, req.RoomID, string(loss))
		}
		return fmt.Errorf("taskrunner: %s", loss)
	}

	req.Notices = r.runNotices(ctx, task)
	result, err := r.rooms.Create(ctx, req)
	if err != nil {
		if lease.lostOwnership() == ownershipHeld && !isDefiniteClientError(err) {
			r.requestLoopCancel(task.ID, req.RoomID, "başlatma sonucu belirsiz: "+err.Error())
		}
		return err
	}
	if loss := lease.lostOwnership(); loss != ownershipHeld {
		if loss != ownershipConflict {
			r.requestLoopCancel(task.ID, req.RoomID, string(loss))
		}
		return fmt.Errorf("taskrunner: %s", loss)
	}

	r.trackLoop(task.ID, &trackedLoop{roomID: req.RoomID, lease: lease, stopLease: stopLease, cancelTask: cancelTask})
	patch := taskPatch{WorktreePath: result.WorkDir}
	// Amadeus#27 6e-1: result.StartCommitSHA is only ever non-empty on a
	// FRESH worktree (taskRunnerRoomClient.Create) - a continuation reuses
	// req.RoomID as a brand-new room's id in the SAME physical worktree
	// (this function's own req.RoomID = loopRoomID(task.SessionID), always
	// this task's own session - never the original task's room), so
	// "room-"+req.RoomID would name the wrong branch here. The right
	// values are already sitting on the task this one continues.
	if result.StartCommitSHA != "" {
		patch.BranchName = "room-" + req.RoomID
		patch.StartCommitSHA = result.StartCommitSHA
	}
	lease.patch(ctx, patch)
	if loss := lease.lostOwnership(); loss != ownershipHeld {
		if tracked := r.untrackLoop(task.ID); tracked != nil {
			tracked.stopLease()
		}
		return fmt.Errorf("taskrunner: %s", loss)
	}
	return nil
}

func (r *Runner) loopCreateRequest(ctx context.Context, task Task) (RoomCreate, error) {
	req := RoomCreate{
		TargetAgentID: task.TargetAgentID,
		Task:          task.Prompt,
		RoomID:        loopRoomID(task.SessionID),
	}
	if task.ContinueOfTaskID != nil {
		prior, err := r.backend.getTask(ctx, *task.ContinueOfTaskID)
		if err != nil {
			return RoomCreate{}, err
		}
		if strings.TrimSpace(prior.WorktreePath) == "" {
			return RoomCreate{}, fmt.Errorf("continue_of_task_id %d için worktree_path yok", *task.ContinueOfTaskID)
		}
		req.WorkDir = prior.WorktreePath
		return req, nil
	}
	if task.ProjectID == nil {
		return RoomCreate{}, fmt.Errorf("loop görevi project_id veya continue_of_task_id gerektirir")
	}
	project, err := r.backend.getProject(ctx, *task.ProjectID)
	if err != nil {
		return RoomCreate{}, err
	}
	req.RepoDir = expandHome(project.RepoPath, r.homeDir)
	// Amadeus#27 6d-2: only attempt a clone when there is something to
	// clone (project.GithubURL set) and this gateway can authenticate the
	// request (r.environmentID set, i.e. -center-url/-environment-id
	// configured) - otherwise behaviour is byte-for-byte what it was
	// before 6d: a missing repoDir surfaces exactly where it always did
	// (worktree.Create, httpapi.go), never a new error path here.
	if project.GithubURL != "" && r.environmentID != "" {
		projectID := *task.ProjectID
		err := projectenv.Ensure(ctx, req.RepoDir, worktree.Exists, r.allowedProjectRoots,
			func(ctx context.Context) (projectenv.Credential, error) {
				view, err := r.backend.cloneCredential(ctx, projectID, r.environmentID)
				if err != nil {
					return projectenv.Credential{}, err
				}
				return projectenv.Credential{
					RepoURL:       view.RepoURL,
					OAuthToken:    view.OAuthToken,
					DefaultBranch: view.DefaultBranch,
				}, nil
			})
		if err != nil {
			return RoomCreate{}, fmt.Errorf("taskrunner: proje %d ortamı hazırlanamadı: %w", projectID, err)
		}
	}
	return req, nil
}

func (r *Runner) pollInFlightLoopTasks(ctx context.Context) {
	for _, id := range r.inFlightIDs() {
		if ctx.Err() != nil {
			return
		}
		tracked := r.trackedLoop(id)
		if tracked == nil {
			continue
		}
		if loss := tracked.lease.lostOwnership(); loss != ownershipHeld {
			r.untrackLoop(id)
			tracked.stopLease()
			r.requestLoopCancel(id, tracked.roomID, string(loss))
			continue
		}
		snap, err := r.rooms.Status(ctx, tracked.roomID)
		if err != nil {
			if !isRoomNotFound(err) {
				r.logf("taskrunner: görev %d oda durumu: %v", id, err)
			}
			continue
		}
		if snap.Status == roomStatusOpen || snap.Status == "" {
			continue
		}
		// The room reached a terminal state. Claim the right to report it
		// before writing anything: Status() above can take long enough for
		// this same lease to lose ownership in the meantime (a watchdog/
		// heartbeat failure races in independently, via handleLoopLeaseLoss),
		// and untrackLoop's mutex-guarded map is the one place that can
		// arbitrate which of the two ever gets to PATCH a final status - the
		// real backend accepts either write (same runner_id, "last one wins",
		// tasks.service.ts patch()), so without this a genuinely finished
		// task can be silently overwritten with a stale "error", or vice
		// versa (QA-1's concern, applied to this runner's own two internal
		// paths instead of two separate runner processes).
		if tracked.lease.lostOwnership() != ownershipHeld {
			continue
		}
		claimed := r.untrackLoop(id)
		if claimed == nil {
			continue
		}
		claimed.stopLease()
		r.reportOutcome(id, roomOutcomePatch(snap))
	}
}

// reportRoomOutcome is handleLoopLeaseLoss's own late-report path only - by
// the time it runs there, that function has already untracked the task
// itself (its first action), so there is no separate claim to make here.
// pollInFlightLoopTasks does NOT use this helper - it needs to claim
// ownership of reporting AFTER checking the room's status, not before, so it
// inlines the same status/patch logic with that ordering above.
func (r *Runner) reportRoomOutcome(ctx context.Context, taskID int64, roomID string) (bool, error) {
	snap, err := r.rooms.Status(ctx, roomID)
	if err != nil {
		if isRoomNotFound(err) {
			return false, nil
		}
		return false, err
	}
	if snap.Status == roomStatusOpen || snap.Status == "" {
		return false, nil
	}
	r.reportOutcome(taskID, roomOutcomePatch(snap))
	return true, nil
}

func roomOutcomePatch(snap RoomSnapshot) taskPatch {
	if snap.Status == roomStatusHardClosed {
		return taskPatch{Status: "done", Output: stringPointer(snap.LastMessage)}
	}
	patch := taskPatch{Status: "error", ErrorMessage: roomErrorMessage(snap)}
	if snap.LastMessage != "" {
		patch.Output = stringPointer(snap.LastMessage)
	}
	return patch
}

func roomErrorMessage(snap RoomSnapshot) string {
	if snap.Status == roomStatusBudgetExceeded {
		return fmt.Sprintf("oda bütçe sınırını aştı (%d tur, $%g)", snap.TotalTurns, snap.TotalCostUSD)
	}
	return fmt.Sprintf("oda beklenmeyen durumda kapandı: %s", snap.Status)
}

func (r *Runner) handleLoopLeaseLoss(taskID int64, roomID string, reason ownershipLoss) {
	if tracked := r.untrackLoop(taskID); tracked != nil {
		go tracked.stopLease()
		if roomID == "" {
			roomID = tracked.roomID
		}
	}
	if roomID == "" {
		return
	}
	r.requestLoopCancel(taskID, roomID, string(reason))
	if reason == ownershipConflict {
		go func() {
			reportCtx, cancel := reportContext()
			defer cancel()
			if _, err := r.reportRoomOutcome(reportCtx, taskID, roomID); err != nil {
				r.logf("taskrunner: görev %d geç rapor: %v", taskID, err)
			}
		}()
		return
	}
	r.reportError(taskID, fmt.Errorf("kira kaybedildi (%s); loop işinin durdurulması isteniyor", reason), ExecutionResult{})
}

func (r *Runner) requestLoopCancel(taskID int64, roomID, reason string) {
	if roomID == "" || r.rooms == nil {
		return
	}
	r.cancelsMu.Lock()
	if _, exists := r.pendingCancels[taskID]; exists {
		r.cancelsMu.Unlock()
		return
	}
	r.pendingCancels[taskID] = &loopCancel{roomID: roomID, reason: reason}
	r.cancelsMu.Unlock()
	go r.attemptLoopCancel(taskID)
}

func (r *Runner) attemptLoopCancel(taskID int64) {
	r.cancelsMu.Lock()
	entry := r.pendingCancels[taskID]
	if entry == nil || entry.inFlight {
		r.cancelsMu.Unlock()
		return
	}
	entry.inFlight = true
	entry.attempts++
	roomID, reason, attempts := entry.roomID, entry.reason, entry.attempts
	r.cancelsMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), r.cancelTimeout)
	err := r.rooms.Close(ctx, roomID)
	cancel()

	r.cancelsMu.Lock()
	entry = r.pendingCancels[taskID]
	if entry == nil {
		r.cancelsMu.Unlock()
		return
	}
	entry.inFlight = false
	if err == nil || isRoomNotFound(err) {
		delete(r.pendingCancels, taskID)
		r.cancelsMu.Unlock()
		if err == nil {
			r.logf("taskrunner: görev %d loop işi durduruldu - sebep: %s", taskID, reason)
		} else {
			r.logf("taskrunner: görev %d loop işi zaten yok (404) - sebep: %s", taskID, reason)
		}
		return
	}
	if attempts >= r.cancelMaxAttempts {
		entry.unresolved = true
		r.cancelsMu.Unlock()
		r.logf("taskrunner: görev %d loop işinin durduğu doğrulanamadı (%v) - takipte tutuluyor", taskID, err)
		return
	}
	r.cancelsMu.Unlock()
	timer := time.NewTimer(r.cancelRetryDelay)
	defer timer.Stop()
	<-timer.C
	r.attemptLoopCancel(taskID)
}

func (r *Runner) retryUnresolvedCancels() {
	r.cancelsMu.Lock()
	var ids []int64
	for id, entry := range r.pendingCancels {
		if entry.unresolved && !entry.inFlight {
			entry.attempts = 0
			entry.unresolved = false
			ids = append(ids, id)
		}
	}
	r.cancelsMu.Unlock()
	for _, id := range ids {
		go r.attemptLoopCancel(id)
	}
}

// stopInFlightLeases runs once Run()'s poll loop exits (its context
// cancelled - a graceful shutdown, SIGTERM). Amadeus's own deploy docs
// (docs/deploy.md) budget an ~11s grace window (taskRunnerStopTimeout,
// apps/gateway/cmd/gateway/main.go) specifically so an active loop task
// gets a clear "gateway kapanıyor" error report here, rather than sitting
// as ambiguously "running" for up to TASK_LEASE_MS (5 minutes) until the
// next claim() sweep notices its expired lease - the same self-healing,
// eventually-correct backstop QA-1 already relies on, just five minutes
// later than it needs to be for a shutdown the gateway KNOWS is happening
// right now. Every task reports in parallel (goroutines) since the whole
// point is staying inside one shared, short deadline regardless of how
// many are in flight.
func (r *Runner) stopInFlightLeases() {
	ids := r.inFlightIDs()
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Add(1)
		go func(taskID int64) {
			defer wg.Done()
			r.reportShutdownInterrupted(taskID)
		}(id)
	}
	wg.Wait()
}

// reportShutdownInterrupted mirrors pollInFlightLoopTasks's own arbitration:
// untrackLoop is the one mutex-guarded step that decides which of two
// concurrent paths (this one, or a heartbeat-failure-triggered
// handleLoopLeaseLoss racing in independently) ever gets to report a given
// task's final status - claiming it here is what makes it safe to call
// reportOutcome unconditionally below, never in a race with another writer.
func (r *Runner) reportShutdownInterrupted(taskID int64) {
	claimed := r.untrackLoop(taskID)
	if claimed == nil {
		return
	}
	claimed.stopLease()
	if claimed.lease.lostOwnership() != ownershipHeld {
		// Already lost to/reported by another path - nothing left to say.
		return
	}
	closeCtx, cancelClose := context.WithTimeout(context.Background(), shutdownRoomCloseTimeout)
	// Best-effort room cleanup, not the report itself - Close's own
	// success/failure never gates whether the task gets reported below, and
	// its own separate timeout budget never eats into reportCtx's (a
	// slow/stuck Close must not cost the actually-important part its
	// remaining time).
	_ = r.rooms.Close(closeCtx, claimed.roomID)
	cancelClose()

	reportCtx, cancelReport := context.WithTimeout(context.Background(), shutdownReportTimeout)
	defer cancelReport()
	r.reportOutcomeOnce(reportCtx, taskID, taskPatch{Status: "error", ErrorMessage: shutdownErrorMessage})
}

// reportOutcomeOnce is reportOutcome's shutdown-time sibling: exactly one
// bounded attempt, never reportOutcome's multi-attempt retry loop (which
// can run past the ~11s window the process actually has left to live once
// shutdown starts - see shutdownReportTimeout's own doc comment). A failed
// attempt falls back to the exact same outcome journal reportOutcome
// itself uses (keepUndeliveredOutcome) - never worse than the pre-existing
// passive lease-timeout sweep, just without spending the whole shutdown
// budget on retries that cannot help once the process is about to exit
// regardless.
func (r *Runner) reportOutcomeOnce(ctx context.Context, taskID int64, patch taskPatch) {
	if err := r.backend.patch(ctx, taskID, patch); err != nil {
		r.keepUndeliveredOutcome(taskID, patch, err)
	}
}

func (r *Runner) trackLoop(taskID int64, tracked *trackedLoop) {
	r.inFlightMu.Lock()
	defer r.inFlightMu.Unlock()
	r.inFlight[taskID] = tracked
}

func (r *Runner) untrackLoop(taskID int64) *trackedLoop {
	r.inFlightMu.Lock()
	tracked := r.inFlight[taskID]
	delete(r.inFlight, taskID)
	r.inFlightMu.Unlock()
	if tracked != nil && tracked.cancelTask != nil {
		tracked.cancelTask()
	}
	return tracked
}

func (r *Runner) trackedLoop(taskID int64) *trackedLoop {
	r.inFlightMu.Lock()
	defer r.inFlightMu.Unlock()
	return r.inFlight[taskID]
}

func (r *Runner) inFlightIDs() []int64 {
	r.inFlightMu.Lock()
	defer r.inFlightMu.Unlock()
	ids := make([]int64, 0, len(r.inFlight))
	for id := range r.inFlight {
		ids = append(ids, id)
	}
	return ids
}

func loopRoomID(sessionID string) string { return loopRoomIDPrefix + sessionID }

func expandHome(path, homeDir string) string {
	if path == "~" {
		if homeDir == "" {
			return path
		}
		return homeDir
	}
	if strings.HasPrefix(path, "~/") {
		if homeDir == "" {
			return path
		}
		return filepath.Join(homeDir, path[2:])
	}
	return path
}
