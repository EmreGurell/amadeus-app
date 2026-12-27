package httpapi

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/harness/tools"
)

// H7.2a, H7.2b: the cron tools (CronList, CronCreate, CronDelete) in the
// gateway's main chat (native and the Claude / Codex bridge): with -cron-tools
// only, on EVERY turn of the chat (where nobody reads, the writing two refuse);
// no other session has them.

var cronToolNames = []string{tools.ToolCronList, tools.ToolCronCreate, tools.ToolCronDelete}

var goalToolNames = []string{tools.ToolCreateGoal, tools.ToolGetGoal, tools.ToolUpdateGoal, tools.ToolSetGoalBudget}

type fakeAutomationBackend struct {
	mu      sync.Mutex
	rules   []tools.AutomationRule
	err     error
	calls   int
	created []tools.NewAutomation
	deleted []int
}

func (f *fakeAutomationBackend) ListRules(context.Context) ([]tools.AutomationRule, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.rules, f.err
}

func (f *fakeAutomationBackend) GetRule(_ context.Context, id int) (tools.AutomationRule, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.rules {
		if r.ID == id {
			return r, nil
		}
	}
	return tools.AutomationRule{}, tools.ErrAutomationNotFound
}

func (f *fakeAutomationBackend) CreateRule(_ context.Context, n tools.NewAutomation) (tools.AutomationRule, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.created = append(f.created, n)
	next, exp := "2026-12-13T06:00:00.000Z", "2027-01-12T06:00:00.000Z"
	return tools.AutomationRule{ID: 40 + len(f.created), Name: n.Name, Enabled: true, TriggerKind: "schedule", TriggerConfig: tools.AutomationTrigger(n.TriggerConfig),
		Timezone: n.Timezone, NextRunAt: &next, ExpiresAt: &exp, Runner: n.Runner, CreatedVia: "agent"}, nil
}

func (f *fakeAutomationBackend) DeleteRule(_ context.Context, id int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, id)
	return nil
}

func agentRule(id int, name, session string) tools.AutomationRule {
	r := tools.AutomationRule{ID: id, Name: name, Enabled: true, TriggerKind: "schedule", Timezone: "Europe/Istanbul", CreatedVia: "user"}
	r.TriggerConfig = tools.AutomationTrigger{Type: "daily", At: "09:00"}
	if session != "" {
		r.CreatedVia, r.CreatedSessionID = "agent", &session
	}
	return r
}

func without(names []string, drop ...string) []string {
	var out []string
	for _, n := range names {
		if !slices.Contains(drop, n) {
			out = append(out, n)
		}
	}
	return out
}

func hasAll(names []string, want []string) bool {
	for _, w := range want {
		if !slices.Contains(names, w) {
			return false
		}
	}
	return true
}

func hasAny(names []string, want []string) bool {
	for _, w := range want {
		if slices.Contains(names, w) {
			return true
		}
	}
	return false
}

