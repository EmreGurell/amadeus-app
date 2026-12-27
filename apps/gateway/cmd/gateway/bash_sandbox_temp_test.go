package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"amadeus/internal/gwtemp"
	"amadeus/internal/harness/sandbox"
)

func unusableTmp(t *testing.T) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "notadir")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", file)
}

func configureWithProbe(t *testing.T, mode sandbox.Mode, ok bool) sandbox.Config {
	t.Helper()
	restore := sandbox.SetProbeForTest(func() (bool, string) { return ok, "test" })
	t.Cleanup(restore)
	cfg := sandbox.Config{Mode: mode}
	sandbox.Configure(cfg)
	t.Cleanup(func() { sandbox.Configure(sandbox.Config{Mode: sandbox.Off}) })
	return cfg
}

func TestPrivateTempIsSetUpAndRemovedWithTheCageOff(t *testing.T) {
	base := t.TempDir()
	t.Setenv("TMPDIR", base)
	cfg := configureWithProbe(t, sandbox.Off, false)
	stale := filepath.Join(base, "amadeus-gw-1-old") // pid 1 is alive: left alone
	dead := filepath.Join(base, "amadeus-gw-"+deadPID(t)+"-old")
	for _, d := range []string{stale, dead} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cleanup, err := setupPrivateTemp(cfg)
	if err != nil {
		t.Fatal(err)
	}
	dir := gwtemp.Path()
	if dir == "" {
		t.Fatal("off mode left no private directory")
	}
	if _, err := os.Stat(dead); err == nil {
		t.Error("off mode did not sweep a dead gateway's directory")
	}
	if _, err := os.Stat(stale); err != nil {
		t.Error("a live gateway's directory was swept")
	}
	cleanup()
	if _, err := os.Stat(dir); err == nil {
		t.Error("cleanup left the directory")
	}
}

func TestUnusableTempDirectoryDoesNotStopANonStrictGateway(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode sandbox.Mode
		ok   bool
	}{
		{"off", sandbox.Off, false},
		{"auto with a cage", sandbox.Auto, true},
		{"auto without a cage", sandbox.Auto, false},
		{"strict without a cage", sandbox.Strict, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unusableTmp(t)
			cfg := configureWithProbe(t, tc.mode, tc.ok)
			cleanup, err := setupPrivateTemp(cfg)
			if err != nil {
				t.Fatalf("must start: %v", err)
			}
			cleanup()
		})
	}
}

func TestUnusableTempDirectoryStopsAStrictGatewayThatHasACage(t *testing.T) {
	unusableTmp(t)
	cfg := configureWithProbe(t, sandbox.Strict, true)
	_, err := setupPrivateTemp(cfg)
	if err == nil || !strings.Contains(err.Error(), "private temp directory") {
		t.Fatalf("want a start error, got %v", err)
	}
}

// deadPID is a pid no process has: a child that was started and waited for.
func deadPID(t *testing.T) string {
	t.Helper()
	cmd := exec.Command("/usr/bin/true")
	if err := cmd.Run(); err != nil {
		t.Skipf("cannot start a helper process: %v", err)
	}
	return strconv.Itoa(cmd.Process.Pid)
}
