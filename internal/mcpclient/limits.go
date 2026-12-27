package mcpclient

import (
	"errors"
	"fmt"
	"io"
)

// Resource limits on what a server sends (H3.6h fix 8). A server is
// untrusted: what it lists and what it answers is bounded while it is read,
// before it is copied or converted. Variables so tests can lower them.
var (
	// maxListedTools is how many tools one server may list; a server listing
	// more is refused whole (ErrToolListTooLarge): its first N tools are in
	// an order only the server decides, so keeping some would make the tool
	// list depend on it.
	maxListedTools = 256
	// maxToolPages is how many tools/list pages are read; a server asking
	// for more is refused the same way, and the rest is never fetched.
	maxToolPages = 16
	// maxMessageBytes bounds one message from a server: an HTTP response
	// body (one SSE event when the body is an event stream) and one stdio
	// line.
	maxMessageBytes = 8 << 20
	// maxResultBlocks bounds the content blocks of one call result; the rest
	// is dropped with a line saying so.
	maxResultBlocks = 64
	// maxBlockTextBytes bounds one text block (and an embedded resource's
	// text); a longer one is cut with a line saying so.
	maxBlockTextBytes = 2 << 20
	// maxResultBytes bounds one converted result: its blocks together, and
	// its structured content on its own.
	maxResultBytes = 8 << 20
)

// ErrToolListTooLarge is a server listing more tools, or more pages, than
// this client reads.
var ErrToolListTooLarge = errors.New("mcpclient: sunucunun araç listesi sınırı aşıyor")

// ErrMessageTooLarge is a server message past maxMessageBytes. Its text names
// no address.
var ErrMessageTooLarge = errors.New("mcpclient: sunucu iletisi boyut sınırını aşıyor")

func messageTooLarge() error {
	return fmt.Errorf("%w (%s)", ErrMessageTooLarge, sizeText(maxMessageBytes))
}

// sizeText says n bytes the way a limit is said: "8 MiB", "16 KiB", "100 bayt".
func sizeText(n int) string {
	switch {
	case n >= 1<<20 && n%(1<<20) == 0:
		return fmt.Sprintf("%d MiB", n>>20)
	case n >= 1<<10 && n%(1<<10) == 0:
		return fmt.Sprintf("%d KiB", n>>10)
	}
	return fmt.Sprintf("%d bayt", n)
}

// boundedReader fails a read once one message passes max bytes. A message is
// what lies between separators: a line for stdio (sep "\n"), an SSE event
// for an event stream (a blank line), the whole body otherwise (no
// separator). Separators themselves are not counted.
type boundedReader struct {
	r        io.Reader
	max      int
	mode     boundMode
	n        int
	prevLine bool // the last byte that was not '\r' ended a line
	err      error
}

type boundMode int

const (
	boundWhole boundMode = iota
	boundLine
	boundEvent
)

func (b *boundedReader) Read(p []byte) (int, error) {
	if b.err != nil {
		return 0, b.err
	}
	n, err := b.r.Read(p)
	for _, c := range p[:n] {
		switch {
		case b.mode == boundLine && c == '\n':
			b.n = 0
			continue
		case b.mode == boundEvent && c == '\n':
			if b.prevLine {
				b.n = 0
			}
			b.prevLine = true
			continue
		case b.mode == boundEvent && c == '\r':
			continue
		}
		b.prevLine = false
		b.n++
		if b.n > b.max {
			b.err = messageTooLarge()
			return 0, b.err
		}
	}
	return n, err
}
