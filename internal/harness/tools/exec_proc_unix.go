//go:build !windows

package tools

import (
	"errors"
	"os/exec"
	"syscall"
)

// configureCommandProcess puts the shell in its own process group, so a
// cancelled or stopped command is ended as a whole group (killProcessGroup).
// Killing only /bin/sh left its children (npx, node, tsc, anything started
// with &) alive; they kept the output pipe open and cmd.Run blocked until
// they exited, so a 60 s timeout became a 730 s hang that the MCP client
// finally aborted. Bash no longer uses exec.CommandContext (H2.4: a timed-out
// command may live on as a background job), so the kill is explicit at each
// call site instead of a cmd.Cancel hook.
func configureCommandProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// killProcessGroup sends SIGKILL to the command's whole process group.
func killProcessGroup(cmd *exec.Cmd) error {
	return signalProcessGroup(cmd, syscall.SIGKILL)
}

// terminateProcessGroup asks the command's whole process group to exit
// (SIGTERM); TaskStop and shutdown follow it with killProcessGroup.
func terminateProcessGroup(cmd *exec.Cmd) error {
	return signalProcessGroup(cmd, syscall.SIGTERM)
}

// killStoppedGroup sends SIGKILL to the job's process group and to nothing
// else - the last step of every stop the manager starts, also after the
// shell (the group leader) has been reaped. No cmd.Process.Signal fallback
// here: its target would be that reaped leader. ESRCH (the group is empty)
// is not an error. Why the group id cannot name an unrelated group by then
// is explained at JobManager.stop.
func killStoppedGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

func signalProcessGroup(cmd *exec.Cmd, sig syscall.Signal) error {
	if cmd.Process == nil {
		return nil
	}
	// A negative pid signals the whole group.
	if err := syscall.Kill(-cmd.Process.Pid, sig); err != nil {
		return cmd.Process.Signal(sig)
	}
	return nil
}
