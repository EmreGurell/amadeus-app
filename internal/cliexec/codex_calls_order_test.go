package cliexec

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"amadeus/internal/router"
)

// The order between a call's withdrawal and its result. All of it runs on
// synctest's clock: file reads take no time there, only the waits do, so the
// durations below are exact however loaded the machine is.

// syncTook reports how long stdout was held for one finished call.
func syncTook(w *codexRolloutWatcher) time.Duration {
	started := time.Now()
	w.MCPCallCompleted()
	return time.Since(started)
}

func wantCalls(t *testing.T, l *callLog, want ...string) {
	t.Helper()
	if got := l.got(); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func (l *callLog) setWaiting(waiting bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.waiting = waiting
}

// settle lets the watcher poll what is in the file now.
func settle() {
	time.Sleep(2 * codexRolloutPollInterval)
	synctest.Wait()
}

func wantOneWarning(t *testing.T, out, reason, home string) {
	t.Helper()
	if strings.Count(out, "\n") != 1 || !strings.Contains(out, "izlenemiyor ("+reason) || strings.Contains(out, home) {
		t.Fatalf("log = %q, want one line with %q and no path", out, reason)
	}
}

func cellLines(item string) string {
	return strings.Join([]string{execLine(item, "c-"+item), execOutLine("c-"+item, runningText("9")),
		waitLine("w-"+item, "9", true), waitOutLine("w-"+item, terminatedText)}, "\n") + "\n"
}

func TestCodexCallOrderRecordShortlyAfterStdout(t *testing.T) {
	logged := captureLog(t)
	home := t.TempDir()
	path := testCodexRolloutPath(t, home, testCallThread)
	appendFile(t, path, "")
	synctest.Test(t, func(t *testing.T) {
		l := callLog{waiting: true}
		w := startCallWatcher(t, home, "", &l)
		w.ThreadStarted(testCallThread)
		time.AfterFunc(60*time.Millisecond, func() {
			appendFile(t, path, mcpDoneLine(testCallThread, "exec-1", "failed")+"\n")
		})
		if took := syncTook(w); took < 60*time.Millisecond || took >= codexCallSyncWait {
			t.Fatalf("stdout held for %v", took)
		}
		wantCalls(t, &l, "ended exec-1")
		synctest.Wait()
		if out := logged(); out != "" {
			t.Fatalf("log = %q", out)
		}
	})
}

// A rollout that never records calls (another history format) costs the wait
// once.
func TestCodexCallOrderGivenUpOnce(t *testing.T) {
	logged := captureLog(t)
	home := t.TempDir()
	path := testCodexRolloutPath(t, home, testCallThread)
	appendFile(t, path, "")
	synctest.Test(t, func(t *testing.T) {
		l := callLog{waiting: true}
		w := startCallWatcher(t, home, testCallThread, &l)
		if took := syncTook(w); took != codexCallSyncWait {
			t.Fatalf("missing record held stdout for %v", took)
		}
		wantCalls(t, &l, "unordered")
		for range 3 {
			if took := syncTook(w); took != 0 {
				t.Fatalf("held stdout again for %v", took)
			}
		}
		// Every result that goes out from here may be a waiting call's.
		wantCalls(t, &l, "unordered", "unordered", "unordered", "unordered")
		// The records come after all: a call's withdraws nothing, a cell's is
		// still told.
		appendFile(t, path, mcpDoneLine(testCallThread, "exec-1", "failed")+"\n"+cellLines("ctc_1"))
		settle()
		wantCalls(t, &l, "unordered", "unordered", "unordered", "unordered", "cell ctc_1")
		wantOneWarning(t, logged(), "çağrı tamamlanma kaydı görülmedi", home)
	})
}

func TestCodexCallOrderNothingWaiting(t *testing.T) {
	home := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		var l callLog // nothing waits on a person, and there is no file
		w := startCallWatcher(t, home, testCallThread, &l)
		for range 10 {
			if took := syncTook(w); took != 0 {
				t.Fatalf("stdout held for %v", took)
			}
		}
		wantCalls(t, &l)
		// Nothing was given up by that: the next call that matters is waited
		// for, past the records of the ones that did not.
		l.setWaiting(true)
		path := testCodexRolloutPath(t, home, testCallThread)
		appendFile(t, path, strings.Repeat(mcpDoneLine(testCallThread, "exec-0", "completed")+"\n", 10))
		time.AfterFunc(50*time.Millisecond, func() {
			appendFile(t, path, mcpDoneLine(testCallThread, "exec-1", "failed")+"\n")
		})
		w.MCPCallCompleted()
		if got := l.got(); len(got) != 11 || got[10] != "ended exec-1" {
			t.Fatalf("got %v", got)
		}
	})
}

