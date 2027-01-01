// Package accountauth orchestrates real CLI login flows (claude auth login,
// codex login --device-auth) so the dashboard can add a new cloud account
// without the user ever touching a terminal (Amadeus#16). Each prints a URL
// (codex also prints a one-time device code) and then blocks until the
// browser-side login completes, exiting 0 on success. Claude's browser side
// ends at a listener on this machine; when the browser is on another one (a
// server's login) the page shows a code instead, and SendCode hands it over. That is
// exactly internal/orchestrator's own "spawn, track status, poll" shape
// (see jobs.go), so JobTable mirrors it rather than inventing a new pattern.
package accountauth

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"amadeus/internal/clipath"
	"amadeus/internal/envfilter"
	"amadeus/internal/providers"
)

// DefaultTimeout is the ceiling for one login attempt - codex's own
// device-auth flow already says "expires in 15 minutes"; this is the same
// cap applied uniformly to claude's flow too (which has no such built-in
// message), and a safety net either way.
const DefaultTimeout = 15 * time.Minute

// Status is one LoginJob's lifecycle state.
type Status string

const (
	StatusRunning   Status = "running"
	StatusDone      Status = "done"
	StatusError     Status = "error"
	StatusCancelled Status = "cancelled"
)

// LoginJob is one tracked login attempt. AuthURL/UserCode populate as soon
// as they're parsed from the subprocess's stdout - the caller doesn't have
// to wait for the whole flow to finish to show the user where to go.
// UserCode stays empty for brand "claude" (its flow has no separate code,
// verified live - the browser completes it automatically via local
// callback).
type LoginJob struct {
	SessionID string
	AccountID string
	Brand     string
	// ConfigDir is the CLAUDE_CONFIG_DIR/CODEX_HOME value the login
	// subprocess ran with - exposed so the caller (dashboard-backend, once
	// it sees Status done) can echo it straight into the account it creates
	// via POST /v1/accounts, no path reconstruction/guessing needed.
	ConfigDir string
	Status    Status
	AuthURL   string
	UserCode  string
	// NeedsCode: the CLI takes the code the sign-in page may show (SendCode).
	NeedsCode    bool
	ErrorMessage string
	// InstallCommand is set when the CLI is not on this computer, or too old:
	// the vendor's own one-line installer, for the user to allow (StartInstall)
	// or to run.
	InstallCommand string
	// Outdated: the CLI is there, but cannot do what Amadeus asks of it.
	Outdated bool
	// Installing: the installer is at work; the login comes after it.
	Installing bool
	StartedAt  time.Time
	UpdatedAt  time.Time
}

// ErrLoginInProgress is returned by Start when another login is already
// running - Amadeus#16 deliberately keeps this to one global in-flight slot,
// no concurrent login flows.
var ErrLoginInProgress = errors.New("accountauth: a login is already in progress")

// ErrNotFound is returned by Cancel when sessionID doesn't match the
// currently tracked job (already finished, or never existed).
var ErrNotFound = errors.New("accountauth: session not found")

// ErrCodeInvalid is returned by SendCode for text that cannot be such a code,
// ErrNoCodeWanted when the login does not wait for one.
var (
	ErrCodeInvalid  = errors.New("accountauth: not a sign-in code")
	ErrNoCodeWanted = errors.New("accountauth: the login does not wait for a code")
)

// CommandBuilder returns the *exec.Cmd for one login attempt. RealCommand is
// the production implementation; tests inject a fake builder that runs a
// real `sh` script printing scripted output - the same "real subprocess,
// fake CLI" pattern internal/router's tests already use (fakeExecutor),
// rather than mocking exec.Cmd itself.
type CommandBuilder func(ctx context.Context, brand, configDir string) (*exec.Cmd, error)

