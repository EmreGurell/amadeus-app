package httpapi

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"amadeus/internal/chatjournal"
	"amadeus/internal/harness/tools"
)

// ReportFindings (H8.6): the list is the call's input, so the stream and the
// journal must carry all of it, masked. The largest list the tool takes is
// kept whole; no card opens.
func TestChatStream_ReportFindings(t *testing.T) {
	if tools.FindingsMaxBytes > chatjournal.MaxToolInputBytes {
		t.Fatal("the journal would cut a list the tool takes")
	}
	list := make([]map[string]any, 13)
	for i := range list {
		list[i] = map[string]any{"severity": "low", "title": fmt.Sprintf("bulgu %d <x>", i+1), "detail": strings.Repeat("a", 500), "file": "a/b.go", "line": i + 1}
	}
	list[0]["detail"] = "token=" + fakeNoticeKeyBody
	in, err := json.Marshal(map[string]any{"findings": list})
	if err != nil {
		t.Fatal(err)
	}
	check := func(t *testing.T, input json.RawMessage, rows string) {
		t.Helper()
		var got struct {
			Findings []struct{ Title, Detail string } `json:"findings"`
		}
		if err := json.Unmarshal(input, &got); err != nil || len(got.Findings) != len(list) || got.Findings[0].Detail != "token=[gizlendi]" {
			t.Fatalf("tool_use %v %s", err, input)
		}
		if strings.Contains(rows, fakeNoticeKeyBody) || !strings.Contains(rows, "bulgu 1 ") || !strings.Contains(rows, "bulgu 13 ") {
			t.Fatalf("journal rows %s", rows)
		}
	}
	for _, brand := range []string{"claude", "codex"} {
		t.Run(brand, func(t *testing.T) {
			cj, _ := openTestChatJournal(t, chatjournal.Options{})
			f := newGoalBridgeFixture(t, WithChatJournal(cj))
			f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{{tools.ToolReportFindings, string(in)}}})
			events := f.turn(t, map[string]any{"brand": brand, "approval_mode": "ask", "conversation_id": "c1"})
			if r := resultOf(t, events, 1); r.IsError || r.Output != "13 bulgu gösterildi" {
				t.Fatalf("result %+v", r)
			}
			if len(eventsOf(events, "approval_request")) != 0 {
				t.Fatal("a card opened")
			}
			if names, _ := f.cli.offered(); !slices.Contains(names[0], tools.ToolReportFindings) {
				t.Fatalf("tools %v", names[0])
			}
			check(t, eventsOf(events, "tool_use")[0].Input, journalRowsText(t, testRouter(t, &fakeExecutor{}), cj))
		})
	}
	t.Run("native", func(t *testing.T) {
		cj, _ := openTestChatJournal(t, chatjournal.Options{})
		f := newNativeChatFixture(t, WithChatJournal(cj))
		f.llm.queue(sseTools(llmCall{"c_f", tools.ToolReportFindings, string(in)}), sseText("bitti"))
		_, _, events := f.runTurn(t, map[string]any{"approval_mode": "ask", "conversation_id": "c1"})
		if r := resultsByCall(events)["c_f"]; r.IsError {
			t.Fatalf("result %+v", r.StreamEvent)
		}
		for _, ev := range events {
			if ev.Type == "tool_use" {
				check(t, ev.Input, journalRowsText(t, f.router, cj))
			}
		}
	})
}
