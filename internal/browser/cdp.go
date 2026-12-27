package browser

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

// maxMessage bounds one message of the browser (a screenshot, a page's tree).
const maxMessage = 64 << 20

// ErrGone: the browser process ended.
var ErrGone = errors.New("tarayıcı kapandı; sayfayı yeniden aç")

var errTooLarge = errors.New("browser: message too large")

type cdpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *cdpError) Error() string { return fmt.Sprintf("browser: %s (%d)", e.Message, e.Code) }

type cdpMessage struct {
	ID        int64           `json:"id"`
	Method    string          `json:"method"`
	Params    json.RawMessage `json:"params"`
	Result    json.RawMessage `json:"result"`
	Error     *cdpError       `json:"error"`
	SessionID string          `json:"sessionId"`
}

// conn speaks the DevTools protocol over the browser's pipe: JSON messages
// that each end in a NUL byte.
type conn struct {
	out     chan []byte
	done    chan struct{}
	once    sync.Once
	onEvent func(m cdpMessage) // on the read loop: must not block or call

	mu      sync.Mutex
	next    int64
	pending map[int64]chan cdpMessage
}

func newConn(r io.Reader, w io.Writer, onEvent func(cdpMessage)) *conn {
	c := &conn{out: make(chan []byte, 256), done: make(chan struct{}), onEvent: onEvent, pending: map[int64]chan cdpMessage{}}
	go c.read(bufio.NewReaderSize(r, 256<<10))
	go c.write(w)
	return c
}

func (c *conn) close() { c.once.Do(func() { close(c.done) }) }

func (c *conn) write(w io.Writer) {
	for {
		select {
		case <-c.done:
			return
		case b := <-c.out:
			if _, err := w.Write(b); err != nil {
				c.close()
				return
			}
		}
	}
}

func (c *conn) read(r *bufio.Reader) {
	defer c.close()
	for {
		raw, err := readMessage(r, maxMessage)
		if err != nil {
			return
		}
		var m cdpMessage
		if json.Unmarshal(raw, &m) != nil {
			return
		}
		if m.ID == 0 {
			if c.onEvent != nil {
				c.onEvent(m)
			}
			continue
		}
		c.mu.Lock()
		ch := c.pending[m.ID]
		delete(c.pending, m.ID)
		c.mu.Unlock()
		if ch != nil {
			ch <- m
		}
	}
}

func readMessage(r *bufio.Reader, max int) ([]byte, error) {
	var out []byte
	for {
		part, err := r.ReadSlice(0)
		if len(out)+len(part) > max {
			return nil, errTooLarge
		}
		out = append(out, part...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return out[:len(out)-1], nil
	}
}

// call sends one command and decodes its result into out (nil: ignored).
func (c *conn) call(ctx context.Context, session, method string, params, out any) error {
	if params == nil {
		params = struct{}{}
	}
	ch := make(chan cdpMessage, 1)
	c.mu.Lock()
	c.next++
	id := c.next
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()
	body, err := json.Marshal(struct {
		ID        int64  `json:"id"`
		Method    string `json:"method"`
		Params    any    `json:"params"`
		SessionID string `json:"sessionId,omitempty"`
	}{id, method, params, session})
	if err != nil {
		return err
	}
	select {
	case c.out <- append(body, 0):
	case <-c.done:
		return ErrGone
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case m := <-ch:
		if m.Error != nil {
			return m.Error
		}
		if out == nil {
			return nil
		}
		return json.Unmarshal(m.Result, out)
	case <-c.done:
		return ErrGone
	case <-ctx.Done():
		return ctx.Err()
	}
}
