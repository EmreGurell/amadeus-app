package receipt

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fp(v float64) *float64 { return &v }

func TestLinkFieldsAreOmittedWhenEmpty(t *testing.T) {
	line, err := json.Marshal(Receipt{AccountID: "a", Brand: "claude", Result: ResultSuccess, SessionID: "s", AgentID: "x"})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"room_id", "parent_session_id", "origin"} {
		if strings.Contains(string(line), key) {
			t.Fatalf("%s must not appear on an ordinary line: %s", key, line)
		}
	}
	// New fields come last: the existing ones keep their names and order.
	linked, _ := json.Marshal(Receipt{AccountID: "a", SessionID: "s", AgentID: "x", RoomID: "r", ParentSessionID: "p", Origin: OriginSubagent})
	if !strings.HasSuffix(string(linked), `"agent_id":"x","room_id":"r","parent_session_id":"p","origin":"subagent"}`) {
		t.Fatalf("link fields are not appended at the end: %s", linked)
	}
}

func TestLinkApplyAndZero(t *testing.T) {
	var zero Link
	if !zero.IsZero() {
		t.Fatal("zero link must be zero")
	}
	r := Receipt{AccountID: "a"}
	zero.Apply(&r)
	if r.RoomID != "" || r.Origin != "" || r.ParentSessionID != "" {
		t.Fatalf("zero link changed the receipt: %+v", r)
	}
	Link{RoomID: "r", ParentSessionID: "p", Origin: OriginResultReminder}.Apply(&r)
	if r.RoomID != "r" || r.ParentSessionID != "p" || r.Origin != OriginResultReminder {
		t.Fatalf("link not applied: %+v", r)
	}
}

