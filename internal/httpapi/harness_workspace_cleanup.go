package httpapi

import (
	"container/list"
	"context"
	"sync"
	"time"

	"amadeus/internal/harness/room"
	"amadeus/internal/harness/tools"
	"amadeus/internal/worktree"
)

// Cleaning up worker worktrees (H6.2b): the gateway side of tools.RemoveWorkspace.
// A worktree and its branch go only when the work is merged and the tree clean
// (worktree.RemoveMerged); everything else stays. It is tried when a worker is
// closed, when a room is closed or deleted, at gateway start and once an hour.

// workerSweepEvery is how often the sweep runs.
const workerSweepEvery = time.Hour

// turnProbe tells whether a session has a turn running or queued. Nil when the
// event log is not there: the removal then keeps everything.
func (d *HarnessDeps) turnProbe() tools.TurnProbe {
	if d == nil || d.Events == nil {
		return nil
	}
	return func(ctx context.Context, sessionID string) (bool, error) {
		return d.sessionHasTurn(ctx, sessionID, "")
	}
}

// RemoveWorkspace is tools.WorkspaceRemover: CloseAgent asks it once the worker
// has stopped.
func (d *HarnessDeps) RemoveWorkspace(ctx context.Context, roomID, agentID string) tools.RemoveOutcome {
	if d == nil || d.Engine == nil || d.Engine.Room == nil {
		return tools.RemoveOutcome{}
	}
	return tools.RemoveWorkspace(ctx, d.Engine.Room, d.Engine.WorkerWorktreeDir, roomID, agentID, d.turnProbe())
}

// maintenanceContext is the context cleanup work runs on: the gateway's, so that
// a shutdown stops it; Background before the maintenance was started.
func (d *HarnessDeps) maintenanceContext() context.Context {
	if d != nil && d.maintCtx != nil {
		return d.maintCtx
	}
	return context.Background()
}

// cleanupRoomWorkspaces tries to remove every usable worktree of a room.
func (d *HarnessDeps) cleanupRoomWorkspaces(ctx context.Context, roomID string) {
	if d == nil || d.Engine == nil || d.Engine.Room == nil {
		return
	}
	list, err := d.Engine.Room.WorkspacesFor(ctx, roomID)
	if err != nil {
		return
	}
	for _, w := range list {
		if ctx.Err() != nil {
			return
		}
		if w.State == room.WorkspaceActive || w.State == room.WorkspaceFinished {
			d.RemoveWorkspace(ctx, roomID, w.AgentID)
		}
	}
}

// cleanupRoomWorkspacesAsync is cleanupRoomWorkspaces off the request's path:
// removing a worktree takes git calls, and the request must not wait for them.
func (d *HarnessDeps) cleanupRoomWorkspacesAsync(roomID string) {
	if d == nil || d.Engine == nil || d.Engine.Room == nil {
		return
	}
	go d.cleanupRoomWorkspaces(d.maintenanceContext(), roomID)
}

// maintainWorkerWorktrees is one pass: at the first (start of the gateway) it
// settles the workers whose turn the stop cut short and reports the directories
// no record names; then it sweeps what is due. With no worktree rows it makes
// no git call. It works whether or not isolation is switched on.
func (d *HarnessDeps) maintainWorkerWorktrees(ctx context.Context, now time.Time, logf func(string, ...any), first bool) {
	if d == nil || d.Engine == nil || d.Engine.Room == nil {
		return
	}
	store, dir := d.Engine.Room, d.Engine.WorkerWorktreeDir
	if first {
		d.recoverAtStart(ctx, logf)
		if n, err := tools.CountOrphanWorktrees(ctx, store, dir); err != nil {
			logf("gateway: işçi tabanı okunamadı (%s): %v", dir, err)
		} else if n > 0 {
			logf("gateway: işçi tabanı %s altında kaydı olmayan %d dizin var (silinmedi)", dir, n)
		}
	}
	rep, err := tools.SweepWorkspaces(ctx, store, dir, now, d.turnProbe())
	if err != nil && ctx.Err() == nil {
		logf("gateway: işçi worktree süpürmesi: %v", err)
	}
	if rep.Tried > 0 {
		logf("gateway: işçi worktree süpürmesi: %d denendi, %d silindi, %d korundu", rep.Tried, rep.Removed, rep.Kept)
	}
}

