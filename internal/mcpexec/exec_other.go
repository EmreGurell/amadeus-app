//go:build !windows

package mcpexec

import "syscall"

func replaceProcess(command string, args, env []string) error {
	return syscall.Exec(command, args, env)
}