// A person's native turn: the tool is listed on every turn of the chat (plan
// mode too), answers from the backend with no card, and "created_here" is this
// chat's own id. Without the switch the list is what it was.
func TestNativeChatCronList(t *testing.T) {
	f := newNativeChatFixture(t)
	withPlanStore(t, f)
	backend := &fakeAutomationBackend{}
	f.deps.Automations = backend

	// Turn one learns the chat's id; the rules it will read are made after.
	f.llm.queue(sseText("bir"))
	session, _, _ := f.runTurn(t, map[string]any{})
	here := session.SessionID
	other := "baska-sohbet"
	backend.rules = []tools.AutomationRule{agentRule(1, "Benim", here), agentRule(2, "Başkasının", other), agentRule(3, "Kullanıcı", "")}

	f.llm.queue(sseTools(llmCall{"c_l", "CronList", `{}`}), sseText("iki"))
	_, _, events := f.runTurn(t, map[string]any{"cli_session_id": session.CLISessionID, "plan_mode": true, "approval_mode": "ask"})
	r := resultsByCall(events)["c_l"]
	if r.IsError {
		t.Fatalf("CronList in plan mode %+v", r.StreamEvent)
	}
	if asks := eventsOfTypeTurn(events, "approval_request"); len(asks) != 0 {
		t.Fatalf("card %+v", asks[0].StreamEvent)
	}
	var out struct {
		Automations []struct {
			ID          int    `json:"id"`
			CreatedVia  string `json:"created_via"`
			CreatedHere bool   `json:"created_here"`
		} `json:"automations"`
	}
	if err := json.Unmarshal([]byte(r.Output), &out); err != nil || len(out.Automations) != 3 {
		t.Fatalf("output %q: %v", r.Output, err)
	}
	if !out.Automations[0].CreatedHere || out.Automations[1].CreatedHere || out.Automations[2].CreatedHere || out.Automations[2].CreatedVia != "user" {
		t.Fatalf("output %s", r.Output)
	}

	// On every turn, the same definitions (the prompt cache's prefix).
	first, second := f.llm.rawTools(t, 0), f.llm.rawTools(t, 1)
	for i := range first {
		if string(first[i]) != string(second[i]) {
			t.Fatalf("tool %d differs between turns", i)
		}
	}
	names := toolNamesOf(t, first)
	if !hasAll(names, cronToolNames) {
		t.Fatalf("tools %v", names)
	}

	// Switch off (the default): the list is the same minus the tools.
	off := newNativeChatFixture(t)
	withPlanStore(t, off)
	off.llm.queue(sseText("bir"))
	off.runTurn(t, map[string]any{})
	offNames := toolNamesOf(t, off.llm.rawTools(t, 0))
	if hasAny(offNames, cronToolNames) || !slices.Equal(offNames, without(names, cronToolNames...)) {
		t.Fatalf("switch off:\n%v\n%v", offNames, names)
	}
}

// With the switch off the request bytes are what they were: every tool
// definition identical to the one with no automations client at all.
func TestNativeChatRequestBytesWithoutCronTools(t *testing.T) {
	plain := newNativeChatFixture(t)
	withPlanStore(t, plain)
	plain.llm.queue(sseText("bir"))
	plain.runTurn(t, map[string]any{})

	on := newNativeChatFixture(t)
	withPlanStore(t, on)
	on.deps.Automations = &fakeAutomationBackend{}
	on.llm.queue(sseText("bir"))
	on.runTurn(t, map[string]any{})

	var kept []json.RawMessage
	for _, raw := range on.llm.rawTools(t, 0) {
		var n struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
			Name string `json:"name"`
		}
		_ = json.Unmarshal(raw, &n)
		if !slices.Contains(cronToolNames, n.Function.Name) && !slices.Contains(cronToolNames, n.Name) {
			kept = append(kept, raw)
		}
	}
	base := plain.llm.rawTools(t, 0)
	if len(kept) != len(base) {
		t.Fatalf("%d tools vs %d", len(kept), len(base))
	}
	for i := range base {
		if string(kept[i]) != string(base[i]) {
			t.Fatalf("tool %d differs:\n%s\n%s", i, kept[i], base[i])
		}
	}
}

