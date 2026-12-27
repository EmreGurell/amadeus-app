package tools

import (
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"
)

// Background jobs (H2.4): a Bash command started with run_in_background, or
// a foreground command that outlived its timeout_ms, keeps running here
// instead of being killed. The model follows it with Monitor and ends it with
// TaskStop.
//
// The manager lives as long as the process (gateway, `amadeus chat`) and is
// shared by every session; each job belongs to exactly one session id, and a
// session sees, reads and stops only its own. Nothing survives a restart:
// Close kills every running job, and a job id from before the restart is
// simply unknown (its output file stays in the spill directory).
//
// There is no notification when a job ends - the model has to look (Monitor).
// Waking a session up on its own is H2.8's queue, not this.

// Limits. Each is a fixed number on purpose (a model cannot raise it) and
// each is replaceable in tests through JobLimits.
const (
	// JobMaxRunningPerSession: a session that needs more than eight things
	// running at once (dev server, watcher, a few test shards) has lost track
	// of them; the ninth start is refused and the model is told to stop one.
	JobMaxRunningPerSession = 8
	// JobMaxRunningTotal bounds the whole process: every job is a process
	// group, two pipes and a goroutine, and a gateway serves many sessions.
	JobMaxRunningTotal = 32
	// JobMaxLifetime ends a job nobody stopped. A dev server forgotten in a
	// chat must not run for weeks; a day covers any real build or test run.
	JobMaxLifetime = 24 * time.Hour
	// JobFinishedRetention / JobFinishedPerSession / JobFinishedTotal bound
	// how long a finished job's record (status, unread output) stays readable.
	// An hour is enough to read a result; twenty per session is more than any
	// turn lists; the process-wide cap keeps many idle sessions from holding
	// memory (each record keeps up to ~2 x bashMaxChars of output).
	JobFinishedRetention  = time.Hour
	JobFinishedPerSession = 20
	JobFinishedTotal      = 256
	// JobStopGrace is how long TaskStop, StopSession and the lifetime limit
	// wait after SIGTERM before SIGKILL: long enough for a server to flush and
	// exit cleanly, short enough that a tool call does not hang.
	JobStopGrace = 5 * time.Second
	// JobShutdownGrace is the same wait when the process itself is going away
	// (Close: gateway shutdown, `amadeus chat` exiting). Shorter on purpose:
	// the desktop app sends the gateway SIGTERM and SIGKILL two seconds later
	// (src-tauri services.rs SHUTDOWN_WAIT). Jobs run in their own process
	// groups, so the gateway's SIGKILL does not reach them; SIGTERM at once
	// and SIGKILL after one second ends them inside that window.
	JobShutdownGrace = time.Second
)

// JobLimits are the manager's limits; zero fields take the constants above.
type JobLimits struct {
	RunningPerSession  int
	RunningTotal       int
	MaxLifetime        time.Duration
	FinishedRetention  time.Duration
	FinishedPerSession int
	FinishedTotal      int
	StopGrace          time.Duration
	ShutdownGrace      time.Duration
}

func (l JobLimits) withDefaults() JobLimits {
	if l.RunningPerSession <= 0 {
		l.RunningPerSession = JobMaxRunningPerSession
	}
	if l.RunningTotal <= 0 {
		l.RunningTotal = JobMaxRunningTotal
	}
	if l.MaxLifetime <= 0 {
		l.MaxLifetime = JobMaxLifetime
	}
	if l.FinishedRetention <= 0 {
		l.FinishedRetention = JobFinishedRetention
	}
	if l.FinishedPerSession <= 0 {
		l.FinishedPerSession = JobFinishedPerSession
	}
	if l.FinishedTotal <= 0 {
		l.FinishedTotal = JobFinishedTotal
	}
	if l.StopGrace <= 0 {
		l.StopGrace = JobStopGrace
	}
	if l.ShutdownGrace <= 0 {
		l.ShutdownGrace = JobShutdownGrace
	}
	return l
}

// JobManager owns every background job of the process.
type JobManager struct {
	limits JobLimits
	// now is the clock record retention is judged by (tests move it
	// forward). Start, end and elapsed times are always the real clock.
	now func() time.Time

	mu     sync.Mutex
	jobs   map[string]*job
	closed bool
	// closing is closed once the first Close has stopped every job it saw;
	// a later Close waits on it instead of signalling again.
	closing chan struct{}

	// beforeAdopt, when set, runs in a timeout handoff between reserving the
	// job and adopting the process (tests: a Close landing in that window).
	beforeAdopt func()
}

// NewJobManager returns a manager with the default limits.
func NewJobManager() *JobManager { return NewJobManagerWithLimits(JobLimits{}) }

