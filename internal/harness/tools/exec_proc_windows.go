//go:build windows

package tools

import "os/exec"

// configureCommandProcess has no process-group handling on Windows yet; the
// WaitDelay set by the caller still stops a lingering child from holding
// Wait open after the kill.
func configureCommandProcess(cmd *exec.Cmd) {}

// killProcessGroup kills the shell only: without a process group (or a job
// object) its children are not reached on Windows.
func killProcessGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}

// killStoppedGroup is killProcessGroup: there is no group to reach on
// Windows. After Wait, os.Process knows the process is done (it holds a
// handle, not a bare pid) and Kill returns an error instead of signalling.
func killStoppedGroup(cmd *exec.Cmd) error { return killProcessGroup(cmd) }

// terminateProcessGroup has no graceful variant on Windows (no SIGTERM to a
// console process); it kills like killProcessGroup.
func terminateProcessGroup(cmd *exec.Cmd) error { return killProcessGroup(cmd) }
