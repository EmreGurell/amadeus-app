package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/tools"
)

// H7.4d: a Workflow that goes on after its turn.

func (c *agentChat) call(t *testing.T, ctx context.Context, tool string, input map[string]any) tools.Result {
	t.Helper()
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	return c.registry.Dispatch(ctx, tools.Call{ID: "bg", Name: tool, Input: raw})
}

func runsOn(f *sharedTasksFixture) {
	workflowOn(f)
	f.d.Jobs = tools.NewJobManager()
	f.d.Workflow.Runs = &tools.WorkflowRuns{Store: f.store}
}

// inBackground starts script and returns the run's id once the call answered.
func (c *agentChat) inBackground(t *testing.T, script string) string {
	t.Helper()
	turn, end := context.WithCancel(context.Background())
	res := c.call(t, turn, tools.ToolWorkflow, map[string]any{"title": "uzun iş", "script": script, "run_in_background": true})
	end() // the turn is over; the script is not
	var out struct {
		Status string `json:"status"`
		ID     string `json:"run_id"`
	}
	if err := json.Unmarshal([]byte(res.Output), &out); err != nil || out.Status != "running" || !strings.HasPrefix(out.ID, "wf-") {
		t.Fatalf("start: %+v", res)
	}
	return out.ID
}

func newBackgroundChat(t *testing.T, mode agents.ApprovalMode, delay time.Duration) *agentChat {
	t.Helper()
	c := newAgentChat(t, mode, approval.DecisionSession, okText, runsOn)
	c.bots.delay = delay
	return c
}

func TestBackgroundWorkflowOutlivesItsTurn(t *testing.T) {
	c := newBackgroundChat(t, agents.ApprovalModeFullAuto, 2500*time.Millisecond)
	id := c.inBackground(t, `const a = await agent("bir", {agent_id: "coder"}); return a.result.text`)
	ctx := context.Background()
	if res := c.call(t, ctx, tools.ToolMonitor, map[string]any{"job_id": id, "wait_ms": 0}); !strings.Contains(res.Output, "çalışıyor") {
		t.Fatalf("while it runs: %+v", res)
	}
	if res := c.call(t, ctx, tools.ToolMonitor, map[string]any{}); !strings.Contains(res.Output, id) || !strings.Contains(res.Output, "uzun iş") {
		t.Fatalf("list: %+v", res)
	}
	// One run at a time per chat.
	if res := c.call(t, ctx, tools.ToolWorkflow, map[string]any{"title": "x", "script": "return 1"}); !res.IsError || !strings.Contains(res.Output, "meşgul") {
		t.Fatalf("second run: %+v", res)
	}
	if res := c.call(t, ctx, tools.ToolMonitor, map[string]any{"job_id": id, "wait_ms": 10000}); !strings.Contains(res.Output, "bitti") || !strings.Contains(res.Output, "coder bitti") {
		t.Fatalf("the end: %+v", res)
	}
	if left, err := c.f.store.UncollectedResults(ctx); err != nil || len(left) != 0 {
		t.Fatalf("uncollected after Monitor: %+v, %v", left, err)
	}
	if out := c.run(t, `return 2`); string(out.Result) != "2" {
		t.Fatalf("after it: %+v", out)
	}
}

func TestBackgroundWorkflowThatEndsAtOnceAnswersAtOnce(t *testing.T) {
	c := newBackgroundChat(t, agents.ApprovalModeFullAuto, time.Millisecond)
	ctx := context.Background()
	for script, want := range map[string]string{`return 7`: `"result":7`, `return (`: "sözdizimi hatası"} {
		res := c.call(t, ctx, tools.ToolWorkflow, map[string]any{"title": "x", "script": script, "run_in_background": true})
		if !strings.Contains(res.Output, want) || res.IsError != (want == "sözdizimi hatası") {
			t.Fatalf("%s: %+v", script, res)
		}
	}
	if left, err := c.f.store.UncollectedResults(ctx); err != nil || len(left) != 0 {
		t.Fatalf("uncollected: %+v, %v", left, err)
	}
}

