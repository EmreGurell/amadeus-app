package chatjournal

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func openTest(t *testing.T, opts Options) (*Journal, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "journal.db")
	return openAt(t, path, opts), path
}

func openAt(t *testing.T, path string, opts Options) *Journal {
	t.Helper()
	j, err := Open(path, opts)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = j.Close(context.Background()) })
	return j
}

func bg() context.Context { return context.Background() }

func item(session, turn, id string, rev int, d ItemData) Entry {
	return Entry{Session: session, Kind: KindItem, TurnID: turn, ItemID: id, Revision: rev, Data: d}
}

func mustFlush(t *testing.T, j *Journal) {
	t.Helper()
	ctx, cancel := context.WithTimeout(bg(), 5*time.Second)
	defer cancel()
	if err := j.Flush(ctx); err != nil {
		t.Fatalf("Flush: %v", err)
	}
}

func readAll(t *testing.T, j *Journal, session string) []Row {
	t.Helper()
	var rows []Row
	var after, epoch int64
	for {
		p, err := j.Read(bg(), session, epoch, after, 50, 0)
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		if p.Reset != nil {
			t.Fatalf("unexpected reset %+v", p.Reset)
		}
		rows = append(rows, p.Rows...)
		if !p.More {
			return rows
		}
		after, epoch = p.NextSeq, p.Epoch
	}
}

func TestSeqIsDenseAndOrderedUnderConcurrency(t *testing.T) {
	j, _ := openTest(t, Options{})
	const writers, per = 8, 200
	var wg sync.WaitGroup
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < per; i++ {
				// distinct item ids: nothing may coalesce away
				id := "turn:t" + string(rune('a'+w)) + ":" + itoa(i)
				if err := j.Append(item("s1", "t"+string(rune('a'+w)), id, 1, ItemData{Type: TypeText, Text: "x"})); err != nil {
					t.Errorf("Append: %v", err)
				}
			}
		}(w)
	}
	wg.Wait()
	mustFlush(t, j)
	rows := readAll(t, j, "s1")
	if len(rows) != writers*per+1 { // + epoch row
		t.Fatalf("rows = %d, want %d", len(rows), writers*per+1)
	}
	for i, r := range rows {
		if r.Seq != int64(i+1) {
			t.Fatalf("row %d has seq %d: seq must be gap-free and strictly increasing", i, r.Seq)
		}
	}
	if rows[0].Kind != KindEpoch {
		t.Fatalf("first row = %q, want epoch", rows[0].Kind)
	}
}

func itoa(i int) string { b, _ := json.Marshal(i); return string(b) }

func TestStaleFenceIsRejectedLoudly(t *testing.T) {
	j, _ := openTest(t, Options{})
	ctx := bg()
	if _, err := j.AppendSync(ctx, Entry{Session: "s", Kind: KindItem, Fence: 7, ItemID: "i1", Revision: 1, Data: ItemData{Type: TypeText}}); err != nil {
		t.Fatalf("fence 7: %v", err)
	}
	_, err := j.AppendSync(ctx, Entry{Session: "s", Kind: KindItem, Fence: 3, ItemID: "i2", Revision: 1, Data: ItemData{Type: TypeText}})
	if !errors.Is(err, ErrStaleFence) {
		t.Fatalf("fence 3 after 7: err = %v, want journal_stale_fence", err)
	}
	if got := j.Stats().StaleFence; got != 1 {
		t.Fatalf("StaleFence = %d, want 1", got)
	}
	for _, r := range readAll(t, j, "s") {
		if r.ItemID == "i2" {
			t.Fatal("stale-fence row was written")
		}
	}
}