func TestCodexCallOrderFileAppearsInTime(t *testing.T) {
	logged := captureLog(t)
	home := t.TempDir()
	path := testCodexRolloutPath(t, home, testCallThread)
	synctest.Test(t, func(t *testing.T) {
		l := callLog{waiting: true}
		w := startCallWatcher(t, home, "", &l)
		w.ThreadStarted(testCallThread)
		time.AfterFunc(400*time.Millisecond, func() {
			appendFile(t, path, mcpDoneLine(testCallThread, "exec-1", "failed")+"\n")
		})
		if took := syncTook(w); took < 400*time.Millisecond || took >= codexCallSyncWait {
			t.Fatalf("stdout held for %v", took)
		}
		wantCalls(t, &l, "ended exec-1")
		synctest.Wait()
		if out := logged(); out != "" {
			t.Fatalf("log = %q", out)
		}
	})
}

func TestCodexCallOrderFileAppearsTooLate(t *testing.T) {
	logged := captureLog(t)
	home := t.TempDir()
	path := testCodexRolloutPath(t, home, testCallThread)
	synctest.Test(t, func(t *testing.T) {
		l := callLog{waiting: true}
		w := startCallWatcher(t, home, "", &l)
		w.ThreadStarted(testCallThread)
		if took := syncTook(w); took != codexCallSyncWait {
			t.Fatalf("missing file held stdout for %v", took)
		}
		wantCalls(t, &l, "unordered")
		// The cell's end is read after the call's, so the call's was read.
		appendFile(t, path, mcpDoneLine(testCallThread, "exec-1", "failed")+"\n"+cellLines("ctc_1"))
		settle()
		wantCalls(t, &l, "unordered", "cell ctc_1")
		wantOneWarning(t, logged(), "dosya bulunamadı", home)
	})
}

func TestCodexCallOrderNoFile(t *testing.T) {
	logged := captureLog(t)
	home := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		l := callLog{waiting: true}
		w := startCallWatcher(t, home, testCallThread, &l)
		if took := syncTook(w); took != codexCallSyncWait {
			t.Fatalf("missing file held stdout for %v", took)
		}
		if took := syncTook(w); took != 0 {
			t.Fatalf("held stdout again for %v", took)
		}
		time.Sleep(2 * codexCallFileWait)
		wantOneWarning(t, logged(), "dosya bulunamadı", home)
		w.Finish()
		wantCalls(t, &l, "unordered", "unordered")
	})
}

// Without a call to wait for, a missing file is only logged, and late.
func TestCodexCallRolloutMissingFileIsLoggedOnce(t *testing.T) {
	logged := captureLog(t)
	synctest.Test(t, func(t *testing.T) {
		calls := testCallRollout(&callLog{})
		now := time.Now()
		calls.checkFile(now)
		synctest.Wait()
		if out := logged(); out != "" {
			t.Fatalf("logged before the file had time to appear: %q", out)
		}
		for i := range 4 {
			calls.checkFile(now.Add(time.Duration(i) * codexCallFileWait))
		}
		synctest.Wait()
		wantOneWarning(t, logged(), "dosya bulunamadı", "sessions")
	})
}

// stuckLog makes the log block on the watch's line until release is called.
// Within a synctest bubble only; nothing else in this package runs meanwhile.
func stuckLog(t *testing.T) (logged func() string, release func()) {
	t.Helper()
	var mu sync.Mutex
	var buf bytes.Buffer
	stuck := make(chan struct{})
	release = sync.OnceFunc(func() { close(stuck) })
	previous := log.Writer()
	log.SetOutput(writerFunc(func(p []byte) (int, error) {
		if !bytes.Contains(p, []byte("izlenemiyor")) {
			return previous.Write(p) // a goroutine outside the bubble
		}
		<-stuck
		mu.Lock()
		defer mu.Unlock()
		return buf.Write(p)
	}))
	t.Cleanup(func() {
		release()
		synctest.Wait()
		log.SetOutput(previous)
	})
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		return buf.String()
	}, release
}

