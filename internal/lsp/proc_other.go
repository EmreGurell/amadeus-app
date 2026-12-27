//go:build windows

package lsp

import "os/exec"

// There is no cage on Windows, so no server is ever started there.
func own(*exec.Cmd) {}

func killGroup(int) {}
