package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

// RPCError is a JSON-RPC error object.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *RPCError) Error() string { return fmt.Sprintf("lsp: server error %d: %s", e.Code, e.Message) }

// ErrClosed: the connection ended (the server exited or Close was called).
var ErrClosed = errors.New("lsp: connection closed")

// Handlers answer what the server sends. Both run on the read loop: keep them
// short.
type Handlers struct {
	// Notify gets every notification.
	Notify func(method string, params json.RawMessage)
	// Request answers a server request; a nil error with a nil result replies
	// null. A nil Request replies "method not found" to everything.
	Request func(method string, params json.RawMessage) (any, *RPCError)
}

// Client is one JSON-RPC connection. Writes go through one goroutine, so a
// server that stops reading stalls only the callers' own contexts.
type Client struct {
	h     Handlers
	out   chan []byte
	done  chan struct{}
	once  sync.Once
	maxIn int

	mu      sync.Mutex
	nextID  int64
	pending map[int64]chan response
	err     error
}

type response struct {
	result json.RawMessage
	err    *RPCError
	conn   error // the connection ended
}

// connError wraps why a connection ended, so callers can tell it from an
// error the server answered with.
type connError struct{ cause error }

func (e *connError) Error() string { return e.cause.Error() }
func (e *connError) Unwrap() error { return e.cause }

// IsConnectionError reports whether err is the end of the connection (the
// server exited, sent a broken frame or stopped reading).
func IsConnectionError(err error) bool {
	var ce *connError
	return errors.As(err, &ce)
}

type message struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *RPCError       `json:"error,omitempty"`
}

// NewClient starts the read and write loops over r and w.
func NewClient(r io.Reader, w io.Writer, h Handlers) *Client {
	c := &Client{
		h: h, out: make(chan []byte, 256), done: make(chan struct{}), maxIn: MaxMessage,
		pending: map[int64]chan response{},
	}
	go c.readLoop(bufio.NewReaderSize(r, 64<<10))
	go c.writeLoop(w)
	return c
}

// Done is closed when the connection has ended.
func (c *Client) Done() <-chan struct{} { return c.done }

// Err is why it ended (nil while open).
func (c *Client) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// Close ends the connection; calls in flight fail with ErrClosed.
func (c *Client) Close() { c.finish(ErrClosed) }

func (c *Client) finish(err error) {
	c.once.Do(func() {
		err = &connError{cause: err}
		c.mu.Lock()
		c.err = err
		pending := c.pending
		c.pending = map[int64]chan response{}
		c.mu.Unlock()
		close(c.done)
		for _, ch := range pending {
			ch <- response{conn: err}
		}
	})
}

func (c *Client) writeLoop(w io.Writer) {
	for {
		select {
		case <-c.done:
			return
		case body := <-c.out:
			if err := WriteFrame(w, body); err != nil {
				c.finish(fmt.Errorf("lsp: write: %w", err))
				return
			}
		}
	}
}

func (c *Client) readLoop(r *bufio.Reader) {
	for {
		body, err := ReadFrame(r, c.maxIn)
		if err != nil {
			if err == io.EOF {
				err = ErrClosed
			}
			c.finish(err)
			return
		}
		var m message
		if err := json.Unmarshal(body, &m); err != nil {
			c.finish(fmt.Errorf("lsp: bad JSON: %w", err))
			return
		}
		switch {
		case m.Method != "" && len(m.ID) > 0:
			c.answer(m)
		case m.Method != "":
			if c.h.Notify != nil {
				c.h.Notify(m.Method, m.Params)
			}
		case len(m.ID) > 0:
			var id int64
			if json.Unmarshal(m.ID, &id) != nil {
				continue
			}
			c.mu.Lock()
			ch := c.pending[id]
			delete(c.pending, id)
			c.mu.Unlock()
			if ch != nil {
				ch <- response{result: m.Result, err: m.Error}
			}
		}
	}
}

func (c *Client) answer(m message) {
	var result any
	var rpcErr *RPCError
	if c.h.Request == nil {
		rpcErr = &RPCError{Code: -32601, Message: "method not found"}
	} else {
		result, rpcErr = c.h.Request(m.Method, m.Params)
	}
	reply := map[string]any{"jsonrpc": "2.0", "id": m.ID}
	if rpcErr != nil {
		reply["error"] = rpcErr
	} else {
		reply["result"] = result // nil marshals to null
	}
	body, err := json.Marshal(reply)
	if err != nil {
		return
	}
	select {
	case c.out <- body:
	case <-c.done:
	}
}

func (c *Client) send(ctx context.Context, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	select {
	case c.out <- body:
		return nil
	case <-c.done:
		return c.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Call sends a request and waits for its answer. When ctx ends first it tells
// the server to drop the request ($/cancelRequest) and returns ctx's error.
func (c *Client) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	ch := make(chan response, 1)
	c.mu.Lock()
	if c.err != nil {
		err := c.err
		c.mu.Unlock()
		return nil, err
	}
	c.nextID++
	id := c.nextID
	c.pending[id] = ch
	c.mu.Unlock()
	forget := func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}
	if err := c.send(ctx, map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		forget()
		return nil, err
	}
	select {
	case r := <-ch:
		if r.conn != nil {
			return nil, r.conn
		}
		if r.err != nil {
			return nil, r.err
		}
		return r.result, nil
	case <-ctx.Done():
		forget()
		// Best effort, with no wait: the context is already over.
		select {
		case c.out <- mustJSON(map[string]any{"jsonrpc": "2.0", "method": "$/cancelRequest", "params": map[string]any{"id": id}}):
		default:
		}
		return nil, ctx.Err()
	}
}

// Notify sends a notification.
func (c *Client) Notify(ctx context.Context, method string, params any) error {
	return c.send(ctx, map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
