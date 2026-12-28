//go:build windows

package cliexec

import (
	"os/exec"
	"time"

	"amadeus/internal/proctree"
)

// killGrace bounds how long Wait keeps waiting for the pipes after a cancel.
const killGrace = 5 * time.Second

// isolateProcessGroup makes cancellation reach the CLI's children (see the
// unix file for why it must).
func isolateProcessGroup(cmd *exec.Cmd) { proctree.Own(cmd, killGrace) }

// IsolateProcessGroup gives usage probes the same cancellation as turns.
func IsolateProcessGroup(cmd *exec.Cmd) { isolateProcessGroup(cmd) }
