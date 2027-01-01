package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/tools"
	"amadeus/internal/harness/workflow"
)

// helperBots stands for the gateway's queue: each job given to a bot is answered
// by reply after delay, one job per bot at a time.
type helperBots struct {
	t     *testing.T
	store *room.Store
	delay time.Duration
	reply func(agentID, prompt string) string // the result's JSON; "" never answers

	mu      sync.Mutex
	prompts []string
	now     map[string]int
	most    int
	stopped []string
	onStop  func()
}

func (h *helperBots) Dispatch(ctx context.Context, agentID, sessionID, workDir, prompt string, grants []string) error {
	_, err := h.DispatchOnce(ctx, "", agentID, sessionID, workDir, prompt, grants)
	return err
}

func (h *helperBots) DispatchOnce(_ context.Context, _, agentID, _, _, prompt string, _ []string) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.prompts = append(h.prompts, agentID+": "+prompt)
	if h.now == nil {
		h.now = map[string]int{}
	}
	h.now[agentID]++
	if h.now[agentID] > 1 {
		h.t.Errorf("%s got a second job while at work", agentID)
	}
	all := 0
	for _, n := range h.now {
		all += n
	}
	h.most = max(h.most, all)
	go func() {
		time.Sleep(h.delay)
		answer := h.reply(agentID, prompt)
		if answer == "" {
			return
		}
		h.mu.Lock()
		h.now[agentID]--
		h.mu.Unlock()
		ctx := context.Background()
		var err error
		if reason, failed := strings.CutPrefix(answer, "fail:"); failed {
			_, err = h.store.FailResult(ctx, "room-chat", agentID, reason, "yarım")
		} else {
			_, err = h.store.CompleteResult(ctx, "room-chat", agentID, json.RawMessage(answer))
		}
		if err != nil {
			h.t.Errorf("result of %s: %v", agentID, err)
		}
	}()
	return true, nil
}

func (h *helperBots) StopSession(ctx context.Context, sessionID string) (bool, error) {
	h.mu.Lock()
	h.stopped = append(h.stopped, sessionID)
	h.mu.Unlock()
	if h.onStop != nil {
		h.onStop()
	}
	return true, ctx.Err()
}

type agentChat struct {
	*workflowChat
	bots   *helperBots
	mu     sync.Mutex
	cards  []approval.Request
	onCard func()
}

func newAgentChat(t *testing.T, mode agents.ApprovalMode, answer approval.Decision, reply func(agentID, prompt string) string, more ...func(*sharedTasksFixture)) *agentChat {
	t.Helper()
	f := newSharedTasksFixture(t)
	workflowOn(f)
	for _, on := range more {
		on(f)
	}
	if err := f.d.Agents.Add(nativeAgent("writer", "ollama")); err != nil {
		t.Fatal(err)
	}
	c := &agentChat{bots: &helperBots{t: t, store: f.store, delay: 20 * time.Millisecond, reply: reply}}
	f.d.RoomDispatcher, f.d.AgentControl = c.bots, c.bots
	f.d.Asker = approval.AskerFunc(func(_ context.Context, r approval.Request) (approval.Decision, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.cards = append(c.cards, r)
		if c.onCard != nil {
			c.onCard()
		}
		return answer, nil
	})
	req := kindNamed(t, "bridge-main").req(f)
	req.ApprovalMode = mode
	b, err := f.d.BuildBridge(req)
	if err != nil {
		t.Fatal(err)
	}
	c.workflowChat = &workflowChat{f: f, registry: b.Registry}
	return c
}

func okText(agentID, _ string) string { return fmt.Sprintf(`{"text":"%s bitti"}`, agentID) }

func TestWorkflowAgentGivesTheHelpersResult(t *testing.T) {
	c := newAgentChat(t, agents.ApprovalModeAsk, approval.DecisionSession, okText)
	out := c.run(t, `
const jobs = [["coder", "bir"], ["writer", "iki"], ["coder", "üç"], ["coder", "bir"]];
const all = await Promise.all(jobs.map(([agent_id, task]) => agent(task, {agent_id})));
return all.map(a => a.status + " " + a.agent_id + " " + a.result.text);`)
	if want := `["ok coder coder bitti","ok writer writer bitti","ok coder coder bitti","ok coder coder bitti"]`; out.Status != "ok" || string(out.Result) != want {
		t.Fatalf("%+v %s", out, out.Result)
	}
	if len(c.bots.prompts) != 4 || c.bots.most != 2 {
		t.Fatalf("jobs %d, at once %d: %v", len(c.bots.prompts), c.bots.most, c.bots.prompts)
	}
	// One card, with the job on it: the answer covered the session.
	if len(c.cards) != 1 || c.cards[0].Tool != tools.ToolInviteAgent || !strings.Contains(string(c.cards[0].Input), `"task"`) {
		t.Fatalf("cards: %+v", c.cards)
	}
	// Nothing is left that would wake the chat.
	if left, err := c.f.store.UncollectedResults(context.Background()); err != nil || len(left) != 0 {
		t.Fatalf("uncollected: %v, %v", left, err)
	}
}

