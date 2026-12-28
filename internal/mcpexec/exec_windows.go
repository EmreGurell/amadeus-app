//go:build windows

package mcpexec

import (
	"errors"
	"os"
	"os/exec"
)

// replaceProcess: a process cannot become another one on Windows, so the
// server runs as a child on the same pipes and its exit code is passed on.
func replaceProcess(command string, args, env []string) error {
	cmd := exec.Command(command, args[1:]...)
	cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = env, os.Stdin, os.Stdout, os.Stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		os.Exit(exit.ExitCode())
	}
	if err != nil {
		return err
	}
	os.Exit(0)
	return nil
}
