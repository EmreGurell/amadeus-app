package harness

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/pending"
	"amadeus/internal/harness/tools"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

// H2.9d: CallTool in the native loop. The loop resolves a CallTool call to
// its deferred target before the gate, on every path that runs a call, so
// the gate, the rules, stored permissions, the plan lock, the receipt and
// the events see the target by its own name.

// extTool is a deferred external tool: it records the calls it ran and what
// the gate concluded about each.
type extTool struct {
	name, connector, server string
	parallel                bool
	log                     *extLog
}

type extLog struct {
	mu  sync.Mutex
	ran []string // call ids
	ok  map[string]tools.CallApproval
	in  map[string]string
	// active and most count the parallel-safe calls running at once: a
	// batch shows more than one.
	active, most int
}

func newExtLog() *extLog {
	return &extLog{ok: map[string]tools.CallApproval{}, in: map[string]string{}}
}

func (e *extTool) Name() string { return e.name }
func (e *extTool) Schema() tools.Schema {
	return tools.Schema{Name: e.name, Description: "Dış bağlayıcı \"" + e.connector + "\" aracı: " + e.server,
		Parameters: json.RawMessage(`{"type":"object","properties":{"x":{"type":"integer"}}}`)}
}
func (e *extTool) ParallelSafe() bool        { return e.parallel }
func (e *extTool) Connector() string         { return e.connector }
func (e *extTool) ServerToolName() string    { return e.server }
func (e *extTool) ServerDescription() string { return "araç " + e.server }
func (e *extTool) Execute(ctx context.Context, input json.RawMessage) tools.Result {
	id := tools.ToolCallID(ctx)
	a, _ := tools.CallApprovalFrom(ctx)
	if e.parallel {
		e.log.mu.Lock()
		e.log.active++
		e.log.most = max(e.log.most, e.log.active)
		e.log.mu.Unlock()
		time.Sleep(30 * time.Millisecond)
		e.log.mu.Lock()
		e.log.active--
		e.log.mu.Unlock()
	}
	e.log.mu.Lock()
	defer e.log.mu.Unlock()
	e.log.ran = append(e.log.ran, id)
	e.log.ok[id] = a
	e.log.in[id] = string(input)
	return tools.Ok("dış sonuç " + e.name)
}

func (e *extLog) ranIDs() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.ran...)
}

// proxySetup is a registry with one builtin (TodoWrite), the deferred tools,
// ToolSearch and CallTool, and the external classifier of a native chat:
// ext_write and ext_other ask (mcp_policy prompt), ext_read_* need nothing.
type proxySetup struct {
	reg  *tools.Registry
	log  *extLog
	mu   sync.Mutex
	seen []string // every name the external classifier was asked about
}

func newProxySetup() *proxySetup {
	s := &proxySetup{reg: tools.NewRegistry(), log: newExtLog()}
	s.reg.Register(tools.NewTodoWrite())
	for _, e := range []*extTool{
		{name: "ext_write", connector: "github", server: "create_issue"},
		{name: "ext_other", connector: "github", server: "close_issue"},
		{name: "ext_read_a", connector: "slack", server: "list_a", parallel: true},
		{name: "ext_read_b", connector: "slack", server: "list_b", parallel: true},
	} {
		e.log = s.log
		s.reg.RegisterDeferred(e)
	}
	s.reg.Register(tools.NewToolSearch(s.reg.Deferred()))
	s.reg.Register(tools.NewCallTool())
	return s
}

func (s *proxySetup) classifier() approval.ExternalClassifier {
	return approval.ExternalClassifierFunc(func(call tools.Call) (approval.Request, bool) {
		s.mu.Lock()
		s.seen = append(s.seen, call.Name)
		s.mu.Unlock()
		if !strings.HasPrefix(call.Name, "ext_") {
			return approval.Request{}, false
		}
		if strings.HasPrefix(call.Name, "ext_read_") {
			return approval.Request{Tool: call.Name, Input: call.Input}, true
		}
		return approval.Request{Tool: call.Name, Input: call.Input, Risk: approval.RiskExternal,
			Signatures: []string{"mcp_exact:" + call.Name}, Summary: "github bağlayıcısı · " + call.Name}, true
	})
}

