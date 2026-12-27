package tools

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

// Output policy (H2.3a): a tool result that does not fit its budget keeps its
// BEGINNING and its END and drops the middle, marking the gap with one line.
//
// Cutting only from the end (Truncate) loses exactly the part a model most
// often needs from a build or a test run: the summary, the failing test, the
// final error are printed last. Without them the model runs the command again
// with `| tail`, which costs a turn and the command's whole runtime.
//
// The split is 40 % head, 60 % tail. The head carries what the command was
// doing (the first error of a compiler often explains the rest, a test
// runner names its package) and the tail carries how it ended; the end is the
// part a re-run with `| tail` would be after, so it gets the larger share.
const (
	headTailHeadPercent = 40
)

// HeadTail fits s into budget bytes by keeping its head and tail (see the
// output policy above). s is returned unchanged when it fits. spillPath, when
// non-empty, is named in the marker as the place the whole text can be read.
//
// Exported so other tools (WebFetch, Recall, CodeGraph, external MCP results)
// can adopt the same policy later; H2.3a wires it into Bash only.
func HeadTail(s string, budget int, spillPath string) string {
	if budget <= 0 || len(s) <= budget {
		return s
	}
	c := newOutputCapture(budget, SpillTarget{}, "")
	_, _ = c.Write([]byte(s))
	return c.render(spillPath, "")
}

// outputCapture is an io.Writer that keeps a bounded view of everything
// written to it: the whole text while it fits the budget, then only its head
// and its tail, streaming the full text to a spill file when one is
// configured. Memory stays at about budget + 2 x tail no matter how much is
// written - Bash used to hold the full output in a bytes.Buffer, and a command
// printing gigabytes took the gateway down with it.
//
// Safe for concurrent Write; os/exec already serializes writes when Stdout and
// Stderr are the same writer, the mutex makes that a property of this type.
type outputCapture struct {
	mu     sync.Mutex
	budget int
	headN  int
	tailN  int

	// small holds everything until the budget is exceeded; after that it is
	// the head (its first headN bytes are what render uses).
	small []byte
	// tail is a sliding window over the last tailN+1 bytes once overflowed.
	// The extra byte tells render whether the window starts at a line start.
	tail       []byte
	overflowed bool

	total      int64 // bytes written
	totalLines int64 // '\n' bytes written
	totalRunes int64 // UTF-8 rune starts written

	spill     SpillTarget
	spillName string
	file      *spillFile
	spillErr  error

	// lineBase is how many lines of the whole stream came before this
	// capture. Zero for a Bash call; a background job's output is read in
	// segments (jobs_output.go), and the marker's Read offset must count from
	// the start of the job's file, not of the segment.
	lineBase int64
}

func newOutputCapture(budget int, spill SpillTarget, spillName string) *outputCapture {
	head := budget * headTailHeadPercent / 100
	return &outputCapture{budget: budget, headN: head, tailN: budget - head, spill: spill, spillName: spillName}
}

func (c *outputCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := len(p)
	c.total += int64(n)
	c.totalLines += int64(bytes.Count(p, []byte{'\n'}))
	c.totalRunes += int64(countRuneStarts(p))

	if !c.overflowed {
		if len(c.small)+len(p) <= c.budget {
			c.small = append(c.small, p...)
			return n, nil
		}
		// Crossing the budget: everything so far moves to the spill file and
		// the in-memory view switches to head + tail.
		c.overflowed = true
		c.openSpill()
		c.writeSpill(c.small)
		c.appendTail(c.small)
		c.small = c.small[:min(len(c.small), c.headN)]
		if missing := c.headN - len(c.small); missing > 0 {
			c.small = append(c.small, p[:min(missing, len(p))]...)
		}
	}
	c.writeSpill(p)
	c.appendTail(p)
	// A Write never fails: the command must not get EPIPE because its output
	// could not be stored, and a spill failure only costs the full copy.
	return n, nil
}

func (c *outputCapture) appendTail(p []byte) {
	keep := c.tailN + 1
	if len(p) >= keep {
		c.tail = append(c.tail[:0], p[len(p)-keep:]...)
		return
	}
	c.tail = append(c.tail, p...)
	if len(c.tail) > 2*keep {
		n := copy(c.tail, c.tail[len(c.tail)-keep:])
		c.tail = c.tail[:n]
	}
}

func (c *outputCapture) openSpill() {
	if c.spill.Dir == "" {
		return
	}
	c.file, c.spillErr = openSpillFile(c.spill, c.spillName)
}

func (c *outputCapture) writeSpill(p []byte) {
	if c.file != nil {
		c.file.write(p)
	}
}

// lines reports how many '\n' bytes were written.
func (c *outputCapture) lines() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.totalLines
}

// Total reports how many bytes were written.
func (c *outputCapture) Total() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.total
}

// Finish closes the spill file (if any) and renders the model-facing text:
// the whole output when it fit, otherwise head + marker + tail. Trailing
// newlines are trimmed, as Bash always did.
func (c *outputCapture) Finish() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.overflowed {
		return strings.TrimRight(string(c.small), "\n")
	}
	path, note := "", ""
	if c.file != nil {
		path = c.file.path
		if c.file.capped {
			note = fmt.Sprintf("dosya %s sınırında kesildi, sonrası dosyada yok", formatSize(c.file.max))
		}
		if err := c.file.close(); err != nil && path != "" {
			path, note = "", "tam çıktı dosyaya yazılamadı"
		}
		c.file = nil
	} else if c.spillErr != nil {
		note = "tam çıktı dosyaya yazılamadı"
	}
	return c.renderLocked(path, note)
}

