package mcpclient

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"sync"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"amadeus/internal/envfilter"
)

// dialStdio spawns connection's command/args as a subprocess and speaks
// MCP over its stdin/stdout, matching the field names internal/skills
// already established for this shape (codexprofile.go's
// renderMCPServerBlock, materialize.go's materializeMCP).
//
// Env is deliberately minimal: what any program needs to run at all
// (envfilter.BaseNames: PATH, the home and temp folders, the locale, and on
// Windows the system's own folders) plus exactly the binding's own explicit
// env values - not a full inherited-environment passthrough (design doc 4.4).
// None of the base names carries a credential.
func dialStdio(ctx context.Context, skillID string, connection map[string]any) (*Session, error) {
	command, _ := connection["command"].(string)
	if command == "" {
		return nil, fmt.Errorf("mcpclient: %s: connection.command is required for stdio", skillID)
	}
	var args []string
	if raw, ok := connection["args"].([]any); ok {
		for _, a := range raw {
			args = append(args, fmt.Sprint(a))
		}
	}

	// Plain exec.Command, not CommandContext: once Dial returns, the
	// session's process lifetime is governed solely by Session.Close (which
	// the SDK's own Connect already invokes if the handshake below fails) -
	// not by whether the caller's ctx happens to still be live later. A
	// caller passing a short request-scoped ctx here must not have this
	// session's subprocess killed out from under a still-open connection.
	cmd := exec.Command(command, args...)
	cmd.Env = []string{}
	for _, name := range envfilter.BaseNames() {
		if value, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	if env, ok := connection["env"].(map[string]any); ok && len(env) > 0 {
		keys := make([]string, 0, len(env))
		for k := range env {
			keys = append(keys, k)
		}
		sort.Strings(keys) // deterministic argv/env for reproducible spawns
		for _, k := range keys {
			cmd.Env = append(cmd.Env, k+"="+fmt.Sprint(env[k]))
		}
	}

	// Never wire stderr to the gateway's own stderr/log - a downstream
	// server can echo the env values above (real secrets) back out. Only a
	// byte count is ever exposed, via Session.StderrLen.
	stderr := &boundedBuffer{max: 64 << 10}
	cmd.Stderr = stderr

	session, err := connectSession(ctx, skillID, &boundedCommandTransport{cmd: cmd, terminate: stdioTerminateDuration}, stderr)
	if err != nil {
		return nil, err
	}
	return session, nil
}

// stdioTerminateDuration is how long Close waits after closing the server's
// stdin before SIGTERM, and after SIGTERM before SIGKILL: the SDK's own
// CommandTransport default.
var stdioTerminateDuration = 5 * time.Second

// boundedCommandTransport is mcp.CommandTransport with each line the server
// writes bounded by maxMessageBytes (H3.6h fix 8): CommandTransport reads
// the server's stdout with no limit and offers no way to put a reader in
// between (it opens the pipe itself), so this starts the process the same
// way and hands the SDK an IOTransport over the bounded pipe. Close is
// CommandTransport's: stdin closed, then SIGTERM, then SIGKILL.
type boundedCommandTransport struct {
	cmd       *exec.Cmd
	terminate time.Duration
}

func (t *boundedCommandTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	stdout, err := t.cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stdin, err := t.cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := t.cmd.Start(); err != nil {
		return nil, err
	}
	reader := io.NopCloser(&boundedReader{r: stdout, max: maxMessageBytes, mode: boundLine}) // closed by closing stdin, as the SDK does
	return (&mcp.IOTransport{Reader: reader, Writer: &processInput{cmd: t.cmd, stdin: stdin, terminate: t.terminate}}).Connect(ctx)
}

// processInput is the server's stdin; closing it ends the process the way
// the SDK's CommandTransport does.
type processInput struct {
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	terminate time.Duration
}

func (p *processInput) Write(b []byte) (int, error) { return p.stdin.Write(b) }

func (p *processInput) Close() error {
	if err := p.stdin.Close(); err != nil {
		return fmt.Errorf("closing stdin: %v", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- p.cmd.Wait() }()
	wait := func() (error, bool) {
		select {
		case err := <-exited:
			return err, true
		case <-time.After(p.terminate):
			return nil, false
		}
	}
	if err, ok := wait(); ok {
		return err
	}
	if err := p.cmd.Process.Signal(syscall.SIGTERM); err == nil {
		if err, ok := wait(); ok {
			return err
		}
	}
	if err := killServer(p.cmd.Process); err != nil {
		return err
	}
	if err, ok := wait(); ok {
		return err
	}
	return fmt.Errorf("unresponsive subprocess")
}

// boundedBuffer caps how much subprocess stderr this package ever holds in
// memory - a misbehaving/verbose server must not turn into an unbounded
// leak. Safe for concurrent writes (exec.Cmd.Stderr is written from the
// subprocess-reading goroutine while StderrLen may be read concurrently).
type boundedBuffer struct {
	mu  sync.Mutex
	n   int
	max int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.n < b.max {
		b.n += len(p)
	}
	return len(p), nil
}

func (b *boundedBuffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.n
}