// classified reports every name the gate's external classifier saw; CallTool
// must never be one of them.
func (s *proxySetup) classified(t *testing.T) []string {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if slices.Contains(s.seen, tools.ToolCallTool) {
		t.Fatalf("the gate saw CallTool itself: %v", s.seen)
	}
	return append([]string(nil), s.seen...)
}

func proxyCall(id, target, args string) ToolCall {
	return toolCall(id, tools.ToolCallTool, `{"name":"`+target+`","arguments":`+args+`}`)
}

type cardAsker struct {
	mu        sync.Mutex
	decisions []approval.Decision
	asked     []approval.Request
}

func (a *cardAsker) Ask(_ context.Context, r approval.Request) (approval.Decision, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asked = append(a.asked, r)
	if len(a.decisions) == 0 {
		return approval.DecisionDeny, nil
	}
	d := a.decisions[0]
	a.decisions = a.decisions[1:]
	return d, nil
}

func (a *cardAsker) cards() []approval.Request {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]approval.Request(nil), a.asked...)
}

// Acceptances 5 and 11: CallTool runs its target, the result goes back to the
// model under the CallTool call; the card, the receipt and both events name
// the target, the receipt and the card say it came through CallTool.
func TestCallToolRunsItsTargetThroughTheGate(t *testing.T) {
	s := newProxySetup()
	asker := &cardAsker{decisions: []approval.Decision{approval.DecisionOnce}}
	gate := approval.NewGate(asker, approval.WithExternalClassifier(s.classifier()))
	receipts := t.TempDir()
	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{proxyCall("c1", "ext_write", `{"x":1}`)}},
		{StopReason: StopEndTurn, Content: "bitti"},
	}}
	l := newLoop(t, p, s.reg, WithGate(gate), WithReceipts(receipt.NewWriter(receipts)))
	var events []router.StreamEvent
	res, err := l.Run(context.Background(), RunRequest{SessionID: "s1", AgentID: "a1", Prompt: "aç"}, collect(&events))
	if err != nil {
		t.Fatal(err)
	}
	if got := s.log.ranIDs(); len(got) != 1 || got[0] != "c1" {
		t.Fatalf("target ran %v", got)
	}
	if a := s.log.ok["c1"]; !a.External || a.Decision != string(approval.DecisionOnce) || s.log.in["c1"] != `{"x":1}` {
		t.Fatalf("target saw %+v input %s", a, s.log.in["c1"])
	}
	cards := asker.cards()
	if len(cards) != 1 || cards[0].Tool != "ext_write" || cards[0].Via != tools.ToolCallTool || string(cards[0].Input) != `{"x":1}` {
		t.Fatalf("cards %+v", cards)
	}
	s.classified(t)

	// The model gets the result under its own call.
	tool := res.Messages[len(res.Messages)-2]
	if tool.Role != RoleTool || tool.ToolCallID != "c1" || tool.ToolName != tools.ToolCallTool || tool.IsError || !strings.Contains(tool.Content, "dış sonuç ext_write") {
		t.Fatalf("tool message %+v", tool)
	}
	sent := p.gotReqs[1].Messages
	if last := sent[len(sent)-1]; last.ToolCallID != "c1" || last.ToolName != tools.ToolCallTool {
		t.Fatalf("second request's tool message %+v", last)
	}

	// Events keep the call as the model made it and add the target.
	var use, result *router.StreamEvent
	for i := range events {
		switch events[i].Type {
		case "tool_use":
			use = &events[i]
		case "tool_result":
			result = &events[i]
		}
	}
	want := router.ToolTarget{Tool: "ext_write", Connector: "github", Name: "create_issue"}
	if use == nil || use.Tool != tools.ToolCallTool || use.CallID != "c1" || use.Target == nil || *use.Target != want {
		t.Fatalf("tool_use %+v", use)
	}
	if !strings.Contains(string(use.Input), `"name":"ext_write"`) {
		t.Fatalf("tool_use input %s", use.Input)
	}
	if result == nil || result.Tool != tools.ToolCallTool || result.Target == nil || *result.Target != want {
		t.Fatalf("tool_result %+v", result)
	}

	var line *receipt.Receipt
	for _, r := range readReceipts(t, receipts) {
		if r.Result == receipt.ResultToolCall {
			r := r
			line = &r
		}
	}
	if line == nil || line.ToolName != "ext_write" || line.ToolVia != tools.ToolCallTool || line.ToolInput != `{"x":1}` || line.ToolDecision != string(approval.DecisionOnce) {
		t.Fatalf("receipt %+v", line)
	}
}