func TestWorkflowAgentAsksForEachJobAndTakesNo(t *testing.T) {
	c := newAgentChat(t, agents.ApprovalModeAsk, approval.DecisionOnce, okText)
	c.run(t, `await agent("bir", {agent_id: "coder"}); await agent("iki", {agent_id: "coder"})`)
	if len(c.cards) != 2 {
		t.Fatalf("cards %d, want one per job", len(c.cards))
	}
	c = newAgentChat(t, agents.ApprovalModeAsk, approval.DecisionDeny, okText)
	out := c.run(t, `try { await agent("bir", {agent_id: "coder"}) } catch (e) { return "ret: " + e.message }`)
	if !strings.Contains(string(out.Result), "ret: ") || len(c.bots.prompts) != 0 {
		t.Fatalf("declined: %s, jobs %v", out.Result, c.bots.prompts)
	}
	c = newAgentChat(t, agents.ApprovalModeFullAuto, approval.DecisionDeny, okText)
	if out := c.run(t, `return (await agent("bir", {agent_id: "coder"})).status`); string(out.Result) != `"ok"` || len(c.cards) != 0 {
		t.Fatalf("full auto: %s, cards %d", out.Result, len(c.cards))
	}
}

func TestWorkflowAgentSchemaFailureAndRefusals(t *testing.T) {
	secret := "sk-ant-api03-" + strings.Repeat("a", 60)
	big := strings.Repeat("x", 40<<10) // past what WaitAgent returns inline
	c := newAgentChat(t, agents.ApprovalModeFullAuto, approval.DecisionDeny, func(agentID, prompt string) string {
		switch {
		case strings.Contains(prompt, "olmaz"):
			return "fail:yapamadım"
		case strings.Contains(prompt, "sır"):
			return `{"n":1,"note":"` + secret + `"}`
		case strings.Contains(prompt, "büyük"):
			return `{"text":"` + big + `"}`
		}
		return `{"n":7}`
	})
	out := c.run(t, `
const schema = {type: "object", properties: {n: {type: "integer"}, note: {type: "string"}}, required: ["n"]};
const say = async (task, options) => { try { return await agent(task, options) } catch (e) { return e.message } };
const good = await say("say", {agent_id: "coder", schema});
const bad = await say("olmaz", {agent_id: "coder", schema});
const hidden = await say("sır", {agent_id: "coder", schema});
const big = await say("büyük", {agent_id: "coder"});
return {
  good: good.result.n, bad: [bad.status, bad.error, bad.result], hidden: hidden.result.note, big: big.result.text.length,
  nobody: await say("x", {agent_id: "yok"}), self: await say("x", {agent_id: "hera"}), none: await say("x"),
  option: await say("x", {agent_id: "coder", model: "m"}), schema: await say("x", {agent_id: "coder", schema: {type: "string"}}),
  isolation: await say("x", {agent_id: "coder", isolation: "worktree"}),
};`)
	var got map[string]any
	if err := json.Unmarshal(out.Result, &got); err != nil {
		t.Fatalf("%+v: %v", out, err)
	}
	if got["good"] != 7.0 || got["big"] != float64(len(big)) || fmt.Sprint(got["bad"]) != "[failed yapamadım <nil>]" {
		t.Fatalf("%v", got)
	}
	if note, _ := got["hidden"].(string); note == "" || strings.Contains(note, secret[:20]) {
		t.Fatalf("secret reached the script: %q", note)
	}
	for key, want := range map[string]string{"nobody": "böyle bir ajan yok", "self": "kendini davet edemezsin", "none": "agent_id zorunlu",
		"option": "seçenekler yalnız", "schema": "result_schema", "isolation": "isolation"} {
		if text, _ := got[key].(string); !strings.Contains(text, want) {
			t.Errorf("%s: %q, want %q", key, text, want)
		}
	}
}

func TestWorkflowAgentLimitAndABusyBot(t *testing.T) {
	c := newAgentChat(t, agents.ApprovalModeFullAuto, approval.DecisionDeny, okText)
	out := c.run(t, `
const bad = [];
for (let i = 0; i < 12; i++) { try { await agent("iş " + i, {agent_id: "coder"}) } catch (e) { bad.push(e.message) } }
return bad;`)
	if strings.Count(string(out.Result), "en çok 10 iş") != 2 || len(c.bots.prompts) != 10 {
		t.Fatalf("%s, jobs %d", out.Result, len(c.bots.prompts))
	}
	// A bot that still owes the model a result of its own is left alone.
	c = newAgentChat(t, agents.ApprovalModeFullAuto, approval.DecisionDeny, okText)
	if err := c.f.store.DeclareResult(context.Background(), "room-chat", "coder", `{"type":"object"}`, "h"); err != nil {
		t.Fatal(err)
	}
	out = c.run(t, `try { await agent("bir", {agent_id: "coder"}) } catch (e) { return e.message }`)
	if !strings.Contains(string(out.Result), "başka bir işinde") || len(c.bots.prompts) != 0 {
		t.Fatalf("%s", out.Result)
	}
}