// NewJobManagerWithLimits returns a manager with limits (tests).
func NewJobManagerWithLimits(limits JobLimits) *JobManager {
	return &JobManager{limits: limits.withDefaults(), now: time.Now, jobs: make(map[string]*job)}
}

// JobScope is one session's view of the manager. The zero value (no
// manager) means background jobs are off for the session.
type JobScope struct {
	Manager *JobManager
	// Session is the key the session's jobs are filed under: the session id,
	// or a random one for a session without an id (it can share nothing).
	Session string
}

// Enabled reports whether the session can run background jobs.
func (s JobScope) Enabled() bool { return s.Manager != nil }

// ConfigureJobs gives this session's Bash a background job manager (H2.4).
// Gateway-side configuration, never model input.
func (w *Workdir) ConfigureJobs(scope JobScope) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.jobs = scope
}

// Jobs returns the session's job scope (zero when background jobs are off).
func (w *Workdir) Jobs() JobScope {
	if w == nil {
		return JobScope{}
	}
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.jobs
}

type jobState int

const (
	jobRunning jobState = iota
	jobExited
	jobStopped
	jobLifetime
	jobShutdown
)

// stopReason is why the manager ended a job itself.
type stopReason int

const (
	stopNone stopReason = iota
	stopTaskStop
	stopLifetime
	stopShutdown
)

type job struct {
	id      string
	session string
	command string
	started time.Time
	cmd     *exec.Cmd
	out     *jobOutput
	// done is closed once the process has exited, its pipes are drained and
	// the output file is closed.
	done     chan struct{}
	lifetime *time.Timer

	mu       sync.Mutex
	state    jobState
	exitCode int
	signaled bool
	waitErr  error
	ended    time.Time
	stopping stopReason
}

var (
	errJobsClosed       = errors.New("arka plan işleri kapanıyor (gateway ya da oturum kapanıyor)")
	errJobSessionFull   = errors.New("oturum sınırı")
	errJobProcessFull   = errors.New("süreç sınırı")
	errJobNotFound      = errors.New("iş yok")
	errJobInvalidStatus = errors.New("iş durumu geçersiz")
)

// jobLimitError tells the model which limit is full and what to do.
func (m *JobManager) jobLimitError(err error) string {
	switch {
	case errors.Is(err, errJobSessionFull):
		return fmt.Sprintf("bu oturumda aynı anda en çok %d arka plan işi çalışabilir; Monitor ile bak, gereksiz olanı TaskStop ile durdur", m.limits.RunningPerSession)
	case errors.Is(err, errJobProcessFull):
		return fmt.Sprintf("gateway genelinde aynı anda en çok %d arka plan işi çalışabilir; biri bitince yeniden dene ya da kendi işlerinden birini TaskStop ile durdur", m.limits.RunningTotal)
	default:
		return err.Error()
	}
}

// reserve checks the running limits for session and inserts a placeholder
// job under a fresh id, so two concurrent starts cannot both take the last
// slot. The caller fills the job in (adopt) or releases it (cancelReserve).
func (m *JobManager) reserve(session, command string) (*job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, errJobsClosed
	}
	m.pruneLocked()
	running, sessionRunning := 0, 0
	for _, j := range m.jobs {
		if j.isRunning() {
			running++
			if j.session == session {
				sessionRunning++
			}
		}
	}
	if sessionRunning >= m.limits.RunningPerSession {
		return nil, errJobSessionFull
	}
	if running >= m.limits.RunningTotal {
		return nil, errJobProcessFull
	}
	id := newJobID()
	for m.jobs[id] != nil {
		id = newJobID()
	}
	j := &job{id: id, session: session, command: command, done: make(chan struct{})}
	m.jobs[id] = j
	return j, nil
}

func (m *JobManager) cancelReserve(j *job) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.jobs, j.id)
}

// newJobID is "bg-" and six random hex digits. Random, not a counter: after
// a restart "bg-1" would name a different job than the model remembers.
func newJobID() string { return "bg-" + randomHex(3) }

