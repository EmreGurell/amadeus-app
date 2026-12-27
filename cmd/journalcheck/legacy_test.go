package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"amadeus/internal/chatjournal"
)

// legacyImport puts the backend's own history into the journal the way the
// desktop app does after a first open: one fresh legacy_import epoch.
func (f *journalFixture) legacyImport(conv string, maxBytes int, recs ...chatjournal.LegacyRecord) chatjournal.ImportResult {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res, err := f.j.ImportLegacy(ctx, conv, chatjournal.LegacyImport{Source: "backend.chat_messages", SourceVersion: 1, Records: recs, MaxBytes: maxBytes})
	if err != nil {
		f.t.Fatalf("import: %v", err)
	}
	return res
}

func legacyUser(id string) chatjournal.LegacyRecord {
	return chatjournal.LegacyRecord{ID: id, Kind: chatjournal.KindUserMessage, Data: chatjournal.UserMessageData{Text: secretText}}
}

func legacyItem(tid string, seq int, typ string) chatjournal.LegacyRecord {
	return chatjournal.LegacyRecord{ID: fmt.Sprintf("turn:%s:%d", tid, seq), Kind: chatjournal.KindItem, TurnID: tid,
		Data: chatjournal.ItemData{Type: typ, Status: chatjournal.StatusCompleted, Text: secretText}}
}

// Imported rows carry the legacy identity: they join the backend's rows by the
// stable id and are matches, never a history prefix. A user id that is not a
// valid client_message_id (so none was recorded) still matches by identity.
func TestLegacyImportRowsAreMatchedNotPrefix(t *testing.T) {
	jf := newJournal(t)
	jf.legacyImport("chat-7", 0,
		legacyUser("u 1"), legacyItem("t1", 2, "text"), legacyItem("t1", 3, "tool_call"),
		legacyUser("m2"), legacyItem("t2", 2, "text"), legacyItem("t2", 3, "error"))
	be := backendWith(7,
		user("u 1"), item("t1", 2, "text"), item("t1", 3, "tool"),
		user("m2"), item("t2", 2, "text"), item("t2", 3, "error"))
	res := runTool(t, be, jf.handler())
	if res.code != 0 {
		t.Fatalf("exit %d\n%s%s", res.code, res.out, res.err)
	}
	for _, want := range []string{"eşleşen=4", "önek=0", "yalnız-backend=0", "yalnız-defter=0", "tur-öğe-farkı=0", "hata-farkı=0", "geçmiş=legacy_import(tip=6)"} {
		if !strings.Contains(res.out, want) {
			t.Errorf("output lacks %q:\n%s", want, res.out)
		}
	}
}

// A turn run after the import lands in the same epoch and is compared as usual;
// the imported turns are finished, so their item counts are checked too.
func TestLegacyImportThenLiveTurnStillMatches(t *testing.T) {
	jf := newJournal(t)
	jf.legacyImport("chat-7", 0, legacyUser("m1"), legacyItem("t1", 2, "text"))
	jf.turn("chat-7", "t2", "m2", []string{"text"}, true)
	be := backendWith(7, user("m1"), item("t1", 2, "text"), user("m2"), item("t2", 2, "text"))
	res := runTool(t, be, jf.handler())
	if res.code != 0 || !strings.Contains(res.out, "eşleşen=4") || !strings.Contains(res.out, "önek=0") {
		t.Fatalf("exit %d\n%s", res.code, res.out)
	}

	short := newJournal(t)
	short.legacyImport("chat-7", 0, legacyUser("m1"), legacyItem("t1", 2, "text"))
	res = runTool(t, backendWith(7, user("m1"), item("t1", 2, "text"), item("t1", 3, "text")), short.handler())
	if res.code != 1 || !strings.Contains(res.out, "t1 backend=2 defter=1") {
		t.Fatalf("an imported turn is complete, a missing item is a difference: exit %d\n%s", res.code, res.out)
	}
}

// When the import kept only the tail, what it dropped is the prefix and the
// epoch's annotation is reported.
func TestLegacyImportTruncatedHeadIsPrefixAndReported(t *testing.T) {
	jf := newJournal(t)
	big := strings.Repeat("x", 1500)
	pad := func(id string) chatjournal.LegacyRecord {
		r := legacyUser(id)
		r.Data = chatjournal.UserMessageData{Text: big}
		return r
	}
	jf.legacyImport("chat-7", 2500, pad("a"), pad("b"), pad("c"))
	res := runTool(t, backendWith(7, user("a"), user("b"), user("c")), jf.handler())
	if res.code != 0 || !strings.Contains(res.out, "önek=2") || !strings.Contains(res.out, "geçmiş=legacy_import(tip=1,kesik-baş=2)") {
		t.Fatalf("exit %d\n%s", res.code, res.out)
	}
}

func TestLegacyStopMarkerCountsAsAStop(t *testing.T) {
	jf := newJournal(t)
	stopped := chatjournal.LegacyRecord{ID: "rand-uuid", Kind: chatjournal.KindItem, Data: chatjournal.ItemData{Type: "stopped", Status: chatjournal.StatusCompleted, Text: secretText}}
	jf.legacyImport("chat-7", 0, legacyUser("m1"), legacyItem("t1", 2, "text"), stopped)
	be := backendWith(7, user("m1"), item("t1", 2, "text"), map[string]any{"id": "rand-uuid", "kind": "stopped", "text": secretText})
	res := runTool(t, be, jf.handler())
	if res.code != 0 || !strings.Contains(res.out, "durdurma=backend:1/defter:1") {
		t.Fatalf("exit %d\n%s", res.code, res.out)
	}
}

// An origin this build cannot parse is reported as unknown, never reinterpreted.
func TestUnknownHistoryOriginIsReportedRaw(t *testing.T) {
	rows := []chatjournal.Row{{Kind: chatjournal.KindEpoch, Epoch: 2, Seq: 1,
		Data: json.RawMessage(`{"reason":"legacy_import","history_origin":{"kind":"legacy_import","source_version":99}}`)}}
	res := compare("chat-7", nil, rows)
	var out strings.Builder
	writeResult(&out, res)
	if !strings.Contains(out.String(), "geçmiş=legacy_import(köken-bilinmiyor)") {
		t.Fatalf("output:\n%s", out.String())
	}
}