// chanLock is a mutex that synctest sees a goroutine wait on.
type chanLock chan struct{}

func (l chanLock) Lock()   { l <- struct{}{} }
func (l chanLock) Unlock() { <-l }

// The log is stuck: the barrier still keeps its time, and so does the turn's
// end. The line is there once the log goes on.
func TestCodexCallOrderDoesNotDependOnTheLog(t *testing.T) {
	for _, test := range []struct{ name, reason string }{
		{"barrier logs", "çağrı tamamlanma kaydı görülmedi"},
		{"file check logs", "dosya bulunamadı"},
	} {
		t.Run(test.name, func(t *testing.T) {
			home := t.TempDir()
			fileCheck := test.name == "file check logs"
			if !fileCheck {
				appendFile(t, testCodexRolloutPath(t, home, testCallThread), "")
			}
			synctest.Test(t, func(t *testing.T) {
				logged, release := stuckLog(t)
				l := callLog{waiting: true}
				calls := newCodexCallRollout(l.watch())
				calls.mu = make(chanLock, 1)
				w := startCodexRolloutWatcher(t.Context(), home, testCallThread, nil, calls)
				defer release()
				// Whoever waits for the log goes on then, and is late.
				time.AfterFunc(time.Minute, release)
				if fileCheck {
					time.Sleep(2 * codexCallFileWait) // the watcher has had its line to write
				}
				if took := syncTook(w); took != codexCallSyncWait {
					t.Errorf("stdout held for %v", took)
				}
				wantCalls(t, &l, "unordered")
				if took := syncTook(w); took != 0 {
					t.Errorf("held stdout again for %v", took)
				}
				finishing := time.Now()
				w.Finish()
				if took := time.Since(finishing); took >= codexCallSyncWait { // a poll or two
					t.Errorf("the turn's end held for %v", took)
				}
				if out := logged(); !t.Failed() && out != "" {
					t.Errorf("the log was not stuck: %q", out)
				}
				release()
				synctest.Wait()
				wantOneWarning(t, logged(), test.reason, home)
			})
		})
	}
}

func TestCodexCallOrderUnreadableFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	for _, readable := range []bool{true, false} {
		t.Run(fmt.Sprintf("becomes readable=%t", readable), func(t *testing.T) {
			logged := captureLog(t)
			home := t.TempDir()
			path := testCodexRolloutPath(t, home, testCallThread)
			appendFile(t, path, mcpDoneLine(testCallThread, "exec-1", "failed")+"\n"+cellLines("ctc_1"))
			if err := os.Chmod(path, 0); err != nil {
				t.Fatal(err)
			}
			synctest.Test(t, func(t *testing.T) {
				l := callLog{waiting: true}
				w := startCallWatcher(t, home, "", &l)
				w.ThreadStarted(testCallThread)
				if readable {
					time.AfterFunc(300*time.Millisecond, func() { _ = os.Chmod(path, 0o600) })
				}
				took := syncTook(w)
				if readable {
					if took < 300*time.Millisecond || took >= codexCallSyncWait {
						t.Fatalf("stdout held for %v", took)
					}
					wantCalls(t, &l, "ended exec-1", "cell ctc_1")
				} else {
					if took != codexCallSyncWait {
						t.Fatalf("stdout held for %v", took)
					}
					_ = os.Chmod(path, 0o600)
					settle()
					wantCalls(t, &l, "unordered", "cell ctc_1")
				}
				wantOneWarning(t, logged(), "dosya okunamadı", home)
			})
		})
	}
}

// A result cannot go out (report, giveUpOrder) between a withdrawal's start and
// its end.
func TestCodexCallWithdrawalsHoldTheOrderLock(t *testing.T) {
	told := 0
	var calls *codexCallRollout
	held := func(string, string) {
		told++
		if mu := calls.mu.(*sync.Mutex); mu.TryLock() {
			mu.Unlock()
			t.Error("withdrawal without the lock")
		}
	}
	calls = newCodexCallRollout(&router.CodexCallWatch{CallEnded: held, CellEnded: held})
	calls.reader = &codexRolloutReader{threadID: testCallThread}
	feedLines(calls, mcpDoneLine(testCallThread, "exec-1", "failed"))
	feedLines(calls, strings.Split(strings.TrimSpace(cellLines("ctc_1")), "\n")...)
	if told != 2 {
		t.Fatalf("told %d times", told)
	}
}