func TestFenceRisesAcrossReopenSoOldWriterIsStale(t *testing.T) {
	path := filepath.Join(t.TempDir(), "j.db")
	j1 := openAt(t, path, Options{})
	old := j1.Fence()
	if _, err := j1.AppendSync(bg(), Entry{Session: "s", Kind: KindItem, ItemID: "a", Revision: 1, Data: ItemData{Type: TypeText}}); err != nil {
		t.Fatal(err)
	}
	if err := j1.Close(bg()); err != nil {
		t.Fatal(err)
	}
	j2 := openAt(t, path, Options{})
	if j2.Fence() <= old {
		t.Fatalf("fence %d did not rise above %d", j2.Fence(), old)
	}
	if _, err := j2.AppendSync(bg(), Entry{Session: "s", Kind: KindItem, ItemID: "b", Revision: 1, Data: ItemData{Type: TypeText}}); err != nil {
		t.Fatal(err)
	}
	_, err := j2.AppendSync(bg(), Entry{Session: "s", Kind: KindItem, Fence: old, ItemID: "c", Revision: 1, Data: ItemData{Type: TypeText}})
	if !errors.Is(err, ErrStaleFence) {
		t.Fatalf("row from the previous generation: err = %v, want stale fence", err)
	}
}

func TestClientMessageIDSecondUseIsReplayNotDoubleWrite(t *testing.T) {
	j, _ := openTest(t, Options{})
	um := func(turn string) Entry {
		return Entry{Session: "s", Kind: KindUserMessage, TurnID: turn, ClientMessageID: "cm-1", Data: UserMessageData{Text: "hi"}}
	}
	first, err := j.AppendSync(bg(), um("t1"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = j.AppendSync(bg(), um("t2"))
	var dup *DuplicateError
	if !errors.As(err, &dup) || !errors.Is(err, ErrDuplicateClientMessage) {
		t.Fatalf("second use: err = %v, want DuplicateError", err)
	}
	if dup.Seq != first.Seq || dup.Epoch != first.Epoch {
		t.Fatalf("replay points at %+v, first landed at %+v", dup, first)
	}
	// rows of the duplicate turn are not written either
	if err := j.Append(item("s", "t2", "turn:t2:1", 1, ItemData{Type: TypeText, Text: "dup"})); err != nil {
		t.Fatal(err)
	}
	mustFlush(t, j)
	users := 0
	for _, r := range readAll(t, j, "s") {
		if r.Kind == KindUserMessage {
			users++
		}
		if r.TurnID == "t2" {
			t.Fatalf("row of the duplicate turn was written: %+v", r)
		}
	}
	if users != 1 {
		t.Fatalf("user_message rows = %d, want 1", users)
	}
	if s := j.Stats(); s.Duplicates != 1 || s.DuplicateMuted != 1 {
		t.Fatalf("stats = %+v", s)
	}
}

func TestReadAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "j.db")
	j1 := openAt(t, path, Options{})
	for i := 1; i <= 5; i++ {
		_ = j1.Append(item("s", "t", "turn:t:"+itoa(i), 1, ItemData{Type: TypeText, Text: "v" + itoa(i)}))
	}
	if err := j1.Close(bg()); err != nil {
		t.Fatal(err)
	}
	j2 := openAt(t, path, Options{})
	rows := readAll(t, j2, "s")
	if len(rows) != 6 {
		t.Fatalf("rows after restart = %d, want 6", len(rows))
	}
	// seq continues, it does not restart
	rc, err := j2.AppendSync(bg(), item("s", "t", "turn:t:6", 1, ItemData{Type: TypeText}))
	if err != nil || rc.Seq != 7 || rc.Epoch != 1 {
		t.Fatalf("after restart got %+v, %v; want epoch 1 seq 7", rc, err)
	}
}