// recoverAtStart does the git work of the start: it settles the seats an earlier
// run left half made and records what the workers whose turn a stop cut short
// had written. The gates of those workers were taken before the queue worker
// started (StartWorkerWorktreeMaintenance), so their turns wait; each is let go
// when its worker is settled, and all of them when this returns, whatever
// happens (a panic, a cancelled context).
func (d *HarnessDeps) recoverAtStart(ctx context.Context, logf func(string, ...any)) {
	store := d.Engine.Room
	gates := d.startupGates
	d.startupGates = nil
	defer gates.ReleaseAll()
	if err := tools.RecoverWorkspaces(ctx, store, d.Engine.WorkerWorktrees, gates); err != nil {
		logf("gateway: işçi worktree kurtarması: %v", err)
	}
	if n, err := tools.RecoverActiveWorkspaces(ctx, store, gates); err != nil {
		logf("gateway: işçi worktree'leri açılışta kaydedilemedi: %v", err)
	} else if n > 0 {
		logf("gateway: yarım kalan %d işçi turunun değişiklikleri dallarına kaydedildi", n)
	}
}

// StartWorkerWorktreeMaintenance runs the first pass and then one every hour on
// its own goroutine until ctx ends. It does not hold up the start, and nothing
// that serves a request waits for it: a turn of a worker it is committing waits
// on that worker's gate, nothing else. Call it BEFORE RunWorker: the gates of
// the unsettled workers are taken here, from the database alone, so that no
// queued turn can start ahead of the recovery of its worker.
func (d *HarnessDeps) StartWorkerWorktreeMaintenance(ctx context.Context, logf func(string, ...any)) {
	if d == nil || d.Engine == nil || d.Engine.Room == nil {
		return
	}
	d.maintCtx = ctx
	gates, err := tools.ReserveStartupGates(ctx, d.Engine.Room)
	if err != nil {
		logf("gateway: işçi kapıları ayrılamadı: %v", err)
	}
	d.startupGates = gates
	go func() {
		d.maintainWorkerWorktrees(ctx, time.Now(), logf, true)
		ticker := time.NewTicker(workerSweepEvery)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				d.maintainWorkerWorktrees(ctx, now, logf, false)
			}
		}
	}()
}

// --- what GET /v1/chat/subagents says about a worker's worktree ---

// workspaceViewBudget is the TOTAL time one request spends on git for all of its
// workers; past it the remaining fields are null and the git processes are killed
// with the request's context.
const workspaceViewBudget = 1500 * time.Millisecond

const (
	// workspaceViewTTL: an answer is served this long without asking git at all
	// (the screen polls every few seconds).
	workspaceViewTTL = 5 * time.Second
	// maxCachedWorkspaceViews bounds the cache (least recently used goes first).
	maxCachedWorkspaceViews = 200
	// maxWorkspaceGitJobs bounds the git jobs the views run at once, gateway wide.
	maxWorkspaceGitJobs = 4
	// workspaceCommitErrorText is all the API says about a failed commit: the raw
	// text can hold an absolute path.
	workspaceCommitErrorText = "İşçinin değişiklikleri dala kaydedilemedi"
)

// chatWorkspaceView is the workspace object of a worker row.
type chatWorkspaceView struct {
	Branch       string `json:"branch"`
	State        string `json:"state"`
	CommitsAhead *int   `json:"commits_ahead"`
	FilesChanged *int   `json:"files_changed"`
	Merged       *bool  `json:"merged"`
	CommitError  string `json:"commit_error,omitempty"`
}

// workspaceViewCache keeps what git said about a worker's branch. An answer is
// served without any git call for workspaceViewTTL; after that the branch tip and
// the source HEAD are read again (two ref lookups) and the statistics recomputed
// only if one of them moved. The cache is bounded (LRU), one job per key runs at a
// time (the others join it), and at most maxWorkspaceGitJobs git jobs run at once.
type workspaceViewCache struct {
	mu      sync.Mutex
	entries map[string]*list.Element // *viewEntry, front of order = most recent
	order   list.List
	flights map[string]*viewFlight
	slots   chan struct{}
	// Test seams: budget overrides workspaceViewBudget, now is the clock,
	// computed runs when statistics are computed, hold runs inside a git job.
	budget   time.Duration
	now      func() time.Time
	computed func()
	hold     func(ctx context.Context)
}

type viewEntry struct {
	key       string
	tip, head string
	sum       worktree.Summary
	ok        bool
	at        time.Time
}

type viewFlight struct {
	done chan struct{}
	sum  worktree.Summary
	ok   bool
}

func viewState(state string) string {
	switch state {
	case room.WorkspaceFinished, room.WorkspaceRemoved, room.WorkspaceBroken:
		return state
	}
	return room.WorkspaceActive // active, and a worktree still being made
}