// RealCommand builds the catalog's cloud_cli login invocation (Amadeus#16
// / #27 1d), isolated via the provider's config_env set to configDir.
func RealCommand(ctx context.Context, brand, configDir string) (*exec.Cmd, error) {
	p, ok := providers.Lookup(brand)
	if !ok || p.Kind != providers.KindCloudCLI {
		return nil, fmt.Errorf("accountauth: brand %q has no login flow", brand)
	}
	clipath.Refresh() // the CLI may have been installed since the gateway started
	if version := outdated(ctx, p); version != "" {
		return nil, &OutdatedError{Label: p.Label, Version: version}
	}
	args := p.LoginArgs
	if p.SingleLogin && signedIn(ctx, p) {
		// The computer already has the CLI's login: the job ends at once with
		// it instead of opening the browser again.
		args = statusArgs(p)
	}
	cmd := envfilter.CommandContext(ctx, p.Command, args...)
	cmd.Env = append(envfilter.HelperEnviron(), p.ConfigEnv+"="+configDir)
	return cmd, nil
}

// statusCheckTimeout bounds the question whether the CLI is signed in.
const statusCheckTimeout = 10 * time.Second

func statusArgs(p providers.Provider) []string {
	return append(append([]string(nil), p.LoginArgs...), "--status")
}

func signedIn(ctx context.Context, p providers.Provider) bool {
	ctx, cancel := context.WithTimeout(ctx, statusCheckTimeout)
	defer cancel()
	cmd := envfilter.CommandContext(ctx, p.Command, statusArgs(p)...)
	cmd.Env = envfilter.HelperEnviron()
	return cmd.Run() == nil
}

// JobTable tracks the single in-flight login job, if any. Safe for
// concurrent use.
type JobTable struct {
	build     CommandBuilder
	installer installerBuilder
	timeout   time.Duration

	mu      sync.Mutex
	current *LoginJob
	cancel  context.CancelFunc
	stdin   io.WriteCloser // the running login's input
}

// NewJobTable returns a JobTable that spawns login subprocesses via build
// (pass RealCommand in production). timeout <= 0 uses DefaultTimeout.
func NewJobTable(build CommandBuilder, timeout time.Duration) *JobTable {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	return &JobTable{build: build, installer: installerProcess, timeout: timeout}
}

// ansiRe strips terminal color escape codes before line-parsing - real CLI
// output wraps the URL/code in them (verified live against both claude and
// codex).
var ansiRe = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

var urlRe = regexp.MustCompile(`https://\S+`)

// codeRe matches codex's one-time device code shape, e.g. "93F8-QIDRQ"
// (captured live 2026-08-24).
var codeRe = regexp.MustCompile(`^[A-Z0-9]{4}-[A-Z0-9]{5}$`)

// Start spawns a login subprocess for accountID/brand, isolated via
// configDir, and returns immediately with a sessionID to poll (Get) - the
// subprocess itself keeps running in the background until it exits, times
// out, or is Cancelled. Returns ErrLoginInProgress if another login is
// already running; an unsupported brand or a subprocess that fails to start
// is recorded as an immediately-errored job (sessionID still returned, no
// error) rather than surfaced as a Start error - consistent with
// orchestrator.JobTable.Finish's convention of recording failures on the Job,
// not the call that launched it.
func (t *JobTable) Start(accountID, brand, configDir string) (string, error) {
	return t.start(accountID, brand, configDir, false)
}

// StartInstall is Start, with the vendor's installer run first. Only for a
// user who was shown what will be installed and said yes.
func (t *JobTable) StartInstall(accountID, brand, configDir string) (string, error) {
	return t.start(accountID, brand, configDir, true)
}

