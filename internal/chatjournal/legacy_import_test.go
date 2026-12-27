package chatjournal

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
)

func legacyRecords(n int) []LegacyRecord {
	var recs []LegacyRecord
	for i := 0; i < n; i++ {
		id := "u" + strconv.Itoa(i)
		recs = append(recs, LegacyRecord{ID: id, Kind: KindUserMessage, ClientMessageID: id, Data: UserMessageData{Text: "soru " + id}})
		tid := "t" + strconv.Itoa(i)
		recs = append(recs, LegacyRecord{ID: "turn:" + tid + ":1", Kind: KindItem, TurnID: tid,
			Data: ItemData{Type: TypeText, Status: StatusCompleted, Text: "cevap " + tid}})
	}
	return recs
}

func legacyImport(recs []LegacyRecord) LegacyImport {
	return LegacyImport{Source: "backend.chat_messages", SourceVersion: 1, SourceTip: json.RawMessage(`{"count":4,"last_id":9}`), Records: recs}
}

func importOK(t *testing.T, j *Journal, session string, in LegacyImport) ImportResult {
	t.Helper()
	res, err := j.ImportLegacy(bg(), session, in)
	if err != nil {
		t.Fatalf("ImportLegacy: %v", err)
	}
	return res
}

func seedFinishedTurn(t *testing.T, j *Journal, session, turn, cmid string) {
	t.Helper()
	if _, err := j.AppendSync(bg(), Entry{Session: session, Kind: KindUserMessage, TurnID: turn, ClientMessageID: cmid, Data: UserMessageData{Text: "x"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := j.AppendSync(bg(), Entry{Session: session, Kind: KindTerminal, TurnID: turn, Data: TerminalData{Reason: TermDone}}); err != nil {
		t.Fatal(err)
	}
}

type epochData struct {
	Reason string `json:"reason"`
	Origin struct {
		Kind          string `json:"kind"`
		Source        string `json:"source"`
		SourceVersion int    `json:"source_version"`
		ImportedAt    int64  `json:"imported_at"`
		Tip           int    `json:"tip"`
		TruncatedHead bool   `json:"truncated_head"`
		Dropped       int    `json:"dropped"`
	} `json:"history_origin"`
}

func TestImportOpensFreshEpochAndWritesLegacyIdentities(t *testing.T) {
	j, _ := openTest(t, Options{})
	seedFinishedTurn(t, j, "s1", "t9", "u1") // a shadow-written session already lives in epoch 1
	res := importOK(t, j, "s1", legacyImport(legacyRecords(2)))
	if !res.Imported || res.Epoch != 2 || res.Tip != 4 || res.TruncatedHead {
		t.Fatalf("result = %+v", res)
	}
	rows := readAll(t, j, "s1")
	if len(rows) != 5 || rows[0].Kind != KindEpoch || rows[0].Epoch != 2 {
		t.Fatalf("rows = %+v", rows)
	}
	var ep epochData
	if err := json.Unmarshal(rows[0].Data, &ep); err != nil {
		t.Fatal(err)
	}
	if ep.Reason != "legacy_import" || ep.Origin.Kind != "legacy_import" || ep.Origin.Source != "backend.chat_messages" ||
		ep.Origin.SourceVersion != 1 || ep.Origin.Tip != 4 || ep.Origin.ImportedAt == 0 || ep.Origin.TruncatedHead {
		t.Fatalf("epoch data = %s", rows[0].Data)
	}
	for _, r := range rows {
		if r.Fence != 0 {
			t.Fatalf("imported row %d fence = %d, want 0 (owned by no writer)", r.Seq, r.Fence)
		}
	}
	for _, r := range rows[1:] {
		if !strings.HasPrefix(r.ItemID, "legacy:") {
			t.Fatalf("row %d item id = %q", r.Seq, r.ItemID)
		}
	}
	if rows[1].Kind != KindUserMessage || rows[1].ItemID != "legacy:u0" || rows[1].ClientMessageID != "u0" {
		t.Fatalf("user row = %+v", rows[1])
	}
	if rows[2].Kind != KindItem || rows[2].ItemID != "legacy:turn:t0:1" || rows[2].TurnID != "t0" || rows[2].Revision != 1 {
		t.Fatalf("item row = %+v", rows[2])
	}
}

func TestImportIntoUnknownSessionStartsAtEpochOne(t *testing.T) {
	j, _ := openTest(t, Options{})
	res := importOK(t, j, "fresh", legacyImport(legacyRecords(1)))
	if !res.Imported || res.Epoch != 1 {
		t.Fatalf("result = %+v", res)
	}
	rows := readAll(t, j, "fresh")
	if len(rows) != 3 || !strings.Contains(string(rows[0].Data), `"legacy_import"`) {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestSecondImportOfSameSourceOpensNoEpoch(t *testing.T) {
	j, _ := openTest(t, Options{})
	first := importOK(t, j, "s1", legacyImport(legacyRecords(2)))
	again := importOK(t, j, "s1", legacyImport(legacyRecords(3))) // even with a grown payload
	if again.Imported || again.Epoch != first.Epoch || again.Reason != "already_imported" || again.Tip != first.Tip {
		t.Fatalf("again = %+v, first = %+v", again, first)
	}
	if rows := readAll(t, j, "s1"); len(rows) != 5 {
		t.Fatalf("rows = %d, want 5 (no second copy)", len(rows))
	}
}

func TestImportSurvivesReopenAsIdempotent(t *testing.T) {
	path := t.TempDir() + "/j.db"
	j := openAt(t, path, Options{})
	first := importOK(t, j, "s1", legacyImport(legacyRecords(1)))
	if err := j.Close(bg()); err != nil {
		t.Fatal(err)
	}
	j2 := openAt(t, path, Options{})
	again := importOK(t, j2, "s1", legacyImport(legacyRecords(1)))
	if again.Imported || again.Epoch != first.Epoch {
		t.Fatalf("after reopen: %+v", again)
	}
}

func TestImportRefusedWhileATurnIsOpen(t *testing.T) {
	j, _ := openTest(t, Options{})
	if _, err := j.AppendSync(bg(), Entry{Session: "s1", Kind: KindUserMessage, TurnID: "live", ClientMessageID: "c1", Data: UserMessageData{Text: "x"}}); err != nil {
		t.Fatal(err)
	}
	_, err := j.ImportLegacy(bg(), "s1", legacyImport(legacyRecords(1)))
	if !errors.Is(err, ErrTurnActive) {
		t.Fatalf("err = %v, want ErrTurnActive", err)
	}
	if _, err := j.AppendSync(bg(), Entry{Session: "s1", Kind: KindTerminal, TurnID: "live", Data: TerminalData{Reason: TermDone}}); err != nil {
		t.Fatal(err)
	}
	if res := importOK(t, j, "s1", legacyImport(legacyRecords(1))); !res.Imported {
		t.Fatalf("after the turn ended: %+v", res)
	}
}

func TestImportKeepsOldEpochAsArchive(t *testing.T) {
	j, _ := openTest(t, Options{})
	seedFinishedTurn(t, j, "s1", "t9", "old")
	importOK(t, j, "s1", legacyImport(legacyRecords(1)))

	for _, r := range readAll(t, j, "s1") { // the default read sees only the current epoch
		if r.Epoch != 2 {
			t.Fatalf("default read returned epoch %d row", r.Epoch)
		}
	}
	// A cursor of the old epoch gets the typed reset, never old rows.
	p, err := j.Read(bg(), "s1", 1, 1, 50, 0)
	if err != nil || p.Reset == nil || p.Reset.Reason != ResetEpochMismatch || p.Reset.Epoch != 2 {
		t.Fatalf("old cursor: %+v err=%v", p, err)
	}
	// Only the explicit archive read returns the old rows.
	a, err := j.ReadArchive(bg(), "s1", 1, 0, 50, 0)
	if err != nil || a.Reset != nil || a.Epoch != 1 || len(a.Rows) != 3 {
		t.Fatalf("archive: %+v err=%v", a, err)
	}
	if a.Rows[1].ClientMessageID != "old" || a.Rows[0].Kind != KindEpoch {
		t.Fatalf("archive rows = %+v", a.Rows)
	}
	for _, bad := range []int64{0, 2, 3} { // not strictly older than the current epoch
		p, err := j.ReadArchive(bg(), "s1", bad, 0, 50, 0)
		if err != nil || p.Reset == nil || p.Reset.Reason != ResetEpochMismatch {
			t.Fatalf("archive epoch %d: %+v err=%v", bad, p, err)
		}
	}
}

func TestImportRepointsSubmissionsAndLaterTurnsLandInTheNewEpoch(t *testing.T) {
	j, _ := openTest(t, Options{})
	seedFinishedTurn(t, j, "s1", "t9", "u0") // the old epoch knows client id u0
	importOK(t, j, "s1", legacyImport(legacyRecords(1)))
	_, err := j.AppendSync(bg(), Entry{Session: "s1", Kind: KindUserMessage, TurnID: "again", ClientMessageID: "u0", Data: UserMessageData{Text: "x"}})
	var dup *DuplicateError
	if !errors.As(err, &dup) || dup.Epoch != 2 || dup.Seq != 2 {
		t.Fatalf("err = %v (want a duplicate pointing at the imported row, epoch 2 seq 2)", err)
	}
	if _, err := j.AppendSync(bg(), Entry{Session: "s1", Kind: KindUserMessage, TurnID: "n1", ClientMessageID: "new1", Data: UserMessageData{Text: "yeni"}}); err != nil {
		t.Fatal(err)
	}
	rows := readAll(t, j, "s1")
	last := rows[len(rows)-1]
	if last.Epoch != 2 || last.Seq != 4 || last.Fence != j.Fence() {
		t.Fatalf("last = %+v", last)
	}
}

func TestImportDedupesRepeatedIDs(t *testing.T) {
	j, _ := openTest(t, Options{})
	recs := []LegacyRecord{
		{ID: "a", Kind: KindItem, Data: ItemData{Type: TypeText, Text: "bir"}},
		{ID: "b", Kind: KindItem, Data: ItemData{Type: TypeText, Text: "iki"}},
		{ID: "a", Kind: KindItem, Data: ItemData{Type: TypeText, Text: "bir-son"}},
	}
	res := importOK(t, j, "s1", legacyImport(recs))
	rows := readAll(t, j, "s1")
	if res.Tip != 2 || len(rows) != 3 || rows[1].ItemID != "legacy:a" || !strings.Contains(string(rows[1].Data), "bir-son") {
		t.Fatalf("res=%+v rows=%+v", res, rows)
	}
}

func TestImportKeepsOnlyTheTailWhenOverTheByteBudget(t *testing.T) {
	j, _ := openTest(t, Options{})
	big := strings.Repeat("x", 1000)
	var recs []LegacyRecord
	for i := 0; i < 10; i++ {
		recs = append(recs, LegacyRecord{ID: "m" + strconv.Itoa(i), Kind: KindItem, Data: ItemData{Type: TypeText, Text: big}})
	}
	in := legacyImport(recs)
	in.MaxBytes = 3500 // room for three rows of ~1.1 KB
	res := importOK(t, j, "s1", in)
	if !res.TruncatedHead || res.Tip != 3 || res.Dropped != 7 {
		t.Fatalf("result = %+v", res)
	}
	rows := readAll(t, j, "s1")
	if len(rows) != 4 || rows[1].ItemID != "legacy:m7" || rows[3].ItemID != "legacy:m9" {
		t.Fatalf("rows = %+v", rows)
	}
	var ep epochData
	_ = json.Unmarshal(rows[0].Data, &ep)
	if !ep.Origin.TruncatedHead || ep.Origin.Dropped != 7 || ep.Origin.Tip != 3 {
		t.Fatalf("epoch data = %s", rows[0].Data)
	}
}

func TestImportRefusesStaleFenceAndBadInput(t *testing.T) {
	path := t.TempDir() + "/j.db"
	old := openAt(t, path, Options{})
	newer := openAt(t, path, Options{}) // takes a higher fence
	if _, err := newer.AppendSync(bg(), Entry{Session: "s2", Kind: KindUserMessage, Data: UserMessageData{Text: "x"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := old.ImportLegacy(bg(), "s2", legacyImport(legacyRecords(1))); !errors.Is(err, ErrStaleFence) {
		t.Fatalf("stale importer: %v", err)
	}
	for name, in := range map[string]LegacyImport{
		"empty source":    {SourceVersion: 1, Records: legacyRecords(1)},
		"no records":      {Source: "x", SourceVersion: 1},
		"record no id":    {Source: "x", SourceVersion: 1, Records: []LegacyRecord{{Kind: KindItem, Data: ItemData{Type: TypeText}}}},
		"bad record kind": {Source: "x", SourceVersion: 1, Records: []LegacyRecord{{ID: "a", Kind: KindGap}}},
	} {
		if _, err := newer.ImportLegacy(bg(), "s3", in); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestImportDowngradesUnfinishedLegacyState(t *testing.T) {
	j, _ := openTest(t, Options{})
	recs := []LegacyRecord{
		{ID: "c1", Kind: KindItem, Data: ItemData{Type: TypeToolCall, Status: StatusRunning, Tool: "Bash"}},
		{ID: "a1", Kind: KindItem, Data: ItemData{Type: TypeApproval, Status: StatusPending}},
	}
	importOK(t, j, "s1", legacyImport(recs))
	rows := readAll(t, j, "s1")
	var d1, d2 ItemData
	_ = json.Unmarshal(rows[1].Data, &d1)
	_ = json.Unmarshal(rows[2].Data, &d2)
	if d1.Status != StatusCanceled || d2.Status != StatusStale || d1.Note != "legacy_unfinished" {
		t.Fatalf("d1=%+v d2=%+v", d1, d2)
	}
}

func TestReadOnlyJournalRefusesImport(t *testing.T) {
	path := t.TempDir() + "/j.db"
	j := openAt(t, path, Options{})
	importOK(t, j, "s1", legacyImport(legacyRecords(1)))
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
	raw.Close()
	ro := openAt(t, path, Options{})
	if _, err := ro.ImportLegacy(bg(), "s1", legacyImport(legacyRecords(1))); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("err = %v", err)
	}
}

func TestParseEpochData(t *testing.T) {
	reason, origin, raw := ParseEpochData(json.RawMessage(`{"reason":"legacy_import","history_origin":{"kind":"legacy_import","source":"s","source_version":1,"tip":7}}`))
	if reason != "legacy_import" || origin == nil || origin.Tip != 7 || raw != nil {
		t.Fatalf("known: %q %+v %s", reason, origin, raw)
	}
	reason, origin, raw = ParseEpochData(json.RawMessage(`{"reason":"legacy_import","history_origin":{"kind":"legacy_import","source_version":99,"tip":7,"extra":true}}`))
	if reason != "legacy_import" || origin != nil || !strings.Contains(string(raw), `"extra":true`) {
		t.Fatalf("unknown version must stay raw: %q %+v %s", reason, origin, raw)
	}
	reason, origin, raw = ParseEpochData(json.RawMessage(`{"reason":"session_created"}`))
	if reason != "session_created" || origin != nil || raw != nil {
		t.Fatalf("plain: %q %+v %s", reason, origin, raw)
	}
}