func TestCursorResets(t *testing.T) {
	j, path := openTest(t, Options{})
	for i := 1; i <= 4; i++ {
		_ = j.Append(item("s", "t", "turn:t:"+itoa(i), 1, ItemData{Type: TypeText}))
	}
	mustFlush(t, j) // epoch row + 4 = last seq 5

	p, err := j.Read(bg(), "s", 1, 2, 100, 0)
	if err != nil || p.Reset != nil || len(p.Rows) != 3 || p.Rows[0].Seq != 3 {
		t.Fatalf("after=2: %+v %v", p, err)
	}
	if p, _ = j.Read(bg(), "s", 1, 5, 100, 0); p.Reset != nil || len(p.Rows) != 0 || p.More {
		t.Fatalf("after=last must be an empty page, got %+v", p)
	}
	if p, _ = j.Read(bg(), "s", 1, 6, 100, 0); p.Reset == nil || p.Reset.Reason != ResetCursorAhead || len(p.Rows) != 0 {
		t.Fatalf("after>last: %+v", p)
	}
	if p, _ = j.Read(bg(), "s", 9, 0, 100, 0); p.Reset == nil || p.Reset.Reason != ResetEpochMismatch || p.Reset.Epoch != 1 || len(p.Rows) != 0 {
		t.Fatalf("wrong epoch: %+v", p)
	}
	// epoch 0 with a nonzero cursor is not "current epoch": it is a mismatch
	if p, _ = j.Read(bg(), "s", 0, 2, 100, 0); p.Reset == nil || p.Reset.Reason != ResetEpochMismatch {
		t.Fatalf("epoch 0 with after>0: %+v", p)
	}
	if p, _ = j.Read(bg(), "nope", 0, 0, 100, 0); p.Reset != nil || len(p.Rows) != 0 {
		t.Fatalf("unknown session from the start: %+v", p)
	}
	if p, _ = j.Read(bg(), "nope", 3, 0, 100, 0); p.Reset == nil || p.Reset.Reason != ResetEpochMismatch {
		t.Fatalf("unknown session, explicit epoch: %+v", p)
	}

	// Compaction does not exist yet; simulate the floor it will set.
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`UPDATE journal_sessions SET floor_seq=3 WHERE session_id='s'`); err != nil {
		t.Fatal(err)
	}
	if p, _ = j.Read(bg(), "s", 1, 2, 100, 0); p.Reset == nil || p.Reset.Reason != ResetCursorCompacted || p.Reset.FirstSeq != 3 || len(p.Rows) != 0 {
		t.Fatalf("below the floor: %+v", p)
	}
	if p, _ = j.Read(bg(), "s", 1, 3, 100, 0); p.Reset != nil || len(p.Rows) != 2 {
		t.Fatalf("at the floor: %+v", p)
	}
}

func TestPageIsBoundedByRowsAndBytes(t *testing.T) {
	j, _ := openTest(t, Options{})
	big := string(bytes.Repeat([]byte("a"), 2000))
	for i := 1; i <= 10; i++ {
		_ = j.Append(item("s", "t", "turn:t:"+itoa(i), 1, ItemData{Type: TypeText, Text: big}))
	}
	mustFlush(t, j)
	p, err := j.Read(bg(), "s", 0, 0, 3, 0)
	if err != nil || len(p.Rows) != 3 || !p.More || p.NextSeq != 3 {
		t.Fatalf("row limit: %+v %v", p, err)
	}
	p, _ = j.Read(bg(), "s", 0, 0, 100, 5000) // ~2 big rows fit
	if len(p.Rows) < 1 || len(p.Rows) > 3 || !p.More {
		t.Fatalf("byte limit: %d rows, more=%v", len(p.Rows), p.More)
	}
	p, _ = j.Read(bg(), "s", 1, 5, 100, 1) // a single row always fits
	if len(p.Rows) != 1 {
		t.Fatalf("a page must carry at least one row, got %d", len(p.Rows))
	}
}

func TestNewerSchemaOpensReadOnlyAndTouchesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "j.db")
	j := openAt(t, path, Options{})
	if _, err := j.AppendSync(bg(), item("s", "t", "i1", 1, ItemData{Type: TypeText, Text: "kept"})); err != nil {
		t.Fatal(err)
	}
	if err := j.Close(bg()); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`UPDATE journal_meta SET value='999' WHERE key='schema_version'`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	before, _ := os.ReadFile(path)

	ro := openAt(t, path, Options{})
	if !ro.ReadOnly() {
		t.Fatal("a newer-schema database must open read-only")
	}
	if err := ro.Append(item("s", "t", "i2", 1, ItemData{Type: TypeText})); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("Append on read-only: %v", err)
	}
	if _, err := ro.AppendSync(bg(), item("s", "t", "i2", 1, ItemData{Type: TypeText})); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("AppendSync on read-only: %v", err)
	}
	if rows := readAll(t, ro, "s"); len(rows) != 2 {
		t.Fatalf("read-only journal must still read: %d rows", len(rows))
	}
	if err := ro.Close(bg()); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Fatal("opening a newer-schema database changed the file")
	}
	// the version must not have been downgraded
	raw, _ = sql.Open("sqlite", "file:"+path+"?mode=ro")
	defer raw.Close()
	var v string
	_ = raw.QueryRow(`SELECT value FROM journal_meta WHERE key='schema_version'`).Scan(&v)
	if v != "999" {
		t.Fatalf("schema_version = %q, want 999", v)
	}
}

