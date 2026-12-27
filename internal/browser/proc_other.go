//go:build windows

package browser

import "os/exec"

// There is no cage on Windows, so no browser is ever started there.
func own(*exec.Cmd) {}

func killGroup(int) {}

func pidAlive(int) bool { return true }
