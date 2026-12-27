package harness

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

// H3.6g: the native plan lock (WithPlanLock).

// planTool is an echoTool that can say it is read-only and parallel-safe, and
// records into a shared order log when it runs.
type planTool struct {
	echoTool
	readOnly, parallel bool
	order              *planOrder
}

func (p *planTool) ReadOnly() bool     { return p.readOnly }
func (p *planTool) ParallelSafe() bool { return p.parallel }
func (p *planTool) Execute(ctx context.Context, input json.RawMessage) tools.Result {
	p.order.add(p.name)
	return p.echoTool.Execute(ctx, input)
}

type planOrder struct {
	mu  sync.Mutex
	log []string
}

func (o *planOrder) add(s string) {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.log = append(o.log, s)
}

func (o *planOrder) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return strings.Join(o.log, ",")
}

// planRegistry: Read/Grep/Glob/WebFetch/AskUserQuestion read-only (Read and
// Grep parallel-safe), Write/Edit/Bash/Memory/TaskStop not, ParWrite
// parallel-safe without being read-only, and ExitPlanMode over approver.
func planRegistry(order *planOrder, approver tools.PlanApprover, lock *tools.PlanLock) (*tools.Registry, map[string]*planTool) {
	reg := tools.NewRegistry()
	byName := map[string]*planTool{}
	add := func(name string, readOnly, parallel bool) {
		t := &planTool{echoTool: echoTool{name: name}, readOnly: readOnly, parallel: parallel, order: order}
		byName[name] = t
		reg.Register(t)
	}
	add(tools.ToolRead, true, true)
	add(tools.ToolGrep, true, true)
	add(tools.ToolGlob, true, false)
	add(tools.ToolWebFetch, true, false)
	add(tools.ToolAskUserQuestion, true, false)
	add(tools.ToolWrite, false, false)
	add(tools.ToolEdit, false, false)
	add(tools.ToolBash, false, false)
	add(tools.ToolMemory, false, false)
	add(tools.ToolTaskStop, false, false)
	add("ParWrite", false, true)
	if approver != nil {
		reg.Register(tools.NewExitPlanMode(approver, lock))
	}
	return reg, byName
}

// planApprover records into order and answers with the verdicts in turn,
// the first one when they run out.
func planApprover(order *planOrder, calls *int, verdicts ...tools.PlanVerdict) tools.PlanApprover {
	var mu sync.Mutex
	return tools.PlanApproverFunc(func(_ context.Context, callID string, input json.RawMessage) (tools.PlanVerdict, error) {
		mu.Lock()
		defer mu.Unlock()
		order.add("plan:" + callID)
		v := verdicts[0]
		if *calls < len(verdicts) {
			v = verdicts[*calls]
		}
		*calls++
		return v, nil
	})
}

func toolResults(events []router.StreamEvent) map[string]router.StreamEvent {
	out := map[string]router.StreamEvent{}
	for _, ev := range events {
		if ev.Type == "tool_result" {
			out[ev.CallID] = ev
		}
	}
	return out
}