func TestQueueOverflowDropsVisiblyAndNeverBlocks(t *testing.T) {
	gate := make(chan struct{})
	var once sync.Once
	j, _ := openTest(t, Options{QueueSize: 4, CriticalWait: 30 * time.Millisecond,
		beforeCommit: func() { <-gate }})
	release := func() { once.Do(func() { close(gate) }) }
	defer release()

	// First row is taken by the (blocked) writer; then the 4 slots fill.
	_ = j.Append(item("s", "t", "turn:t:0", 1, ItemData{Type: TypeText}))
	time.Sleep(50 * time.Millisecond)
	for i := 1; i <= 4; i++ {
		if err := j.Append(item("s", "t", "turn:t:"+itoa(i), 1, ItemData{Type: TypeText})); err != nil {
			t.Fatalf("row %d should fit the queue: %v", i, err)
		}
	}
	start := time.Now()
	var dropped int
	for i := 5; i < 25; i++ {
		if err := j.Append(item("s", "t", "turn:t:"+itoa(i), 1, ItemData{Type: TypeText})); errors.Is(err, ErrQueueFull) {
			dropped++
		}
	}
	if d := time.Since(start); d > 25*time.Millisecond {
		t.Fatalf("20 Appends on a full queue took %v: a droppable row must not wait", d)
	}
	if dropped != 20 {
		t.Fatalf("dropped = %d, want 20", dropped)
	}
	// critical rows wait a bounded time, then are counted
	cs := time.Now()
	err := j.Append(Entry{Session: "s", Kind: KindTerminal, TurnID: "t", Data: TerminalData{Reason: TermDone}})
	if !errors.Is(err, ErrQueueFull) {
		t.Fatalf("terminal on a full queue: %v", err)
	}
	if d := time.Since(cs); d < 25*time.Millisecond || d > 500*time.Millisecond {
		t.Fatalf("critical wait took %v, want ~30ms", d)
	}
	s := j.Stats()
	if s.Dropped != 20 || s.CriticalTimeouts != 1 {
		t.Fatalf("stats = %+v", s)
	}

	release()
	mustFlush(t, j)
	rows := readAll(t, j, "s")
	var gap *Row
	for i := range rows {
		if rows[i].Seq != int64(i+1) {
			t.Fatalf("seq broke at index %d: %d", i, rows[i].Seq)
		}
		if rows[i].Kind == KindGap {
			gap = &rows[i]
		}
	}
	if gap == nil {
		t.Fatal("overflow left no gap row: the hole would be silent")
	}
	var g struct{ Dropped int }
	_ = json.Unmarshal(gap.Data, &g)
	if g.Dropped != 21 { // 20 items + the lost terminal
		t.Fatalf("gap says %d dropped, want 21", g.Dropped)
	}
	if j.Stats().GapRows != 1 {
		t.Fatalf("GapRows = %d", j.Stats().GapRows)
	}
}