func TestWorkflowAgentHelperStopsWithTheScript(t *testing.T) {
	c := newAgentChat(t, agents.ApprovalModeFullAuto, approval.DecisionDeny, func(string, string) string { return "" })
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			c.bots.mu.Lock()
			given := len(c.bots.prompts)
			c.bots.mu.Unlock()
			if given > 0 {
				break
			}
		}
		cancel()
	}()
	input := json.RawMessage(`{"title":"x","script":"await agent('bir', {agent_id: 'coder'})"}`)
	res := c.registry.Dispatch(ctx, tools.Call{ID: "c", Name: tools.ToolWorkflow, Input: input})
	if !strings.Contains(res.Output, workflow.StatusCancelled) {
		t.Fatalf("%s", res.Output)
	}
	c.bots.mu.Lock()
	defer c.bots.mu.Unlock()
	if !slices.Equal(c.bots.stopped, []string{room.SessionIDFor("room-chat", "coder")}) {
		t.Fatalf("stopped %v", c.bots.stopped)
	}
}

// A script that returns without waiting leaves nobody at work either.
func TestWorkflowAgentNotAwaitedIsStopped(t *testing.T) {
	c := newAgentChat(t, agents.ApprovalModeFullAuto, approval.DecisionDeny, func(string, string) string { return "" })
	c.run(t, `agent("bir", {agent_id: "coder"}); for (let i = 0; i < 20; i++) await tools.Glob({pattern: "*"}); return 1`)
	c.bots.mu.Lock()
	defer c.bots.mu.Unlock()
	if len(c.bots.prompts) != len(c.bots.stopped) {
		t.Fatalf("given %d, stopped %d", len(c.bots.prompts), len(c.bots.stopped))
	}
}

// A result that was ready before the script went away wakes nobody.
func TestWorkflowAgentReadyResultOfAGoneScriptIsWrittenOff(t *testing.T) {
	c := newAgentChat(t, agents.ApprovalModeFullAuto, approval.DecisionDeny, func(string, string) string { return "" })
	c.bots.onStop = func() {
		if _, err := c.f.store.CompleteResult(context.Background(), "room-chat", "coder", json.RawMessage(`{"text":"hazır"}`)); err != nil {
			t.Error(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	input := json.RawMessage(`{"title":"x","script":"await agent('bir', {agent_id: 'coder'})"}`)
	c.registry.Dispatch(ctx, tools.Call{ID: "c", Name: tools.ToolWorkflow, Input: input})
	row, _, err := c.f.store.ResultFor(context.Background(), "room-chat", "coder")
	if err != nil || row.Status != room.ResultOK || !row.Collected {
		t.Fatalf("%+v, %v", row, err)
	}
}

// Work the bot was given while the card was open is not touched.
func TestWorkflowAgentLeavesWorkGivenDuringTheCard(t *testing.T) {
	c := newAgentChat(t, agents.ApprovalModeAsk, approval.DecisionOnce, okText)
	c.onCard = func() {
		if err := c.f.store.DeclareResult(context.Background(), "room-chat", "coder", `{"type":"object"}`, "h"); err != nil {
			t.Error(err)
		}
	}
	out := c.run(t, `try { await agent("bir", {agent_id: "coder"}) } catch (e) { return e.message }`)
	if !strings.Contains(string(out.Result), "başka bir işinde") || len(c.bots.prompts) != 0 || len(c.bots.stopped) != 0 {
		t.Fatalf("%s, jobs %v, stopped %v", out.Result, c.bots.prompts, c.bots.stopped)
	}
}

func TestWorkflowHasNoAgentInPlanMode(t *testing.T) {
	f := newSharedTasksFixture(t)
	workflowOn(f)
	req := kindNamed(t, "bridge-main").req(f)
	req.PlanMode = true
	b, err := f.d.BuildBridge(req)
	if err != nil {
		t.Fatal(err)
	}
	if d := schemaOf(t, b.Registry, tools.ToolWorkflow).Description; strings.Contains(d, "agent(") {
		t.Fatalf("plan mode: %s", d)
	}
	out := (&workflowChat{f: f, registry: b.Registry}).run(t, `try { await agent("x", {agent_id: "coder"}) } catch (e) { return e.message }`)
	if !strings.Contains(string(out.Result), "agent bu oturumda yok") {
		t.Fatalf("%s", out.Result)
	}
}
