//go:build windows

package workflow

import (
	"os/exec"

	"amadeus/internal/proctree"
)

func ownProcessGroup(*exec.Cmd) {}

func killGroup(cmd *exec.Cmd) {
	if cmd.ProcessState == nil && cmd.Process != nil {
		_ = proctree.Kill(cmd.Process)
	}
}
