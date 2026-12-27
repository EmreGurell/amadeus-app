package httpapi

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

// H2.7a: a native turn's compact event is kept in the session log, in order
// after the text streamed before it, with what the loop measured; compacting
// is transient and not kept; done's context fill reaches turn.completed.
func TestHarnessRecorderKeepsTheNativeCompaction(t *testing.T) {
	store, err := sessionlog.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	if _, err := store.Append(ctx, sessionlog.Event{SessionID: "s", TurnID: "t", Type: sessionlog.TurnStarted}); err != nil {
		t.Fatal(err)
	}
	r := newHarnessEventRecorder(store, "s", "t", "anthropic-1")
	for _, ev := range []router.StreamEvent{
		{Type: "text", Delta: "önce"},
		{Type: "compacting", CompactTrigger: "auto"},
		{Type: "compact", CompactTrigger: "auto", PreTokens: 161000},
		{Type: "text", Delta: "sonra"},
		{Type: "done", ContextTokens: 42000, ContextWindow: 200000},
	} {
		if err := r.Record(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Complete(ctx); err != nil {
		t.Fatal(err)
	}
	events, err := store.After(ctx, "s", 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, e := range events {
		switch e.Type {
		case sessionlog.AssistantMessage:
			var p struct{ Content string }
			_ = json.Unmarshal(e.Payload, &p)
			order = append(order, "text:"+p.Content)
		case sessionlog.ContextCompacted:
			var p router.StreamEvent
			_ = json.Unmarshal(e.Payload, &p)
			if p.CompactTrigger != "auto" || p.PreTokens != 161000 {
				t.Fatalf("compact payload = %+v", p)
			}
			order = append(order, "compact")
		case sessionlog.TurnCompleted:
			var p router.StreamEvent
			_ = json.Unmarshal(e.Payload, &p)
			if p.ContextTokens != 42000 || p.ContextWindow != 200000 {
				t.Fatalf("done payload = %+v", p)
			}
			order = append(order, "done")
		}
	}
	if strings.Join(order, ",") != "text:önce,compact,text:sonra,done" {
		t.Fatalf("order = %v", order)
	}
}

// H2.7a, bridge share: a CLI's compact event on a chat stream drops the read
// record of the bridge session (rec.ID), so its next Edit needs a Read.
func TestChatBridgeCompactForgetsReadRecord(t *testing.T) {
	sessions, err := NewChatStreamSessions(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rec, err := sessions.acquire(chatStreamRequest{Brand: "claude", Prompt: "x"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sessions.release(rec)
	d := &engine.Deps{Files: tools.NewFileStateManager()}
	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, "r.txt"), []byte("bir\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bridge, err := d.BuildBridge(engine.Request{SessionID: rec.ID, WorkDir: work})
	if err != nil {
		t.Fatal(err)
	}
	call := func(name string, args map[string]any) tools.Result {
		in, _ := json.Marshal(args)
		return bridge.Registry.Dispatch(context.Background(), tools.Call{ID: "1", Name: name, Input: in})
	}
	if res := call(tools.ToolRead, map[string]any{"path": "r.txt"}); res.IsError {
		t.Fatal(res.Output)
	}

	turn := &chatTurn{deps: chatStreamDeps{sessions: sessions, harness: &HarnessDeps{Engine: d}}, session: rec, cancel: func() {}}
	var got []string
	emit := turn.sessionEventHandler(rec, router.StreamCandidate{Account: accounts.Account{ID: "a"},
		OnEvent: func(ev router.StreamEvent) { got = append(got, ev.Type) }})
	emit(router.StreamEvent{Type: "compact", CompactTrigger: "auto"})
	if strings.Join(got, ",") != "compact" {
		t.Fatalf("forwarded = %v", got)
	}
	res := call(tools.ToolEdit, map[string]any{"path": "r.txt", "old_string": "bir", "new_string": "iki"})
	if !res.IsError || !strings.HasPrefix(res.Output, tools.ClassNotRead) {
		t.Fatalf("Edit after the CLI compacted = %q, want not_read", res.Output)
	}
}