// startBusyWatcher is a watcher for images and calls whose image lines keep it
// busy for as long as busy runs.
func startBusyWatcher(ctx context.Context, home string, l *callLog, busy func()) *codexRolloutWatcher {
	image := newCodexImageGenRollout(home, testCallThread, time.Now(), func(codexImageGenerationEvent) { busy() })
	return startCodexRolloutWatcher(ctx, home, testCallThread, image, newCodexCallRollout(l.watch()))
}

// The watcher is in the middle of something long: stdout is let go at the time
// limit, or right when the turn is cancelled, and not when the watcher is done.
// Either way the watcher withdraws nothing when it goes on.
func TestCodexCallOrderDoesNotDependOnTheWatcher(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		t.Run(fmt.Sprintf("canceled=%t", canceled), func(t *testing.T) {
			logged := captureLog(t)
			home := t.TempDir()
			path := testCodexRolloutPath(t, home, testCallThread)
			appendFile(t, path, "")
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				l := callLog{waiting: true}
				release := make(chan struct{})
				w := startBusyWatcher(ctx, home, &l, func() { <-release })
				appendFile(t, path, testImageGenStartOne+"\n"+mcpDoneLine(testCallThread, "exec-1", "failed")+"\n")
				settle() // the watcher is stuck in the image line now
				l.setWaiting(false)
				if took := syncTook(w); took != 0 {
					t.Fatalf("nothing waits and stdout held for %v", took)
				}
				l.setWaiting(true)
				want := codexCallSyncWait
				if canceled {
					want = 70 * time.Millisecond
					time.AfterFunc(want, cancel)
				}
				if took := syncTook(w); took != want {
					t.Fatalf("stdout held for %v, want %v", took, want)
				}
				// The result is published here.
				wantCalls(t, &l, "unordered")
				close(release)
				synctest.Wait()
				wantCalls(t, &l, "unordered") // the record is read, too late
				if w.calls.recorded != 1 {
					t.Fatal("the record was not read")
				}
				if out := logged(); canceled && out != "" {
					t.Fatalf("a cancelled turn logged %q", out)
				}
				cancel()
				<-w.done
			})
		})
	}
}

// The record is there but the watcher does not get to say so before the wait
// ends: the order holds, and nothing is forgotten.
func TestCodexCallOrderHoldsWhenTheRecordIsThere(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		t.Run(fmt.Sprintf("canceled=%t", canceled), func(t *testing.T) {
			logged := captureLog(t)
			home := t.TempDir()
			path := testCodexRolloutPath(t, home, testCallThread)
			appendFile(t, path, "")
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				l := callLog{waiting: true}
				release := make(chan struct{})
				w := startBusyWatcher(ctx, home, &l, func() { <-release })
				// Stuck right behind the record, so the end of the wait is what
				// the barrier always sees, never the watcher's answer.
				appendFile(t, path, mcpDoneLine(testCallThread, "exec-1", "failed")+"\n"+testImageGenStartOne+"\n")
				want := codexCallSyncWait
				if canceled {
					want = 70 * time.Millisecond
					time.AfterFunc(want, cancel)
				}
				if took := syncTook(w); took != want {
					t.Fatalf("stdout held for %v, want %v", took, want)
				}
				wantCalls(t, &l, "ended exec-1")
				close(release)
				if !canceled {
					// Another call is still withdrawn, by its cell's end or its own.
					appendFile(t, path, cellLines("ctc_1")+mcpDoneLine(testCallThread, "exec-2", "failed")+"\n")
					if took := syncTook(w); took >= codexCallSyncWait {
						t.Fatalf("stdout held for %v", took)
					}
					wantCalls(t, &l, "ended exec-1", "cell ctc_1", "ended exec-2")
				}
				synctest.Wait()
				if out := logged(); out != "" {
					t.Fatalf("log = %q", out)
				}
				cancel()
				<-w.done
			})
		})
	}
}

