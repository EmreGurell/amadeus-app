package gwtemp

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The helper process of TestTwoGatewaysDoNotDisturbEachOther: it plays a second
// gateway. It is the test binary started again with GWTEMP_HELPER set.
func TestMain(m *testing.M) {
	if os.Getenv("GWTEMP_HELPER") == "1" {
		d, err := Init(false)
		if err != nil {
			os.Stderr.WriteString(err.Error() + "\n")
			os.Exit(2)
		}
		os.Stdout.WriteString(d + "\n")
		// Wait for the parent to close our stdin, then shut down cleanly.
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		Cleanup()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestInitFallsBackToTheSystemTempDirectoryWhenTheDirectoryCannotBeMade(t *testing.T) {
	// A TMPDIR that is a file: nothing can be created under it.
	file := filepath.Join(t.TempDir(), "notadir")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", file)
	t.Cleanup(Cleanup)

	d, err := Init(false)
	if err != nil {
		t.Fatalf("a non-strict start must not fail: %v", err)
	}
	if d != "" || Path() != "" {
		t.Errorf("no private directory expected, got %q / %q", d, Path())
	}
	got, err := Dir()
	if err != nil || got != os.TempDir() {
		t.Errorf("Dir() should fall back to the system temp directory %q, got %q (%v)", os.TempDir(), got, err)
	}
}

func TestStrictInitFailsWhenTheDirectoryCannotBeMade(t *testing.T) {
	file := filepath.Join(t.TempDir(), "notadir")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", file)
	t.Cleanup(Cleanup)
	if _, err := Init(true); err == nil {
		t.Fatal("strict Init must fail: an unprotected scratch file is not acceptable")
	}
}

func TestInitFallsBackWhenTheTempPathIsTooLong(t *testing.T) {
	base := t.TempDir()
	long := base
	for len(long) < 2000 {
		long = filepath.Join(long, strings.Repeat("d", 200))
	}
	t.Setenv("TMPDIR", long)
	t.Cleanup(Cleanup)
	if _, err := Init(false); err != nil {
		t.Fatalf("an over-long TMPDIR must not stop the gateway: %v", err)
	}
	// Dir falls back to the shared directory; Private refuses instead.
	if d, err := Dir(); err != nil || d == "" {
		t.Fatalf("Dir after the fallback: %q, %v", d, err)
	}
	if d, err := Private(); err == nil {
		t.Fatalf("Private answered %q without a private directory", d)
	}
}

func TestInitSweepsByLockEvenWhenTheProcessIdWasReused(t *testing.T) {
	base := t.TempDir()
	t.Setenv("TMPDIR", base)
	t.Cleanup(Cleanup)
	// A directory named after a LIVE pid (ours) but whose lock nobody holds: the
	// gateway that made it is gone and the pid was reused.
	stale := filepath.Join(base, "amadeus-gw-"+strconv.Itoa(os.Getppid())+"-stale")
	if err := os.Mkdir(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stale, lockName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Init(false); err != nil {
		t.Fatal(err)
	}
	if exists(stale) {
		t.Error("a directory whose lock is free survived the sweep")
	}
}

func TestInitLeavesADirectoryWhoseLockIsHeld(t *testing.T) {
	base := t.TempDir()
	t.Setenv("TMPDIR", base)
	t.Cleanup(Cleanup)
	other := filepath.Join(base, "amadeus-gw-"+strconv.Itoa(deadPID(t))+"-held")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	// The pid is dead but the lock is held (by this test): it is not ours to remove.
	f, err := os.OpenFile(filepath.Join(other, lockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := tryLock(f); err != nil {
		t.Fatal(err)
	}
	if _, err := Init(false); err != nil {
		t.Fatal(err)
	}
	if !exists(other) {
		t.Error("the directory of a gateway that holds its lock was removed")
	}
}

func TestTwoGatewaysDoNotDisturbEachOther(t *testing.T) {
	base := t.TempDir()
	t.Setenv("TMPDIR", base)
	t.Cleanup(Cleanup)

	cmd := exec.Command(os.Args[0], "-test.run=NONE")
	cmd.Env = append(os.Environ(), "GWTEMP_HELPER=1", "TMPDIR="+base)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start a second gateway process: %v", err)
	}
	waited := false
	defer func() {
		if !waited {
			_ = in.Close()
			_ = cmd.Wait()
		}
	}()
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatalf("the second gateway printed nothing: %v", err)
	}
	theirs := strings.TrimSpace(line)
	if !exists(theirs) {
		t.Fatalf("the second gateway's directory %q is missing", theirs)
	}

	mine, err := Init(false)
	if err != nil {
		t.Fatal(err)
	}
	if mine == theirs {
		t.Fatal("two gateways got the same directory")
	}
	if !exists(theirs) {
		t.Error("starting a gateway removed another running gateway's directory")
	}
	Cleanup()
	if exists(mine) {
		t.Error("Cleanup left this gateway's own directory")
	}
	if !exists(theirs) {
		t.Error("shutting a gateway down removed another running gateway's directory")
	}

	_ = in.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("the second gateway: %v", err)
	}
	waited = true
	if exists(theirs) {
		t.Error("a clean shutdown left the directory")
	}
}