func (t *JobTable) start(accountID, brand, configDir string, install bool) (string, error) {
	t.mu.Lock()
	if t.current != nil && t.current.Status == StatusRunning {
		t.mu.Unlock()
		return "", ErrLoginInProgress
	}

	ctx, cancel := context.WithTimeout(context.Background(), t.timeout)
	now := time.Now()
	sessionID := fmt.Sprintf("login-%s-%d", accountID, now.UnixNano())
	job := &LoginJob{SessionID: sessionID, AccountID: accountID, Brand: brand, ConfigDir: configDir, Status: StatusRunning, Installing: install, StartedAt: now, UpdatedAt: now}
	t.current = job
	t.cancel = cancel
	t.stdin = nil
	t.mu.Unlock()

	// Both claude and codex refuse to run at all if their config dir
	// doesn't already exist (verified live 2026-08-24: codex prints
	// "CODEX_HOME points to ..., but that path does not exist" and exits 1
	// immediately, before ever printing a URL) - a fresh account's configDir
	// never exists yet, so this MkdirAll is not optional.
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		cancel()
		t.finish(job, StatusError, fmt.Sprintf("mkdir config dir %s: %v", configDir, err))
		return sessionID, nil
	}

	if install {
		go func() {
			if err := t.install(ctx, brand); err != nil {
				cancel()
				t.offerInstaller(job, false)
				t.finish(job, StatusError, err.Error())
				return
			}
			t.mu.Lock()
			job.Installing = false
			job.UpdatedAt = time.Now()
			t.mu.Unlock()
			t.login(ctx, cancel, job)
		}()
		return sessionID, nil
	}
	t.login(ctx, cancel, job)
	return sessionID, nil
}

// login starts the CLI's own login and follows it in the background.
func (t *JobTable) login(ctx context.Context, cancel context.CancelFunc, job *LoginJob) {
	brand := job.Brand
	cmd, err := t.build(ctx, brand, job.ConfigDir)
	if err != nil {
		cancel()
		if old := (*OutdatedError)(nil); errors.As(err, &old) {
			t.offerInstaller(job, true)
		}
		t.finish(job, StatusError, err.Error())
		return
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		t.finish(job, StatusError, fmt.Sprintf("stdout pipe: %v", err))
		return
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		t.finish(job, StatusError, fmt.Sprintf("stdin pipe: %v", err))
		return
	}
	said := &tail{}
	cmd.Stderr = said
	cmd.WaitDelay = pipeGrace
	if err := cmd.Start(); err != nil {
		cancel()
		if errors.Is(err, exec.ErrNotFound) {
			t.offerInstaller(job, false)
		}
		t.finish(job, StatusError, fmt.Sprintf("start: %v", err))
		return
	}

	t.mu.Lock()
	if t.current == job {
		t.stdin = stdin
	}
	t.mu.Unlock()

	// Wait closes StdoutPipe, so it must not race the scanner: a fast CLI
	// can exit before its buffered URL/code has been consumed. Cancellation
	// closes the reader as well, so a descendant retaining stdout cannot
	// prevent the login timeout from completing.
	stopClose := context.AfterFunc(ctx, func() { _ = stdout.Close() })
	go func() {
		defer cancel()
		defer stopClose()
		t.stream(job, stdout, brand, said)
		t.wait(job, cmd, ctx, said)
	}()
}

func (t *JobTable) offerInstaller(job *LoginJob, outdated bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	job.InstallCommand = installCommand(job.Brand, runtime.GOOS)
	job.Outdated = outdated
}

// stream parses stdout line by line, populating AuthURL (both brands) and
// UserCode (codex only - claude's flow never prints one, verified live) as
// soon as they appear. Never returns an error - a parse miss just means the
// dashboard shows nothing until the next line matches; Wait's exit code is
// still the real success/failure signal.
func (t *JobTable) stream(job *LoginJob, stdout io.Reader, brand string, said *tail) {
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	expectCode := false
	for sc.Scan() {
		line := ansiRe.ReplaceAllString(sc.Text(), "")
		trimmed := strings.TrimSpace(line)
		said.add(trimmed)

		if u := urlRe.FindString(line); u != "" {
			t.mu.Lock()
			job.AuthURL = u
			job.NeedsCode = brand == "claude"
			job.UpdatedAt = time.Now()
			t.mu.Unlock()
		}

		if brand != "codex" {
			continue
		}
		if strings.Contains(trimmed, "Enter this one-time code") {
			expectCode = true
			continue
		}
		if expectCode && codeRe.MatchString(trimmed) {
			t.mu.Lock()
			job.UserCode = trimmed
			job.UpdatedAt = time.Now()
			t.mu.Unlock()
			expectCode = false
		}
	}
}