// Locked: every call of a tool that is not read-only is refused before the
// gate, whatever the approval mode, a session grant or a stored permission
// says; nobody is asked; read-only tools run.
func TestPlanLockRefusesBeforeTheGate(t *testing.T) {
	writes := []ToolCall{
		toolCall("w", tools.ToolWrite, `{"path":"a.txt","content":"x"}`),
		toolCall("e", tools.ToolEdit, `{"path":"a.txt","old_string":"x","new_string":"y"}`),
		toolCall("b", tools.ToolBash, `{"command":"ls"}`),
		toolCall("m", tools.ToolMemory, `{"action":"read","target":"memory"}`),
		toolCall("k", tools.ToolTaskStop, `{"id":"j1"}`),
		toolCall("u", "Mystery", `{}`),
		toolCall("pw", "ParWrite", `{}`),
	}
	reads := []ToolCall{
		toolCall("r", tools.ToolRead, `{"path":"a.txt"}`),
		toolCall("g", tools.ToolGrep, `{"pattern":"x"}`),
		toolCall("gl", tools.ToolGlob, `{"pattern":"*"}`),
		toolCall("wf", tools.ToolWebFetch, `{"url":"https://example.com"}`),
		toolCall("q", tools.ToolAskUserQuestion, `{}`),
	}
	var signatures []string
	for _, c := range writes {
		signatures = append(signatures, approval.Classify(tools.Call{ID: c.ID, Name: c.Name, Input: c.Input}).Signatures...)
	}
	for _, mode := range []agents.ApprovalMode{agents.ApprovalModeAsk, agents.ApprovalModeAutoRisky, agents.ApprovalModeFullAuto} {
		for _, grant := range []string{"none", "session", "always"} {
			t.Run(string(mode)+"/"+grant, func(t *testing.T) {
				asked := 0
				opts := []approval.Option{approval.WithApprovalMode(mode), approval.WithAgentID("a1")}
				switch grant {
				case "session":
					opts = append(opts, approval.WithPreApproved(signatures))
				case "always":
					list, err := approval.LoadAllowlist(filepath.Join(t.TempDir(), "allow.json"))
					if err != nil {
						t.Fatal(err)
					}
					for _, sig := range signatures {
						if err := list.Grant("a1", sig, "test"); err != nil {
							t.Fatal(err)
						}
					}
					opts = append(opts, approval.WithAllowlist(list))
				}
				gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
					asked++
					return approval.DecisionOnce, nil
				}), opts...)
				lock := &tools.PlanLock{}
				reg, byName := planRegistry(nil, nil, nil)
				// Sequential and as one response with reads in between: the
				// refused calls never join a batch.
				calls := append(append([]ToolCall{reads[0], reads[1]}, writes...), reads...)
				p := &scriptedProvider{turns: []ProviderResult{{StopReason: StopToolUse, ToolCalls: calls}}}
				dir := t.TempDir()
				l := newLoop(t, p, reg, WithGate(gate), WithPlanLock(lock), WithReceipts(receipt.NewWriter(dir)))
				var events []router.StreamEvent
				if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", AgentID: "a1", Prompt: "planla"}, collect(&events)); err != nil {
					t.Fatalf("Run: %v", err)
				}
				if asked != 0 {
					t.Fatalf("the gate asked %d times", asked)
				}
				results := toolResults(events)
				for _, c := range writes {
					if tool := byName[c.Name]; tool != nil && tool.count() != 0 {
						t.Fatalf("%s ran under the plan lock", c.Name)
					}
					r := results[c.ID]
					if !r.IsError || !strings.Contains(r.Output, "plan modu açık") || !strings.Contains(r.Output, "ExitPlanMode") {
						t.Fatalf("%s result %+v", c.Name, r)
					}
				}
				for _, c := range reads {
					if byName[c.Name].count() == 0 || results[c.ID].IsError {
						t.Fatalf("%s did not run: %+v", c.Name, results[c.ID])
					}
				}
				for _, r := range readReceipts(t, dir) {
					if r.Result != receipt.ResultToolCall {
						continue
					}
					locked := r.ToolDecision == DecisionPlanLocked
					if read := r.ToolName == tools.ToolRead || r.ToolName == tools.ToolGrep || r.ToolName == tools.ToolGlob ||
						r.ToolName == tools.ToolWebFetch || r.ToolName == tools.ToolAskUserQuestion; read == locked {
						t.Fatalf("receipt %s decision %s", r.ToolName, r.ToolDecision)
					}
				}
			})
		}
	}
}