// A goal turn the gateway starts on its own has nobody to show a card to, but
// the chat's tool list must not move between turns (N4): the three tools are
// there with the very same definitions, and CronCreate refuses saying nobody
// is reading, asking no card.
func TestGoalTurnHasTheSameCronToolsAndTheWritingOnesRefuse(t *testing.T) {
	f, p := newGoalLoopFixture(t, false)
	backend := &fakeAutomationBackend{}
	f.deps.Automations = backend
	f.deps.AutomationRunner, f.deps.AutomationTimezone = "desktop", "Europe/Istanbul"
	f.llm.queue(
		sseTools(llmCall{"c_goal", "CreateGoal", `{"objective":"Göçü bitir","success_criteria":["testler geçiyor"]}`}), sseText("hedef açıldı"),
		sseTools(llmCall{"c_cron", "CronCreate", `{"name":"n","prompt":"p","schedule":{"type":"daily","at":"09:00"}}`}), sseText("devam"),
		sseTools(llmCall{"g_done", "UpdateGoal", `{"status":"complete","evidence":["go test temiz"]}`}), sseText("bitti"),
	)
	s := f.start(t, map[string]any{"approval_mode": "ask"})
	s.expect(t, "session")
	card := s.expect(t, "tool_use", "approval_request")[1]
	f.decide(t, card.ApprovalID, "once")
	s.rest(t)
	d := p.expect(t, goalStarted)
	events := f.follow(t, d.TurnID).rest(t)
	person, goal := f.llm.rawTools(t, 0), f.llm.rawTools(t, 2)
	if !hasAll(toolNamesOf(t, person), cronToolNames) || !hasAll(toolNamesOf(t, goal), cronToolNames) {
		t.Fatalf("person turn %v, goal turn %v", toolNamesOf(t, person), toolNamesOf(t, goal))
	}
	pick := func(raw []json.RawMessage) map[string]string {
		out := map[string]string{}
		for _, r := range raw {
			var n struct {
				Name     string `json:"name"`
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			}
			_ = json.Unmarshal(r, &n)
			name := n.Name
			if name == "" {
				name = n.Function.Name
			}
			if slices.Contains(cronToolNames, name) {
				out[name] = string(r)
			}
		}
		return out
	}
	a, b := pick(person), pick(goal)
	for _, name := range cronToolNames {
		if a[name] == "" || a[name] != b[name] {
			t.Fatalf("%s's definition moved between the person's turn and the goal turn", name)
		}
	}
	r := resultsByCall(events)["c_cron"]
	if !r.IsError || !strings.Contains(r.Output, "kullanıcı yok") {
		t.Fatalf("CronCreate on the goal turn: %+v", r)
	}
	if len(eventsOfTypeTurn(events, "approval_request")) != 0 || len(backend.created) != 0 {
		t.Fatalf("a card or a rule on a turn nobody reads: %d", len(backend.created))
	}
}

// The bridge, Claude and Codex: offered by tools/list with the goal tools
// still last, answered through the MCP server, and listed in plan mode.
func TestChatStream_BridgeCronList(t *testing.T) {
	for _, brand := range []string{"claude", "codex"} {
		t.Run(brand, func(t *testing.T) {
			f := newGoalBridgeFixture(t)
			backend := &fakeAutomationBackend{rules: []tools.AutomationRule{agentRule(1, "Sabah", "x")}}
			f.deps.Automations = backend
			f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{{tools.ToolCronList, `{}`}}})
			events := f.turn(t, map[string]any{"brand": brand, "approval_mode": "ask", "conversation_id": "c1"})
			if r := resultOf(t, events, 1); r.IsError || !strings.Contains(r.Output, `"name":"Sabah"`) || !strings.Contains(r.Output, `"created_here":false`) {
				t.Fatalf("result %+v", r)
			}
			if cards := eventsOf(events, "approval_request"); len(cards) != 0 {
				t.Fatalf("card %+v", cards[0])
			}
			names, _ := f.cli.offered()
			n := len(names[0])
			if !hasAll(names[0], cronToolNames) || strings.Join(names[0][n-4:], ",") != "CreateGoal,GetGoal,UpdateGoal,SetGoalBudget" {
				t.Fatalf("tools %v", names[0])
			}

			// Off: nothing of it, the rest as it was.
			f.deps.Automations = nil
			f.cli.queue(goalBridgeTurn{})
			f.turn(t, map[string]any{"brand": brand, "cli_session_id": brand + "-session", "approval_mode": "ask"})
			names, _ = f.cli.offered()
			if !slices.Equal(names[1], without(names[0], cronToolNames...)) {
				t.Fatalf("switch off:\n%v\n%v", names[1], names[0])
			}
		})
	}
}

// The gateway's own turn of the bridge (a goal's continuation) has nobody to
// read the list either, and still offers the same tools (the CLI's list never
// moves between turns); the writing ones refuse there.
func TestChatStream_BridgeGoalTurnHasTheSameCronTools(t *testing.T) {
	f, p := newGoalBridgeLoop(t, false)
	f.deps.Automations = &fakeAutomationBackend{}
	sessionID := f.chat(t, "claude", map[string]any{"approval_mode": "full_auto"})
	f.seed(t, sessionID, 2)
	f.cli.queue(goalBridgeTurn{})
	f.kick(t, sessionID)
	d := p.expect(t, goalStarted)
	f.follow(t, d.TurnID).rest(t)
	names, _ := f.cli.offered()
	if len(names) < 2 {
		t.Fatalf("%d turns offered tools", len(names))
	}
	if !hasAll(names[0], cronToolNames) {
		t.Fatalf("the person's turn: %v", names[0])
	}
	if !hasAll(names[1], cronToolNames) {
		t.Fatalf("the goal turn: %v", names[1])
	}
	if !slices.Equal(names[0], names[1]) {
		t.Fatalf("the list moved between the person's turn and the goal turn:\n%v\n%v", names[0], names[1])
	}
}

