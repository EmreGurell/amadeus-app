//go:build !windows

package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// promptWriter collects output and reports each REPL prompt ("› ") written.
type promptWriter struct {
	mu      sync.Mutex
	b       strings.Builder
	prompts chan struct{}
}

func (w *promptWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.b.Write(p)
	for i := strings.Count(string(p), "› "); i > 0; i-- {
		select {
		case w.prompts <- struct{}{}:
		default:
		}
	}
	return len(p), nil
}

func (w *promptWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

// TestChatHangupClosesThroughTheNormalPath: a hangup (terminal closed) while
// the REPL sits idle at its prompt ends runChat the normal way - every
// closer runs, so the background job a turn started is killed - instead of
// an exit that skips the closers.
func TestChatHangupClosesThroughTheNormalPath(t *testing.T) {
	fake := &fakeOllama{turns: []string{
		toolTurn("Bash", `{"command":"echo $$ > job.pid; exec sleep 300","run_in_background":true}`),
		finalTurn("başlattım"),
	}}
	env := newChatEnv(t, fake.start(t))

	// A terminal nobody types into: the prompt read blocks until the hangup.
	stdin, typing := io.Pipe()
	defer typing.Close()
	out := &promptWriter{prompts: make(chan struct{}, 4)}
	var errOut strings.Builder
	result := make(chan error, 1)
	go func() {
		result <- runChat(context.Background(), env.args, stdin, out, &errOut)
	}()

	waitPrompt := func() {
		t.Helper()
		select {
		case <-out.prompts:
		case <-time.After(20 * time.Second):
			t.Fatalf("no prompt:\n%s", out.String())
		}
	}
	waitPrompt()
	// The prompt, then "1" (bu seferlik) for Bash's approval.
	if _, err := io.WriteString(typing, "sunucuyu başlat\n1\n"); err != nil {
		t.Fatal(err)
	}
	waitPrompt() // the turn is over, the REPL waits for the next line

	// The job runs on its own; its pid file appears when its shell gets there.
	var pid int
	for deadline := time.Now().Add(20 * time.Second); ; {
		data, err := os.ReadFile(filepath.Join(env.workDir, "job.pid"))
		if err == nil && strings.HasSuffix(string(data), "\n") {
			if pid, err = strconv.Atoi(strings.TrimSpace(string(data))); err != nil {
				t.Fatal(err)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the job did not start: %v\n%s", err, out.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })

	// runChat catches SIGHUP from its start (it is registered before the
	// first prompt), so this cannot end the test binary.
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("runChat = %v, want the cancelled context", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("runChat did not return after the hangup:\n%s", out.String())
	}

	deadline := time.Now().Add(20 * time.Second)
	for {
		if syscall.Kill(pid, 0) != nil {
			break
		}
		if ps, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output(); err != nil || strings.HasPrefix(strings.TrimSpace(string(ps)), "Z") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the background job %d outlived the hangup", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
