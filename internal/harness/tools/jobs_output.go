package tools

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
)

// jobMatchChunk is the most of one line a pattern is matched against at a
// time; a longer line is matched in consecutive pieces of this size (a match
// that straddles two pieces is missed). Matching runs on the job's write
// path, so this, with the pattern's program size (monitorMaxProgram), is
// what bounds the cost of one match: RE2 is linear, but linear in piece
// length x program size. Measured worst case for a 300-instruction program
// on a 4 KiB piece: about 7 ms (H2-4-RAPOR.md, "Düzeltme turu 1").
const jobMatchChunk = 4 << 10

// jobOutput is where a background job's stdout and stderr go (H2.4).
//
// Three views of one stream, every one of them bounded in memory:
//   - file: the whole output in the session's spill directory (64 MiB cap,
//     0600), so Read pages through it while the job is still running. Nil
//     when spill is off or the file could not be opened.
//   - seg: head + tail of the output since the last Monitor/TaskStop read
//     (the per-job read cursor); take renders it and starts a fresh one.
//   - carry: the current unfinished line (at most jobMatchChunk bytes), so a
//     pattern sees whole lines even when a line arrives in several writes.
//
// Two locks: mu guards the first two, matchMu the line matching (carry,
// watchers). Matching never holds mu, so a slow pattern does not block take,
// unread or another Monitor of the same job. A Write updates the views and
// then matches; watch takes matchMu, then mu, so a line is either in the
// backlog it returns or matched by the new watcher (possibly both), never
// neither.
type jobOutput struct {
	mu   sync.Mutex
	file *spillFile
	path string
	// note says why the file is missing or incomplete ("" when it is fine).
	note string

	seg        *outputCapture
	totalLines int64

	// denied: the job's output, all of it and not only what has not been read,
	// held "Operation not permitted" (the sandbox note must not depend on which
	// Monitor call took the text). denyTail is the end of the last write, so a
	// marker split between two writes is still seen.
	denied   bool
	denyTail []byte
	// bypassed: the person let this job out of the cage (H5.2e); a denial in
	// its output is not the cage's.
	bypassed bool
	// net: the command under the list of sites; nil when it is not.
	net *commandNet
	// onCageFail runs when a job that ran inside the cage ends with a non-zero
	// exit; denied: the cage's refusal showed in its output (H5.2e).
	onCageFail func(denied bool)

	matchMu sync.Mutex
	carry   []byte
	// split: the last piece matched was cut at jobMatchChunk, not at a
	// newline, so a newline arriving next ends that line (it is not an empty
	// line of its own).
	split    bool
	watchers []*jobWatcher
}

// jobWatcher is one Monitor waiting for a pattern; hit is closed on the
// first matching line.
type jobWatcher struct {
	re   *regexp.Regexp
	hit  chan struct{}
	done bool
}

func newJobOutput(file *spillFile, note string, lineBase int64) *jobOutput {
	o := &jobOutput{file: file, note: note, totalLines: lineBase}
	if file != nil {
		o.path = file.path
	}
	o.seg = o.newSegment()
	return o
}

func (o *jobOutput) newSegment() *outputCapture {
	c := newOutputCapture(bashMaxChars, SpillTarget{}, "")
	c.lineBase = o.totalLines
	return c
}

// Write never fails, like outputCapture: the command must not get EPIPE
// because its output could not be stored. os/exec calls it from one
// goroutine (stdout and stderr are the same writer).
func (o *jobOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	if o.file != nil {
		o.file.write(p)
	}
	_, _ = o.seg.Write(p)
	o.totalLines += int64(bytes.Count(p, []byte{'\n'}))
	o.noteDenial(p)
	o.mu.Unlock()

	o.matchMu.Lock()
	o.feedLines(p)
	o.matchMu.Unlock()
	return len(p), nil
}