// The watcher has answered and the time is up by when the barrier looks, and it
// is the time it sees: the order holds all the same. The barrier runs on a
// watcher of its own, whose request is passed on and the answer kept from it.
func TestCodexCallOrderHoldsWhenTheTimeIsUpToo(t *testing.T) {
	logged := captureLog(t)
	home := t.TempDir()
	path := testCodexRolloutPath(t, home, testCallThread)
	appendFile(t, path, "")
	synctest.Test(t, func(t *testing.T) {
		l := callLog{waiting: true}
		w := startCallWatcher(t, home, testCallThread, &l)
		barrier := &codexRolloutWatcher{ctx: w.ctx, calls: w.calls, callSync: make(chan chan struct{}), done: w.done}
		answered := make(chan struct{})
		go func() {
			<-barrier.callSync
			w.callSync <- answered
		}()
		appendFile(t, path, mcpDoneLine(testCallThread, "exec-1", "failed")+"\n")
		if took := syncTook(barrier); took != codexCallSyncWait {
			t.Fatalf("stdout held for %v", took)
		}
		select {
		case <-answered:
		default:
			t.Fatal("the watcher had not answered")
		}
		wantCalls(t, &l, "ended exec-1")
		// Another call's cell ends: told, and nothing was forgotten before it.
		appendFile(t, path, cellLines("ctc_1"))
		settle()
		wantCalls(t, &l, "ended exec-1", "cell ctc_1")
		if out := logged(); out != "" {
			t.Fatalf("log = %q", out)
		}
	})
}

// erredContext is a turn's context with another Err.
type erredContext struct {
	context.Context
	err error
}

func (c erredContext) Err() error { return c.err }

// A cancelled watcher answers without the record.
func TestCodexCallOrderCanceledWatcherAnswers(t *testing.T) {
	logged := captureLog(t)
	synctest.Test(t, func(t *testing.T) {
		l := callLog{waiting: true}
		// Never Done, so it is the watcher's answer that the barrier sees.
		ctx := erredContext{Context: context.Background(), err: context.Canceled}
		w := startCodexRolloutWatcher(ctx, t.TempDir(), testCallThread, nil, newCodexCallRollout(l.watch()))
		defer w.Finish()
		if took := syncTook(w); took != 0 {
			t.Fatalf("stdout held for %v", took)
		}
		wantCalls(t, &l, "unordered")
	})
	if out := logged(); out != "" {
		t.Fatalf("log = %q", out)
	}
}

// Cancelled in the middle of a withdrawal: the result waits until it is out.
func TestCodexCallOrderCancelWaitsOutAWithdrawal(t *testing.T) {
	captureLog(t)
	home := t.TempDir()
	path := testCodexRolloutPath(t, home, testCallThread)
	appendFile(t, path, "")
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		returned := make(chan struct{})
		told := 0
		calls := newCodexCallRollout(&router.CodexCallWatch{
			Awaiting: func() bool { return true },
			CallEnded: func(string, string) {
				told++
				cancel()
				synctest.Wait() // the barrier has gone as far as it can
				select {
				case <-returned:
					t.Error("the result went out before the withdrawal")
				default:
				}
			},
			Unordered: func() { t.Error("unordered, but the record was there") },
		})
		calls.mu = make(chanLock, 1)
		w := startCodexRolloutWatcher(ctx, home, testCallThread, nil, calls)
		go func() {
			w.MCPCallCompleted()
			close(returned)
		}()
		synctest.Wait() // the barrier waits for the record
		appendFile(t, path, mcpDoneLine(testCallThread, "exec-1", "failed")+"\n")
		<-returned
		<-w.done
		if told != 1 {
			t.Fatalf("told %d times", told)
		}
	})
}

const bigRolloutBytes = 40 << 20

// bigRollout is tens of MB of lines no chunk boundary falls between.
func bigRollout(line string) string {
	return strings.Repeat(line+"\n", bigRolloutBytes/(len(line)+1))
}