// wait blocks for the subprocess to exit and records the outcome. A
// context deadline (15-minute timeout) is distinguished from a real exec
// error so the job's ErrorMessage is meaningful either way.
func (t *JobTable) wait(job *LoginJob, cmd *exec.Cmd, ctx context.Context, said *tail) {
	err := cmd.Wait()
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil // it ended well; something it started still holds a pipe
	}
	if ctx.Err() == context.DeadlineExceeded {
		t.finish(job, StatusError, fmt.Sprintf("login timed out after %s", t.timeout))
		return
	}
	if err != nil {
		// Cancel() also causes Wait to return an error (process killed) -
		// finish() no-ops if the job was already moved out of "running" by
		// Cancel, so this doesn't clobber a StatusCancelled with StatusError.
		t.finish(job, StatusError, said.explain(err))
		return
	}
	t.finish(job, StatusDone, "")
}

// finish moves job out of "running" - a no-op if something else (Cancel,
// or a prior call racing in) already did, so the first real outcome wins.
func (t *JobTable) finish(job *LoginJob, status Status, errMsg string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if job.Status != StatusRunning {
		return
	}
	job.Status = status
	job.Installing = false
	job.NeedsCode = false
	job.ErrorMessage = errMsg
	job.UpdatedAt = time.Now()
}

// Get returns a copy of the currently tracked job, if sessionID matches it.
// A finished job stays gettable (its Status is done/error/cancelled) until
// the next Start replaces it - same "poll long after it finished" contract
// as orchestrator.JobTable.Get.
func (t *JobTable) Get(sessionID string) (LoginJob, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.current == nil || t.current.SessionID != sessionID {
		return LoginJob{}, false
	}
	return *t.current, true
}

// signInCodeRe is Claude's code, two parts around a #, on one line: nothing
// else may reach the CLI's input. (It answers half a code only on its terminal.)
var signInCodeRe = regexp.MustCompile(`^[A-Za-z0-9._~%+/=-]{1,1000}#[A-Za-z0-9._~%+/=-]{1,1000}$`)

// SendCode types the code the sign-in page showed into the waiting login. The
// CLI's exit still says whether the login worked. The code is a credential: it
// is kept nowhere and is in no error.
func (t *JobTable) SendCode(sessionID, code string) error {
	code = strings.TrimSpace(code)
	if !signInCodeRe.MatchString(code) {
		return ErrCodeInvalid
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.current == nil || t.current.SessionID != sessionID {
		return ErrNotFound
	}
	if t.current.Status != StatusRunning || !t.current.NeedsCode || t.stdin == nil {
		return ErrNoCodeWanted
	}
	// One short line fits the pipe's buffer, so this does not block.
	if _, err := io.WriteString(t.stdin, code+"\n"); err != nil {
		return ErrNoCodeWanted
	}
	t.current.UpdatedAt = time.Now()
	return nil
}

// Cancel kills the in-flight subprocess for sessionID (via its context, so
// the whole process tree started by exec.CommandContext dies) and marks the
// job cancelled. Returns ErrNotFound if sessionID isn't the currently
// tracked job, or nil (no-op) if it already finished on its own.
func (t *JobTable) Cancel(sessionID string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.current == nil || t.current.SessionID != sessionID {
		return ErrNotFound
	}
	if t.current.Status != StatusRunning {
		return nil
	}
	t.cancel()
	t.current.Status = StatusCancelled
	t.current.NeedsCode = false
	t.current.Installing = false
	t.current.UpdatedAt = time.Now()
	return nil
}
