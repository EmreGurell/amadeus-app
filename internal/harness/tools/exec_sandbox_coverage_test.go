package tools

import (
	"runtime"
	"testing"

	"amadeus/internal/harness/sandbox"
)

// The Bash sandbox's acceptance tests (exec_sandbox_*_darwin_test.go) are built
// only on darwin, and they skip themselves where no cage can be built. A run
// elsewhere, or a run that skipped, must not look like a pass of those tests:
// this one test runs on every platform and says which it was. Search the log
// (go test -v) for SANDBOX-TESTS.
func TestSandboxAcceptanceTestsReportWhetherTheyRan(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Logf("SANDBOX-TESTS-NOT-RUN: GOOS=%s; the Bash sandbox acceptance tests are darwin-only and were NOT compiled into this run, so this green result says nothing about the cage", runtime.GOOS)
		return
	}
	sandbox.Configure(sandbox.Config{Mode: sandbox.Strict})
	defer sandbox.Configure(sandbox.Config{})
	state, why := sandbox.Status()
	if state != sandbox.StateOn {
		t.Logf("SANDBOX-TESTS-SKIPPED: GOOS=darwin but no cage can be built here (%s); the acceptance tests skipped themselves with SKIP-SANDBOX", why)
		return
	}
	t.Log("SANDBOX-TESTS-RAN: GOOS=darwin and a real cage can be built; the acceptance tests ran against sandbox-exec")
}