func TestBatchCoalescesSuccessiveRevisionsOfOneItem(t *testing.T) {
	gate := make(chan struct{})
	var once sync.Once
	j, _ := openTest(t, Options{beforeCommit: func() { <-gate }})
	release := func() { once.Do(func() { close(gate) }) }
	defer release()

	// the blocked first batch holds a throwaway row so the next three share a batch
	_ = j.Append(item("s", "t", "turn:t:0", 1, ItemData{Type: TypeText, Text: "first"}))
	time.Sleep(50 * time.Millisecond)
	_ = j.Append(item("s", "t", "turn:t:1", 1, ItemData{Type: TypeToolCall, Status: StatusRunning, Tool: "Bash"}))
	_ = j.Append(item("s", "t", "turn:t:1", 2, ItemData{Type: TypeToolCall, Status: StatusRunning, Tool: "Bash", Output: "partial"}))
	_ = j.Append(item("s", "t", "turn:t:1", 3, ItemData{Type: TypeToolCall, Status: StatusCompleted, Tool: "Bash", Output: "final"}))
	release()
	mustFlush(t, j)

	var got []Row
	for _, r := range readAll(t, j, "s") {
		if r.ItemID == "turn:t:1" {
			got = append(got, r)
		}
	}
	if len(got) != 1 || got[0].Revision != 3 {
		t.Fatalf("item rows = %+v, want exactly one at revision 3", got)
	}
	var d ItemData
	_ = json.Unmarshal(got[0].Data, &d)
	if d.Output != "final" || d.Status != StatusCompleted {
		t.Fatalf("coalesced content = %+v, want the last revision", d)
	}
	if c := j.Stats().Coalesced; c != 2 {
		t.Fatalf("Coalesced = %d, want 2", c)
	}
}

func TestCoalesceKeepsFirstPosition(t *testing.T) {
	gate := make(chan struct{})
	var once sync.Once
	j, _ := openTest(t, Options{beforeCommit: func() { <-gate }})
	release := func() { once.Do(func() { close(gate) }) }
	defer release()
	_ = j.Append(item("s", "t", "turn:t:0", 1, ItemData{Type: TypeText}))
	time.Sleep(50 * time.Millisecond)
	_ = j.Append(item("s", "t", "A", 1, ItemData{Type: TypeToolCall, Status: StatusRunning}))
	_ = j.Append(item("s", "t", "B", 1, ItemData{Type: TypeText, Text: "b"}))
	_ = j.Append(item("s", "t", "A", 2, ItemData{Type: TypeToolCall, Status: StatusCompleted}))
	release()
	mustFlush(t, j)
	var order []string
	for _, r := range readAll(t, j, "s") {
		if r.Kind == KindItem && (r.ItemID == "A" || r.ItemID == "B") {
			order = append(order, r.ItemID)
		}
	}
	if len(order) != 2 || order[0] != "A" || order[1] != "B" {
		t.Fatalf("order = %v, want [A B] (a revision keeps its creation position)", order)
	}
}

func TestGracefulCloseFlushesQueue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "j.db")
	// a window and batch size that would never flush on their own
	j := openAt(t, path, Options{BatchWindow: time.Hour, MaxBatch: 100000})
	for i := 1; i <= 300; i++ {
		if err := j.Append(item("s", "t", "turn:t:"+itoa(i), 1, ItemData{Type: TypeText})); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(bg(), 10*time.Second)
	defer cancel()
	if err := j.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := j.Append(item("s", "t", "late", 1, ItemData{Type: TypeText})); !errors.Is(err, ErrClosed) {
		t.Fatalf("Append after Close: %v", err)
	}
	j2 := openAt(t, path, Options{})
	if rows := readAll(t, j2, "s"); len(rows) != 301 {
		t.Fatalf("rows after graceful close = %d, want 301", len(rows))
	}
}