// ExitPlanMode presents the plan; on approval the lock opens and a write the
// model asks for next runs, through the gate as usual. A rejection leaves the
// lock shut: the model reads the note, presents again, and only the second,
// approved plan lets the write through.
func TestPlanLockOpensOnApprovalOnly(t *testing.T) {
	order := &planOrder{}
	calls := 0
	lock := &tools.PlanLock{}
	approver := planApprover(order, &calls,
		tools.PlanVerdict{Note: "testleri de ekle"},
		tools.PlanVerdict{Approved: true})
	reg, byName := planRegistry(order, approver, lock)
	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("p1", tools.ToolExitPlanMode, `{"plan":"1. a.txt yaz"}`)}},
		{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("w1", tools.ToolWrite, `{"path":"a.txt","content":"x"}`)}},
		{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("p2", tools.ToolExitPlanMode, `{"plan":"1. a.txt yaz\n2. test ekle"}`)}},
		{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("w2", tools.ToolWrite, `{"path":"a.txt","content":"x"}`)}},
	}}
	asked := 0
	gate := approval.NewGate(approval.AskerFunc(func(_ context.Context, req approval.Request) (approval.Decision, error) {
		asked++
		if req.Tool != tools.ToolWrite {
			t.Errorf("gate asked about %s", req.Tool)
		}
		return approval.DecisionOnce, nil
	}), approval.WithPlanTool())
	l := newLoop(t, p, reg, WithGate(gate), WithPlanLock(lock))
	var events []router.StreamEvent
	if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "planla"}, collect(&events)); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := order.String(); got != "plan:p1,plan:p2,Write" {
		t.Fatalf("order %s", got)
	}
	if asked != 1 || byName[tools.ToolWrite].count() != 1 || lock.Locked() {
		t.Fatalf("asked=%d writes=%d locked=%v", asked, byName[tools.ToolWrite].count(), lock.Locked())
	}
	results := toolResults(events)
	if r := results["p1"]; !r.IsError || !strings.Contains(r.Output, "reddetti") || !strings.Contains(r.Output, "testleri de ekle") {
		t.Fatalf("rejection %+v", r)
	}
	if r := results["w1"]; !r.IsError || !strings.Contains(r.Output, "plan modu açık") {
		t.Fatalf("write after rejection %+v", r)
	}
	if r := results["p2"]; r.IsError || !strings.Contains(r.Output, "onayladı") {
		t.Fatalf("approval %+v", r)
	}
	if r := results["w2"]; r.IsError {
		t.Fatalf("write after approval %+v", r)
	}
	// The model read the note in the tool result of its own call.
	req := p.request(1)
	last := req.Messages[len(req.Messages)-1]
	if last.Role != RoleTool || last.ToolCallID != "p1" || !strings.Contains(last.Content, "testleri de ekle") {
		t.Fatalf("model read %+v", last)
	}
}