// Acceptance 6: a denied card runs nothing; "always" is stored for the target
// and lets the next CallTool to it through without a card, not one to
// another tool; a deny rule on the target's name refuses; the plan lock
// refuses by the target's tier, while ToolSearch still works.
func TestCallToolGateDecisionsAreTheTargets(t *testing.T) {
	s := newProxySetup()
	list, err := approval.LoadAllowlist(filepath.Join(t.TempDir(), "allow.json"))
	if err != nil {
		t.Fatal(err)
	}
	asker := &cardAsker{decisions: []approval.Decision{approval.DecisionDeny, approval.DecisionAlways, approval.DecisionOnce}}
	gate := approval.NewGate(asker, approval.WithExternalClassifier(s.classifier()), approval.WithAllowlist(list), approval.WithAgentID("a1"))
	run := func(calls ...ToolCall) []Message {
		t.Helper()
		p := &scriptedProvider{turns: []ProviderResult{{StopReason: StopToolUse, ToolCalls: calls}, {StopReason: StopEndTurn, Content: "ok"}}}
		res, err := newLoop(t, p, s.reg, WithGate(gate)).Run(context.Background(), RunRequest{SessionID: "s1", AgentID: "a1", Prompt: "x"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return res.Messages
	}

	denied := run(proxyCall("d1", "ext_write", `{}`))
	if len(s.log.ranIDs()) != 0 || !denied[len(denied)-2].IsError {
		t.Fatalf("denied call ran: %v", s.log.ranIDs())
	}
	run(proxyCall("a1", "ext_write", `{}`))
	if !list.Allows("a1", "mcp_exact:ext_write") || list.Allows("a1", "mcp_exact:"+tools.ToolCallTool) {
		t.Fatalf("always stored as %+v", list.List())
	}
	before := len(asker.cards())
	run(proxyCall("a2", "ext_write", `{}`), proxyCall("o1", "ext_other", `{}`))
	cards := asker.cards()[before:]
	if len(cards) != 1 || cards[0].Tool != "ext_other" {
		t.Fatalf("after always, cards %+v", cards)
	}
	if got := s.log.ranIDs(); !slices.Equal(got, []string{"a1", "a2", "o1"}) {
		t.Fatalf("ran %v", got)
	}

	// A deny rule names the target.
	rules := filepath.Join(t.TempDir(), "rules.json")
	if err := os.WriteFile(rules, []byte(`{"version":1,"rules":[{"id":"no-ext-write","tool":"ext_write","decision":"deny","reason":"yazma yok"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ruled := approval.NewGate(&cardAsker{decisions: []approval.Decision{approval.DecisionOnce}},
		approval.WithExternalClassifier(s.classifier()), approval.WithRules(approval.NewRuleSet(rules, nil)))
	p := &scriptedProvider{turns: []ProviderResult{{StopReason: StopToolUse, ToolCalls: []ToolCall{proxyCall("r1", "ext_write", `{}`)}}, {StopReason: StopEndTurn}}}
	res, err := newLoop(t, p, s.reg, WithGate(ruled)).Run(context.Background(), RunRequest{SessionID: "s2", Prompt: "x"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if msg := res.Messages[len(res.Messages)-2]; !msg.IsError || !strings.Contains(msg.Content, "no-ext-write") || slices.Contains(s.log.ranIDs(), "r1") {
		t.Fatalf("deny rule: %+v", msg)
	}

	// The plan lock: the external target is exec, refused without a card;
	// ToolSearch reads and goes on.
	planAsker := &cardAsker{}
	planGate := approval.NewGate(planAsker, approval.WithExternalClassifier(s.classifier()))
	p = &scriptedProvider{turns: []ProviderResult{{StopReason: StopToolUse, ToolCalls: []ToolCall{
		toolCall("ts", tools.ToolToolSearch, `{"query":"github"}`), proxyCall("pl", "ext_write", `{}`),
	}}, {StopReason: StopEndTurn}}}
	res, err = newLoop(t, p, s.reg, WithGate(planGate), WithPlanLock(&tools.PlanLock{})).Run(context.Background(), RunRequest{SessionID: "s3", Prompt: "x"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	search, locked := res.Messages[len(res.Messages)-3], res.Messages[len(res.Messages)-2]
	if search.IsError || len(tools.SearchedToolNames(search.Content)) != 2 {
		t.Fatalf("ToolSearch under plan mode: %+v", search)
	}
	if !locked.IsError || len(planAsker.cards()) != 0 || slices.Contains(s.log.ranIDs(), "pl") {
		t.Fatalf("plan lock let the target through: %+v cards %d", locked, len(planAsker.cards()))
	}
	s.classified(t)
}

// Acceptance 7 in the loop: CallTool aimed at a builtin, at itself, at
// ToolSearch or at an unknown name is refused before the gate: no card, no
// run, the result says why.
func TestCallToolRefusesNonDeferredTargets(t *testing.T) {
	s := newProxySetup()
	asker := &cardAsker{decisions: []approval.Decision{approval.DecisionOnce, approval.DecisionOnce, approval.DecisionOnce, approval.DecisionOnce}}
	gate := approval.NewGate(asker, approval.WithExternalClassifier(s.classifier()))
	receipts := t.TempDir()
	p := &scriptedProvider{turns: []ProviderResult{{StopReason: StopToolUse, ToolCalls: []ToolCall{
		proxyCall("b", tools.ToolTodoWrite, `{"todos":[]}`),
		proxyCall("s", tools.ToolCallTool, `{"name":"ext_write"}`),
		proxyCall("q", tools.ToolToolSearch, `{"query":"x"}`),
		proxyCall("u", "nope", `{}`),
	}}, {StopReason: StopEndTurn}}}
	res, err := newLoop(t, p, s.reg, WithGate(gate), WithReceipts(receipt.NewWriter(receipts))).Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "x"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range res.Messages[len(res.Messages)-5 : len(res.Messages)-1] {
		if !m.IsError || m.ToolName != tools.ToolCallTool {
			t.Fatalf("refused proxy %+v", m)
		}
	}
	if len(asker.cards()) != 0 || len(s.log.ranIDs()) != 0 {
		t.Fatalf("cards %d ran %v", len(asker.cards()), s.log.ranIDs())
	}
	for _, r := range readReceipts(t, receipts) {
		if r.Result == receipt.ResultToolCall && (r.ToolName != tools.ToolCallTool || r.ToolDecision != DecisionProxyRefused || !r.ToolIsError) {
			t.Fatalf("refused proxy receipt %+v", r)
		}
	}
	s.classified(t)
}

// Acceptance 8: every path that runs a call resolves it first. Sequential
// (execute) is above; here the parallel batch (batchable's WouldAsk,
// startBatchCall's Evaluate), the pending file a pause writes, and the
// answer to a parked call (executeDecided). The provider's request retries
// resend requests, never tool calls: there is no fourth tool path.
func TestEveryCallPathResolvesCallTool(t *testing.T) {
	s := newProxySetup()
	store, err := pending.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var parked pending.Session
	asker := approval.AskerFunc(func(_ context.Context, r approval.Request) (approval.Decision, error) {
		sess, err := store.Load("s1")
		if err != nil {
			t.Errorf("no pending file while asking: %v", err)
		}
		parked = sess
		return approval.DecisionOnce, nil
	})
	gate := approval.NewGate(asker, approval.WithExternalClassifier(s.classifier()))
	p := &scriptedProvider{turns: []ProviderResult{{StopReason: StopToolUse, ToolCalls: []ToolCall{
		proxyCall("p1", "ext_read_a", `{"x":1}`), proxyCall("p2", "ext_read_b", `{"x":2}`),
		proxyCall("w1", "ext_write", `{"x":3}`), proxyCall("p3", "ext_read_a", `{}`),
	}}, {StopReason: StopEndTurn}}}
	if _, err := newLoop(t, p, s.reg, WithGate(gate), WithPending(store)).Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "x"}, nil); err != nil {
		t.Fatal(err)
	}
	if got := s.log.ranIDs(); len(got) != 4 || !slices.Contains(got, "p1") || !slices.Contains(got, "p2") || got[2] != "w1" || got[3] != "p3" {
		t.Fatalf("ran %v", got)
	}
	for _, id := range []string{"p1", "p2", "p3"} {
		if a := s.log.ok[id]; !a.External || a.Decision != string(approval.DecisionAuto) {
			t.Fatalf("batch call %s saw %+v", id, a)
		}
	}
	// The pause keeps the call as the model made it, the request the target's.
	if parked.PendingCall.Name != tools.ToolCallTool || parked.PendingCall.ID != "w1" || parked.Request.Tool != "ext_write" || parked.Request.Via != tools.ToolCallTool {
		t.Fatalf("pending file call %+v request %+v", parked.PendingCall, parked.Request)
	}
	if len(parked.RemainingCalls) != 1 || parked.RemainingCalls[0].Name != tools.ToolCallTool {
		t.Fatalf("remaining %+v", parked.RemainingCalls)
	}
	seen := s.classified(t)
	for _, name := range []string{"ext_read_a", "ext_read_b", "ext_write"} {
		if !slices.Contains(seen, name) {
			t.Fatalf("the gate never saw %s: %v", name, seen)
		}
	}

	// The parked call answered after a restart: the stored CallTool call and
	// request, resolved again, run the target under the stored decision.
	l := newLoop(t, &scriptedProvider{}, s.reg, WithGate(gate))
	msg := l.executeDecided(context.Background(), ResumeRequest{
		RunRequest: RunRequest{SessionID: "s1"},
		Call:       ToolCall{ID: parked.PendingCall.ID + "-again", Name: parked.PendingCall.Name, Input: parked.PendingCall.Input},
		Request:    parked.Request, Decision: approval.DecisionOnce,
	}, func(router.StreamEvent) {})
	if msg.IsError || msg.ToolName != tools.ToolCallTool || !strings.Contains(msg.Content, "dış sonuç ext_write") {
		t.Fatalf("resumed %+v", msg)
	}
	// The pending file gives the JSON back semantically (pending.Store), so
	// compared without its spacing.
	if a := s.log.ok["w1-again"]; !a.External || a.Decision != string(approval.DecisionOnce) || strings.Join(strings.Fields(s.log.in["w1-again"]), "") != `{"x":3}` {
		t.Fatalf("resumed target saw %+v input %s", a, s.log.in["w1-again"])
	}
	// A parked request without its tool (an old file): classified again, as
	// the target.
	msg = l.executeDecided(context.Background(), ResumeRequest{
		RunRequest: RunRequest{SessionID: "s1"}, Call: proxyCall("w2", "ext_write", `{}`),
		Request: approval.Request{ID: "ap-x"}, Decision: approval.DecisionOnce,
	}, func(router.StreamEvent) {})
	if msg.IsError || !s.log.ok["w2"].External {
		t.Fatalf("resumed without request %+v / %+v", msg, s.log.ok["w2"])
	}
	// A parked CallTool under a plan lock is refused as its target.
	locked := newLoop(t, &scriptedProvider{}, s.reg, WithGate(gate), WithPlanLock(&tools.PlanLock{}))
	msg = locked.executeDecided(context.Background(), ResumeRequest{
		RunRequest: RunRequest{SessionID: "s1"}, Call: proxyCall("w3", "ext_write", `{}`),
		Request: parked.Request, Decision: approval.DecisionOnce,
	}, func(router.StreamEvent) {})
	if !msg.IsError || slices.Contains(s.log.ranIDs(), "w3") {
		t.Fatalf("plan lock on resume %+v", msg)
	}
	s.classified(t)
}

// Acceptance 12: two CallTool calls of parallel-safe targets in one batch
// (run under -race).
func TestParallelCallTools(t *testing.T) {
	s := newProxySetup()
	gate := approval.NewGate(&cardAsker{}, approval.WithExternalClassifier(s.classifier()))
	var calls []ToolCall
	for i := 0; i < 6; i++ {
		target := []string{"ext_read_a", "ext_read_b"}[i%2]
		calls = append(calls, proxyCall("par"+string(rune('0'+i)), target, `{}`))
	}
	p := &scriptedProvider{turns: []ProviderResult{{StopReason: StopToolUse, ToolCalls: calls}, {StopReason: StopEndTurn}}}
	var events []router.StreamEvent
	res, err := newLoop(t, p, s.reg, WithGate(gate)).Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "x"}, collect(&events))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.log.ranIDs()) != 6 {
		t.Fatalf("ran %v", s.log.ranIDs())
	}
	s.log.mu.Lock()
	most := s.log.most
	s.log.mu.Unlock()
	if most < 2 {
		t.Fatalf("the CallTool calls ran one at a time (at most %d at once): not batched", most)
	}
	results := res.Messages[len(res.Messages)-7 : len(res.Messages)-1]
	for i, m := range results {
		if m.ToolCallID != calls[i].ID || m.IsError || m.ToolName != tools.ToolCallTool {
			t.Fatalf("result %d %+v", i, m)
		}
	}
	targets := 0
	for _, e := range events {
		if e.Type == "tool_result" && e.Target != nil && strings.HasPrefix(e.Target.Tool, "ext_read_") {
			targets++
		}
	}
	if targets != 6 {
		t.Fatalf("%d tool_result events with a target", targets)
	}
	s.classified(t)
}

// Acceptance 10: pruning keeps the newest ToolSearch result (within the
// skill budget it shares) and prunes older ones; a summary names the tools
// whose schemas were handed over in the summarized part, one line.
func TestPruneKeepsTheNewestToolSearchResult(t *testing.T) {
	s := newProxySetup()
	search := func(id, query string) []Message {
		out := s.reg.Dispatch(context.Background(), tools.Call{ID: id, Name: tools.ToolToolSearch, Input: json.RawMessage(`{"query":"` + query + `"}`)})
		return []Message{
			{Role: RoleAssistant, ToolCalls: []ToolCall{toolCall(id, tools.ToolToolSearch, `{"query":"`+query+`"}`)}},
			{Role: RoleTool, ToolCallID: id, ToolName: tools.ToolToolSearch, Content: out.Output + strings.Repeat(" ", 3000)},
		}
	}
	msgs := []Message{{Role: RoleUser, Content: "başla"}}
	msgs = append(msgs, search("t1", "github")...) // 1, 2
	msgs = append(msgs, readCall("r1", 3000)...)   // 3, 4
	msgs = append(msgs, search("t2", "slack")...)  // 5, 6
	msgs = append(msgs, readCall("r2", 3000)...)   // 7, 8
	msgs = append(msgs, Message{Role: RoleAssistant, Content: "tamam"})
	out, changed := pruneToolResults(msgs, 0, compactSkillKeepMaxTokens, mediaCost{})
	if !changed || out[6].Content != msgs[6].Content {
		t.Fatal("the newest ToolSearch result was pruned")
	}
	if !strings.HasPrefix(out[2].Content, prunedToolResultPrefix) {
		t.Fatalf("older ToolSearch result kept: %.80q", out[2].Content)
	}
	if all, _ := pruneToolResults(msgs, 0, 0, mediaCost{}); !strings.HasPrefix(all[6].Content, prunedToolResultPrefix) {
		t.Fatal("no budget still kept the ToolSearch result")
	}

	if got := summarizedSearchedTools(msgs[:5], msgs[5:]); !slices.Equal(got, []string{"ext_other", "ext_write"}) {
		t.Fatalf("summarized searched tools %v", got)
	}
	if got := summarizedSearchedTools(msgs[:7], msgs[7:]); !slices.Equal(got, []string{"ext_other", "ext_write", "ext_read_a", "ext_read_b"}) {
		t.Fatalf("summarized searched tools %v", got)
	}
	line := searchedToolsReminderLine([]string{"ext_other", "ext_write"})
	if line != "Şemaları yüklenmiş araçlar: ext_other, ext_write; şema gerekiyorsa ToolSearch ile yeniden ara.\n" {
		t.Fatalf("reminder %q", line)
	}
	if searchedToolsReminderLine(nil) != "" {
		t.Fatal("reminder without tools")
	}
	block := (&Loop{}).summaryBlockWith("özet", "", nil, []string{"ext_write"}, todoList{}, false)
	if !strings.Contains(block, "Şemaları yüklenmiş araçlar: ext_write;") || strings.Contains(block, `"properties"`) {
		t.Fatalf("summary block:\n%s", block)
	}
}
