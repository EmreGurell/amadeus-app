package harness_test

// H2.9e: the TodoWrite reminder note is added to the provider request only.
// The request log records requests as they were sent, so the note IS in the
// log, and a rebuilt request matches the sent one byte for byte, note
// included. The stored conversation, the stream events, history.db and the
// compaction transcript never carry it.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"amadeus/internal/harness"
	"amadeus/internal/harness/history"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

const todoNoteMark = "[Amadeus hatırlatma:"

func TestTodoReminderIsInTheRequestLogOnly(t *testing.T) {
	reqlog := openLog(t)
	hist, err := history.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hist.Close() })

	const todos = `{"todos":[{"content":"Birinci","status":"completed"},{"content":"İkinci","status":"in_progress"},{"content":"Üçüncü","status":"pending"}]}`
	steps := []captureStep{{result: harness.ProviderResult{StopReason: harness.StopToolUse,
		ToolCalls: []harness.ToolCall{call("t", tools.ToolTodoWrite, todos)}}}}
	for i := 0; i < 12; i++ {
		steps = append(steps, captureStep{result: harness.ProviderResult{StopReason: harness.StopToolUse,
			ToolCalls: []harness.ToolCall{call(fmt.Sprintf("r%d", i), "Read", fmt.Sprintf(`{"path":"f%d.go"}`, i))}}})
	}
	steps = append(steps, captureStep{result: harness.ProviderResult{StopReason: harness.StopEndTurn, Content: "bitti"}})
	p := &captureProvider{steps: steps}

	reg := registry()
	reg.Register(tools.NewTodoWrite())
	l, err := harness.New(p, reg, harness.WithModel("m"), harness.WithRequestRecorder(reqlog), harness.WithHistory(hist))
	if err != nil {
		t.Fatal(err)
	}
	var events []router.StreamEvent
	res, err := l.Run(context.Background(), harness.RunRequest{SessionID: "s-todo", Prompt: "üç adımlı iş"},
		func(ev router.StreamEvent) { events = append(events, ev) })
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	got := p.requests()
	if len(got) != 14 {
		t.Fatalf("provider got %d requests", len(got))
	}
	// Request 11 follows Read step 10: the first that carries the note.
	sent := got[11].Messages[len(got[11].Messages)-1]
	if !strings.Contains(sent.Content, todoNoteMark) {
		t.Fatalf("request 11 lacks the note: %q", sent.Content)
	}

	// The log rebuilds every request exactly, the note included.
	assertLogMatches(t, reqlog, "s-todo", got)
	inLog := 0
	for i, want := range got {
		rebuilt, err := reqlog.Reconstruct(context.Background(), "s-todo", int64(i+1))
		if err != nil {
			t.Fatal(err)
		}
		a, _ := json.Marshal(rebuilt)
		b, _ := json.Marshal(want)
		if !bytes.Equal(a, b) {
			t.Fatalf("seq %d: rebuilt bytes differ from the sent request", i+1)
		}
		if bytes.Contains(a, []byte(todoNoteMark)) {
			inLog++
		}
	}
	if inLog != 3 { // requests 11, 12 and 13 all repeat it
		t.Fatalf("note in %d logged requests, want 3", inLog)
	}

	// Nowhere else.
	conv, err := harness.MarshalMessages(res.Messages)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(conv, []byte(todoNoteMark)) {
		t.Fatal("the stored conversation carries the note")
	}
	for _, ev := range events {
		raw, _ := json.Marshal(ev)
		if bytes.Contains(raw, []byte(todoNoteMark)) {
			t.Fatalf("stream event %s carries the note", ev.Type)
		}
	}
	hmsgs, err := hist.Session(context.Background(), "s-todo", 0)
	if err != nil || len(hmsgs) == 0 {
		t.Fatalf("history: %d messages, %v", len(hmsgs), err)
	}
	if raw, _ := json.Marshal(hmsgs); bytes.Contains(raw, []byte(todoNoteMark)) {
		t.Fatal("history carries the note")
	}

	// The transcript a summary saves is the stored conversation's.
	var transcript []byte
	cl, err := harness.New(&captureProvider{}, reg, harness.WithModel("m"), harness.WithCompactHooks(harness.CompactHooks{
		SaveTranscript: func(_ string, text []byte) (string, error) {
			transcript = append([]byte(nil), text...)
			return "t.md", nil
		},
	}))
	if err != nil {
		t.Fatal(err)
	}
	cres, err := cl.Compact(context.Background(), harness.CompactRequest{SessionID: "s-todo", Messages: res.Messages}, nil)
	if err != nil || cres.Stage != "summary" {
		t.Fatalf("compact = %+v, %v", cres, err)
	}
	if len(transcript) == 0 || bytes.Contains(transcript, []byte(todoNoteMark)) {
		t.Fatalf("transcript (%d bytes) carries the note or is empty", len(transcript))
	}
	if !cres.Messages[0].Summary {
		t.Fatal("the summary message lacks the Summary mark")
	}
}