// detachSpill hands the capture's full-output file over to a background job
// (H2.4, a command moved to the background at its timeout): the file the
// capture already writes when its output overflowed, otherwise a new one
// holding everything captured so far. The capture never writes to it again;
// its in-memory view still renders. nil when spill is off; an error when the
// file cannot be opened.
func (c *outputCapture) detachSpill() (*spillFile, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.file != nil {
		file := c.file
		c.file = nil
		return file, nil
	}
	if c.spillErr != nil {
		return nil, c.spillErr
	}
	if c.spill.Dir == "" {
		return nil, nil
	}
	file, err := openSpillFile(c.spill, c.spillName)
	if err != nil {
		c.spillErr = err
		return nil, err
	}
	// Not overflowed (an overflowed capture with spill on has its file):
	// small is the whole output so far.
	file.write(c.small)
	return file, nil
}

func (c *outputCapture) render(path, note string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.renderLocked(path, note)
}

// renderLocked cuts the head back to a line end and the tail forward to a
// line start, so the model never reads half a line as if it were whole. When
// that would throw away more than half of a side's share (one huge line), the
// side is cut on a rune boundary instead.
func (c *outputCapture) renderLocked(path, note string) string {
	if !c.overflowed {
		return string(c.small)
	}
	head := c.small[:min(len(c.small), c.headN)]
	if i := bytes.LastIndexByte(head, '\n'); i >= 0 && i+1 >= c.headN/2 {
		head = head[:i+1]
	} else {
		// Drop a rune the cut split in two: find where the last rune starts
		// and keep it only if all of its bytes are inside the head.
		start := len(head) - 1
		for start > 0 && !utf8.RuneStart(head[start]) {
			start--
		}
		if start >= 0 && !utf8.FullRune(head[start:]) {
			head = head[:start]
		}
	}

	window := c.tail
	var tail []byte
	if len(window) <= c.tailN {
		tail = window
	} else {
		prev := window[len(window)-c.tailN-1]
		tail = window[len(window)-c.tailN:]
		if prev != '\n' {
			if i := bytes.IndexByte(tail, '\n'); i >= 0 && len(tail)-(i+1) >= c.tailN/2 {
				tail = tail[i+1:]
			} else {
				start := 0
				for start < len(tail) && !utf8.RuneStart(tail[start]) {
					start++
				}
				tail = tail[start:]
			}
		}
	}

	headLines := int64(bytes.Count(head, []byte{'\n'}))
	omittedBytes := c.total - int64(len(head)) - int64(len(tail))
	omittedRunes := c.totalRunes - int64(countRuneStarts(head)) - int64(countRuneStarts(tail))
	omittedLines := c.totalLines - headLines - int64(bytes.Count(tail, []byte{'\n'}))
	// A gap that does not end on a newline still dropped (part of) one line.
	if omittedBytes > 0 && !lineStartAfterGap(c, tail) {
		omittedLines++
	}
	// Whether the head ends on a newline or inside a line, the gap starts in
	// line headLines+1 - the number Read's offset takes.
	firstLine := c.lineBase + headLines + 1

	var b strings.Builder
	b.Grow(len(head) + len(tail) + 200)
	b.Write(head)
	if len(head) > 0 && head[len(head)-1] != '\n' {
		b.WriteByte('\n')
	}
	b.WriteString(headTailMarker(omittedLines, omittedRunes, firstLine, path, note))
	b.WriteByte('\n')
	b.WriteString(strings.TrimRight(string(tail), "\n"))
	return b.String()
}

// lineStartAfterGap reports whether tail begins exactly at a line start,
// i.e. the byte just before it (the last omitted byte) was a newline.
func lineStartAfterGap(c *outputCapture, tail []byte) bool {
	idx := len(c.tail) - len(tail) - 1
	if idx < 0 {
		return true
	}
	return c.tail[idx] == '\n'
}

// headTailMarker is the single line standing where the middle was. It says
// how much is missing and where the omitted range starts (Read's offset is a
// 1-based line), and - when the full text was kept - which file holds it.
func headTailMarker(lines, runes, firstLine int64, path, note string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[... %s satır (%s karakter) atlandı", groupDigits(lines), groupDigits(runes))
	if firstLine > 0 {
		fmt.Fprintf(&b, ", %s. satırdan başlayarak", groupDigits(firstLine))
	}
	if path != "" {
		fmt.Fprintf(&b, "; tam çıktı: %s — %s ile offset/limit vererek oku", path, ToolRead)
	}
	if note != "" {
		b.WriteString("; ")
		b.WriteString(note)
	}
	b.WriteString("]")
	return b.String()
}

// groupDigits writes n with a space between thousands ("612 340"): a long
// count is read at a glance that way.
func groupDigits(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	var b strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(' ')
		}
		b.WriteRune(r)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

func formatSize(n int64) string {
	switch {
	case n >= 1<<20 && n%(1<<20) == 0:
		return fmt.Sprintf("%d MiB", n>>20)
	case n >= 1<<10 && n%(1<<10) == 0:
		return fmt.Sprintf("%d KiB", n>>10)
	default:
		return fmt.Sprintf("%d bayt", n)
	}
}

func countRuneStarts(p []byte) int {
	n := 0
	for _, b := range p {
		if utf8.RuneStart(b) {
			n++
		}
	}
	return n
}
