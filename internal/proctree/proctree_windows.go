//go:build windows

package proctree

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"amadeus/internal/envfilter"
)

const killTime = 5 * time.Second

// Kill ends p and its descendants; p alone when taskkill cannot.
func Kill(p *os.Process) error {
	if p == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), killTime)
	defer cancel()
	taskkill := filepath.Join(os.Getenv("SystemRoot"), "System32", "taskkill.exe")
	if envfilter.CommandContext(ctx, taskkill, "/T", "/F", "/PID", strconv.Itoa(p.Pid)).Run() == nil {
		return nil
	}
	return p.Kill()
}

// Own makes cancelling cmd's context reach its descendants too.
func Own(cmd *exec.Cmd, grace time.Duration) {
	cmd.WaitDelay = grace
	cmd.Cancel = func() error { return Kill(cmd.Process) }
}
