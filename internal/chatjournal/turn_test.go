package chatjournal

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func appendSync(t *testing.T, j *Journal, e Entry) {
	t.Helper()
	if _, err := j.AppendSync(bg(), e); err != nil {
		t.Fatal(err)
	}
}

func rowKinds(rows []Row) string {
	var out []string
	for _, r := range rows {
		k := r.Kind
		if r.ItemID != "" {
			k += "(" + r.ItemID + ")"
		}
		out = append(out, k)
	}
	return strings.Join(out, ",")
}

// A turn read by its opener's id: the opener, each item once (first place,
// last revision), its mid-turn message, a gap written while it ran, the
// terminal; nothing of the turns before and after it.
func TestReadTurnByClientMessageID(t *testing.T) {
	j, _ := openTest(t, Options{})
	appendSync(t, j, Entry{Session: "c1", Kind: KindUserMessage, TurnID: "a", ClientMessageID: "m1", Data: UserMessageData{Text: "first"}})
	appendSync(t, j, item("c1", "a", "turn:a:1", 1, ItemData{Type: TypeText, Text: "earlier"}))
	appendSync(t, j, Entry{Session: "c1", Kind: KindTerminal, TurnID: "a", Data: TerminalData{Reason: TermError}})
	appendSync(t, j, Entry{Session: "c1", Kind: KindUserMessage, TurnID: "b", ClientMessageID: "resume:turn-ap-1",
		Data: UserMessageData{Text: "continue", Input: json.RawMessage(`{"auto_resume":"continue"}`)}})
	appendSync(t, j, item("c1", "b", "turn:b:1", 1, ItemData{Type: TypeText, Text: "he"}))
	appendSync(t, j, item("c1", "b", "turn:b:2", 1, ItemData{Type: TypeToolCall, Status: StatusRunning, Tool: "Bash", CallID: "x"}))
	appendSync(t, j, item("c1", "b", "turn:b:1", 2, ItemData{Type: TypeText, Text: "hello"}))
	j.noteGap("c1", 0)
	appendSync(t, j, item("c1", "b", "turn:b:2", 2, ItemData{Type: TypeToolCall, Status: StatusCompleted, Tool: "Bash", CallID: "x", Output: "ok"}))
	appendSync(t, j, Entry{Session: "c1", Kind: KindUserMessage, TurnID: "b", Data: UserMessageData{Text: "also", MidTurn: true}})
	appendSync(t, j, Entry{Session: "c1", Kind: KindTerminal, TurnID: "b", Data: TerminalData{Reason: TermDone}})
	appendSync(t, j, Entry{Session: "c1", Kind: KindUserMessage, TurnID: "c", ClientMessageID: "m3", Data: UserMessageData{Text: "later"}})
	appendSync(t, j, item("c1", "c", "turn:c:1", 1, ItemData{Type: TypeText, Text: "after"}))
	// Another chat's rows never come in.
	appendSync(t, j, item("c2", "b", "turn:b:9", 1, ItemData{Type: TypeText, Text: "other chat"}))

	page, err := j.ReadTurn(bg(), "c1", "resume:turn-ap-1")
	if err != nil {
		t.Fatal(err)
	}
	if page.TurnID != "b" || !page.Complete || page.Truncated {
		t.Fatalf("page: %+v", page)
	}
	want := "user_message,item(turn:b:1),item(turn:b:2),gap,user_message,terminal"
	if got := rowKinds(page.Rows); got != want {
		t.Fatalf("rows %s, want %s", got, want)
	}
	var text, tool ItemData
	_ = json.Unmarshal(page.Rows[1].Data, &text)
	_ = json.Unmarshal(page.Rows[2].Data, &tool)
	if text.Text != "hello" || page.Rows[1].Revision != 2 || tool.Output != "ok" || tool.Status != StatusCompleted {
		t.Fatalf("last revisions: %+v %+v", text, tool)
	}
	if page.Rows[1].Seq >= page.Rows[2].Seq {
		t.Fatalf("an item keeps its first place: %d, %d", page.Rows[1].Seq, page.Rows[2].Seq)
	}
	for i := 1; i < len(page.Rows); i++ {
		if page.Rows[i].Seq <= page.Rows[i-1].Seq {
			t.Fatalf("rows out of order: %s", rowKinds(page.Rows))
		}
	}
	if page.Rows[0].ClientMessageID != "resume:turn-ap-1" || !strings.Contains(string(page.Rows[0].Data), "auto_resume") {
		t.Fatalf("opener: %+v", page.Rows[0])
	}
}