// adopt makes j the owner of a started process: wait is the channel the
// process's Wait result arrives on (exactly once). From here on the job ends
// only by itself, TaskStop, the lifetime limit or Close.
func (m *JobManager) adopt(j *job, cmd *exec.Cmd, out *jobOutput, started time.Time, wait <-chan error) {
	m.mu.Lock()
	j.cmd, j.out, j.started = cmd, out, started
	closed := m.closed
	m.mu.Unlock()
	// Close ran between reserve and here and could not see this job: it is
	// stopped at once (below, after the waiter runs) instead of outliving the
	// process.
	defer func() {
		if closed {
			m.stop(j, stopShutdown, m.limits.ShutdownGrace)
		}
	}()
	j.lifetime = time.AfterFunc(m.limits.MaxLifetime-time.Since(started), func() {
		m.stop(j, stopLifetime, m.limits.StopGrace)
	})
	go func() {
		err := <-wait
		j.lifetime.Stop()
		if errors.Is(err, exec.ErrWaitDelay) {
			// The shell exited; a child it left behind held the pipe
			// (Bash's WaitDelay case). The job's own result is the shell's.
			err = nil
		}
		out.finish()
		j.mu.Lock()
		j.ended = time.Now()
		j.waitErr = err
		j.exitCode = 0
		if cmd.ProcessState != nil {
			j.exitCode = cmd.ProcessState.ExitCode()
			j.signaled = j.exitCode < 0
		}
		switch j.stopping {
		case stopTaskStop:
			j.state = jobStopped
		case stopLifetime:
			j.state = jobLifetime
		case stopShutdown:
			j.state = jobShutdown
		default:
			j.state = jobExited
		}
		failed := j.state == jobExited && !j.signaled && j.exitCode != 0
		j.mu.Unlock()
		if failed && out.onCageFail != nil {
			out.onCageFail(out.sawDenial())
		}
		close(j.done)
	}()
}

// stop ends a running job: SIGTERM to its process group, then - once the job
// is done or grace has passed, whichever comes first - SIGKILL to the group,
// always. Returns once the job is done; bounded by grace plus Bash's
// WaitDelay (after SIGKILL the pipes close at once, unless a process left
// the group and holds them, which WaitDelay cuts off). A job that already
// finished is left as it is.
//
// Why SIGKILL also after the job is done: the shell usually dies on SIGTERM
// at once, while a child that ignores SIGTERM keeps the output pipe open;
// Wait then returns after WaitDelay and done closes long before grace runs
// out. Without the final SIGKILL TaskStop (and Close, and the lifetime
// limit) reported the job stopped while that child lived on.
//
// Why that SIGKILL cannot hit an unrelated process although the shell, the
// group's leader, has been reaped by then: a process group id stays taken
// while any member of the group lives, so as long as the surviving child
// exists, -pgid names exactly this group. When the group is empty the call
// fails with ESRCH and nothing is signalled. For the id to name someone
// else's group within these few seconds, the PID space would have to wrap
// all the way round and the new owner become a group leader in between.
// The signal goes to the group only (killStoppedGroup): never the
// cmd.Process.Signal fallback, whose target is the reaped leader.
//
// A job that ends by itself is never signalled (behavior list item 9): only
// a stop the manager started sends anything, and it starts while the job is
// still running.
func (m *JobManager) stop(j *job, reason stopReason, grace time.Duration) {
	j.mu.Lock()
	if j.state != jobRunning {
		j.mu.Unlock()
		return
	}
	if j.stopping == stopNone {
		j.stopping = reason
	}
	j.mu.Unlock()

	_ = terminateProcessGroup(j.cmd)
	timer := time.NewTimer(grace)
	select {
	case <-j.done:
	case <-timer.C:
	}
	timer.Stop()
	_ = killStoppedGroup(j.cmd)
	<-j.done
}

// get returns session's job id, or errJobNotFound - also for another
// session's job, so an id from elsewhere reveals nothing.
func (m *JobManager) get(session, id string) (*job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneLocked()
	j := m.jobs[id]
	if j == nil || j.session != session || j.cmd == nil {
		return nil, errJobNotFound
	}
	return j, nil
}

// list returns session's jobs, oldest first.
func (m *JobManager) list(session string) []*job {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneLocked()
	var out []*job
	for _, j := range m.jobs {
		if j.session == session && j.cmd != nil {
			out = append(out, j)
		}
	}
	sort.Slice(out, func(a, b int) bool {
		if !out[a].started.Equal(out[b].started) {
			return out[a].started.Before(out[b].started)
		}
		return out[a].id < out[b].id
	})
	return out
}

// pruneLocked drops finished records past retention, past the per-session
// count and past the process-wide count (oldest end first).
func (m *JobManager) pruneLocked() {
	now := m.now()
	type ended struct {
		j  *job
		at time.Time
	}
	var finished []ended
	for id, j := range m.jobs {
		at, ok := j.endedAt()
		if !ok {
			continue
		}
		if now.Sub(at) >= m.limits.FinishedRetention {
			delete(m.jobs, id)
			continue
		}
		finished = append(finished, ended{j, at})
	}
	// Newest first: a record survives while it is among its session's
	// newest FinishedPerSession and the process's newest FinishedTotal.
	sort.Slice(finished, func(a, b int) bool {
		if !finished[a].at.Equal(finished[b].at) {
			return finished[a].at.After(finished[b].at)
		}
		return finished[a].j.id > finished[b].j.id
	})
	perSession := map[string]int{}
	kept := 0
	for _, f := range finished {
		perSession[f.j.session]++
		if perSession[f.j.session] > m.limits.FinishedPerSession || kept >= m.limits.FinishedTotal {
			delete(m.jobs, f.j.id)
			continue
		}
		kept++
	}
}

