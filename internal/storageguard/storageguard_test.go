package storageguard

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

var errPerm = &fs.PathError{Op: "open", Path: "x", Err: fs.ErrPermission}

func scripted(results ...error) (Probe, *int) {
	n := 0
	return func() error {
		r := results[min(n, len(results)-1)]
		n++
		return r
	}, &n
}

func TestTwoConsecutivePermissionFailuresBlock(t *testing.T) {
	probe, _ := scripted(errPerm, errPerm)
	m := New(probe, 0, nil)
	m.Check()
	if m.Blocked() {
		t.Fatal("one failure must not block")
	}
	m.Check()
	if !m.Blocked() {
		t.Fatal("two failures in a row must block")
	}
}

func TestSuccessBetweenFailuresResetsTheCount(t *testing.T) {
	probe, _ := scripted(errPerm, nil, errPerm, nil)
	m := New(probe, 0, nil)
	for i := 0; i < 4; i++ {
		m.Check()
		if m.Blocked() {
			t.Fatalf("blocked at probe %d", i)
		}
	}
}

func TestOneSuccessRecovers(t *testing.T) {
	probe, _ := scripted(errPerm, errPerm, nil)
	var logs []string
	m := New(probe, 0, func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) })
	m.Check()
	m.Check()
	m.Check()
	if m.Blocked() {
		t.Fatal("one success must reopen")
	}
	if len(logs) != 2 {
		t.Fatalf("want one log line for the cut and one for the recovery, got %v", logs)
	}
}

func TestOtherErrorsAreNotABlock(t *testing.T) {
	for _, err := range []error{
		errors.New("no space left on device"),
		&fs.PathError{Op: "open", Path: "x", Err: fs.ErrNotExist},
	} {
		probe, _ := scripted(err)
		m := New(probe, 0, nil)
		for i := 0; i < 5; i++ {
			m.Check()
		}
		if m.Blocked() {
			t.Fatalf("%v must not count as blocked", err)
		}
	}
}

func TestNilMonitorIsNotBlocked(t *testing.T) {
	var m *Monitor
	if m.Blocked() {
		t.Fatal("nil monitor blocked")
	}
}

func TestRunStopsWithContextAndDoesNotOverlap(t *testing.T) {
	release := make(chan struct{})
	var mu sync.Mutex
	calls := 0
	probe := func() error {
		mu.Lock()
		calls++
		mu.Unlock()
		<-release
		return nil
	}
	m := New(probe, 5*time.Millisecond, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.Run(ctx); close(done) }()
	time.Sleep(60 * time.Millisecond)
	mu.Lock()
	got := calls
	mu.Unlock()
	if got != 1 {
		t.Fatalf("a hung probe must not be joined by another, calls = %d", got)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not stop with its context")
	}
	close(release)
}

func TestDirProbeOnAHealthyDirLeavesNothingBehind(t *testing.T) {
	dir := t.TempDir()
	if err := DirProbe(dir)(); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatalf("probe left %d entries", len(entries))
	}
}

func TestDirProbeMissingDirIsNotAPermissionError(t *testing.T) {
	err := DirProbe(filepath.Join(t.TempDir(), "nope"))()
	if err == nil || errors.Is(err, fs.ErrPermission) {
		t.Fatalf("want a not-exist error, got %v", err)
	}
}

func TestDirProbeSeesAChmodedDirAsPermission(t *testing.T) {
	if os.Geteuid() == 0 || runtime.GOOS == "windows" {
		t.Skip("chmod does not stop root")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if err := DirProbe(dir)(); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("want permission error, got %v", err)
	}
}
