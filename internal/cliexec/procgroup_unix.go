//go:build unix

package cliexec

import (
	"os/exec"
	"syscall"
	"time"
)

// killGrace bounds how long Wait keeps waiting after the context ended. The
// group kill below normally makes that instant; this is the backstop for a
// descendant that escaped the group (its own setsid, a daemon it spawned),
// so a cancelled call returns instead of hanging on a pipe nobody will close.
const killGrace = 5 * time.Second

// isolateProcessGroup makes cancellation reach the CLI's children.
//
// exec.CommandContext's default is to signal the process it started, and
// nothing else. A CLI agent is rarely one process: it runs shells, git,
// language servers, whatever the model asked for. Killing only the parent
// leaves those running - with the workdir still theirs to write into - which
// is exactly what "stop this task" must not mean once ownership of the task
// is gone (QA-1). Putting the child in its own process group and signalling
// the negative pid delivers to that whole group.
func isolateProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = killGrace
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
			// The group may already be gone, or never formed (the child
			// failed before setpgid took effect) - fall back to the single
			// process rather than leaving it running.
			return cmd.Process.Kill()
		}
		return nil
	}
}

// IsolateProcessGroup gives usage probes the same cancellation as turns.
func IsolateProcessGroup(cmd *exec.Cmd) { isolateProcessGroup(cmd) }