// A big append that takes long to get through.
func TestCodexCallOrderBigAppend(t *testing.T) {
	captureLog(t)
	home := t.TempDir()
	path := testCodexRolloutPath(t, home, testCallThread)
	appendFile(t, path, "")
	big := bigRollout(strings.Replace(testImageGenStartOne, "fixture", strings.Repeat("x", 90_000), 1)) +
		mcpDoneLine(testCallThread, "exec-1", "failed") + "\n" + cellLines("ctc_1")
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		l := callLog{waiting: true}
		w := startBusyWatcher(ctx, home, &l, func() { time.Sleep(20 * time.Millisecond) })
		appendFile(t, path, big)
		if took := syncTook(w); took != codexCallSyncWait {
			t.Fatalf("stdout held for %v", took)
		}
		wantCalls(t, &l, "unordered")
		time.Sleep(time.Minute) // all of it has been read
		synctest.Wait()
		wantCalls(t, &l, "unordered", "cell ctc_1")
		cancel()
		<-w.done
	})
}

// The turn's end stops a read between two chunks, not after the whole file.
func TestCodexRolloutCancelStopsABigRead(t *testing.T) {
	home := t.TempDir()
	path := testCodexRolloutPath(t, home, testCallThread)
	appendFile(t, path, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := startBusyWatcher(ctx, home, &callLog{}, cancel)
	appendFile(t, path, testImageGenStartOne+"\n"+bigRollout(`{"type":"event_msg","payload":{}}`))
	<-w.done
	if w.reader.offset > codexRolloutReadChunkBytes {
		t.Fatalf("read %d bytes after the turn ended", w.reader.offset)
	}
}

// A backlog is not left to the next ticks, and not lost when the turn ends.
func TestCodexRolloutBigAppendIsReadOn(t *testing.T) {
	for _, finish := range []bool{false, true} {
		t.Run(fmt.Sprintf("finish=%t", finish), func(t *testing.T) {
			home := t.TempDir()
			path := testCodexRolloutPath(t, home, testCallThread)
			appendFile(t, path, "")
			synctest.Test(t, func(t *testing.T) {
				var l callLog
				w := startCallWatcher(t, home, testCallThread, &l)
				appendFile(t, path, bigRollout(`{"type":"event_msg","payload":{}}`)+mcpDoneLine(testCallThread, "exec-1", "completed")+"\n")
				if finish {
					w.Finish()
				} else {
					time.Sleep(codexRolloutPollInterval)
					synctest.Wait()
				}
				wantCalls(t, &l, "ended exec-1")
			})
		})
	}
}

// One read is bounded; together they hand over every line once and in order,
// wherever a read stops.
func TestCodexRolloutReadsInBoundedParts(t *testing.T) {
	home := t.TempDir()
	path := testCodexRolloutPath(t, home, testCallThread)
	var text strings.Builder
	const longestLine = 8 << 20 // an image record is this big at most
	filler := strings.Repeat("x", 4801)
	lines := 0
	addLines := func(until int) {
		for ; text.Len() < until; lines++ {
			fmt.Fprintf(&text, "%d %s\n", lines, filler)
		}
	}
	addLines(codexRolloutReadBytes - maxCodexRolloutLineBytes/2)
	// A longest line across the first read's end is kept, one byte more across
	// the second's is not.
	fmt.Fprintf(&text, "%s\n", strings.Repeat("k", longestLine))
	addLines(2*codexRolloutReadBytes - maxCodexRolloutLineBytes/2)
	fmt.Fprintf(&text, "%s\n", strings.Repeat("d", longestLine+1))
	addLines(2*codexRolloutReadBytes + bigRolloutBytes/2)
	appendFile(t, path, text.String())

	next, longest := 0, 0
	reader := newCodexRolloutReader(home, "", func(line []byte, _ time.Time) {
		switch line[0] {
		case 'k':
			longest++
			return
		case 'd':
			t.Error("over-long line handed over")
			return
		}
		if want := fmt.Sprintf("%d %s", next, filler); string(line) != want {
			t.Errorf("line %d is %.20q", next, line)
		}
		next++
	})
	reader.setThreadID(testCallThread)
	reads := 0
	for offset := int64(0); ; reads++ {
		reader.read(time.Now())
		if n := reader.offset - offset; n > codexRolloutReadBytes {
			t.Fatalf("one read took %d bytes", n)
		}
		offset = reader.offset
		if !reader.more {
			break
		}
	}
	if int(reader.offset) != text.Len() || reads != text.Len()/codexRolloutReadBytes {
		t.Fatalf("read %d of %d bytes in %d reads", reader.offset, text.Len(), reads+1)
	}
	if next != lines || longest != 1 {
		t.Fatalf("got %d of %d lines and %d longest", next, lines, longest)
	}
}
