package chatjournal

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

var benchSizes = []int{200, 600, 1200, 2000}

func benchBody(i int) string { return strings.Repeat("x", benchSizes[i%len(benchSizes)]) }

func benchOpen(b *testing.B, opts Options) *Journal {
	b.Helper()
	j, err := Open(filepath.Join(b.TempDir(), "j.db"), opts)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = j.Close(context.Background()) })
	return j
}

// appendWait is a producer that never loses a row (it yields while the queue
// is full), so the benchmark measures the writer and not the drop path.
func appendWait(j *Journal, e Entry) {
	for {
		err := j.Append(e)
		if !errors.Is(err, ErrQueueFull) {
			return
		}
		runtime.Gosched()
	}
}

// BenchmarkWriterThroughput: rows per second the single writer commits
// (distinct items, 200 B - 2 KB bodies, no coalescing possible).
func BenchmarkWriterThroughput(b *testing.B) {
	j := benchOpen(b, Options{})
	b.ResetTimer()
	start := time.Now()
	for i := 0; i < b.N; i++ {
		appendWait(j, Entry{Session: "s", Kind: KindItem, TurnID: "t", ItemID: "turn:t:" + itoa(i), Revision: 1,
			Data: ItemData{Type: TypeText, Text: benchBody(i)}})
	}
	if err := j.Flush(context.Background()); err != nil {
		b.Fatal(err)
	}
	el := time.Since(start)
	b.ReportMetric(float64(b.N)/el.Seconds(), "rows/s")
	s := j.Stats()
	b.ReportMetric(float64(s.Written)/float64(maxU(s.Batches, 1)), "rows/batch")
}

func maxU(a, b uint64) uint64 {
	if a > b {
		return a
	}
	return b
}

// BenchmarkReadPage100k: one page (200 rows) from the middle of a 100k-row log
// through the PK range scan, while nothing else is writing.
func BenchmarkReadPage100k(b *testing.B) {
	j := benchOpen(b, Options{QueueSize: 1 << 16, MaxBatch: 1024})
	const total = 100_000
	for i := 0; i < total; i++ {
		appendWait(j, Entry{Session: "s", Kind: KindItem, TurnID: "t", ItemID: "turn:t:" + itoa(i), Revision: 1,
			Data: ItemData{Type: TypeText, Text: benchBody(i)}})
	}
	if err := j.Flush(context.Background()); err != nil {
		b.Fatal(err)
	}
	ctx := context.Background()
	b.ResetTimer()
	var rows int
	for i := 0; i < b.N; i++ {
		p, err := j.Read(ctx, "s", 1, 50_000, 200, 0)
		if err != nil || p.Reset != nil || len(p.Rows) != 200 {
			b.Fatalf("page: %v %+v rows=%d", err, p.Reset, len(p.Rows))
		}
		rows += len(p.Rows)
	}
	b.ReportMetric(float64(rows)/float64(b.N), "rows/page")
}

// BenchmarkReadPage100kWhileWriting: the same page read while the writer is busy.
func BenchmarkReadPage100kWhileWriting(b *testing.B) {
	j := benchOpen(b, Options{QueueSize: 1 << 16, MaxBatch: 1024})
	for i := 0; i < 100_000; i++ {
		appendWait(j, Entry{Session: "s", Kind: KindItem, TurnID: "t", ItemID: "turn:t:" + itoa(i), Revision: 1,
			Data: ItemData{Type: TypeText, Text: benchBody(i)}})
	}
	if err := j.Flush(context.Background()); err != nil {
		b.Fatal(err)
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			appendWait(j, Entry{Session: "w", Kind: KindItem, TurnID: "t", ItemID: "turn:t:" + itoa(i), Revision: 1,
				Data: ItemData{Type: TypeText, Text: benchBody(i)}})
		}
	}()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if p, err := j.Read(context.Background(), "s", 1, 50_000, 200, 0); err != nil || len(p.Rows) != 200 {
			b.Fatalf("page: %v rows=%d", err, len(p.Rows))
		}
	}
	b.StopTimer()
	close(stop)
	<-done
}

// BenchmarkAppendEnqueue: cost the caller pays per Append (queue not full).
func BenchmarkAppendEnqueue(b *testing.B) {
	j := benchOpen(b, Options{QueueSize: 1 << 20})
	e := Entry{Session: "s", Kind: KindItem, TurnID: "t", Revision: 1, Data: ItemData{Type: TypeText, Text: benchBody(1)}}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		e.ItemID = "turn:t:x"
		if err := j.Append(e); err != nil {
			b.Fatal(err)
		}
	}
}