// ExitPlanMode and a write in one response run in order: the write waits for
// the plan's decision and passes only an approved one. In a parallel batch
// the plan is a barrier: reads before it run together, the write after it
// only once it is decided.
func TestPlanLockSameResponse(t *testing.T) {
	for _, tc := range []struct {
		name     string
		calls    []ToolCall
		approved bool
		want     string
		alt      string
	}{
		{"sequential/approved", []ToolCall{
			toolCall("p", tools.ToolExitPlanMode, `{"plan":"yaz"}`), toolCall("w", tools.ToolWrite, `{"path":"a.txt","content":"x"}`),
		}, true, "plan:p,Write", ""},
		{"sequential/rejected", []ToolCall{
			toolCall("p", tools.ToolExitPlanMode, `{"plan":"yaz"}`), toolCall("w", tools.ToolWrite, `{"path":"a.txt","content":"x"}`),
		}, false, "plan:p", ""},
		{"write-first", []ToolCall{
			toolCall("w", tools.ToolWrite, `{"path":"a.txt","content":"x"}`), toolCall("p", tools.ToolExitPlanMode, `{"plan":"yaz"}`),
		}, true, "plan:p", ""},
		{"batch/approved", []ToolCall{
			toolCall("r1", tools.ToolRead, `{"path":"a"}`), toolCall("r2", tools.ToolGrep, `{"pattern":"b"}`),
			toolCall("p", tools.ToolExitPlanMode, `{"plan":"yaz"}`), toolCall("pw", "ParWrite", `{}`),
			toolCall("r3", tools.ToolRead, `{"path":"c"}`),
		}, true, "plan:p,ParWrite,Read", "plan:p,Read,ParWrite"},
		{"batch/rejected", []ToolCall{
			toolCall("r1", tools.ToolRead, `{"path":"a"}`), toolCall("r2", tools.ToolGrep, `{"pattern":"b"}`),
			toolCall("p", tools.ToolExitPlanMode, `{"plan":"yaz"}`), toolCall("pw", "ParWrite", `{}`),
			toolCall("r3", tools.ToolRead, `{"path":"c"}`),
		}, false, "plan:p,Read", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			order := &planOrder{}
			calls := 0
			lock := &tools.PlanLock{}
			reg, _ := planRegistry(order, planApprover(order, &calls, tools.PlanVerdict{Approved: tc.approved}), lock)
			p := &scriptedProvider{turns: []ProviderResult{{StopReason: StopToolUse, ToolCalls: tc.calls}}}
			gate := approval.NewGate(nil, approval.WithApprovalMode(agents.ApprovalModeFullAuto), approval.WithPlanTool())
			l := newLoop(t, p, reg, WithGate(gate), WithPlanLock(lock))
			var events []router.StreamEvent
			if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "planla"}, collect(&events)); err != nil {
				t.Fatalf("Run: %v", err)
			}
			got := order.String()
			// The two reads before the plan run together, in either order.
			got = strings.TrimPrefix(strings.TrimPrefix(got, "Read,Grep,"), "Grep,Read,")
			if got != tc.want && got != tc.alt {
				t.Fatalf("order %s, want %s", order.String(), tc.want)
			}
			if n := len(toolResults(events)); n != len(tc.calls) {
				t.Fatalf("%d results for %d calls", n, len(tc.calls))
			}
		})
	}
}

// A call parked on an approval and resumed with an answer (executeDecided)
// does not pass a lock that is still shut; once the plan is approved it does.
func TestPlanLockOnTheDecidedPath(t *testing.T) {
	for _, open := range []bool{false, true} {
		t.Run(map[bool]string{false: "locked", true: "open"}[open], func(t *testing.T) {
			lock := &tools.PlanLock{}
			if open {
				lock.Open()
			}
			reg, byName := planRegistry(nil, nil, nil)
			p := &scriptedProvider{}
			gate := approval.NewGate(approval.AskerFunc(func(_ context.Context, req approval.Request) (approval.Decision, error) {
				if req.Tool != tools.ToolBash || !open {
					t.Errorf("asked about %s", req.Tool)
				}
				return approval.DecisionDeny, nil
			}))
			l := newLoop(t, p, reg, WithGate(gate), WithPlanLock(lock))
			call := toolCall("w", tools.ToolWrite, `{"path":"a.txt","content":"x"}`)
			var events []router.StreamEvent
			_, err := l.Resume(context.Background(), ResumeRequest{
				RunRequest: RunRequest{SessionID: "s1", Messages: []Message{
					{Role: RoleUser, Content: "planla"}, {Role: RoleAssistant, ToolCalls: []ToolCall{call, toolCall("b", tools.ToolBash, `{"command":"ls"}`)}},
				}},
				Call: call, Decision: approval.DecisionOnce,
				Remaining: []ToolCall{toolCall("b", tools.ToolBash, `{"command":"ls"}`)},
			}, collect(&events))
			if err != nil {
				t.Fatalf("Resume: %v", err)
			}
			results := toolResults(events)
			if ran := byName[tools.ToolWrite].count() == 1; ran != open || results["w"].IsError == open {
				t.Fatalf("write ran=%v result %+v", ran, results["w"])
			}
			// The rest of the parked turn is a live one: under a shut lock
			// Bash is refused without asking; under an open one it asks, and
			// is denied here.
			if byName[tools.ToolBash].count() != 0 {
				t.Fatal("Bash ran")
			}
			if !open && !strings.Contains(results["b"].Output, "plan modu açık") {
				t.Fatalf("remaining call %+v", results["b"])
			}
		})
	}
}

