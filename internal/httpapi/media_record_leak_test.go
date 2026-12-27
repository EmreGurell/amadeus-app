package httpapi

// H2.9a: an image a bridge tool returns reaches the gateway inside the CLI's
// stream, as base64 and, from Claude Code, next to a text block naming the
// file the CLI saved it to under the user's home directory. Neither may be
// recorded. This drives the live stream shapes through the real parsers and
// then the real recorders: the session log (harnessEventRecorder into
// session_events) and the chat journal (journalTurn into chat_journal).

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"amadeus/internal/cliexec"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

const (
	recordLeakB64  = "iVBORw0KGgoAAAANSUhEUgAAAQAAAAEACAIAAADTED8xAAACy0lEQVR4nOzVMRGAQBAEwYPCvxA0vZiXccF0K9hk"
	recordLeakPath = "/Users/probe-user/.claude/projects/-private-tmp-probe/0b1f3c2e-5d6a-4e7f-8a9b-c0d1e2f3a4b5/tool-results/mcp-amadeus-blob-1792696578375-91gxg2.png"
	// recordLeakQuotedPath is the same file in a form a later CLI might
	// write: quoted (JSON-escaped here), with a space in the home directory.
	recordLeakQuotedPath = `\"/Users/probe-user/My Files/.claude/projects/p/s/tool-results/mcp-amadeus-blob-1-x y.png\"`
)

// mediaStreamEvents parses one image tool call per bridge CLI, in the shapes
// of the live runs (claude 2.1.325, codex-cli 0.160.1), plus a Claude call
// whose image-file block quotes the path and a Codex call from a server
// whose result has no text block at all.
func mediaStreamEvents(t *testing.T) []router.StreamEvent {
	t.Helper()
	claude := cliexec.NewClaudeStreamParser()
	codex := cliexec.NewCodexStreamParser()
	var events []router.StreamEvent
	for _, line := range []string{
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_img","name":"mcp__amadeus__ReadMediaFile","input":{"path":"probe.png"}}]},"session_id":"s"}`,
		`{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_img","type":"tool_result","content":[` +
			`{"type":"text","text":"probe.png: PNG görsel, 256×256 piksel, 772 bayt"},` +
			`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + recordLeakB64 + `"}},` +
			`{"type":"text","text":"[Image: source: ` + recordLeakPath + `]"}]}]},"session_id":"s"}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_img2","name":"mcp__amadeus__ReadMediaFile","input":{"path":"probe.png"}}]},"session_id":"s"}`,
		`{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_img2","type":"tool_result","content":[` +
			`{"type":"text","text":"probe.png: PNG görsel, 256×256 piksel, 772 bayt"},` +
			`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + recordLeakB64 + `"}},` +
			`{"type":"text","text":"[Image: source: ` + recordLeakQuotedPath + `]"}]}]},"session_id":"s"}`,
	} {
		events = append(events, claude.Parse(line)...)
	}
	for _, line := range []string{
		`{"type":"item.started","item":{"id":"item_0","type":"mcp_tool_call","server":"amadeus","tool":"ReadMediaFile","arguments":{"path":"probe.png"},"status":"in_progress"}}`,
		`{"type":"item.completed","item":{"id":"item_0","type":"mcp_tool_call","server":"amadeus","tool":"ReadMediaFile","arguments":{"path":"probe.png"},` +
			`"result":{"content":[{"type":"text","text":"probe.png: PNG görsel, 256×256 piksel, 772 bayt"},{"type":"image","data":"` + recordLeakB64 + `","mimeType":"image/png"}]},"error":null,"status":"completed"}}`,
		`{"type":"item.started","item":{"id":"item_1","type":"mcp_tool_call","server":"shots","tool":"capture","arguments":{},"status":"in_progress"}}`,
		`{"type":"item.completed","item":{"id":"item_1","type":"mcp_tool_call","server":"shots","tool":"capture","arguments":{},` +
			`"result":{"content":[{"type":"image","data":"` + recordLeakB64 + `","mimeType":"image/png"}]},"error":null,"status":"completed"}}`,
	} {
		events = append(events, codex.Parse(line)...)
	}
	// What the native loop streams for an image result (Loop.finishCall,
	// covered by internal/harness's TestNativeLoopKeepsImageBytesOnlyInTheMediaStore):
	// the summary, with a note when the model did not get the image; never
	// the content blocks (the image itself goes to the media store).
	events = append(events,
		router.StreamEvent{Type: "tool_use", Tool: tools.ToolReadMediaFile, CallID: "n1", Input: json.RawMessage(`{"path":"probe.png"}`)},
		router.StreamEvent{Type: "tool_result", Tool: tools.ToolReadMediaFile, CallID: "n1",
			Output: "probe.png: PNG görsel, 256×256 piksel, 772 bayt\n" + tools.NoImageInputNote},
	)
	results := 0
	for _, ev := range events {
		if ev.Type == "tool_result" {
			results++
		}
	}
	if results != 5 {
		t.Fatalf("parsed %d tool_result events, want 5: %+v", results, events)
	}
	return events
}

func assertNoImageLeak(t *testing.T, what string, data []byte) {
	t.Helper()
	// The CLI's source-path marker in any form: the block itself, a quoted
	// path, or any piece of the path.
	for _, needle := range []string{recordLeakB64[:24], recordLeakB64[40:64], "probe-user", "My Files", "tool-results", "mcp-amadeus-blob",
		"[Image: source: /", `[Image: source: \"`, `[Image: source: "`} {
		if strings.Contains(string(data), needle) {
			t.Errorf("%s carries %q: %.400s", what, needle, data)
		}
	}
}

func TestImageToolResultsAreNotRecordedInTheSessionLog(t *testing.T) {
	store, err := sessionlog.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	if _, err := store.Append(ctx, sessionlog.Event{SessionID: "s-img", Type: sessionlog.SessionCreated}); err != nil {
		t.Fatal(err)
	}
	rec := newHarnessEventRecorder(store, "s-img", "t1", "claude")
	for _, ev := range mediaStreamEvents(t) {
		if err := rec.Record(ctx, ev); err != nil {
			t.Fatalf("Record %s: %v", ev.Type, err)
		}
	}
	events, err := store.After(ctx, "s-img", 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	completed := 0
	for _, e := range events {
		raw, _ := json.Marshal(e)
		assertNoImageLeak(t, "session event "+string(e.Type), raw)
		if e.Type == sessionlog.ToolCompleted && strings.Contains(string(e.Payload), "256×256 piksel") {
			completed++
		}
	}
	if completed != 4 { // the shots call has a placeholder, not the summary
		t.Fatalf("%d tool results with the summary in %d events", completed, len(events))
	}
}

func TestImageToolResultsAreNotRecordedInTheChatJournal(t *testing.T) {
	rows := goldenTurn(t, goldenBody(), append(mediaStreamEvents(t), router.StreamEvent{Type: "done"}), context.Background(), nil)
	if len(rows) == 0 {
		t.Fatal("no journal rows")
	}
	summaries, placeholders := 0, 0
	for _, r := range rows {
		raw, _ := json.Marshal(r)
		assertNoImageLeak(t, "journal row "+r.Kind, raw)
		summaries += strings.Count(string(r.Data), "256×256 piksel")
		placeholders += strings.Count(string(r.Data), "[görsel]")
	}
	if summaries == 0 || placeholders == 0 {
		t.Fatalf("journal lacks the tool results (%d summaries, %d placeholders): %d rows", summaries, placeholders, len(rows))
	}
}
