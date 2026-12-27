package gwtemp

import (
	"os/exec"
	"testing"
)

func startAndReap(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("/usr/bin/true")
	if err := cmd.Run(); err != nil {
		t.Skipf("cannot start a helper process: %v", err)
	}
	return cmd.Process.Pid
}
