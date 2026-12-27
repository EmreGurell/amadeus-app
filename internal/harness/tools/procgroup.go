package tools

import "os/exec"

// OwnProcessGroup and KillProcessGroup give other command runners (the user's
// hooks) Bash's process group handling.
func OwnProcessGroup(cmd *exec.Cmd) { configureCommandProcess(cmd) }

// KillProcessGroup sends SIGKILL to cmd's whole process group.
func KillProcessGroup(cmd *exec.Cmd) error { return killProcessGroup(cmd) }
