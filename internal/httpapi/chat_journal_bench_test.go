package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/chatjournal"
	"amadeus/internal/router"
)

var journalBenchSizes = []int{200, 600, 1200, 2000}

// journalBenchEvents builds a stream-like sequence: text delta, tool_use,
// tool_result, repeating, with 200 B - 2 KB bodies.
func journalBenchEvents(n int) []router.StreamEvent {
	evs := make([]router.StreamEvent, 0, n)
	for i := 0; len(evs) < n; i++ {
		size := journalBenchSizes[i%len(journalBenchSizes)]
		call := fmt.Sprintf("call-%d", i)
		body := strings.Repeat("x", size)
		evs = append(evs,
			router.StreamEvent{Type: "text", Delta: body},
			router.StreamEvent{Type: "tool_use", Tool: "Bash", CallID: call, Input: json.RawMessage(`{"command":"` + body + `"}`)},
			router.StreamEvent{Type: "tool_result", Tool: "Bash", CallID: call, Output: body},
		)
	}
	return evs[:n]
}

// paceEvery sleeps one millisecond after every 5 events (200us/event on
// average). Sleeping, not spinning: eight busy-waiting turns would starve the
// journal's writer goroutine of CPU and the benchmark would measure that.
const paceBatch = 5

// BenchmarkJournalTurnSide measures what a turn goroutine pays per event for
// the journal (journalTurn.Event: accumulate + Append = bounded channel send):
//
//	off   nil recorder, i.e. the default
//	on    recorder over a real journal
//
// for 1 and 8 concurrent turns of 5000 events each, "burst" (no pause between
// events: an overload stress, far faster than any model streams) and "paced"
// (200us between events per turn). Each event is timed individually; floor is
// the cost of the timing itself, subtract it from "off".
func BenchmarkJournalTurnSide(b *testing.B) {
	const events = 5000
	evs := journalBenchEvents(events)
	for _, mode := range []string{"off", "on"} {
		for _, turns := range []int{1, 8} {
			for _, pace := range []time.Duration{0, 200 * time.Microsecond} {
				name := fmt.Sprintf("%s/turns=%d/%s", mode, turns, map[bool]string{true: "burst", false: "paced"}[pace == 0])
				b.Run(name, func(b *testing.B) {
					var cj *ChatJournal
					var j *chatjournal.Journal
					if mode == "on" {
						var err error
						j, err = chatjournal.Open(filepath.Join(b.TempDir(), "j.db"), chatjournal.Options{})
						if err != nil {
							b.Fatal(err)
						}
						defer func() { _ = j.Close(context.Background()) }()
						cj = NewChatJournal(j)
					}
					deps := chatStreamDeps{journal: cj}
					var all []int64
					b.ResetTimer()
					for it := 0; it < b.N; it++ {
						var mu sync.Mutex
						var wg sync.WaitGroup
						for tn := 0; tn < turns; tn++ {
							wg.Add(1)
							go func(tn int) {
								defer wg.Done()
								rec := deps.beginJournal(chatStreamRequest{Prompt: "bench", ConversationID: fmt.Sprintf("c%d", tn),
									ClientMessageID: fmt.Sprintf("m%d-%d", it, tn)}, fmt.Sprintf("turn-%d-%d", it, tn))
								lat := make([]int64, 0, events)
								for i, ev := range evs {
									if pace > 0 && i%paceBatch == 0 {
										time.Sleep(pace * paceBatch)
									}
									t0 := time.Now()
									rec.Event(ev)
									lat = append(lat, int64(time.Since(t0)))
								}
								rec.Finish(context.Background(), nil)
								mu.Lock()
								all = append(all, lat...)
								mu.Unlock()
							}(tn)
						}
						wg.Wait()
						if j != nil { // each iteration is measured from an empty queue
							ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
							_ = j.Flush(ctx)
							cancel()
						}
					}
					b.StopTimer()
					sort.Slice(all, func(x, y int) bool { return all[x] < all[y] })
					var sum int64
					for _, v := range all {
						sum += v
					}
					b.ReportMetric(float64(sum)/float64(len(all)), "ns/event(mean)")
					b.ReportMetric(float64(all[len(all)*99/100]), "ns/event(p99)")
					b.ReportMetric(float64(all[len(all)-1]), "ns/event(max)")
					if j != nil {
						ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
						_ = j.Flush(ctx)
						cancel()
						s := j.Stats()
						b.ReportMetric(float64(s.Dropped+s.CriticalTimeouts)/float64(b.N), "dropped/op")
						b.ReportMetric(float64(s.GapRows)/float64(b.N), "gaprows/op")
						b.ReportMetric(float64(s.Written)/float64(b.N), "rowswritten/op")
						b.ReportMetric(float64(s.CommitNanosTotal)/float64(s.Batches)/1e6, "commit-ms(mean)")
						b.ReportMetric(float64(s.CommitNanosMax)/1e6, "commit-ms(max)")
					}
				})
			}
		}
	}
}

// BenchmarkJournalTimingFloor is the cost of the measurement itself
// (time.Now twice), to be subtracted from the figures above.
func BenchmarkJournalTimingFloor(b *testing.B) {
	lat := make([]int64, 0, b.N)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		t0 := time.Now()
		lat = append(lat, int64(time.Since(t0)))
	}
	sort.Slice(lat, func(x, y int) bool { return lat[x] < lat[y] })
	b.ReportMetric(float64(lat[len(lat)*99/100]), "ns/event(p99)")
}
