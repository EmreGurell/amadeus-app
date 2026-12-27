//go:build !windows

package shell

// Path is the shell commands are run with.
func Path() (string, error) { return "/bin/sh", nil }