// Sub-agents, group rooms, loops' rooms, queued turns of no room, the chat's
// own queue and the raw MCP endpoint: none has CronList, switch on or not.
func TestCronListIsNotOnOtherTurns(t *testing.T) {
	for _, agent := range []string{"coder", "brand:claude", "brand:codex"} {
		for _, setup := range []struct {
			name string
			open func(*testing.T, *deliveryFixture) string
		}{
			{"sub-agent", nil},
			{"group room", openAs("rm-group", "", "group")},
			{"loop's room", openAs("rm-loop", "rm-loop.pilot", "subagent")},
			{"no room", func(*testing.T, *deliveryFixture) string { return "odasiz" }},
		} {
			t.Run(agent+" "+setup.name, func(t *testing.T) {
				f := newDeliveryFixture(t)
				f.deps.Automations = &fakeAutomationBackend{}
				session := ""
				if setup.open != nil {
					session = setup.open(t, f)
				}
				if session == "" {
					session = f.session(agent)
				}
				if err := <-f.attempt(t, f.command(t, agent, session, "t1"), 1, 1); err != nil {
					t.Fatal(err)
				}
				var names []string
				if f.model.count() > 0 {
					names = f.nativeTools(0)
				} else {
					offered, _ := f.cli.offered()
					names = offered[0]
				}
				if hasAny(names, cronToolNames) {
					t.Fatalf("offered: %v", names)
				}
				// The registration matrix is the goal tools': wherever they are
				// not offered, these are not either.
				if hasAny(names, goalToolNames) != hasAny(names, cronToolNames) {
					t.Fatalf("goal tools and cron tools differ here: %v", names)
				}
			})
		}
	}
}

func TestRawMCPHasNoCronList(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	t.Cleanup(func() { _ = f.events.Close() })
	f.deps.Automations = &fakeAutomationBackend{}
	list := f.rpc(t, "chat-raw", f.workDir, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`).Body.String()
	if !strings.Contains(list, `"name":"Read"`) || hasAnyIn(list, cronToolNames) {
		t.Fatalf("tools/list %s", list)
	}
}

// An automation's run (single or loop) is the task runner's: no CronList, so
// a scheduled run cannot read, let alone grow, the schedule.
func TestAutomationRunHasNoCronList(t *testing.T) {
	for _, mode := range []string{"single", "loop"} {
		for _, agent := range []string{"coder", "claude-ajan", "codex-ajan"} {
			if mode == "single" && agent != "coder" {
				continue
			}
			t.Run(mode+" "+agent, func(t *testing.T) {
				f := newDeliveryFixture(t)
				f.addBridgeAgents(t)
				f.deps.Automations = &fakeAutomationBackend{}
				claim := singleClaim(agent, allowed)
				if mode == "loop" {
					claim = loopClaim(agent, allowed)
				}
				b := newAutomationBackend(t, f, claim)
				stop := f.startRunner(t, b)
				if mode == "loop" {
					waitForCompletedTurns(t, f.events, loopSession(agent), 1)
				} else {
					waitTerminal(t, b)
				}
				stop()
				var names []string
				if f.model.count() > 0 {
					names = f.nativeTools(0)
				} else if lists, _ := f.cli.offered(); len(lists) > 0 {
					names = lists[0]
				} else {
					t.Fatal("the run offered no tools at all")
				}
				if hasAny(names, cronToolNames) {
					t.Fatalf("offered: %v", names)
				}
			})
		}
	}
}

func hasAnyIn(list string, names []string) bool {
	for _, n := range names {
		if strings.Contains(list, `"name":"`+n+`"`) {
			return true
		}
	}
	return false
}
