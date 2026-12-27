package main

import (
	"io"
	"sync"
)

// syncWriter serializes writes to one destination.
//
// On the bridge engine the terminal has two writers: the main goroutine
// rendering the CLI's output, and the MCP server's HTTP handlers printing
// approval prompts. Without this they interleave mid-line, and in a test whose
// destination is a strings.Builder they are an outright data race (caught by
// -race, 2026-09-03). The native engine is single-goroutine and does not need
// it; sharing one wrapper is simpler than having two rules.
type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func newSyncWriter(w io.Writer) *syncWriter { return &syncWriter{w: w} }

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}