// noteDenial records the denial marker (mu held).
func (o *jobOutput) noteDenial(p []byte) {
	if o.denied {
		return
	}
	marker := []byte(sandboxDenialMarker)
	keep := len(marker) - 1
	found := bytes.Contains(p, marker)
	if !found && len(o.denyTail) > 0 {
		// Only the seam between the two writes needs a look.
		head := p[:min(len(p), keep)]
		found = bytes.Contains(append(append([]byte(nil), o.denyTail...), head...), marker)
	}
	if found {
		o.denied, o.denyTail = true, nil
		return
	}
	if len(p) >= keep {
		o.denyTail = append(o.denyTail[:0], p[len(p)-keep:]...)
		return
	}
	o.denyTail = append(o.denyTail, p...)
	if len(o.denyTail) > keep {
		o.denyTail = append(o.denyTail[:0], o.denyTail[len(o.denyTail)-keep:]...)
	}
}

// sawDenial reports whether any output so far held the denial marker.
func (o *jobOutput) sawDenial() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.denied
}

// adoptCarry seeds carry with the unfinished last line printed before a
// timeout handoff, so the line the job completes afterwards is matched
// whole. Called before the job's first Write.
func (o *jobOutput) adoptCarry(part []byte) {
	o.matchMu.Lock()
	defer o.matchMu.Unlock()
	o.carry = append(o.carry[:0], part...)
}

// feedLines matches every line p completes, in pieces of at most
// jobMatchChunk bytes, against the waiting watchers and keeps the
// unfinished rest in carry.
func (o *jobOutput) feedLines(p []byte) {
	for len(p) > 0 {
		room := jobMatchChunk - len(o.carry)
		if i := bytes.IndexByte(p[:min(len(p), room)], '\n'); i >= 0 {
			o.carry = append(o.carry, p[:i]...)
			if !(o.split && len(o.carry) == 0) {
				o.matchLine(o.carry)
			}
			o.carry, o.split = o.carry[:0], false
			p = p[i+1:]
			continue
		}
		if len(p) < room {
			o.carry = append(o.carry, p...)
			return
		}
		o.carry = append(o.carry, p[:room]...)
		o.matchLine(o.carry)
		o.carry, o.split = o.carry[:0], true
		p = p[room:]
	}
}

func (o *jobOutput) matchLine(line []byte) {
	if len(o.watchers) == 0 {
		return
	}
	kept := o.watchers[:0]
	for _, w := range o.watchers {
		if !w.done && w.re.Match(line) {
			w.done = true
			close(w.hit)
			continue
		}
		kept = append(kept, w)
	}
	o.watchers = kept
}

// watch registers re against lines completed from now on, and returns the
// backlog (lines completed since the last read but before now) to be checked
// by the caller without holding any lock. The unfinished line in carry is
// not backlog: it is matched by Write when it completes.
func (o *jobOutput) watch(re *regexp.Regexp) (*jobWatcher, jobBacklog) {
	o.matchMu.Lock()
	defer o.matchMu.Unlock()
	w := &jobWatcher{re: re, hit: make(chan struct{})}
	o.watchers = append(o.watchers, w)

	o.mu.Lock()
	defer o.mu.Unlock()
	backlog := jobBacklog{path: o.path, lines: o.totalLines - o.seg.lineBase}
	if o.file != nil {
		backlog.start = o.seg.lineBase
		backlog.end = o.totalLines
		backlog.capped = o.file.capped
	}
	if o.file == nil || o.file.capped {
		// No complete copy on disk: fall back to the in-memory view of the
		// segment (all of it while it fits, head + tail once it did not).
		backlog.memory = o.seg.memoryView()
	}
	return w, backlog
}

func (o *jobOutput) unwatch(w *jobWatcher) {
	o.matchMu.Lock()
	defer o.matchMu.Unlock()
	for i, x := range o.watchers {
		if x == w {
			o.watchers = append(o.watchers[:i], o.watchers[i+1:]...)
			return
		}
	}
}

// jobBacklog is the part of the unread segment that was already written
// when a Monitor with a pattern started.
type jobBacklog struct {
	path       string
	start, end int64 // file line range [start, end), 0-based
	lines      int64
	capped     bool
	memory     []byte
}

