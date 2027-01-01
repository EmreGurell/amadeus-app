//go:build darwin

package tools

// H5.2e against the real sandbox-exec: an approved unsandboxed command really
// leaves the cage, everything else stays in it, and the mode can change between
// two commands of one gateway.

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/harness/sandbox"
)

func TestUnsandboxedApprovedCommandWritesOutsideTheRootAndDeclinedDoesNot(t *testing.T) {
	e := newSbxEnv(t, "root")
	sandbox.Configure(sandbox.Config{Mode: sandbox.Auto})
	log := &cardLog{}
	e.wd.ConfigureUnsandbox(log.host(true, true))

	outside := filepath.Join(e.home, "approved.txt")
	cmd := "echo yes > " + outside
	// Never tried in the cage: refused, no card, nothing written.
	if res := e.run(t, cmd, "unsandboxed", true); !res.IsError || exists(outside) || len(log.calls) != 0 {
		t.Fatalf("not tried first: %+v, cards %d", res, len(log.calls))
	}
	// Without the parameter the cage holds (and the failure is recorded).
	if res := e.run(t, cmd); !res.IsError || exists(outside) || len(log.calls) != 0 {
		t.Fatalf("no parameter: %+v, cards %d", res, len(log.calls))
	}
	res := e.run(t, cmd, "unsandboxed", true)
	if res.IsError || !exists(outside) {
		t.Fatalf("approved: %+v", res)
	}
	if len(log.calls) != 1 || !strings.Contains(log.summaries[0], "Kafes, izin verilmeyen bir yere erişimi engelledi.") {
		t.Fatalf("cards: %d, want one saying the cage denied: %v", len(log.calls), log.summaries)
	}
	// Once only: the same request again needs a new failure in the cage.
	if res := e.run(t, cmd, "unsandboxed", true); !res.IsError || len(log.calls) != 1 {
		t.Fatalf("second request: %+v, cards %d", res, len(log.calls))
	}
	// A failure of a command that left the cage is not blamed on it and is not
	// a record for another request.
	fail := "echo 'Operation not permitted' >&2; exit 3"
	_ = e.run(t, fail)
	res = e.run(t, fail, "unsandboxed", true)
	if !res.IsError || strings.Contains(res.Output, "[sandbox:") {
		t.Fatalf("a bypassed failure carries the sandbox note: %+v", res)
	}
	if res := e.run(t, fail, "unsandboxed", true); len(log.calls) != 2 || !res.IsError {
		t.Fatalf("a bypassed failure left a record: cards %d", len(log.calls))
	}

	log.calls = nil
	e.wd.ConfigureUnsandbox(log.host(true, false))
	denied := filepath.Join(e.home, "declined.txt")
	_ = e.run(t, "echo no > "+denied)
	if res := e.run(t, "echo no > "+denied, "unsandboxed", true); !res.IsError || exists(denied) || len(log.calls) != 1 {
		t.Fatalf("declined: %+v", res)
	}
}

func TestUnsandboxedBackgroundJobStartsOutsideTheCageAfterTheCard(t *testing.T) {
	e := newSbxEnv(t, "root")
	sandbox.Configure(sandbox.Config{Mode: sandbox.Auto})
	e.wd.ConfigureJobs(JobScope{Manager: NewJobManager(), Session: "sbx"})
	log := &cardLog{}
	e.wd.ConfigureUnsandbox(log.host(true, true))
	outside := filepath.Join(e.home, "bg.txt")
	cmd := "echo bg > " + outside
	_ = e.run(t, cmd) // fails in the cage: the record
	res := e.run(t, cmd, "unsandboxed", true, "run_in_background", true)
	if res.IsError || !strings.Contains(res.Output, "arka plan işi başladı") {
		t.Fatalf("background: %+v", res)
	}
	if len(log.calls) != 1 || !strings.Contains(log.summaries[0], "Arka planda başlar") {
		t.Fatalf("card: %+v", log.summaries)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !exists(outside) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !exists(outside) {
		t.Fatal("the background command never wrote outside the root")
	}
}

// A job that starts in the cage and ends with a non-zero exit is a record too.
func TestBackgroundJobFailingInTheCageLeavesARecord(t *testing.T) {
	e := newSbxEnv(t, "root")
	sandbox.Configure(sandbox.Config{Mode: sandbox.Auto})
	e.wd.ConfigureJobs(JobScope{Manager: NewJobManager(), Session: "sbx"})
	log := &cardLog{}
	e.wd.ConfigureUnsandbox(log.host(true, false))
	outside := filepath.Join(e.home, "bgfail.txt")
	cmd := "echo bg > " + outside
	if res := e.run(t, cmd, "run_in_background", true); res.IsError {
		t.Fatalf("start: %+v", res)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok, _ := e.wd.cageFailures().lookup(cmd, e.wd.Root()); ok {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if denied, ok, _ := e.wd.cageFailures().lookup(cmd, e.wd.Root()); !ok || !denied {
		t.Fatalf("no record (or no denial flag) after the job failed in the cage: %v %v", denied, ok)
	}
	_ = e.run(t, cmd, "unsandboxed", true)
	if len(log.calls) != 1 {
		t.Fatalf("cards: %d, want 1", len(log.calls))
	}
}

func TestTheModeSwitchesBetweenCommandsOfOneGatewayWithoutARestart(t *testing.T) {
	e := newSbxEnv(t, "root")
	// Start off, the way a gateway does by default; the probe ran at start.
	sandbox.Configure(sandbox.Config{Mode: sandbox.Off})
	t.Cleanup(func() { sandbox.Configure(sandbox.Config{}) })
	free := filepath.Join(e.home, "free.txt")
	if res := e.run(t, "echo a > "+free); res.IsError || !exists(free) {
		t.Fatalf("off: %+v", res)
	}
	sandbox.SetMode(sandbox.Auto)
	caged := filepath.Join(e.home, "caged.txt")
	if res := e.run(t, "echo b > "+caged); !res.IsError || exists(caged) {
		t.Fatalf("auto: the cage did not hold: %+v", res)
	}
	sandbox.SetMode(sandbox.Off)
	again := filepath.Join(e.home, "again.txt")
	if res := e.run(t, "echo c > "+again); res.IsError || !exists(again) {
		t.Fatalf("back to off: %+v", res)
	}
}
