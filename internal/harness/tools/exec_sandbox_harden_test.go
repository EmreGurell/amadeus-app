package tools

import (
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"amadeus/internal/gwtemp"
	"amadeus/internal/harness/sandbox"
)

func TestSandboxPolicyCarriesTheGatewaysProtectionAndPrivateDirectory(t *testing.T) {
	fakeHome(t)
	t.Setenv("TMPDIR", t.TempDir())
	t.Cleanup(gwtemp.Cleanup)
	t.Cleanup(func() { sandbox.SetProtection(sandbox.Protection{}) })
	sandbox.SetProtection(sandbox.Protection{Write: []string{"/x/accounts.yaml"}, All: []string{"/x/accounts"}})
	private, err := gwtemp.Dir()
	if err != nil {
		t.Fatal(err)
	}
	w, _ := newTestWorkdir(t)
	p := w.sandboxPolicy(sandbox.KeychainDeny)
	if len(p.ProtectWrite) != 1 || p.ProtectWrite[0] != "/x/accounts.yaml" || len(p.ProtectAll) != 1 || p.ProtectAll[0] != "/x/accounts" {
		t.Errorf("protection not carried: write=%q all=%q", p.ProtectWrite, p.ProtectAll)
	}
	if p.Private != private {
		t.Errorf("Private = %q, want %q", p.Private, private)
	}
}

func TestSandboxPolicyHasNoPrivateDirectoryBeforeTheGatewayMadeOne(t *testing.T) {
	fakeHome(t)
	gwtemp.Cleanup()
	w, _ := newTestWorkdir(t)
	if p := w.sandboxPolicy(sandbox.KeychainDeny); p.Private != "" {
		t.Errorf("a policy must not create the private directory itself, got %q", p.Private)
	}
	_ = filepath.Join
}

func withCage(t *testing.T) {
	t.Helper()
	defer sandbox.SetProbeForTest(func() (bool, string) { return true, "" })()
	sandbox.Configure(sandbox.Config{Mode: sandbox.Auto})
	t.Cleanup(func() { sandbox.Configure(sandbox.Config{}) })
}

var absolutePath = regexp.MustCompile(`(^|[\s"'(,])/[A-Za-z~._-]`)

func TestSandboxNoteNeedsTheKernelsRefusalAndNamesNoPath(t *testing.T) {
	withCage(t)
	w, _ := newTestWorkdir(t)
	_ = w
	note := sandboxNote("touch: /Users/someone/x: " + sandboxDenialMarker)
	if note == "" {
		t.Fatal("a refused write got no note")
	}
	if absolutePath.MatchString(note) {
		t.Errorf("the note names a path: %q", note)
	}
	for _, want := range []string{sandboxDenialMarker, "Do not retry"} {
		if !strings.Contains(note, want) {
			t.Errorf("the note lacks %q: %q", want, note)
		}
	}
	// The word alone is a coincidence: a build log, a grep, a test name.
	for _, out := range []string{"running sandbox tests", "SANDBOX mode on", "sandbox-exec: not found in PATH", ""} {
		if got := sandboxNote(out); got != "" {
			t.Errorf("output %q got a note: %q", out, got)
		}
	}
	sandbox.Configure(sandbox.Config{Mode: sandbox.Off})
	if got := sandboxNote(sandboxDenialMarker); got != "" {
		t.Errorf("with the sandbox off the result must not change: %q", got)
	}
}

func TestSandboxNoteFollowsABackgroundJobsFailure(t *testing.T) {
	withCage(t)
	m := newJobManager(t, JobLimits{})
	w, _ := newTestWorkdir(t)
	scope := JobScope{Manager: m, Session: "note-jobs"}
	j, err := m.reserve(scope.Session, "false")
	if err != nil {
		t.Fatal(err)
	}
	out := newJobOutput(nil, "", 0)
	cmd := exec.Command("/bin/sh", "-c", "echo 'cp: x: "+sandboxDenialMarker+"' >&2; exit 1")
	cmd.Stderr = out
	started := time.Now()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	wait := make(chan error, 1)
	go func() { wait <- cmd.Wait() }()
	m.adopt(j, cmd, out, started, wait)
	_ = w
	<-j.done
	report := jobReport(m, j, "bitti", "yeni çıktı")
	if !strings.Contains(report, "[sandbox:") || absolutePath.MatchString(report[strings.Index(report, "[sandbox:"):]) {
		t.Errorf("the job's report has no (or a path-naming) note: %q", report)
	}
	// A job that failed for another reason gets none.
	j2, _ := m.reserve(scope.Session, "false")
	out2 := newJobOutput(nil, "", 0)
	cmd2 := exec.Command("/bin/sh", "-c", "echo 'test_sandbox failed' >&2; exit 1")
	cmd2.Stderr = out2
	_ = cmd2.Start()
	wait2 := make(chan error, 1)
	go func() { wait2 <- cmd2.Wait() }()
	m.adopt(j2, cmd2, out2, time.Now(), wait2)
	<-j2.done
	if r := jobReport(m, j2, "bitti", "yeni çıktı"); strings.Contains(r, "[sandbox:") {
		t.Errorf("a failure with only the word sandbox got a note: %q", r)
	}
}

// Review round 2: a Monitor that already took the output must not make the
// final report lose the note.
func TestSandboxNoteSurvivesAMonitorThatAlreadyReadTheOutput(t *testing.T) {
	withCage(t)
	m := newJobManager(t, JobLimits{})
	scope := JobScope{Manager: m, Session: "note-consumed"}
	j, err := m.reserve(scope.Session, "slow")
	if err != nil {
		t.Fatal(err)
	}
	out := newJobOutput(nil, "", 0)
	// The marker is written in two pieces on purpose (a pipe may split it), then
	// the job keeps running until the test has read the output.
	cmd := exec.Command("/bin/sh", "-c", "printf 'cp: x: "+sandboxDenialMarker[:9]+"' >&2; sleep 0.1; echo '"+sandboxDenialMarker[9:]+"' >&2; read line; exit 1")
	cmd.Stderr = out
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	wait := make(chan error, 1)
	go func() { wait <- cmd.Wait() }()
	m.adopt(j, cmd, out, time.Now(), wait)
	deadline := time.Now().Add(5 * time.Second)
	for !out.unread() {
		if time.Now().After(deadline) {
			t.Fatal("the job printed nothing")
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(400 * time.Millisecond) // the second piece
	if first := jobReport(m, j, "çalışıyor", "yeni çıktı"); !strings.Contains(first, sandboxDenialMarker) {
		t.Fatalf("the first read lost the output: %q", first)
	}
	_, _ = stdin.Write([]byte("go\n"))
	<-j.done
	final := jobReport(m, j, "bitti", "yeni çıktı")
	if strings.Contains(final, "cp: x:") {
		t.Fatalf("test premise: the output was read already: %q", final)
	}
	if !strings.Contains(final, "[sandbox:") {
		t.Errorf("the final report has no note although the job's output held the denial: %q", final)
	}
}

func TestSandboxStartupWritesNothingNewWhenOff(t *testing.T) {
	sandbox.Configure(sandbox.Config{Mode: sandbox.Off})
	if state, _ := sandbox.Status(); state != sandbox.StateOff {
		t.Fatal("off is not off")
	}
}