func TestTerminalAndUserMessageFlushWithoutWaitingForTheWindow(t *testing.T) {
	j, _ := openTest(t, Options{BatchWindow: time.Hour})
	_ = j.Append(item("s", "t", "turn:t:1", 1, ItemData{Type: TypeText, Text: "before terminal"}))
	_ = j.Append(Entry{Session: "s", Kind: KindTerminal, TurnID: "t", Data: TerminalData{Reason: TermDone}})
	deadline := time.Now().Add(2 * time.Second)
	for {
		p, _ := j.Read(bg(), "s", 0, 0, 100, 0)
		if len(p.Rows) == 3 { // epoch, item, terminal
			if p.Rows[1].Kind != KindItem || p.Rows[2].Kind != KindTerminal {
				t.Fatalf("terminal must follow the items it closes: %+v", p.Rows)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("terminal did not flush the batch; rows = %d", len(p.Rows))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestAppendFailureOfWriterDoesNotPanicOrWedge(t *testing.T) {
	j, path := openTest(t, Options{})
	if _, err := j.AppendSync(bg(), item("s", "t", "i1", 1, ItemData{Type: TypeText})); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`ALTER TABLE journal_rows RENAME TO journal_rows_gone`); err != nil {
		t.Fatal(err)
	}
	_, err = j.AppendSync(bg(), item("s", "t", "i2", 1, ItemData{Type: TypeText}))
	if err == nil {
		t.Fatal("a failing write must be reported to a sync caller")
	}
	if err := j.Append(item("s", "t", "i3", 1, ItemData{Type: TypeText})); err != nil {
		t.Fatalf("async Append must still accept: %v", err)
	}
	fctx, fcancel := context.WithTimeout(bg(), 5*time.Second)
	_ = j.Flush(fctx) // reports the failed batch; the point is that it returns
	fcancel()
	if j.Stats().WriteErrors == 0 {
		t.Fatal("WriteErrors counter did not move")
	}
	if _, err := raw.Exec(`ALTER TABLE journal_rows_gone RENAME TO journal_rows`); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	rc, err := j.AppendSync(bg(), item("s", "t", "i4", 1, ItemData{Type: TypeText}))
	if err != nil {
		t.Fatalf("writer did not recover after the fault was removed: %v", err)
	}
	if rc.Seq != 3 { // epoch, i1, then i4: the failed rows left no hole
		t.Fatalf("seq after failed batches = %d, want 3", rc.Seq)
	}
}

func TestRowTooLargeIsRejected(t *testing.T) {
	j, _ := openTest(t, Options{MaxRowBytes: 1024})
	_, err := j.AppendSync(bg(), item("s", "t", "i1", 1, ItemData{Type: TypeText, Text: string(bytes.Repeat([]byte("x"), 4096))}))
	if !errors.Is(err, ErrRowTooBig) {
		t.Fatalf("err = %v, want row too large", err)
	}
}

func TestInvalidEntriesAreRefused(t *testing.T) {
	j, _ := openTest(t, Options{})
	if err := j.Append(Entry{Kind: KindItem}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no session: %v", err)
	}
	if err := j.Append(Entry{Session: "s", Kind: "bogus"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad kind: %v", err)
	}
}

func TestInterruptedRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "j.db")
	j1 := openAt(t, path, Options{})
	ctx := bg()
	must := func(e Entry) {
		t.Helper()
		if _, err := j1.AppendSync(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	// turn a: left open mid-flight
	must(Entry{Session: "s", Kind: KindUserMessage, TurnID: "a", ClientMessageID: "m1", Data: UserMessageData{Text: "go"}})
	must(item("s", "a", "turn:a:1", 1, ItemData{Type: TypeText, Text: "working"}))
	must(item("s", "a", "turn:a:2", 1, ItemData{Type: TypeToolCall, Status: StatusRunning, Tool: "Bash", CallID: "c1"}))
	must(item("s", "a", "turn:a:3", 1, ItemData{Type: TypeToolCall, Status: StatusCompleted, Tool: "Read", CallID: "c2", Output: "ok"}))
	must(item("s", "a", "turn:a:4", 1, ItemData{Type: TypeApproval, Status: StatusPending, ApprovalID: "ap1"}))
	// turn b: finished normally
	must(Entry{Session: "s", Kind: KindUserMessage, TurnID: "b", ClientMessageID: "m2", Data: UserMessageData{Text: "again"}})
	must(Entry{Session: "s", Kind: KindTerminal, TurnID: "b", Data: TerminalData{Reason: TermDone}})
	if err := j1.Close(ctx); err != nil {
		t.Fatal(err)
	}

	j2 := openAt(t, path, Options{})
	n, err := j2.RecoverInterrupted(ctx)
	if err != nil || n != 1 {
		t.Fatalf("RecoverInterrupted = %d, %v; want 1 turn closed", n, err)
	}
	rows := readAll(t, j2, "s")
	last := map[string]ItemData{}
	var term []Row
	for _, r := range rows {
		switch r.Kind {
		case KindItem:
			var d ItemData
			_ = json.Unmarshal(r.Data, &d)
			last[r.ItemID] = d
		case KindTerminal:
			term = append(term, r)
		}
	}
	if last["turn:a:2"].Status != StatusCanceled || last["turn:a:2"].Note == "" {
		t.Fatalf("running tool call = %+v, want canceled", last["turn:a:2"])
	}
	if last["turn:a:3"].Status != StatusCompleted {
		t.Fatalf("finished tool call was touched: %+v", last["turn:a:3"])
	}
	if last["turn:a:4"].Status != StatusStale {
		t.Fatalf("pending approval = %+v, want stale", last["turn:a:4"])
	}
	if last["turn:a:1"].Text != "working" {
		t.Fatalf("text item changed: %+v", last["turn:a:1"])
	}
	if len(term) != 2 {
		t.Fatalf("terminal rows = %d, want 2 (b done, a interrupted)", len(term))
	}
	var td TerminalData
	_ = json.Unmarshal(term[1].Data, &td)
	if term[1].TurnID != "a" || td.Reason != TermInterrupted {
		t.Fatalf("turn a terminal = %+v %+v", term[1], td)
	}
	// idempotent
	if n, err := j2.RecoverInterrupted(ctx); err != nil || n != 0 {
		t.Fatalf("second recovery = %d, %v; want 0", n, err)
	}
}

func TestConcurrentReadWriteSubscribe(t *testing.T) {
	j, _ := openTest(t, Options{})
	ctx, cancel := context.WithCancel(bg())
	defer cancel()
	notify, stop := j.Subscribe("s")
	defer stop()
	var wg sync.WaitGroup
	const writers, per = 4, 300
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			turn := "t" + itoa(w)
			for i := 0; i < per; i++ {
				_ = j.Append(item("s", turn, "turn:"+turn+":"+itoa(i), 1, ItemData{Type: TypeText, Text: "hello"}))
			}
		}(w)
	}
	readerErr := make(chan error, 1)
	readerDone := make(chan int64, 1)
	go func() {
		var after, epoch int64
		for {
			p, err := j.Read(ctx, "s", epoch, after, 100, 0)
			if err != nil {
				readerErr <- err
				return
			}
			if p.Reset != nil {
				readerErr <- errors.New("reset " + p.Reset.Reason)
				return
			}
			epoch = p.Epoch
			for _, r := range p.Rows {
				if r.Seq != after+1 {
					readerErr <- errors.New("reader saw a gap in seq")
					return
				}
				after = r.Seq
			}
			if after >= writers*per+1 {
				readerDone <- after
				return
			}
			if !p.More {
				select {
				case <-notify:
				case <-ctx.Done():
					return
				case <-time.After(2 * time.Second):
					readerErr <- errors.New("no notification for 2s")
					return
				}
			}
		}
	}()
	wg.Wait()
	select {
	case err := <-readerErr:
		t.Fatal(err)
	case n := <-readerDone:
		if n != writers*per+1 {
			t.Fatalf("reader ended at %d", n)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("reader did not catch up")
	}
}

func TestSubscribeIsClosedOnJournalClose(t *testing.T) {
	j, _ := openTest(t, Options{})
	ch, _ := j.Subscribe("s")
	if err := j.Close(bg()); err != nil {
		t.Fatal(err)
	}
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("expected a closed channel")
		}
	case <-time.After(time.Second):
		t.Fatal("subscription not closed")
	}
}

func TestBound(t *testing.T) {
	s, cut := Bound("héllo", 2) // 'é' is 2 bytes starting at 1: cut must not split it
	if !cut || s != "h" {
		t.Fatalf("Bound = %q, %v", s, cut)
	}
	if s, cut := Bound("abc", 3); cut || s != "abc" {
		t.Fatalf("Bound within limit = %q, %v", s, cut)
	}
	raw, cut := BoundJSON(json.RawMessage(`{"a":"`+string(bytes.Repeat([]byte("x"), 100))+`"}`), 10)
	if !cut || !json.Valid(raw) {
		t.Fatalf("BoundJSON = %s, %v", raw, cut)
	}
}
