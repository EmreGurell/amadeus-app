package lsp

import (
	"io"
	"os/exec"
	"sync"
)

// Process is a running language server in its own process group.
type Process struct {
	Stdin  io.WriteCloser
	Stdout io.ReadCloser
	PID    int

	mu     sync.Mutex
	reaped bool
	done   chan struct{}
}

// Done is closed once the server has exited and its group has been swept.
func (p *Process) Done() <-chan struct{} { return p.done }

// Kill sends SIGKILL to the whole group (the server and what it started).
// After the leader has been reaped the sweep in the waiter already ran.
func (p *Process) Kill() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.reaped {
		killGroup(p.PID)
	}
}

// StartProcess starts cmd with pipes on stdin and stdout, stderr discarded, in
// a new process group. cleanup runs after the process is gone.
func StartProcess(cmd *exec.Cmd, cleanup func()) (*Process, error) {
	own(cmd)
	cmd.Stderr = nil
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &Process{Stdin: in, Stdout: out, PID: cmd.Process.Pid, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		p.mu.Lock()
		p.reaped = true
		// Children that outlived the leader are still in its group.
		killGroup(p.PID)
		p.mu.Unlock()
		if cleanup != nil {
			cleanup()
		}
		close(p.done)
	}()
	return p, nil
}
