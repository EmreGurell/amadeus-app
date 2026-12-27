package cliexec

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

const (
	codexRolloutPollInterval   = 100 * time.Millisecond
	codexRolloutReadChunkBytes = 64 << 10
	maxCodexRolloutLineBytes   = 8 << 20
	// codexRolloutReadBytes bounds one read; the rest is the next read's. It is
	// more than a longest line, so every read can finish one.
	codexRolloutReadBytes = 2 * maxCodexRolloutLineBytes
)

// codexRolloutReader follows one thread's rollout file as codex appends to it
// and hands over each whole line once. Lines written before the turn (a
// resumed or branched thread) are skipped. A file that is missing or cannot be
// read yields no lines and is tried again on the next read.
type codexRolloutReader struct {
	home     string
	threadID string
	onLine   func(line []byte, now time.Time)
	// stop, when set, ends a read between two chunks.
	stop func() bool

	filePath       string
	offset         int64
	fileSeen       bool
	readFailed     bool // the last read found the file but could not open it
	more           bool // the last read left bytes that were already there
	lastFileChange time.Time
	pendingLine    []byte
	discardLine    bool
}

func newCodexRolloutReader(codexHome, threadID string, onLine func([]byte, time.Time)) *codexRolloutReader {
	reader := &codexRolloutReader{home: codexHome, onLine: onLine}
	reader.setInitialThreadID(threadID)
	return reader
}

// setThreadID points the reader at threadID's file and reports whether that
// is another thread than before.
func (r *codexRolloutReader) setThreadID(threadID string) bool {
	if !safeCodexPathComponent(threadID) || r.threadID == threadID {
		return false
	}
	r.threadID = threadID
	r.filePath = ""
	r.offset = 0
	r.fileSeen = false
	r.readFailed = false
	r.more = false
	r.lastFileChange = time.Time{}
	r.pendingLine = nil
	r.discardLine = false
	return true
}

func (r *codexRolloutReader) setInitialThreadID(threadID string) {
	r.setThreadID(threadID)
	if threadID == "" || r.threadID != threadID {
		return
	}
	if path, err := findCodexRollout(r.home, threadID); err == nil && path != "" {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			r.filePath = path
			r.offset = info.Size()
			r.fileSeen = true
		}
	}
}

