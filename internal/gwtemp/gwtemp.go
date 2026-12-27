// Package gwtemp is the gateway's own scratch directory. Everything the gateway
// writes to a temporary place for its child processes (the bridge's MCP
// configuration, the Codex MCP environment files, identity directories, the
// sandbox profile) goes into one private directory, $TMPDIR/amadeus-gw-<pid>-<random>,
// mode 0700. The Bash sandbox lets commands write to $TMPDIR; it closes this
// one directory to reads and writes (H5.2b), so a command cannot read the
// bridge's configuration or plant a file where the gateway will look.
//
// A test fails on a new os.CreateTemp("", ...), os.MkdirTemp("", ...) or
// os.TempDir() in the gateway's code that is not classified (see lock_test.go).
package gwtemp

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

const (
	prefix = "amadeus-gw-"
	// Prefix is the name every private directory starts with, for the sandbox
	// profile that closes the siblings too.
	Prefix   = prefix
	lockName = ".lock"
)

var (
	mu       sync.Mutex
	dir      string
	lockFile *os.File // held for the life of dir; the OS drops it if we die
	// fallback: Init could not make the private directory, so Dir answers with
	// the system temp directory (the gateway still starts).
	fallback bool
)

// Dir returns the private directory, creating it on first use. A directory that
// was removed, or that sits under a temp directory the process no longer uses
// (tests move TMPDIR), is replaced. After a non-strict Init that could not make
// the directory it returns the system temp directory instead.
func Dir() (string, error) {
	mu.Lock()
	defer mu.Unlock()
	if fallback {
		return os.TempDir(), nil
	}
	return ensure()
}

// Private is Dir for a caller that must not fall back: where the gateway has no
// private directory of its own it fails instead of answering with the shared
// system directory.
func Private() (string, error) {
	mu.Lock()
	defer mu.Unlock()
	if fallback {
		return "", errors.New("gwtemp: no private directory")
	}
	return ensure()
}

// ensure is Dir with mu held.
func ensure() (string, error) {
	base := os.TempDir()
	if dir != "" {
		if info, err := os.Stat(dir); err == nil && info.IsDir() && sameDir(filepath.Dir(dir), base) {
			return dir, nil
		}
		release()
	}
	d, err := os.MkdirTemp(base, prefix+strconv.Itoa(os.Getpid())+"-")
	if err != nil {
		return "", fmt.Errorf("gwtemp: %w", err)
	}
	// MkdirTemp makes 0700; say so anyway, the contents are credentials.
	if err := os.Chmod(d, 0o700); err != nil {
		_ = os.Remove(d)
		return "", fmt.Errorf("gwtemp: %w", err)
	}
	// The lock file says "this directory's owner is running".
	f, err := os.OpenFile(filepath.Join(d, lockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err == nil {
		if err = tryLock(f); err != nil {
			_ = f.Close()
		}
	}
	if err != nil {
		_ = os.RemoveAll(d)
		return "", fmt.Errorf("gwtemp: %w", err)
	}
	dir, lockFile = d, f
	return dir, nil
}

// release forgets the current directory and drops its lock (mu held).
func release() {
	if lockFile != nil {
		_ = lockFile.Close()
		lockFile = nil
	}
	dir = ""
}

func sameDir(a, b string) bool {
	if a == b {
		return true
	}
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && ra == rb
}

// Path returns the directory if it exists now, "" otherwise. It never creates.
func Path() string {
	mu.Lock()
	defer mu.Unlock()
	if dir == "" {
		return ""
	}
	if _, err := os.Stat(dir); err != nil {
		return ""
	}
	return dir
}

// Init sets the directory up at gateway start, in every sandbox mode (the
// directory is there whether or not the cage is), and removes those a dead
// gateway left behind (a crash or a kill skips Cleanup).
//
// When the directory cannot be made (an unwritable or over-long $TMPDIR) the
// gateway must still start: Init logs one line and Dir answers with the system
// temp directory from then on. Only strict is an error: strict means the cage
// is on, and a scratch file outside the private directory would be unprotected.
func Init(strict bool) (string, error) {
	mu.Lock()
	defer mu.Unlock()
	fallback = false
	d, err := ensure()
	if err != nil {
		if strict {
			return "", err
		}
		fallback = true
		log.Printf("gateway: private temp directory unavailable (%s); scratch files use the system temp directory", reason(err))
		sweep(os.TempDir())
		return "", nil
	}
	sweep(filepath.Dir(d))
	return d, nil
}

// reason is the error without the paths in it.
func reason(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

// Cleanup removes the directory; call it on a clean shutdown.
func Cleanup() {
	mu.Lock()
	defer mu.Unlock()
	if dir != "" {
		_ = os.RemoveAll(dir)
	}
	release()
	fallback = false
}

// sweep removes amadeus-gw-<pid>-* directories whose gateway is gone. A held
// lock means the owner runs: that directory is never touched. Without a lock
// file (an older gateway, or one between mkdir and lock) the process id decides.
// A name that does not parse is left alone.
func sweep(base string) {
	entries, err := os.ReadDir(base)
	if err != nil {
		return
	}
	for _, e := range entries {
		rest, ok := strings.CutPrefix(e.Name(), prefix)
		if !ok || !e.IsDir() {
			continue
		}
		pidText, _, ok := strings.Cut(rest, "-")
		if !ok {
			continue
		}
		pid, err := strconv.Atoi(pidText)
		if err != nil || pid <= 0 {
			continue
		}
		full := filepath.Join(base, e.Name())
		if full == dir {
			continue
		}
		if !ownerGone(full, pid) {
			continue
		}
		_ = os.RemoveAll(full)
	}
}

// ownerGone decides from the lock when there is one, from the pid otherwise.
func ownerGone(d string, pid int) bool {
	if lockSupported {
		f, err := os.OpenFile(filepath.Join(d, lockName), os.O_RDWR, 0)
		if err == nil {
			defer f.Close()
			return tryLock(f) == nil
		}
	}
	return !alive(pid)
}

// alive reports whether a process with this pid may exist. Where signal 0 is
// not supported (Windows) every process counts as alive: nothing is swept.
func alive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return true
	}
	err = p.Signal(syscall.Signal(0))
	if err == nil {
		return true
	}
	return err != syscall.ESRCH && !strings.Contains(err.Error(), "process already finished")
}