func TestReadTurnUnknown(t *testing.T) {
	j, _ := openTest(t, Options{})
	appendSync(t, j, Entry{Session: "c1", Kind: KindUserMessage, TurnID: "a", ClientMessageID: "m1", Data: UserMessageData{Text: "x"}})
	for _, c := range []struct{ session, id string }{{"c1", "m2"}, {"c9", "m1"}, {"c1", ""}} {
		if _, err := j.ReadTurn(bg(), c.session, c.id); !errors.Is(err, ErrTurnNotFound) {
			t.Fatalf("%s/%s: %v", c.session, c.id, err)
		}
	}
}

// A turn still running has no terminal row: Complete is false, so a reader
// leaves it for later. The gateway starting again closes it as interrupted.
func TestReadTurnRunningThenInterrupted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "j.db")
	j1 := openAt(t, path, Options{})
	appendSync(t, j1, Entry{Session: "c1", Kind: KindUserMessage, TurnID: "b", ClientMessageID: "resume:turn-ap-2", Data: UserMessageData{Text: "c"}})
	appendSync(t, j1, item("c1", "b", "turn:b:1", 1, ItemData{Type: TypeToolCall, Status: StatusRunning, Tool: "Bash", CallID: "x"}))
	page, err := j1.ReadTurn(bg(), "c1", "resume:turn-ap-2")
	if err != nil || page.Complete || len(page.Rows) != 2 {
		t.Fatalf("running: %+v %v", page, err)
	}
	if err := j1.Close(bg()); err != nil {
		t.Fatal(err)
	}
	j2 := openAt(t, path, Options{})
	if _, err := j2.RecoverInterrupted(bg()); err != nil {
		t.Fatal(err)
	}
	page, err = j2.ReadTurn(bg(), "c1", "resume:turn-ap-2")
	if err != nil || !page.Complete {
		t.Fatalf("interrupted: %+v %v", page, err)
	}
	var term TerminalData
	_ = json.Unmarshal(page.Rows[len(page.Rows)-1].Data, &term)
	var tool ItemData
	_ = json.Unmarshal(page.Rows[1].Data, &tool)
	if term.Reason != TermInterrupted || tool.Status != StatusCanceled || len(page.Rows) != 3 {
		t.Fatalf("interrupted rows %s: %+v %+v", rowKinds(page.Rows), term, tool)
	}
}

