package httpapi

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/room"
	"amadeus/internal/receipt"
)

func rawReceipts(t *testing.T, dir string) []string {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dir, "receipts-*.jsonl"))
	var lines []string
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			if line != "" {
				lines = append(lines, line)
			}
		}
	}
	return lines
}

func hasLinkKeys(line string) bool {
	return strings.Contains(line, `"room_id"`) || strings.Contains(line, `"parent_session_id"`) || strings.Contains(line, `"origin"`)
}

func linkDeps(t *testing.T) (*HarnessDeps, *room.Store) {
	t.Helper()
	store, err := room.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return &HarnessDeps{Engine: &engine.Deps{Room: store}}, store
}

func TestSubagentReceiptLinkByRoomKind(t *testing.T) {
	d, store := linkDeps(t)
	ctx := context.Background()
	mk := func(origin, id, owner string) {
		t.Helper()
		if _, err := store.CreateRoomFrom(ctx, origin, id, "kirke", owner, t.TempDir(), 0, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Invite(ctx, id, "worker", room.SessionIDFor(id, "worker"), "do it"); err != nil {
			t.Fatal(err)
		}
	}
	mk(room.OriginChat, "rm-chat", "chat-1")
	mk(room.OriginSession, "rm-loop", "task-1")

	if got := d.subagentReceiptLink(ctx, room.SessionIDFor("rm-chat", "worker"), "t1"); got != (receipt.Link{RoomID: "rm-chat", ParentSessionID: "chat-1", Origin: receipt.OriginSubagent}) {
		t.Fatalf("chat room sub-agent: %+v", got)
	}
	// A room an agent's own session (a loop task) opened: room only.
	if got := d.subagentReceiptLink(ctx, room.SessionIDFor("rm-loop", "worker"), "t1"); got != (receipt.Link{RoomID: "rm-loop", Origin: receipt.OriginSubagent}) {
		t.Fatalf("loop room sub-agent: %+v", got)
	}
	// The room owner's own turn, and a session in no room, are ordinary.
	if got := d.subagentReceiptLink(ctx, "chat-1", "t1"); !got.IsZero() {
		t.Fatalf("owner: %+v", got)
	}
	if got := d.subagentReceiptLink(ctx, "nobody", "t1"); !got.IsZero() {
		t.Fatalf("no room: %+v", got)
	}
	// Nothing to look up with: zero, no panic.
	if got := (*HarnessDeps)(nil).subagentReceiptLink(ctx, "x", "t"); !got.IsZero() {
		t.Fatalf("nil deps: %+v", got)
	}
}

func TestSubagentReceiptLinkOfAGroupRoomIsZero(t *testing.T) {
	d, store := linkDeps(t)
	ctx := context.Background()
	if _, err := store.CreateRoomWithKind(ctx, "rm-group", "kirke", "chat-g", t.TempDir(), 0, 0, room.KindGroup); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Invite(ctx, "rm-group", "worker", room.SessionIDFor("rm-group", "worker"), "hi"); err != nil {
		t.Fatal(err)
	}
	if got := d.subagentReceiptLink(ctx, room.SessionIDFor("rm-group", "worker"), "t1"); !got.IsZero() {
		t.Fatalf("group participant: %+v", got)
	}
}

// End to end with a native parent and sub-agent: the sub-agent's lines (turn
// and tool) carry the room and its origin, the reminder turn is told apart,
// the parent's lines stay as they were, and the sums see only the sub-agent.
func TestSubagentTurnsAreReceiptedWithTheRoomLink(t *testing.T) {
	parent := &scriptedOllama{}
	child := &scriptedOllama{}
	var mu sync.Mutex
	turn := 0
	child.respond = func(idx int, req fakeOllamaRequest) string {
		role, _ := lastMessage(req)
		if role == "tool" {
			return finalTurn("bitti")
		}
		mu.Lock()
		defer mu.Unlock()
		turn++
		if turn == 1 {
			return finalTurn("işi yaptım ama aracı unuttum")
		}
		return toolTurn("ReturnResult", `{"summary":"tamam"}`)
	}
	parent.respond = parentScript(t, []map[string]any{invite("coder", "özetle")}, map[string]any{"timeout_s": 30})
	f, _ := startResultFixture(t, parent, child)
	dir := t.TempDir()
	f.deps.Engine.Receipts = receipt.NewWriter(dir)
	startParentTurn(t, f)
	parent.waitCalls(t, 3)

	roomID := mustRoomID(t, f)
	childSession := room.SessionIDFor(roomID, "coder")
	var turns, reminders, tools int
	for _, line := range rawReceipts(t, dir) {
		var rec receipt.Receipt
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatal(err)
		}
		switch rec.SessionID {
		case "s-pilot":
			if hasLinkKeys(line) {
				t.Fatalf("the parent's line gained the link: %s", line)
			}
		case childSession:
			if rec.RoomID != roomID || rec.AgentID != "coder" {
				t.Fatalf("sub-agent line: %s", line)
			}
			switch {
			case rec.Result == receipt.ResultToolCall:
				tools++
				if rec.Origin != receipt.OriginSubagent && rec.Origin != receipt.OriginResultReminder {
					t.Fatalf("tool line origin: %s", line)
				}
			case rec.Origin == receipt.OriginResultReminder:
				reminders++
			case rec.Origin == receipt.OriginSubagent:
				turns++
			default:
				t.Fatalf("sub-agent turn line without an origin: %s", line)
			}
		}
	}
	if turns != 1 || reminders != 1 || tools == 0 {
		t.Fatalf("turn lines: %d task, %d reminder, %d tool", turns, reminders, tools)
	}
	usage, err := f.deps.Engine.Receipts.RoomUsage(roomID, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if got := usage.BySession[childSession]; got.Turns != 2 || len(usage.BySession) != 1 {
		t.Fatalf("usage = %+v", usage)
	}
}

// The main chat's wake turn says so; the person's turn before it says nothing.
func TestWakeTurnReceiptSaysSubagentWake(t *testing.T) {
	w := newSubagentWakeNative(t)
	dir := t.TempDir()
	w.deps.Engine.Receipts = receipt.NewWriter(dir)
	w.openRoom(t, "rm-1", "worker")
	w.person(t, nil)
	w.llm.queue(sseTools(waitAgentCall("wa", "rm-1", 0)), sseText("Çalışan bitirdi."))
	w.complete(t, "rm-1", "worker")
	w.nextWake(t)

	var wake, plain int
	for _, line := range rawReceipts(t, dir) {
		var rec receipt.Receipt
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatal(err)
		}
		if rec.Result == receipt.ResultToolCall {
			continue
		}
		if rec.Origin == receipt.OriginSubagentWake {
			wake++
			if rec.RoomID != "" || rec.ParentSessionID != "" {
				t.Fatalf("a wake line names only its origin: %s", line)
			}
		} else {
			plain++
			if hasLinkKeys(line) {
				t.Fatalf("an ordinary chat turn gained the link: %s", line)
			}
		}
	}
	if wake != 1 || plain == 0 {
		t.Fatalf("wake lines %d, ordinary %d", wake, plain)
	}
}