// matches reports whether any completed backlog line matches re, piece by
// piece like the write path. The file is read a piece at a time (bounded by
// its 64 MiB cap), never into memory whole. stop is asked before every
// piece; when it says so the scan ends at once with stopped=true - a
// cancelled call, a wait that ran out, or a match the live watcher already
// found. That check is what bounds a Monitor over a large unread backlog:
// between two checks there is at most one piece of matching.
func (b jobBacklog) matches(re *regexp.Regexp, stop func() bool) (matched, stopped bool) {
	if b.lines <= 0 {
		return false, false
	}
	if b.memory != nil {
		lines := bytes.Split(b.memory, []byte{'\n'})
		// The last element is the unfinished line (or empty after a '\n').
		for _, line := range lines[:len(lines)-1] {
			for first := true; first || len(line) > 0; first = false {
				if stop() {
					return false, true
				}
				piece := line[:min(len(line), jobMatchChunk)]
				if re.Match(piece) {
					return true, false
				}
				line = line[len(piece):]
			}
		}
		if b.capped {
			return false, false
		}
	}
	if b.path == "" || b.end <= b.start {
		return false, false
	}
	f, err := os.Open(b.path)
	if err != nil {
		return false, false
	}
	defer f.Close()
	// A buffer of exactly one piece: ReadSlice hands out a line, or the next
	// jobMatchChunk bytes of a longer one (ErrBufferFull).
	r := bufio.NewReaderSize(f, jobMatchChunk)
	var n int64
	split := false
	for n < b.end {
		if stop() {
			return false, true
		}
		piece, err := r.ReadSlice('\n')
		ended := err == nil
		if err != nil && err != bufio.ErrBufferFull {
			// EOF: the rest is an unfinished line, not backlog.
			return false, false
		}
		if ended {
			piece = piece[:len(piece)-1]
		}
		if n >= b.start && !(split && ended && len(piece) == 0) && re.Match(piece) {
			return true, false
		}
		split = !ended
		if ended {
			n++
		}
	}
	return false, false
}

// take renders the output since the last read and moves the read cursor to
// the end: head + tail within the Bash budget, the marker naming the job's
// file with a Read offset counted from the file's start.
func (o *jobOutput) take() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	seg := o.seg
	o.seg = o.newSegment()
	note := o.note
	if o.file != nil && o.file.capped {
		note = fmt.Sprintf("dosya %s sınırında kesildi, sonrası dosyada yok", formatSize(o.file.max))
	}
	return strings.TrimRight(seg.render(o.path, note), "\n")
}

// unread reports whether output arrived since the last read.
func (o *jobOutput) unread() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.seg.Total() > 0
}

// filePath is the job's output file ("" when there is none).
func (o *jobOutput) filePath() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.path
}

// finish closes the file once the process and its pipes are done (no Write
// comes after it). A file that could not be written completely is removed
// (spillFile.close) and no longer named.
func (o *jobOutput) finish() {
	o.matchMu.Lock()
	if len(o.carry) > 0 {
		o.matchLine(o.carry)
		o.carry = o.carry[:0]
	}
	o.matchMu.Unlock()

	o.mu.Lock()
	defer o.mu.Unlock()
	if o.file == nil {
		return
	}
	if err := o.file.close(); err != nil {
		o.path, o.note = "", "tam çıktı dosyaya yazılamadı"
	}
	// close keeps max/capped readable; take still reports the cap.
}

// memoryView is a copy of what the capture holds: the whole text while it
// fits, otherwise head and tail joined by a newline (the gap is a line break
// the scan treats as one).
func (c *outputCapture) memoryView() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.overflowed {
		return append([]byte(nil), c.small...)
	}
	out := append([]byte(nil), c.small[:min(len(c.small), c.headN)]...)
	out = append(out, '\n')
	return append(out, c.tail...)
}

// unfinishedLine is the end of the output after its last newline - the line
// a command was in the middle of printing - at most max bytes of it (its
// end, when longer).
func (c *outputCapture) unfinishedLine(max int) []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	view := c.small
	if c.overflowed {
		view = c.tail
	}
	part := view[bytes.LastIndexByte(view, '\n')+1:]
	if len(part) > max {
		part = part[len(part)-max:]
	}
	return append([]byte(nil), part...)
}
