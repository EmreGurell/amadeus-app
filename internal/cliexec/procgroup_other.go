//go:build !unix && !windows

package cliexec

import "os/exec"

// isolateProcessGroup is a no-op here: cancellation keeps exec's default, the
// CLI process itself is signalled and its children are not.
func isolateProcessGroup(cmd *exec.Cmd) {}

// IsolateProcessGroup gives usage probes the same cancellation as turns.
func IsolateProcessGroup(cmd *exec.Cmd) { isolateProcessGroup(cmd) }
