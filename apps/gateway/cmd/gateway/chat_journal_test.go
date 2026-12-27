package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/chatjournal"
)

type logCapture struct{ lines []string }

func (l *logCapture) logf(format string, args ...any) {
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}
func (l *logCapture) joined() string { return strings.Join(l.lines, "\n") }

func TestChatJournalIsOffByDefaultAndWritesNothing(t *testing.T) {
	dir := t.TempDir()
	var lc logCapture
	if got := openChatJournal(false, "", dir, lc.logf); got != nil {
		t.Fatal("journal opened although the flag is off")
	}
	if got := openChatJournal(false, filepath.Join(dir, "explicit.db"), dir, lc.logf); got != nil {
		t.Fatal("journal opened although the flag is off (explicit path)")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("the disabled journal created files: %v", entries)
	}
	if len(lc.lines) != 0 {
		t.Fatalf("the disabled journal logged: %v", lc.lines)
	}
	closeChatJournal(nil, lc.logf) // nil must be safe
}

func TestChatJournalSwitch(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string {
			if k != chatJournalEnv {
				t.Fatalf("unexpected env %q", k)
			}
			return v
		}
	}
	for _, c := range []struct {
		flag bool
		env  string
		want bool
	}{{false, "", false}, {false, "0", false}, {false, "nope", false}, {true, "", true}, {false, "1", true}, {false, "TRUE", true}, {false, " on ", true}} {
		if got := chatJournalEnabled(c.flag, env(c.env)); got != c.want {
			t.Errorf("flag=%v env=%q: got %v, want %v", c.flag, c.env, got, c.want)
		}
	}
}

func TestChatJournalOpensUnderHarnessDirAndClosesInterruptedTurns(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, chatJournalFile)

	// a previous process died mid-turn
	prev, err := chatjournal.Open(path, chatjournal.Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := prev.AppendSync(ctx, chatjournal.Entry{Session: "c1", Kind: chatjournal.KindUserMessage, TurnID: "t1", Data: chatjournal.UserMessageData{Text: "hi"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := prev.AppendSync(ctx, chatjournal.Entry{Session: "c1", Kind: chatjournal.KindItem, TurnID: "t1", ItemID: "turn:t1:1", Revision: 1,
		Data: chatjournal.ItemData{Type: chatjournal.TypeToolCall, Status: chatjournal.StatusRunning}}); err != nil {
		t.Fatal(err)
	}
	if err := prev.Close(ctx); err != nil {
		t.Fatal(err)
	}

	var lc logCapture
	cj := openChatJournal(true, "", dir, lc.logf)
	if cj == nil {
		t.Fatalf("journal did not open; log: %s", lc.joined())
	}
	defer closeChatJournal(cj, lc.logf)
	if !strings.Contains(lc.joined(), "closed 1 turn(s)") {
		t.Fatalf("recovery was not reported: %s", lc.joined())
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		p, err := cj.J.Read(ctx, "c1", 0, 0, 100, 0)
		if err != nil {
			t.Fatal(err)
		}
		if n := len(p.Rows); n > 0 && p.Rows[n-1].Kind == chatjournal.KindTerminal {
			if !strings.Contains(string(p.Rows[n-1].Data), chatjournal.TermInterrupted) {
				t.Fatalf("terminal = %s", p.Rows[n-1].Data)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("interrupted terminal row was not written at startup")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestChatJournalOpenFailureDoesNotStopTheGateway(t *testing.T) {
	dir := t.TempDir()
	var lc logCapture
	// a directory where the database file should be
	if cj := openChatJournal(true, dir, "", lc.logf); cj != nil {
		t.Fatal("expected no journal")
	}
	if !strings.Contains(lc.joined(), "running without it") {
		t.Fatalf("failure was not reported: %q", lc.joined())
	}
	lc = logCapture{}
	if cj := openChatJournal(true, "", "", lc.logf); cj != nil || !strings.Contains(lc.joined(), "running without it") {
		t.Fatalf("no path and no harness dir: %v / %q", cj, lc.joined())
	}
}