func TestTaskStopEndsABackgroundWorkflowAndItsHelpers(t *testing.T) {
	c := newBackgroundChat(t, agents.ApprovalModeFullAuto, time.Minute)
	id := c.inBackground(t, `await agent("bir", {agent_id: "coder"})`)
	res := c.call(t, context.Background(), tools.ToolTaskStop, map[string]any{"job_id": id})
	if !strings.Contains(res.Output, "durduruldu") {
		t.Fatalf("%+v", res)
	}
	c.bots.mu.Lock()
	stopped := len(c.bots.stopped)
	c.bots.mu.Unlock()
	if left, err := c.f.store.UncollectedResults(context.Background()); err != nil || len(left) != 0 || stopped != 1 {
		t.Fatalf("uncollected %+v, stopped %d, %v", left, stopped, err)
	}
}

// Nobody is there to answer a card, so none opens; what the person allowed for
// the session before still counts, and so does a mode they chose meanwhile.
func TestBackgroundWorkflowOpensNoCard(t *testing.T) {
	c := newBackgroundChat(t, agents.ApprovalModeAsk, time.Millisecond)
	ctx := context.Background()
	start := func() tools.Result {
		return c.call(t, ctx, tools.ToolWorkflow, map[string]any{"title": "x", "run_in_background": true,
			"script": `return (await agent("bir", {agent_id: "coder"})).status`})
	}
	if res := start(); !res.IsError || !strings.Contains(res.Output, "arka planda kullanıcıya sorulamaz") || len(c.cards) != 0 {
		t.Fatalf("ask: %+v, cards %d", res, len(c.cards))
	}
	if err := c.f.store.SetSessionApprovalMode(ctx, "chat-1", string(agents.ApprovalModeFullAuto)); err != nil {
		t.Fatal(err)
	}
	if res := start(); res.IsError || !strings.Contains(res.Output, `"result":"ok"`) || len(c.cards) != 0 {
		t.Fatalf("full auto by now: %+v, cards %d", res, len(c.cards))
	}
	if err := c.f.store.SetSessionApprovalMode(ctx, "chat-1", string(agents.ApprovalModeAsk)); err != nil {
		t.Fatal(err)
	}
	c.run(t, `await agent("iki", {agent_id: "coder"})`) // the card's answer covers the session
	if res := start(); res.IsError || len(c.cards) != 1 {
		t.Fatalf("allowed for the session: %+v, cards %d", res, len(c.cards))
	}
}

func TestLostBackgroundWorkflowIsReported(t *testing.T) {
	c := newBackgroundChat(t, agents.ApprovalModeFullAuto, time.Millisecond)
	ctx := context.Background()
	if err := c.f.store.StartWorkflowRun(ctx, "wf-old", "chat-1", "eski"); err != nil {
		t.Fatal(err)
	}
	if err := c.f.store.StartWorkflowRun(ctx, "wf-other", "chat-other", "başka"); err != nil {
		t.Fatal(err)
	}
	if err := c.f.store.FailLostWorkflowRuns(ctx, `{"note":"yarım"}`); err != nil {
		t.Fatal(err)
	}
	if left, err := c.f.store.UncollectedResults(ctx); err != nil || len(left) != 2 || !left[0].Workflow || left[0].Result.Status != room.ResultFailed {
		t.Fatalf("%+v, %v", left, err)
	}
	if res := c.call(t, ctx, tools.ToolMonitor, map[string]any{"job_id": "wf-old"}); !strings.Contains(res.Output, "yarım kaldı") {
		t.Fatalf("%+v", res)
	}
	if res := c.call(t, ctx, tools.ToolMonitor, map[string]any{"job_id": "wf-other"}); !res.IsError {
		t.Fatalf("another chat's run: %+v", res)
	}
}

// With the wake off nobody would hear of a run: none is offered.
func TestNoBackgroundWorkflowWithoutTheWake(t *testing.T) {
	c := newAgentChat(t, agents.ApprovalModeFullAuto, approval.DecisionDeny, okText, runsOn, func(f *sharedTasksFixture) {
		f.d.Workflow.Runs.Wakes = func() bool { return false }
	})
	res := c.call(t, context.Background(), tools.ToolWorkflow, map[string]any{"title": "x", "script": "return 1", "run_in_background": true})
	if !res.IsError || strings.Contains(string(schemaOf(t, c.registry, tools.ToolWorkflow).Parameters), "run_in_background") {
		t.Fatalf("%+v", res)
	}
}
