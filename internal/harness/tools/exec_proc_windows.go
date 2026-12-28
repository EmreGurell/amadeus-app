//go:build windows

package tools

import (
	"os/exec"

	"amadeus/internal/proctree"
)

// configureCommandProcess: Windows has no process groups; killProcessGroup
// walks the tree instead.
func configureCommandProcess(cmd *exec.Cmd) {}

// killProcessGroup ends the shell and everything it started.
func killProcessGroup(cmd *exec.Cmd) error { return proctree.Kill(cmd.Process) }

// killStoppedGroup runs after Wait: the pid may already belong to somebody
// else, and there is no group left to reach by it.
func killStoppedGroup(cmd *exec.Cmd) error { return nil }

// terminateProcessGroup has no graceful variant on Windows (no SIGTERM to a
// console process); it kills like killProcessGroup.
func terminateProcessGroup(cmd *exec.Cmd) error { return killProcessGroup(cmd) }
