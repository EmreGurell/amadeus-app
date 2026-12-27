package agyacp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

// maxLine bounds one JSON-RPC line.
const maxLine = 10 * 1024 * 1024

// ErrClosed is a call whose server ended before answering.
var ErrClosed = errors.New("agyacp: the server closed the connection")

// RPCError is an error answer of the server.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string { return e.Message }

type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

func (m message) hasID() bool { return len(m.ID) > 0 && string(m.ID) != "null" }

// Conn is the client side of one server's stdio. Every permission the server
// asks for is refused: Amadeus's own tools are allowed by rule (Prepare) and go
// through Amadeus's gate, and nothing else may run.
type Conn struct {
	onUpdate func(sessionID string, update json.RawMessage)

	writeMu sync.Mutex
	stdin   io.Writer

	mu      sync.Mutex
	nextID  int
	pending map[int]chan message
	closed  bool
	done    chan struct{}
}

// NewConn starts reading stdout. onUpdate gets the session/update payloads one
// at a time, all of a request's before that request's answer is returned.
func NewConn(stdin io.Writer, stdout io.Reader, onUpdate func(sessionID string, update json.RawMessage)) *Conn {
	c := &Conn{onUpdate: onUpdate, stdin: stdin, pending: map[int]chan message{}, done: make(chan struct{})}
	go c.read(stdout)
	return c
}

// Done is closed when the server's stdout ended.
func (c *Conn) Done() <-chan struct{} { return c.done }

func (c *Conn) read(stdout io.Reader) {
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64*1024), maxLine)
	for sc.Scan() {
		var m message
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		switch {
		case m.Method != "" && m.hasID():
			c.answer(m)
		case m.Method == "session/update":
			var p struct {
				SessionID string          `json:"sessionId"`
				Update    json.RawMessage `json:"update"`
			}
			if json.Unmarshal(m.Params, &p) == nil && c.onUpdate != nil {
				c.onUpdate(p.SessionID, p.Update)
			}
		case m.Method == "" && m.hasID():
			var id int
			if json.Unmarshal(m.ID, &id) != nil {
				continue
			}
			c.mu.Lock()
			ch := c.pending[id]
			delete(c.pending, id)
			c.mu.Unlock()
			if ch != nil {
				ch <- m
			}
		}
	}
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	close(c.done)
	// An over-long line ends the reading; the pipe is still emptied so the
	// server can exit.
	_, _ = io.Copy(io.Discard, stdout)
}

func (c *Conn) answer(m message) {
	reply := message{JSONRPC: "2.0", ID: m.ID}
	if m.Method == "session/request_permission" {
		reply.Result = refusal(m.Params)
	} else {
		// No file, terminal or form service is offered to the server.
		reply.Error = &RPCError{Code: -32601, Message: "not supported by this client"}
	}
	_ = c.write(reply)
}

// refusal picks the request's own "reject" option, once before always, so the
// turn goes on without the tool; a request with none is cancelled.
func refusal(params json.RawMessage) json.RawMessage {
	var p struct {
		Options []struct {
			OptionID string `json:"optionId"`
			Kind     string `json:"kind"`
		} `json:"options"`
	}
	_ = json.Unmarshal(params, &p)
	outcome := map[string]string{"outcome": "cancelled"}
	for _, kind := range []string{"reject_always", "reject_once"} {
		for _, o := range p.Options {
			if o.Kind == kind && o.OptionID != "" {
				outcome = map[string]string{"outcome": "selected", "optionId": o.OptionID}
			}
		}
	}
	data, _ := json.Marshal(map[string]any{"outcome": outcome})
	return data
}

func (c *Conn) write(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.stdin.Write(append(data, '\n'))
	return err
}

// Notify sends a notification.
func (c *Conn) Notify(method string, params any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return c.write(message{JSONRPC: "2.0", Method: method, Params: raw})
}

// Call sends a request and waits for its answer; out may be nil.
func (c *Conn) Call(ctx context.Context, method string, params, out any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	ch := make(chan message, 1)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return fmt.Errorf("%w (%s)", ErrClosed, method)
	}
	c.nextID++
	id := c.nextID
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() { c.mu.Lock(); delete(c.pending, id); c.mu.Unlock() }()
	if err := c.write(message{JSONRPC: "2.0", ID: json.RawMessage(fmt.Sprint(id)), Method: method, Params: raw}); err != nil {
		return fmt.Errorf("%w (%s)", ErrClosed, method)
	}
	var m message
	select {
	case m = <-ch:
	case <-ctx.Done():
		return ctx.Err()
	case <-c.done:
		// The answer may have been the last line.
		select {
		case m = <-ch:
		default:
			return fmt.Errorf("%w (%s)", ErrClosed, method)
		}
	}
	if m.Error != nil {
		return m.Error
	}
	if out == nil || len(m.Result) == 0 {
		return nil
	}
	if err := json.Unmarshal(m.Result, out); err != nil {
		return fmt.Errorf("agyacp: %s answer: %w", method, err)
	}
	return nil
}

// Initialize opens the protocol; no client service is offered.
func (c *Conn) Initialize(ctx context.Context) error {
	return c.Call(ctx, "initialize", map[string]any{
		"protocolVersion":    1,
		"clientCapabilities": map[string]any{},
		"clientInfo":         map[string]string{"name": "amadeus", "title": "Amadeus", "version": "1.0.0"},
	}, nil)
}
