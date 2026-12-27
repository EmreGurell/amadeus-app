package lsp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"time"
)

type key struct {
	lang Lang
	root string
}

// server is one language server process and the state read off its messages.
type server struct {
	p     *Pool
	k     key
	spec  StartSpec
	proc  *Process
	cl    *Client
	sem   chan struct{} // one call at a time: one open document at a time
	ready chan struct{} // closed when start has finished, ok or not

	// busy and lastUsed belong to the pool (guarded by Pool.mu).
	busy     int
	lastUsed time.Time
	byWarmUp bool // a warm-up opened it (guarded by Pool.mu)
	warming  bool // a warm-up has been given this server (guarded by Pool.mu)

	mu            sync.Mutex
	initErr       error
	closing       bool
	exited        bool
	broken        bool // the connection ended; the process may not be reaped yet
	warmed        bool // a call has been answered
	version       int
	scan          map[string]fileStat
	scanTruncated bool
	whole         bool // every package of the project was loaded at the last check
}

func newServer(p *Pool, k key, spec StartSpec) *server {
	return &server{
		p: p, k: k, spec: spec, sem: make(chan struct{}, 1), ready: make(chan struct{}),
	}
}

// start launches the process and runs the initialize handshake. It never
// uses a caller's context: a call that gave up must not kill a server that
// is still loading.
func (s *server) start() {
	defer close(s.ready)
	proc, err := s.p.cfg.Start(s.spec)
	if err != nil {
		s.fail(err)
		s.p.serverExited(s, true)
		return
	}
	s.proc = proc
	s.cl = NewClient(proc.Stdout, proc.Stdin, Handlers{Request: s.onRequest})
	go func() {
		select {
		case <-proc.Done():
		case <-s.cl.Done():
			// A broken stream with a live process: end it, the exit follows.
			proc.Kill()
			<-proc.Done()
		}
		s.onExit()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), s.p.cfg.InitTimeout)
	defer cancel()
	root := fileURI(s.spec.Root)
	_, err = s.cl.Call(ctx, "initialize", map[string]any{
		"processId":             os.Getpid(),
		"rootUri":               root,
		"workspaceFolders":      []map[string]string{{"uri": root, "name": "project"}},
		"initializationOptions": initOptions(s.spec),
		"capabilities": map[string]any{
			"workspace": map[string]any{"configuration": true, "workspaceFolders": true, "applyEdit": false,
				"didChangeWatchedFiles": map[string]any{"dynamicRegistration": false}},
			"window": map[string]any{"workDoneProgress": true},
			"textDocument": map[string]any{
				"definition":         map[string]any{"linkSupport": false},
				"references":         map[string]any{},
				"publishDiagnostics": map[string]any{"relatedInformation": false},
			},
		},
	})
	if err != nil {
		s.fail(fmt.Errorf("initialize: %w", err))
		return
	}
	if err := s.cl.Notify(ctx, "initialized", map[string]any{}); err != nil {
		s.fail(fmt.Errorf("initialized: %w", err))
	}
}

func (s *server) fail(err error) {
	s.mu.Lock()
	s.initErr = err
	s.mu.Unlock()
	if s.proc != nil {
		s.proc.Kill()
	}
}

// onExit runs once the process is gone. An exit nobody asked for is a crash.
func (s *server) onExit() {
	s.mu.Lock()
	s.exited = true
	crashed := !s.closing
	s.mu.Unlock()
	if s.cl != nil {
		s.cl.Close()
	}
	s.p.serverExited(s, crashed)
}

// isWarmed: a call has been answered. Taken inside Pool.mu; nothing holding
// s.mu waits for Pool.mu.
func (s *server) isWarmed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.warmed
}

func (s *server) dead() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exited || s.broken || s.closing || s.initErr != nil
}

// onRequest answers what the server asks of its client. Applying an edit is
// refused: this tool reads.
func (s *server) onRequest(method string, params json.RawMessage) (any, *RPCError) {
	switch method {
	case "workspace/configuration":
		var v struct {
			Items []json.RawMessage `json:"items"`
		}
		_ = json.Unmarshal(params, &v)
		return make([]any, len(v.Items)), nil
	case "client/registerCapability", "client/unregisterCapability", "window/workDoneProgress/create",
		"window/showMessageRequest", "window/showDocument":
		return nil, nil
	case "workspace/workspaceFolders":
		return []map[string]string{{"uri": fileURI(s.spec.Root), "name": "project"}}, nil
	case "workspace/applyEdit":
		return map[string]any{"applied": false, "failureReason": "this client does not apply edits"}, nil
	}
	return nil, &RPCError{Code: -32601, Message: "method not found"}
}

// shutdown asks politely, then kills the group (always: the server's children
// must not outlive it).
func (s *server) shutdown() {
	s.mu.Lock()
	s.closing = true
	s.mu.Unlock()
	<-s.ready
	if s.proc == nil {
		return
	}
	if s.cl != nil && s.initErr == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, _ = s.cl.Call(ctx, "shutdown", nil)
		_ = s.cl.Notify(ctx, "exit", nil)
		cancel()
		select {
		case <-s.proc.Done():
		case <-time.After(time.Second):
		}
	}
	s.proc.Kill()
	select {
	case <-s.proc.Done():
	case <-time.After(5 * time.Second):
	}
	if s.cl != nil {
		s.cl.Close()
	}
}
