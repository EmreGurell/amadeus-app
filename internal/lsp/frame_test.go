package lsp

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func TestFrameRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	for _, body := range []string{`{"a":1}`, "", strings.Repeat("ş", 100000)} {
		if err := WriteFrame(&buf, []byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	r := bufio.NewReader(&buf)
	for _, want := range []string{`{"a":1}`, "", strings.Repeat("ş", 100000)} {
		got, err := ReadFrame(r, MaxMessage)
		if err != nil || string(got) != want {
			t.Fatalf("got %d bytes, %v; want %d", len(got), err, len(want))
		}
	}
	if _, err := ReadFrame(r, MaxMessage); err != io.EOF {
		t.Fatalf("end of stream = %v", err)
	}
}

func TestFrameSplitReads(t *testing.T) {
	msg := "Content-Length: 11\r\nContent-Type: application/vscode-jsonrpc; charset=utf-8\r\n\r\nhello world"
	r := bufio.NewReaderSize(iotest.OneByteReader(strings.NewReader(msg)), 16)
	got, err := ReadFrame(r, MaxMessage)
	if err != nil || string(got) != "hello world" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestFrameHeaderNameIsCaseInsensitive(t *testing.T) {
	got, err := ReadFrame(bufio.NewReader(strings.NewReader("content-length: 2\r\n\r\nok")), MaxMessage)
	if err != nil || string(got) != "ok" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestFrameRefusesWhatIsNotAFrame(t *testing.T) {
	cases := map[string]struct {
		in   string
		want error
	}{
		"no length":      {"Content-Type: x\r\n\r\nabc", ErrBadFrame},
		"not a number":   {"Content-Length: abc\r\n\r\n", ErrBadFrame},
		"negative":       {"Content-Length: -5\r\n\r\n", ErrBadFrame},
		"no colon":       {"garbage\r\n\r\n", ErrBadFrame},
		"giant":          {"Content-Length: 33554433\r\n\r\n", ErrTooLarge},
		"giant digits":   {"Content-Length: 99999999999999999999\r\n\r\n", ErrBadFrame},
		"long header":    {"X: " + strings.Repeat("a", 70000) + "\r\n\r\n", ErrBadFrame},
		"many headers":   {strings.Repeat("X: 1\r\n", 100) + "\r\n", ErrBadFrame},
		"short body":     {"Content-Length: 10\r\n\r\nabc", io.ErrUnexpectedEOF},
		"cut in headers": {"Content-Length: 3\r\n", io.ErrUnexpectedEOF},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ReadFrame(bufio.NewReaderSize(strings.NewReader(c.in), 4096), MaxMessage)
			if !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
		})
	}
}

func TestFrameAcceptsTheLimitExactly(t *testing.T) {
	body := bytes.Repeat([]byte("x"), 1<<20)
	var buf bytes.Buffer
	_ = WriteFrame(&buf, body)
	if got, err := ReadFrame(bufio.NewReader(&buf), len(body)); err != nil || len(got) != len(body) {
		t.Fatalf("%d, %v", len(got), err)
	}
	buf.Reset()
	_ = WriteFrame(&buf, body)
	if _, err := ReadFrame(bufio.NewReader(&buf), len(body)-1); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v", err)
	}
	if err := WriteFrame(io.Discard, make([]byte, MaxMessage+1)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("write of a giant message: %v", err)
	}
}
