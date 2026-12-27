// Package lsp talks to language servers (gopls, typescript-language-server)
// for the LSP tool (H8.4a): framing, a JSON-RPC client, and a small pool of
// caged server processes keyed by (language, project root).
package lsp

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// MaxMessage is the largest message body either side may send.
const MaxMessage = 32 << 20

const (
	maxHeaderLine  = 4 << 10
	maxHeaderLines = 32
)

var (
	// ErrTooLarge: a Content-Length above the limit.
	ErrTooLarge = errors.New("lsp: message too large")
	// ErrBadFrame: a header block that is not LSP framing.
	ErrBadFrame = errors.New("lsp: bad frame")
)

// ReadFrame reads one message body. io.EOF only when the stream ended before
// the first header byte; anywhere else the end is io.ErrUnexpectedEOF.
func ReadFrame(r *bufio.Reader, max int) ([]byte, error) {
	length := -1
	for lines := 0; ; lines++ {
		if lines > maxHeaderLines {
			return nil, fmt.Errorf("%w: too many header lines", ErrBadFrame)
		}
		line, err := readHeaderLine(r)
		switch {
		case err == io.EOF && len(line) == 0 && lines == 0:
			return nil, io.EOF
		case err == io.EOF:
			return nil, io.ErrUnexpectedEOF
		case err != nil:
			return nil, err
		}
		text := strings.TrimRight(string(line), "\r\n")
		if text == "" {
			break
		}
		name, value, ok := strings.Cut(text, ":")
		if !ok {
			return nil, fmt.Errorf("%w: header without a colon", ErrBadFrame)
		}
		if strings.EqualFold(strings.TrimSpace(name), "Content-Length") {
			n, err := strconv.Atoi(strings.TrimSpace(value))
			if err != nil || n < 0 {
				return nil, fmt.Errorf("%w: Content-Length %q", ErrBadFrame, strings.TrimSpace(value))
			}
			length = n
		}
	}
	if length < 0 {
		return nil, fmt.Errorf("%w: no Content-Length", ErrBadFrame)
	}
	if length > max {
		return nil, fmt.Errorf("%w: %d bytes", ErrTooLarge, length)
	}
	var buf bytes.Buffer
	if n, err := io.CopyN(&buf, r, int64(length)); err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return nil, fmt.Errorf("lsp: body ended after %d of %d bytes: %w", n, length, err)
	}
	return buf.Bytes(), nil
}

// WriteFrame writes one message with its header in a single Write.
func WriteFrame(w io.Writer, body []byte) error {
	if len(body) > MaxMessage {
		return ErrTooLarge
	}
	msg := make([]byte, 0, len(body)+32)
	msg = append(msg, "Content-Length: "...)
	msg = strconv.AppendInt(msg, int64(len(body)), 10)
	msg = append(msg, "\r\n\r\n"...)
	msg = append(msg, body...)
	_, err := w.Write(msg)
	return err
}

// readHeaderLine reads up to and including '\n', at most maxHeaderLine bytes,
// whatever the reader's own buffer size.
func readHeaderLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		line = append(line, part...)
		if len(line) > maxHeaderLine {
			return nil, fmt.Errorf("%w: header line too long", ErrBadFrame)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return line, err
	}
}