func (c *workspaceViewCache) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// views describes the records within ONE budget for the whole call.
func (c *workspaceViewCache) views(ctx context.Context, recs []room.Workspace) []*chatWorkspaceView {
	budget := c.budget
	if budget <= 0 {
		budget = workspaceViewBudget
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	out := make([]*chatWorkspaceView, len(recs))
	var wg sync.WaitGroup
	for i := range recs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[i] = c.view(ctx, recs[i])
		}()
	}
	wg.Wait()
	return out
}

// view describes one record. ctx carries the request's budget: past it the
// numbers are null.
func (c *workspaceViewCache) view(ctx context.Context, rec room.Workspace) *chatWorkspaceView {
	v := &chatWorkspaceView{Branch: rec.Branch, State: viewState(rec.State)}
	if rec.CommitError != "" {
		v.CommitError = workspaceCommitErrorText
	}
	switch rec.State {
	case room.WorkspaceRemoved:
		merged := true // it was removed because the work was merged (or there was none)
		v.Merged = &merged
		v.CommitError = ""
		return v
	case room.WorkspaceBroken, room.WorkspaceCreating:
		return v
	}
	if sum, ok := c.summary(ctx, rec); ok {
		ahead, files, merged := sum.CommitsAhead, sum.FilesChanged, sum.Merged
		v.CommitsAhead, v.FilesChanged, v.Merged = &ahead, &files, &merged
	}
	return v
}

// summary is the summary of the record's branch; false when git cannot say (or
// the budget ran out).
func (c *workspaceViewCache) summary(ctx context.Context, rec room.Workspace) (worktree.Summary, bool) {
	key := rec.RepoDir + "\x00" + rec.Branch + "\x00" + rec.BaseSHA
	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[string]*list.Element{}
		c.flights = map[string]*viewFlight{}
		c.slots = make(chan struct{}, maxWorkspaceGitJobs)
	}
	var prev viewEntry
	if el, ok := c.entries[key]; ok {
		e := el.Value.(*viewEntry)
		if c.clock().Sub(e.at) < workspaceViewTTL {
			c.order.MoveToFront(el)
			sum, ok := e.sum, e.ok
			c.mu.Unlock()
			return sum, ok
		}
		prev = *e
	}
	if fl, ok := c.flights[key]; ok {
		c.mu.Unlock()
		select {
		case <-fl.done:
			return fl.sum, fl.ok
		case <-ctx.Done():
			return worktree.Summary{}, false
		}
	}
	fl := &viewFlight{done: make(chan struct{})}
	c.flights[key] = fl
	c.mu.Unlock()

	var entry *viewEntry
	defer func() {
		c.mu.Lock()
		delete(c.flights, key)
		if entry != nil {
			c.store(key, entry)
		}
		c.mu.Unlock()
		close(fl.done)
	}()
	entry = c.compute(ctx, rec, key, prev)
	if entry != nil {
		fl.sum, fl.ok = entry.sum, entry.ok
	}
	return fl.sum, fl.ok
}

// store puts the entry in (c.mu held), dropping the least recently used ones.
func (c *workspaceViewCache) store(key string, e *viewEntry) {
	if el, ok := c.entries[key]; ok {
		el.Value = e
		c.order.MoveToFront(el)
		return
	}
	c.entries[key] = c.order.PushFront(e)
	for c.order.Len() > maxCachedWorkspaceViews {
		last := c.order.Back()
		delete(c.entries, last.Value.(*viewEntry).key)
		c.order.Remove(last)
	}
}

// compute does the git work for one key under a job slot. It returns nil when the
// budget ran out (nothing is cached then), and an entry with ok false when git
// failed (cached, so that a broken repository is not asked about on every poll).
func (c *workspaceViewCache) compute(ctx context.Context, rec room.Workspace, key string, prev viewEntry) *viewEntry {
	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	case <-ctx.Done():
		return nil
	}
	if c.hold != nil {
		c.hold(ctx)
	}
	if ctx.Err() != nil {
		return nil
	}
	e := &viewEntry{key: key, at: c.clock()}
	tip, head, err := worktree.BranchHeads(ctx, rec.RepoDir, rec.Branch)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return e
	}
	e.tip, e.head = tip, head
	if prev.ok && prev.tip == tip && prev.head == head {
		e.sum, e.ok = prev.sum, true
		return e
	}
	sum, err := worktree.Summarize(ctx, rec.RepoDir, rec.BaseSHA, tip)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return e
	}
	if c.computed != nil {
		c.computed()
	}
	e.sum, e.ok = sum, true
	return e
}
