//go:build !unix

package cliexec

import "os/exec"

// isolateProcessGroup is a no-op off unix: process groups and negative-pid
// signalling are a POSIX facility. Cancellation there keeps exec's default
// behavior - the CLI process itself is signalled, its children are not.
// Amadeus is developed and deployed on macOS and Linux; this file exists so
// the package still builds elsewhere, not as a claim that cancellation is
// equally thorough there.
func isolateProcessGroup(cmd *exec.Cmd) {}

// IsolateProcessGroup gives usage probes the same cancellation as turns.
func IsolateProcessGroup(cmd *exec.Cmd) { isolateProcessGroup(cmd) }
