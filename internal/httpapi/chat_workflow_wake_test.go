package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/tools"
	"amadeus/internal/harness/workflow"
)

// H7.4d: a background Workflow that ended wakes its chat; the model reads the
// answer with Monitor. End to end but for the script itself.
func TestBackgroundWorkflowWakesItsChat(t *testing.T) {
	w := newSubagentWakeNative(t)
	ctx := context.Background()
	w.deps.Engine.Jobs = tools.NewJobManager()
	w.deps.Engine.Workflow = &engine.WorkflowDeps{Host: workflow.NewHost(), Runs: &tools.WorkflowRuns{Store: w.rooms}}
	if err := w.rooms.StartWorkflowRun(ctx, "wf-0a0b0c0d", w.chat, "Uzun iş"); err != nil {
		t.Fatal(err)
	}
	w.person(t, nil) // its end keeps the recipe, though the chat has no room
	args, _ := json.Marshal(map[string]any{"job_id": "wf-0a0b0c0d", "wait_ms": 0})
	w.llm.queue(sseTools(llmCall{"mo", "Monitor", string(args)}), sseText("İş bitti."))
	if err := w.rooms.FinishWorkflowRun(ctx, "wf-0a0b0c0d", "ok", `{"status":"ok","result":42}`); err != nil {
		t.Fatal(err)
	}
	info, events := w.nextWake(t)
	if got := resultsByCall(events)["mo"]; got.IsError || !strings.Contains(got.Output, `"result":42`) {
		t.Fatalf("Monitor in the wake turn: %+v", got)
	}
	users := resumeUserTexts(w.llm.request(t, w.llm.count()-2))
	if prompt := users[len(users)-1]; !strings.Contains(prompt, "job_id wf-0a0b0c0d: ok") || strings.Contains(prompt, "WaitAgent") || strings.Contains(prompt, "Uzun iş") {
		t.Fatalf("prompt: %q", prompt)
	}
	if _, data := journalUserMessage(t, w.handler, w.cj, info.TurnID); data.Text != "Arka plandaki iş akışı bitti: Uzun iş" {
		t.Fatalf("shown: %q", data.Text)
	}
	if n := w.quiet(t); n != 1 {
		t.Fatalf("%d wake turns, want 1", n)
	}

	// A wake turn that does not read it has had its chance: no second one.
	w.llm.queue(sseText("Bakmadım."))
	_ = w.rooms.StartWorkflowRun(ctx, "wf-2", w.chat, "İkinci")
	_ = w.rooms.FinishWorkflowRun(ctx, "wf-2", "failed", `{}`)
	w.nextWake(t)
	if n := w.quiet(t); n != 2 {
		t.Fatalf("%d wake turns, want 2", n)
	}
	// A stopped one wakes nobody.
	_ = w.rooms.StartWorkflowRun(ctx, "wf-3", w.chat, "Üçüncü")
	_ = w.rooms.FinishWorkflowRun(ctx, "wf-3", "interrupted", `{}`)
	if n := w.quiet(t); n != 2 {
		t.Fatalf("%d wake turns after a stop, want 2", n)
	}
}

func TestWorkflowStripStopWithNothingRunning(t *testing.T) {
	w := newSubagentWakeNative(t)
	rec := doRequest(t, w.handler, http.MethodPost, "/v1/chat/wakeup", `{"session_id":"`+w.chat+`","action":"cancel","target":"workflow"}`, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	rec = doRequest(t, w.handler, http.MethodGet, "/v1/chat/wakeup?session_id="+w.chat, "", nil)
	if !strings.Contains(rec.Body.String(), `"workflow":null`) {
		t.Fatalf("%s", rec.Body)
	}
}
