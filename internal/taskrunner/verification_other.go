//go:build !unix

package taskrunner

import (
	"os/exec"
	"time"
)

func configureVerificationProcess(cmd *exec.Cmd) { cmd.WaitDelay = 5 * time.Second }
