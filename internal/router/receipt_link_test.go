package router

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/receipt"
)

func rawReceiptLines(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) == 0 {
		t.Fatalf("no receipt file: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// A CLI turn of a sub-agent (bridge) is receipted with the room link and its
// own session id; the same turn without a link keeps the old line exactly.
func TestRouteStreamWritesTheReceiptLink(t *testing.T) {
	link := receipt.Link{RoomID: "room1", ParentSessionID: "chat1", Origin: receipt.OriginSubagent}
	run := func(l receipt.Link) []string {
		exec := newFakeStreamExecutor()
		exec.byAccount["claude-1"] = Result{InputTokens: 3, OutputTokens: 4}
		dir := t.TempDir()
		r := New(testPool(t), exec, receipt.NewWriter(dir))
		onEvent, _ := collectEvents()
		if err := r.RouteStream(context.Background(), StreamRequest{Brand: "claude", Prompt: "hi", SessionID: "room1.hera", ReceiptLink: l}, onEvent); err != nil {
			t.Fatal(err)
		}
		return rawReceiptLines(t, dir)
	}

	linked := run(link)
	if len(linked) != 1 {
		t.Fatalf("lines = %v", linked)
	}
	for _, want := range []string{`"room_id":"room1"`, `"parent_session_id":"chat1"`, `"origin":"subagent"`, `"session_id":"room1.hera"`} {
		if !strings.Contains(linked[0], want) {
			t.Fatalf("line lacks %s: %s", want, linked[0])
		}
	}
	for _, line := range run(receipt.Link{}) {
		for _, key := range []string{"room_id", "parent_session_id", "origin", "session_id"} {
			if strings.Contains(line, key) {
				t.Fatalf("an ordinary line gained %s: %s", key, line)
			}
		}
	}
}

func TestRouteWritesTheReceiptLink(t *testing.T) {
	exec := &fakeExecutor{byAccount: map[string]Result{"claude-1": {Stdout: "hi"}}}
	dir := t.TempDir()
	r := New(testPool(t), exec, receipt.NewWriter(dir))
	_, err := r.Route(context.Background(), Request{Brand: "claude", Prompt: "hi", SessionID: "room1.hera",
		ReceiptLink: receipt.Link{RoomID: "room1", Origin: receipt.OriginResultReminder}})
	if err != nil {
		t.Fatal(err)
	}
	line := rawReceiptLines(t, dir)[0]
	if !strings.Contains(line, `"room_id":"room1"`) || !strings.Contains(line, `"origin":"result_reminder"`) || strings.Contains(line, "parent_session_id") {
		t.Fatalf("line = %s", line)
	}
}