// Close kills every running job (SIGTERM, ShutdownGrace, SIGKILL; in
// parallel) and refuses new ones from the moment it is called. Called when
// the gateway shuts down and when `amadeus chat` exits. Safe to call more
// than once and on a nil manager: a second call signals nothing and returns
// once the first one has finished.
func (m *JobManager) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.closing != nil {
		closing := m.closing
		m.mu.Unlock()
		<-closing
		return
	}
	m.closed = true
	m.closing = make(chan struct{})
	defer close(m.closing)
	var running []*job
	for _, j := range m.jobs {
		if j.cmd != nil && j.isRunning() {
			running = append(running, j)
		}
	}
	m.mu.Unlock()
	var wg sync.WaitGroup
	for _, j := range running {
		wg.Add(1)
		go func(j *job) {
			defer wg.Done()
			m.stop(j, stopShutdown, m.limits.ShutdownGrace)
		}(j)
	}
	wg.Wait()
}

// StopSession kills every running job of one session - the hook for a
// session that is deleted for good. Not called when a bridge turn ends: a
// turn ending is exactly when a background job must keep running.
func (m *JobManager) StopSession(session string) {
	if m == nil {
		return
	}
	var running []*job
	m.mu.Lock()
	for _, j := range m.jobs {
		if j.session == session && j.cmd != nil && j.isRunning() {
			running = append(running, j)
		}
	}
	m.mu.Unlock()
	var wg sync.WaitGroup
	for _, j := range running {
		wg.Add(1)
		go func(j *job) {
			defer wg.Done()
			m.stop(j, stopTaskStop, m.limits.StopGrace)
		}(j)
	}
	wg.Wait()
}

// Running reports how many jobs are running (diagnostics, tests).
func (m *JobManager) Running() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, j := range m.jobs {
		if j.isRunning() {
			n++
		}
	}
	return n
}

func (j *job) isRunning() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.state == jobRunning
}

func (j *job) endedAt() (time.Time, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.ended, j.state != jobRunning
}

// jobSnapshot is a consistent copy of a job's status.
type jobSnapshot struct {
	state    jobState
	exitCode int
	signaled bool
	waitErr  error
	elapsed  time.Duration
}

func (j *job) snapshot() jobSnapshot {
	now := time.Now()
	j.mu.Lock()
	defer j.mu.Unlock()
	s := jobSnapshot{state: j.state, exitCode: j.exitCode, signaled: j.signaled, waitErr: j.waitErr}
	if j.state == jobRunning {
		s.elapsed = now.Sub(j.started)
	} else {
		s.elapsed = j.ended.Sub(j.started)
	}
	return s
}

// statusText is the one-phrase status the first line of every Monitor and
// TaskStop result starts with.
func (s jobSnapshot) statusText(limits JobLimits) string {
	d := roundElapsed(s.elapsed)
	switch s.state {
	case jobRunning:
		return fmt.Sprintf("çalışıyor (%s)", d)
	case jobStopped:
		return fmt.Sprintf("durduruldu (TaskStop, %s çalıştı)", d)
	case jobLifetime:
		return fmt.Sprintf("ömür sınırı (%s) dolduğu için öldürüldü", limits.MaxLifetime)
	case jobShutdown:
		return fmt.Sprintf("kapanışta öldürüldü (%s çalıştı)", d)
	case jobExited:
		switch {
		case s.waitErr != nil && !isExitError(s.waitErr):
			return fmt.Sprintf("bitti, beklenirken hata: %v (%s)", s.waitErr, d)
		case s.signaled:
			return fmt.Sprintf("bitti, bir sinyalle sonlandı (%s)", d)
		default:
			return fmt.Sprintf("bitti, çıkış kodu %d (%s)", s.exitCode, d)
		}
	}
	return errJobInvalidStatus.Error()
}

func isExitError(err error) bool {
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr)
}

func roundElapsed(d time.Duration) time.Duration {
	if d < time.Second {
		return d.Round(time.Millisecond)
	}
	return d.Round(time.Second)
}

// shortCommand is the command as one line of at most 80 runes, for lists.
func shortCommand(command string) string {
	line := strings.Join(strings.Fields(command), " ")
	r := []rune(line)
	if len(r) > 80 {
		return string(r[:79]) + "…"
	}
	return line
}