func safeCodexPathComponent(value string) bool {
	if value == "" || filepath.Base(value) != value {
		return false
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

func findCodexRollout(codexHome, threadID string) (string, error) {
	if codexHome == "" || !safeCodexPathComponent(threadID) {
		return "", nil
	}
	pattern := filepath.Join(codexHome, "sessions", "*", "*", "*", "rollout-*-"+threadID+".jsonl")
	paths, err := filepath.Glob(pattern)
	if err != nil || len(paths) == 0 {
		return "", err
	}
	sort.Slice(paths, func(i, j int) bool {
		left, leftErr := os.Stat(paths[i])
		right, rightErr := os.Stat(paths[j])
		if leftErr != nil || rightErr != nil {
			return paths[i] > paths[j]
		}
		return left.ModTime().After(right.ModTime())
	})
	return paths[0], nil
}

// read hands over the lines appended since the last read, as far as one read
// goes; more says there is a rest.
func (r *codexRolloutReader) read(now time.Time) {
	r.more = false
	if r.threadID == "" {
		return
	}
	if r.filePath == "" {
		path, err := findCodexRollout(r.home, r.threadID)
		if err != nil || path == "" {
			return
		}
		r.filePath = path
		r.fileSeen = true
		r.lastFileChange = now
	}
	r.readFailed = true
	file, err := os.Open(r.filePath)
	if err != nil {
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return
	}
	r.readFailed = false
	r.fileSeen = true
	if info.Size() < r.offset {
		r.offset = 0
		r.pendingLine = nil
		r.discardLine = false
	}
	if info.Size() > r.offset {
		r.readUpdates(file, info.Size(), now)
	}
}

func (r *codexRolloutReader) readUpdates(file *os.File, size int64, now time.Time) {
	reader := io.NewSectionReader(file, r.offset, min(size-r.offset, codexRolloutReadBytes))
	buffer := make([]byte, codexRolloutReadChunkBytes)
	readAny := false
	for r.stop == nil || !r.stop() {
		n, err := reader.Read(buffer)
		if n > 0 {
			readAny = true
			r.offset += int64(n)
			r.consume(buffer[:n], now)
		}
		if err != nil || n == 0 {
			break
		}
	}
	if readAny {
		r.lastFileChange = now
		r.more = r.offset < size
	}
}

func (r *codexRolloutReader) consume(data []byte, now time.Time) {
	remaining := data
	for len(remaining) > 0 {
		newline := bytes.IndexByte(remaining, '\n')
		if newline < 0 {
			if r.discardLine {
				return
			}
			if len(r.pendingLine)+len(remaining) > maxCodexRolloutLineBytes {
				r.pendingLine = nil
				r.discardLine = true
				return
			}
			if len(r.pendingLine) == 0 {
				// Reserve once so completing a near-limit line doesn't duplicate its buffer.
				r.pendingLine = make([]byte, 0, maxCodexRolloutLineBytes)
			}
			r.pendingLine = append(r.pendingLine, remaining...)
			return
		}
		if r.discardLine {
			r.discardLine = false
		} else if len(r.pendingLine) == 0 {
			if newline <= maxCodexRolloutLineBytes {
				r.onLine(bytes.TrimSuffix(remaining[:newline], []byte{'\r'}), now)
			}
		} else {
			if len(r.pendingLine)+newline <= maxCodexRolloutLineBytes {
				r.pendingLine = append(r.pendingLine, remaining[:newline]...)
				r.onLine(bytes.TrimSuffix(r.pendingLine, []byte{'\r'}), now)
			}
			r.pendingLine = nil
		}
		remaining = remaining[newline+1:]
	}
}

// codexRolloutWatcher polls the turn's rollout on one goroutine for whatever
// the turn wants from it: generated images, ended tool calls, or both.
type codexRolloutWatcher struct {
	ctx      context.Context
	reader   *codexRolloutReader
	image    *codexImageGenRollout // nil: images are not watched
	calls    *codexCallRollout     // nil: calls are not watched
	threadID chan string
	callSync chan chan struct{}
	finish   chan struct{}
	done     chan struct{}
	once     sync.Once
}

// startCodexRolloutWatcher watches for image and calls, at least one of which
// is set. image brings its own reader; both then read through it.
func startCodexRolloutWatcher(ctx context.Context, codexHome, threadID string, image *codexImageGenRollout, calls *codexCallRollout) *codexRolloutWatcher {
	watcher := &codexRolloutWatcher{
		ctx: ctx, image: image, calls: calls,
		threadID: make(chan string, 1), callSync: make(chan chan struct{}),
		finish: make(chan struct{}), done: make(chan struct{}),
	}
	if image != nil {
		watcher.reader = image.codexRolloutReader
	} else {
		watcher.reader = newCodexRolloutReader(codexHome, threadID, nil)
	}
	if calls != nil {
		calls.reader = watcher.reader
	}
	watcher.reader.onLine = watcher.processLine
	watcher.reader.stop = func() bool { return ctx.Err() != nil }
	go watcher.run()
	return watcher
}

func (w *codexRolloutWatcher) processLine(line []byte, now time.Time) {
	if w.image != nil {
		w.image.processLine(line, now)
	}
	if w.calls != nil {
		w.calls.processLine(line)
	}
}

func (w *codexRolloutWatcher) ThreadStarted(threadID string) {
	select {
	case w.threadID <- threadID:
	default:
	}
}

// MCPCallCompleted is told that codex's stdout reported an MCP call finished,
// and returns once the rollout has been read up to that call: whoever handles
// the stdout event next finds the call's approval already withdrawn. It waits
// no longer than codexCallSyncWait, whatever the watcher is busy with, and not
// at all past the turn's end; only a withdrawal under way is waited out. A
// record that is later than that withdraws nothing, not even when the watcher
// is still busy with lines it had read (codexCallRollout.giveUpOrder).
func (w *codexRolloutWatcher) MCPCallCompleted() {
	if w.calls == nil || !w.calls.report() {
		return
	}
	timeout := time.NewTimer(codexCallSyncWait)
	defer timeout.Stop()
	synced := make(chan struct{})
	request := w.callSync
	for {
		select {
		case request <- synced:
			request = nil
		case <-synced:
			// A cancelled watcher stops short of the record.
			if w.ctx.Err() != nil {
				w.calls.giveUpOrder(true)
			}
			return
		case <-w.ctx.Done():
			w.calls.giveUpOrder(true)
			return
		case <-w.done:
			return // it can withdraw nothing any more
		case <-timeout.C:
			w.calls.giveUpOrder(false)
			return
		}
	}
}

func (w *codexRolloutWatcher) Finish() {
	w.once.Do(func() { close(w.finish) })
	<-w.done
}

func (w *codexRolloutWatcher) run() {
	defer close(w.done)
	ticker := time.NewTicker(codexRolloutPollInterval)
	defer ticker.Stop()
	finishCh := (<-chan struct{})(w.finish)
	var finishAt time.Time
	ready := make(chan struct{})
	close(ready)
	for {
		var more <-chan struct{}
		if w.reader.more {
			more = ready
		}
		select {
		case <-w.ctx.Done():
			return
		case threadID := <-w.threadID:
			w.setThreadID(threadID)
			w.poll(time.Now())
		case synced := <-w.callSync:
			w.drainThreadID()
			w.syncCalls()
			close(synced)
		case <-finishCh:
			finishAt = time.Now()
			finishCh = nil
			w.drainThreadID()
		case now := <-ticker.C:
			w.poll(now)
		case <-more:
			w.poll(time.Now())
		}
		if !finishAt.IsZero() {
			now := time.Now()
			w.poll(now)
			if w.image == nil {
				if w.reader.more && now.Sub(finishAt) < codexCallSyncWait {
					continue
				}
				return
			}
			if w.image.finishReady(now, finishAt) {
				w.image.finalize(now)
				return
			}
		}
	}
}

func (w *codexRolloutWatcher) drainThreadID() {
	for {
		select {
		case threadID := <-w.threadID:
			w.setThreadID(threadID)
		default:
			return
		}
	}
}

func (w *codexRolloutWatcher) setThreadID(threadID string) {
	if !w.reader.setThreadID(threadID) {
		return
	}
	if w.image != nil {
		w.image.reset()
	}
	if w.calls != nil {
		w.calls.reset()
	}
}

func (w *codexRolloutWatcher) poll(now time.Time) {
	if w.image != nil {
		w.image.poll(now)
	} else {
		w.reader.read(now)
	}
	if w.calls != nil {
		w.calls.checkFile(now)
	}
}

// syncCalls reads the rollout until it holds as many finished calls as stdout
// has reported, or nobody waits for that any more (MCPCallCompleted keeps the
// time), see codexCallRollout.waitForRecord.
func (w *codexRolloutWatcher) syncCalls() {
	for w.ctx.Err() == nil {
		w.poll(time.Now())
		if !w.calls.waitForRecord() {
			return
		}
		if w.reader.more {
			continue
		}
		select {
		case <-w.ctx.Done():
		case <-time.After(codexCallSyncPoll):
		}
	}
}