func writeAll(t *testing.T, w *Writer, rs ...Receipt) {
	t.Helper()
	for _, r := range rs {
		if err := w.Write(r); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRoomUsageCountsOnlyLinkedSubagentLines(t *testing.T) {
	dir := t.TempDir()
	w := NewWriter(dir)
	day1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	day2 := day1.Add(24 * time.Hour)
	// A legacy line (no link fields) and a main-chat line of the same room's
	// owner are not counted.
	legacy := `{"timestamp":"2026-12-01T09:00:00Z","account_id":"a","brand":"claude","result":"success","exit_code":0,"duration_ms":1,"input_tokens":999,"output_tokens":999,"session_id":"room1.agent1","agent_id":"agent1"}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "receipts-2026-12-01.jsonl"), []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	link := func(origin string) Receipt {
		return Receipt{AccountID: "a", Brand: "claude", RoomID: "room1", ParentSessionID: "chat1", Origin: origin}
	}
	mk := func(ts time.Time, sess, origin string, in, out, cache int, cost *float64, res Result) Receipt {
		r := link(origin)
		r.Timestamp, r.SessionID, r.AgentID = ts, sess, strings.TrimPrefix(sess, "room1.")
		r.InputTokens, r.OutputTokens, r.CacheReadInputTokens, r.CostUSD, r.Result = in, out, cache, cost, res
		return r
	}
	writeAll(t, w,
		mk(day1, "room1.agent1", OriginSubagent, 100, 10, 50, fp(0.01), ResultSuccess),
		mk(day1.Add(time.Minute), "room1.agent1", OriginResultReminder, 20, 5, 0, fp(0.002), ResultSuccess),
		mk(day2, "room1.agent2", OriginSubagent, 300, 30, 0, fp(0.03), ResultSuccess),
		// A tool line carries the link but no tokens: not a turn.
		Receipt{Timestamp: day2, Result: ResultToolCall, SessionID: "room1.agent2", RoomID: "room1", ParentSessionID: "chat1", Origin: OriginSubagent, ToolName: "Read"},
		// The parent's own wake turn is the parent's, not a sub-agent's.
		Receipt{Timestamp: day2, Result: ResultSuccess, SessionID: "chat1", InputTokens: 5000, Origin: OriginSubagentWake},
		// Another room.
		Receipt{Timestamp: day2, Result: ResultSuccess, SessionID: "room2.agent9", RoomID: "room2", ParentSessionID: "chat2", Origin: OriginSubagent, InputTokens: 7777},
	)

	got, err := w.RoomUsage("room1", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	a1 := got.BySession["room1.agent1"]
	if a1.Turns != 2 || a1.InputTokens != 120 || a1.OutputTokens != 15 || a1.CacheReadInputTokens != 50 {
		t.Fatalf("agent1 = %+v", a1)
	}
	if a1.CostUSD == nil || *a1.CostUSD < 0.0119 || *a1.CostUSD > 0.0121 || a1.CostEstimated {
		t.Fatalf("agent1 cost = %v estimated=%v", a1.CostUSD, a1.CostEstimated)
	}
	if got.Total.Turns != 3 || got.Total.InputTokens != 420 || got.Total.OutputTokens != 45 {
		t.Fatalf("total = %+v", got.Total)
	}
	if got.Since == nil || !got.Since.Equal(day1) {
		t.Fatalf("since = %v, want %v", got.Since, day1)
	}
}

func TestRoomUsageCostStates(t *testing.T) {
	dir := t.TempDir()
	w := NewWriter(dir)
	ts := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	base := Receipt{Timestamp: ts, Result: ResultSuccess, RoomID: "r", ParentSessionID: "p", Origin: OriginSubagent}
	withCost, noCost := base, base
	withCost.SessionID, withCost.CostUSD = "r.a", fp(0.5)
	noCost.SessionID = "r.b"
	mixedA, mixedB := base, base
	mixedA.SessionID, mixedA.CostUSD = "r.c", fp(0.25)
	mixedB.SessionID = "r.c"
	writeAll(t, w, withCost, noCost, mixedA, mixedB)

	got, err := w.RoomUsage("r", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if u := got.BySession["r.a"]; u.CostUSD == nil || *u.CostUSD != 0.5 || u.CostEstimated {
		t.Fatalf("with cost: %+v", u)
	}
	if u := got.BySession["r.b"]; u.CostUSD != nil || u.CostEstimated {
		t.Fatalf("no cost at all must be null and not estimated: %+v", u)
	}
	if u := got.BySession["r.c"]; u.CostUSD == nil || *u.CostUSD != 0.25 || !u.CostEstimated {
		t.Fatalf("partial cost must be a lower bound marked estimated: %+v", u)
	}
	if got.Total.CostUSD == nil || *got.Total.CostUSD != 0.75 || !got.Total.CostEstimated {
		t.Fatalf("total: %+v", got.Total)
	}
}

func TestRoomUsageNothingCounted(t *testing.T) {
	w := NewWriter(t.TempDir())
	writeAll(t, w, Receipt{Result: ResultSuccess, SessionID: "x"})
	got, err := w.RoomUsage("room1", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Since != nil || got.Total.Turns != 0 || len(got.BySession) != 0 {
		t.Fatalf("expected empty usage, got %+v", got)
	}
	// A directory that does not exist yet is not an error either.
	if _, err := NewWriter(filepath.Join(t.TempDir(), "none")).RoomUsage("room1", time.Time{}); err != nil {
		t.Fatal(err)
	}
}

func TestRoomUsageCacheFollowsTheFiles(t *testing.T) {
	dir := t.TempDir()
	w := NewWriter(dir)
	ts := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	w.usage.now = func() time.Time { return ts }
	line := func(in int) Receipt {
		return Receipt{Timestamp: ts, Result: ResultSuccess, SessionID: "r.a", RoomID: "r", ParentSessionID: "p", Origin: OriginSubagent, InputTokens: in}
	}
	writeAll(t, w, line(10))
	first, _ := w.RoomUsage("r", time.Time{})
	if first.Total.InputTokens != 10 {
		t.Fatalf("first = %+v", first.Total)
	}
	// Unchanged files: the file is not read again.
	scans := w.usage.scans
	again, _ := w.RoomUsage("r", time.Time{})
	if again.Total.InputTokens != 10 || w.usage.scans != scans {
		t.Fatalf("unchanged files were read again (scans %d -> %d)", scans, w.usage.scans)
	}
	// An appended line is picked up.
	writeAll(t, w, line(5))
	grown, _ := w.RoomUsage("r", time.Time{})
	if grown.Total.InputTokens != 15 || grown.Total.Turns != 2 {
		t.Fatalf("after append = %+v", grown.Total)
	}
	// A file replaced by a shorter one is read from scratch, nothing stale stays.
	path := filepath.Join(dir, "receipts-2026-12-03.jsonl")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	cleared, _ := w.RoomUsage("r", time.Time{})
	if cleared.Total.Turns != 0 || cleared.Since != nil {
		t.Fatalf("after truncate = %+v", cleared)
	}
}

func TestRoomUsageCacheKeepsAtMost200RoomsLRU(t *testing.T) {
	w := NewWriter(t.TempDir())
	w.usage.maxRooms = 3
	writeAll(t, w, Receipt{Result: ResultSuccess, RoomID: "r0", Origin: OriginSubagent, SessionID: "r0.a"})
	for _, id := range []string{"r0", "r1", "r2", "r0", "r3"} { // r1 is the least recent when r3 arrives
		if _, err := w.RoomUsage(id, time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(w.usage.rooms); n != 3 {
		t.Fatalf("cache holds %d rooms, want 3", n)
	}
	if _, ok := w.usage.rooms["r1"]; ok {
		t.Fatal("least recently used room r1 was kept")
	}
	if _, ok := w.usage.rooms["r0"]; !ok {
		t.Fatal("recently used room r0 was evicted")
	}
	if NewWriter(t.TempDir()).usage.maxRooms != 200 {
		t.Fatal("default cap must be 200 rooms")
	}
}

// An ordinary line is the same bytes as before the link fields existed. The
// expected text is what the writer produced before H6.1e.
func TestOrdinaryLineIsByteIdenticalToTheOldFormat(t *testing.T) {
	dir := t.TempDir()
	w := NewWriter(dir)
	ts := time.Date(2026, 12, 3, 8, 9, 10, 0, time.UTC)
	cost := 0.0125
	if err := w.Write(Receipt{
		Timestamp: ts, AccountID: "acc", Brand: "claude", Model: "m", Result: ResultSuccess,
		DurationMs: 1200, InputTokens: 10, OutputTokens: 20, CacheReadInputTokens: 30,
		CostUSD: &cost, SessionID: "s1", AgentID: "ag",
	}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "receipts-2026-12-03.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != oldFormatLine {
		t.Fatalf("ordinary line changed:\n got %s\nwant %s", got, oldFormatLine)
	}
}

// A line that spent tokens and reported no cost makes the sum a lower bound,
// also when the turn failed or was failed over.
func TestRoomUsageMarksCostPartialForFailedLinesWithTokens(t *testing.T) {
	for _, res := range []Result{ResultError, ResultRateLimited} {
		w := NewWriter(t.TempDir())
		ts := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
		ok := Receipt{Timestamp: ts, Result: ResultSuccess, RoomID: "r", Origin: OriginSubagent, SessionID: "r.a", InputTokens: 5, CostUSD: fp(0.5)}
		bad := Receipt{Timestamp: ts, Result: res, RoomID: "r", Origin: OriginSubagent, SessionID: "r.a", InputTokens: 7}
		empty := Receipt{Timestamp: ts, Result: res, RoomID: "r", Origin: OriginSubagent, SessionID: "r.b"}
		paid := Receipt{Timestamp: ts, Result: ResultSuccess, RoomID: "r", Origin: OriginSubagent, SessionID: "r.b", CostUSD: fp(0.1)}
		writeAll(t, w, ok, bad, empty, paid)
		got, err := w.RoomUsage("r", time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		if u := got.BySession["r.a"]; u.CostUSD == nil || *u.CostUSD != 0.5 || !u.CostEstimated {
			t.Fatalf("%s with tokens and no cost must mark the sum partial: %+v", res, u)
		}
		// A failed line that spent nothing hides no cost.
		if u := got.BySession["r.b"]; u.CostUSD == nil || u.CostEstimated {
			t.Fatalf("%s without tokens must not mark the sum partial: %+v", res, u)
		}
	}
}

// Files from before the room existed are neither read nor remembered.
func TestRoomUsageSkipsFilesOlderThanTheRoom(t *testing.T) {
	dir := t.TempDir()
	w := NewWriter(dir)
	created := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	w.usage.now = func() time.Time { return created.AddDate(0, 0, 1) }
	mk := func(ts time.Time) Receipt {
		return Receipt{Timestamp: ts, Result: ResultSuccess, RoomID: "r", Origin: OriginSubagent, SessionID: "r.a", InputTokens: 1}
	}
	// Three old days, the slack day, the day itself and one later.
	for _, d := range []int{-30, -5, -2, -1, 0, 1} {
		writeAll(t, w, mk(created.AddDate(0, 0, d)))
	}
	got, err := w.RoomUsage("r", created)
	if err != nil {
		t.Fatal(err)
	}
	if got.Total.Turns != 3 || w.usage.scans != 3 {
		t.Fatalf("want 3 turns from 3 files read, got %d turns, %d reads", got.Total.Turns, w.usage.scans)
	}
	if n := len(w.usage.rooms["r"].files); n != 3 {
		t.Fatalf("old files must not be remembered: %d", n)
	}
	// Unknown creation time: everything is read.
	all, err := NewWriter(dir).RoomUsage("r", time.Time{})
	if err != nil || all.Total.Turns != 6 {
		t.Fatalf("zero time must read all files: %+v %v", all.Total, err)
	}
}

const oldFormatLine = `{"timestamp":"2026-12-03T08:09:10Z","account_id":"acc","brand":"claude","model":"m","result":"success","exit_code":0,"duration_ms":1200,"input_tokens":10,"output_tokens":20,"cache_read_input_tokens":30,"cost_usd":0.0125,"session_id":"s1","agent_id":"ag"}` + "\n"

// Days that can no longer grow are folded into the room's sums once and are
// not looked at again: memory and stats per call stay at the last few days,
// however long the room lives.
func TestRoomUsageFoldsClosedDays(t *testing.T) {
	dir := t.TempDir()
	w := NewWriter(dir)
	day0 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	now := day0.AddDate(0, 0, 40)
	w.usage.now = func() time.Time { return now }
	mk := func(ts time.Time, sess string, in int, cost *float64) Receipt {
		return Receipt{Timestamp: ts, Result: ResultSuccess, RoomID: "r", Origin: OriginSubagent, SessionID: sess, InputTokens: in, CostUSD: cost}
	}
	for d := 0; d < 30; d++ {
		writeAll(t, w, mk(day0.AddDate(0, 0, d), "r.a", 1, fp(0.01)))
	}
	writeAll(t, w, mk(day0.AddDate(0, 0, 3), "r.b", 7, nil), mk(now, "r.a", 100, fp(1)))
	first, err := w.RoomUsage("r", day0)
	if err != nil {
		t.Fatal(err)
	}
	if a := first.BySession["r.a"]; a.Turns != 31 || a.InputTokens != 130 || a.CostUSD == nil || a.CostEstimated {
		t.Fatalf("r.a = %+v", a)
	}
	if b := first.BySession["r.b"]; b.Turns != 1 || b.InputTokens != 7 || b.CostUSD != nil {
		t.Fatalf("r.b = %+v", b)
	}
	if first.Since == nil || !first.Since.Equal(day0) {
		t.Fatalf("since = %v", first.Since)
	}
	if n := len(w.usage.rooms["r"].files); n != 1 {
		t.Fatalf("only the open day may be kept per file, got %d", n)
	}
	// A new line today is picked up; the 30 closed files are not read again.
	scans := w.usage.scans
	writeAll(t, w, mk(now.Add(time.Minute), "r.b", 3, nil))
	second, err := w.RoomUsage("r", day0)
	if err != nil {
		t.Fatal(err)
	}
	if w.usage.scans != scans+1 {
		t.Fatalf("closed days were read again: %d reads", w.usage.scans-scans)
	}
	if second.Total.Turns != 33 || second.Total.InputTokens != 140 || !second.Total.CostEstimated {
		t.Fatalf("total = %+v", second.Total)
	}
	if !second.Since.Equal(day0) {
		t.Fatalf("since moved: %v", second.Since)
	}
}
