package cliexec

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"sync/atomic"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/bridgeauth"
	"amadeus/internal/callerenv"
)

// The gateway talks to `codex app-server` (stdio JSON-RPC, one message per
// line) for the few things `codex exec` cannot do: compacting a thread
// (codex_compact.go) and branching one at a given turn (codex_fork.go). Each
// use is a short-lived server: started for one exchange in the account's (or
// agent's) CODEX_HOME, so it reads and writes the same rollouts `exec resume`
// does, and closed before anything else touches the thread.

// codexAppServerExitGrace bounds how long a finished app-server may take to
// exit after its stdin closes before its process group is killed.
const codexAppServerExitGrace = 2 * time.Second

// codexAppServerRun is how one app-server exchange ended.
type codexAppServerRun struct {
	stderr string
	// lingered: the server had to be killed after its stdin closed (an MCP
	// child holding it open, say). The exchange itself had already ended, so
	// the cancellation this caused is not the turn's.
	lingered bool
}

// runCodexAppServer starts `codex app-server` (extra are its own flags, from
// agentAccountEnv), hands its stdio to drive, and once drive returns closes
// stdin and waits for the process to exit, killing its group (through cancel,
// which must cancel ctx) if it lingers. drive's reads count as activity for
// an inactivity timeout on ctx.
func (e *Executor) runCodexAppServer(ctx context.Context, cancel context.CancelFunc, account accounts.Account, env, extra []string, workDir string, drive func(rpc *codexRPCConn, stdout io.Reader)) (codexAppServerRun, error) {
	serverEnv, extra, err := bridgeauth.PrepareCodex(account.Command, callerenv.Append(ctx, env), extra)
	if err != nil {
		return codexAppServerRun{}, err
	}
	cmd := exec.CommandContext(ctx, account.Command, append([]string{"app-server"}, extra...)...)
	cmd.Env = serverEnv
	isolateProcessGroup(cmd)
	if workDir != "" {
		cmd.Dir = workDir
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return codexAppServerRun{}, fmt.Errorf("cliexec: stdout pipe %s (account %s): %w", account.Command, account.ID, err)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return codexAppServerRun{}, fmt.Errorf("cliexec: stdin pipe %s (account %s): %w", account.Command, account.ID, err)
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return codexAppServerRun{}, fmt.Errorf("cliexec: start %s (account %s): %w", account.Command, account.ID, err)
	}
	release := e.Processes.Track(ctx, cmd.Process.Pid, cancel)
	defer release()

	reader := activityReader{ctx: ctx, reader: stdout}
	drive(&codexRPCConn{stdin: stdin}, reader)

	// The server exits on stdin EOF; one that lingers is killed with its
	// group once the result is known. Its remaining output is drained so a
	// full pipe cannot keep it from exiting.
	_ = stdin.Close()
	var lingered atomic.Bool
	kill := time.AfterFunc(codexAppServerExitGrace, func() { lingered.Store(true); cancel() })
	drained := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, reader); close(drained) }()
	select {
	case <-drained:
	case <-time.After(2 * codexAppServerExitGrace):
	}
	_ = cmd.Wait()
	kill.Stop()
	return codexAppServerRun{stderr: stderrBuf.String(), lingered: lingered.Load()}, nil
}

// JSON-RPC request ids. Each exchange is a fixed sequence; the ids only need
// to be distinct within one server.
const (
	codexRPCInitialize = 1
	codexRPCResume     = 2
	codexRPCCompact    = 3
	codexRPCFork       = 2
)

type codexRPCMessage struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// kind sorts an incoming message: a server-to-client request (it has both an
// id and a method), a response to one of ours (an id only), or a
// notification.
func (m codexRPCMessage) isRequest() bool  { return m.hasID() && m.Method != "" }
func (m codexRPCMessage) isResponse() bool { return m.hasID() && m.Method == "" }
func (m codexRPCMessage) hasID() bool      { return len(m.ID) > 0 && string(m.ID) != "null" }

// responseID is the numeric id of a response to one of our requests.
func (m codexRPCMessage) responseID() (int, bool) {
	var id int
	return id, m.isResponse() && json.Unmarshal(m.ID, &id) == nil
}

// codexRPCConn writes the client side of the protocol.
type codexRPCConn struct {
	stdin io.Writer
}

func (c *codexRPCConn) send(message any) error {
	data, err := json.Marshal(message)
	if err != nil {
		return err
	}
	_, err = c.stdin.Write(append(data, '\n'))
	return err
}

func (c *codexRPCConn) request(id int, method string, params any) error {
	return c.send(struct {
		ID     int    `json:"id"`
		Method string `json:"method"`
		Params any    `json:"params"`
	}{id, method, params})
}

// initialize opens the handshake; the server's answer is followed by
// initialized (see initialized).
func (c *codexRPCConn) initialize() error {
	return c.request(codexRPCInitialize, "initialize", map[string]any{
		"clientInfo": map[string]string{"name": "amadeus", "title": "Amadeus", "version": "1.0.0"},
	})
}

func (c *codexRPCConn) initialized() error {
	return c.send(map[string]string{"method": "initialized"})
}

// refuse answers a server-to-client request (an approval, say). None of the
// gateway's exchanges needs one; refusing keeps the server from waiting on an
// answer forever.
func (c *codexRPCConn) refuse(msg codexRPCMessage) {
	_ = c.send(struct {
		ID    json.RawMessage `json:"id"`
		Error any             `json:"error"`
	}{msg.ID, map[string]any{"code": -32601, "message": "not supported by this client"}})
}