// The answer is bounded: past MaxTurnRows items are left out (Truncated), the
// opener and the terminal row always stay.
func TestReadTurnBounded(t *testing.T) {
	j, _ := openTest(t, Options{})
	appendSync(t, j, Entry{Session: "c1", Kind: KindUserMessage, TurnID: "b", ClientMessageID: "m1", Data: UserMessageData{Text: "c"}})
	for i := 0; i < MaxTurnRows+50; i++ {
		if err := j.Append(item("c1", "b", "turn:b:"+itoa(i), 1, ItemData{Type: TypeText, Text: "x"})); err != nil {
			t.Fatal(err)
		}
	}
	appendSync(t, j, Entry{Session: "c1", Kind: KindTerminal, TurnID: "b", Data: TerminalData{Reason: TermDone}})
	page, err := j.ReadTurn(bg(), "c1", "m1")
	if err != nil {
		t.Fatal(err)
	}
	if !page.Truncated || !page.Complete || len(page.Rows) != MaxTurnRows ||
		page.Rows[0].Kind != KindUserMessage || page.Rows[len(page.Rows)-1].Kind != KindTerminal {
		t.Fatalf("bounded: truncated=%v complete=%v rows=%d", page.Truncated, page.Complete, len(page.Rows))
	}

	// Bytes too: a few large items, past MaxTurnBytes.
	big := strings.Repeat("y", MaxTextBytes-1024)
	appendSync(t, j, Entry{Session: "c1", Kind: KindUserMessage, TurnID: "d", ClientMessageID: "m2", Data: UserMessageData{Text: "c"}})
	for i := 0; i < 20; i++ {
		appendSync(t, j, item("c1", "d", "turn:d:"+itoa(i), 1, ItemData{Type: TypeText, Text: big}))
	}
	appendSync(t, j, Entry{Session: "c1", Kind: KindTerminal, TurnID: "d", Data: TerminalData{Reason: TermDone}})
	page, err = j.ReadTurn(bg(), "c1", "m2")
	if err != nil {
		t.Fatal(err)
	}
	size := 0
	for _, r := range page.Rows {
		size += len(r.Data)
	}
	if !page.Truncated || !page.Complete || size > MaxTurnBytes || page.Rows[len(page.Rows)-1].Kind != KindTerminal {
		t.Fatalf("bytes: truncated=%v complete=%v size=%d rows=%d", page.Truncated, page.Complete, size, len(page.Rows))
	}
}

// What the read keeps in memory is bounded while it reads, not only in the
// answer: a turn of many large items (and large revisions of them) is scanned
// to its terminal row with at most MaxTurnBytes plus one terminal row held.
func TestReadTurnHoldsBoundedMemory(t *testing.T) {
	j, _ := openTest(t, Options{})
	big := strings.Repeat("z", MaxTextBytes-1024)
	appendSync(t, j, Entry{Session: "c1", Kind: KindUserMessage, TurnID: "b", ClientMessageID: "m1", Data: UserMessageData{Text: "c"}})
	total := 0
	for i := 0; i < 60; i++ {
		appendSync(t, j, item("c1", "b", "turn:b:"+itoa(i), 1, ItemData{Type: TypeText, Text: big[:len(big)/2]}))
		total += len(big) / 2
	}
	// Later revisions of every item, larger than the first.
	for i := 0; i < 60; i++ {
		appendSync(t, j, item("c1", "b", "turn:b:"+itoa(i), 2, ItemData{Type: TypeText, Text: big}))
		total += len(big)
	}
	appendSync(t, j, Entry{Session: "c1", Kind: KindTerminal, TurnID: "b", Data: TerminalData{Reason: TermDone}})
	if total < 4*MaxTurnBytes {
		t.Fatalf("fixture too small: %d", total)
	}

	peak := 0
	page, err := j.readTurn(bg(), "c1", "m1", func(n int) {
		if n > peak {
			peak = n
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if peak == 0 || peak > MaxTurnBytes+MaxTextBytes {
		t.Fatalf("held %d bytes, bound %d", peak, MaxTurnBytes+MaxTextBytes)
	}
	if !page.Truncated || !page.Complete || page.Rows[len(page.Rows)-1].Kind != KindTerminal {
		t.Fatalf("page: truncated=%v complete=%v rows=%s", page.Truncated, page.Complete, rowKinds(page.Rows))
	}
	size := 0
	for i, r := range page.Rows {
		size += len(r.Data)
		if i > 0 && i < len(page.Rows)-1 && r.Seq <= page.Rows[i-1].Seq {
			t.Fatalf("rows out of order: %s", rowKinds(page.Rows))
		}
	}
	if size > MaxTurnBytes {
		t.Fatalf("answer %d bytes", size)
	}
	// ReadTurn answers the same page.
	again, err := j.ReadTurn(bg(), "c1", "m1")
	if err != nil || len(again.Rows) != len(page.Rows) || again.Truncated != page.Truncated {
		t.Fatalf("ReadTurn differs: %d vs %d, %v", len(again.Rows), len(page.Rows), err)
	}
}