// The second wall: dispatch refuses a call the lock refuses even when a path
// reached it without the first check.
func TestPlanLockDispatchWall(t *testing.T) {
	lock := &tools.PlanLock{}
	reg, byName := planRegistry(nil, nil, nil)
	l := newLoop(t, &scriptedProvider{}, reg, WithPlanLock(lock))
	if res := l.dispatch(context.Background(), tools.Call{ID: "w", Name: tools.ToolWrite, Input: json.RawMessage(`{}`)}); !res.IsError || byName[tools.ToolWrite].count() != 0 {
		t.Fatalf("dispatch ran a locked call: %+v", res)
	}
	if res := l.dispatch(context.Background(), tools.Call{ID: "r", Name: tools.ToolRead, Input: json.RawMessage(`{}`)}); res.IsError {
		t.Fatalf("dispatch refused a read: %+v", res)
	}
	lock.Open()
	if res := l.dispatch(context.Background(), tools.Call{ID: "w", Name: tools.ToolWrite, Input: json.RawMessage(`{}`)}); res.IsError || byName[tools.ToolWrite].count() != 1 {
		t.Fatalf("dispatch after approval: %+v", res)
	}
}

// A Loop without a plan lock is what it was: nothing is refused for plan
// mode, and the lock's decision label never appears.
func TestNoPlanLockUnchanged(t *testing.T) {
	reg, byName := planRegistry(nil, nil, nil)
	p := &scriptedProvider{turns: []ProviderResult{{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("w", tools.ToolWrite, `{}`)}}}}
	l := newLoop(t, p, reg)
	if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "yaz"}, nil); err != nil {
		t.Fatal(err)
	}
	if byName[tools.ToolWrite].count() != 1 {
		t.Fatal("write refused without a plan lock")
	}
}

// Failover (H3.2c) moves the Run, not its lock: after a switch a write is
// still refused; after the plan is approved a later switch keeps it open.
func TestPlanLockAcrossFailover(t *testing.T) {
	order := &planOrder{}
	calls := 0
	lock := &tools.PlanLock{}
	reg, byName := planRegistry(order, planApprover(order, &calls, tools.PlanVerdict{Approved: true}), lock)
	write := func(id string) ProviderResult {
		return ProviderResult{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall(id, tools.ToolWrite, `{"path":"a.txt","content":"x"}`)}}
	}
	quota := httpFailure(429, "", "quota_exhausted")
	first := &stepProvider{name: "a", steps: []failStep{{err: quota}}}
	second := &stepProvider{name: "b", steps: []failStep{
		{res: write("w1")},
		{res: ProviderResult{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("p", tools.ToolExitPlanMode, `{"plan":"yaz"}`)}}},
		{err: quota},
	}}
	third := &stepProvider{name: "c", steps: []failStep{{res: write("w2")}}}
	fo := &fixedFailover{next: []AccountTarget{{AccountID: "acc-b", Provider: second}, {AccountID: "acc-c", Provider: third}}}
	gate := approval.NewGate(nil, approval.WithApprovalMode(agents.ApprovalModeFullAuto), approval.WithPlanTool())
	l := newLoop(t, first, reg, WithGate(gate), WithPlanLock(lock), WithRetryPolicy(noSleepRetry()), WithAccountFailover(fo.fn))
	var events []router.StreamEvent
	if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", AccountID: "acc-a", Prompt: "planla"}, collect(&events)); err != nil {
		t.Fatalf("Run: %v", err)
	}
	results := toolResults(events)
	if !results["w1"].IsError || !strings.Contains(results["w1"].Output, "plan modu açık") {
		t.Fatalf("write after the first switch %+v", results["w1"])
	}
	if results["w2"].IsError || byName[tools.ToolWrite].count() != 1 {
		t.Fatalf("write after approval and the second switch %+v", results["w2"])
	}
	if third.count() != 2 {
		t.Fatalf("third account requests %d", third.count())
	}
}
