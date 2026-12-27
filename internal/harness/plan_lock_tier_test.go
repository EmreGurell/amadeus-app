package harness

import (
	"context"
	"encoding/json"
	"os"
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

// H5.1d acceptance 3 and 6: the native plan lock reads the call's tier. A
// read-only Bash command passes the lock and meets the ordinary gate (a card
// in ask, none in full_auto, a deny rule's refusal); any other Bash call and
// every write is refused before the gate, whatever mode, grant or allow rule
// says, with a message that says what plan mode allows and why this call is
// not it.
//
// fakeShell is the shell tool as the lock sees it (tools.ShellTool) and runs
// nothing: no command in these tests is executed.
type fakeShell struct{ planTool }

func (f *fakeShell) ShellInput(input json.RawMessage) (tools.ShellInput, bool) {
	var in struct {
		Command         string `json:"command"`
		Workdir         string `json:"workdir"`
		RunInBackground bool   `json:"run_in_background"`
	}
	if json.Unmarshal(input, &in) != nil {
		return tools.ShellInput{}, false
	}
	return tools.ShellInput{Command: in.Command, Workdir: in.Workdir, Background: in.RunInBackground}, true
}

type tierTool struct {
	planTool
	tier tools.Tier
}

func (t *tierTool) Tier() tools.Tier { return t.tier }

// tierRegistry: Read (read), the fake shell as Bash, Write and Edit (write),
// Memory (write), the app's write tool (write).
func tierRegistry() (*tools.Registry, map[string]interface{ count() int }) {
	reg := tools.NewRegistry()
	byName := map[string]interface{ count() int }{}
	read := &planTool{echoTool: echoTool{name: tools.ToolRead}, readOnly: true}
	shell := &fakeShell{planTool{echoTool: echoTool{name: tools.ToolBash}}}
	reg.Register(read)
	reg.Register(shell)
	byName[tools.ToolRead], byName[tools.ToolBash] = read, shell
	for _, name := range []string{tools.ToolWrite, tools.ToolEdit, tools.ToolMemory, tools.ToolAppChatMoveToProject} {
		t := &tierTool{planTool{echoTool: echoTool{name: name}}, tools.TierWrite}
		reg.Register(t)
		byName[name] = t
	}
	return reg, byName
}

func bashCall(id, command string) ToolCall {
	in, _ := json.Marshal(map[string]string{"command": command})
	return toolCall(id, tools.ToolBash, string(in))
}

func writeRules(t *testing.T, body string) *approval.RuleSet {
	t.Helper()
	path := filepath.Join(t.TempDir(), approval.RulesFileName)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return approval.NewRuleSet(path, nil)
}

func TestPlanLockLetsReadOnlyBashToTheGate(t *testing.T) {
	refused := []struct {
		call ToolCall
		why  string
	}{
		{bashCall("redirect", "ls > f"), "yönlendirme"},
		{bashCall("tee", "cat a | tee b"), "tee"},
		{bashCall("rm", "git status && rm x"), "rm"},
		{bashCall("make", "make"), "liste dışı komut: make"},
		{toolCall("bg", tools.ToolBash, `{"command":"ls","run_in_background":true}`), "arka plan"},
	}
	for _, mode := range []agents.ApprovalMode{agents.ApprovalModeAsk, agents.ApprovalModeFullAuto} {
		t.Run(string(mode), func(t *testing.T) {
			root := t.TempDir()
			var asked []string
			gate := approval.NewGate(approval.AskerFunc(func(_ context.Context, req approval.Request) (approval.Decision, error) {
				asked = append(asked, req.Summary)
				return approval.DecisionOnce, nil
			}), approval.WithApprovalMode(mode), approval.WithWorkdir(root))
			reg, byName := tierRegistry()
			calls := []ToolCall{bashCall("status", "git status")}
			for _, r := range refused {
				calls = append(calls, r.call)
			}
			p := &scriptedProvider{turns: []ProviderResult{{StopReason: StopToolUse, ToolCalls: calls}}}
			dir := t.TempDir()
			l := newLoop(t, p, reg, WithGate(gate), WithPlanLock(&tools.PlanLock{}), WithReceipts(receipt.NewWriter(dir)))
			var events []router.StreamEvent
			if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "planla"}, collect(&events)); err != nil {
				t.Fatal(err)
			}
			// Only the read-only command reached the gate: a card in ask,
			// none in full_auto.
			wantAsked := 0
			if mode == agents.ApprovalModeAsk {
				wantAsked = 1
			}
			if len(asked) != wantAsked || (wantAsked == 1 && asked[0] != "git status") {
				t.Fatalf("asked %v", asked)
			}
			if byName[tools.ToolBash].count() != 1 {
				t.Fatalf("shell ran %d times", byName[tools.ToolBash].count())
			}
			results := toolResults(events)
			if results["status"].IsError {
				t.Fatalf("read-only command refused: %+v", results["status"])
			}
			for _, r := range refused {
				res := results[r.call.ID]
				if !res.IsError || !strings.Contains(res.Output, "plan modu açık") || !strings.Contains(res.Output, "salt okunur") ||
					!strings.Contains(res.Output, "ExitPlanMode") || !strings.Contains(res.Output, r.why) {
					t.Fatalf("%s: %+v", r.call.ID, res)
				}
			}
			for _, rec := range readReceipts(t, dir) {
				if rec.Result != receipt.ResultToolCall {
					continue
				}
				if locked := rec.ToolDecision == DecisionPlanLocked; locked == strings.Contains(string(rec.ToolInput), "git status\"") {
					t.Fatalf("receipt %s %s", rec.ToolInput, rec.ToolDecision)
				}
			}
		})
	}
}

// handoffShell is fakeShell recording whether each call may hand a timed-out
// command to the job manager (tools.JobHandoffAllowed). It runs nothing.
type handoffShell struct {
	fakeShell
	mu      sync.Mutex
	handoff []bool
}

func (h *handoffShell) Execute(ctx context.Context, input json.RawMessage) tools.Result {
	h.mu.Lock()
	h.handoff = append(h.handoff, tools.JobHandoffAllowed(ctx))
	h.mu.Unlock()
	return h.fakeShell.Execute(ctx, input)
}

// Fix 1: a read-only Bash call the plan lock lets through runs without the
// timeout handoff (a job nobody could stop in plan mode: TaskStop is exec);
// out of plan mode, and once the plan is approved, the handoff is as before.
func TestPlanLockRunsBashWithoutHandoff(t *testing.T) {
	for _, tc := range []struct {
		name    string
		lock    *tools.PlanLock
		handoff bool
	}{
		{"locked", &tools.PlanLock{}, false},
		{"approved", func() *tools.PlanLock { l := &tools.PlanLock{}; l.Open(); return l }(), true},
		{"no plan mode", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gate := approval.NewGate(nil, approval.WithApprovalMode(agents.ApprovalModeFullAuto), approval.WithWorkdir(t.TempDir()))
			reg := tools.NewRegistry()
			shell := &handoffShell{fakeShell: fakeShell{planTool{echoTool: echoTool{name: tools.ToolBash}}}}
			reg.Register(shell)
			p := &scriptedProvider{turns: []ProviderResult{{StopReason: StopToolUse, ToolCalls: []ToolCall{bashCall("s", "git status")}}}}
			opts := []Option{WithGate(gate)}
			if tc.lock != nil {
				opts = append(opts, WithPlanLock(tc.lock))
			}
			l := newLoop(t, p, reg, opts...)
			var events []router.StreamEvent
			if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "planla"}, collect(&events)); err != nil {
				t.Fatal(err)
			}
			shell.mu.Lock()
			defer shell.mu.Unlock()
			if len(shell.handoff) != 1 || shell.handoff[0] != tc.handoff {
				t.Fatalf("handoff %v, want [%v]; %+v", shell.handoff, tc.handoff, toolResults(events)["s"])
			}
		})
	}
}

// A deny rule still refuses a read-only command: plan mode only narrows, the
// gate decides the rest.
func TestPlanLockReadOnlyBashMeetsADenyRule(t *testing.T) {
	rules := writeRules(t, `{"version":1,"rules":[{"id":"no-status","tool":"Bash","prefix":["git","status"],
		"decision":"deny","reason":"durum yok","match":["git status"]}]}`)
	gate := approval.NewGate(nil, approval.WithApprovalMode(agents.ApprovalModeFullAuto), approval.WithWorkdir(t.TempDir()), approval.WithRules(rules))
	reg, byName := tierRegistry()
	p := &scriptedProvider{turns: []ProviderResult{{StopReason: StopToolUse, ToolCalls: []ToolCall{bashCall("s", "git status")}}}}
	l := newLoop(t, p, reg, WithGate(gate), WithPlanLock(&tools.PlanLock{}))
	var events []router.StreamEvent
	if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "planla"}, collect(&events)); err != nil {
		t.Fatal(err)
	}
	res := toolResults(events)["s"]
	if byName[tools.ToolBash].count() != 0 || !res.IsError || !strings.Contains(res.Output, "no-status") || strings.Contains(res.Output, "plan modu") {
		t.Fatalf("ran=%d %+v", byName[tools.ToolBash].count(), res)
	}
}

// Nothing opens the lock: full_auto, an always grant for every signature, a
// session pre-approval and an allow rule for the command are all behind it.
func TestPlanLockHoldsOverEveryGrant(t *testing.T) {
	calls := []ToolCall{
		toolCall("w", tools.ToolWrite, `{"path":"a.txt","content":"x"}`),
		toolCall("e", tools.ToolEdit, `{"path":"a.txt","old_string":"x","new_string":"y"}`),
		bashCall("touch", "touch f"),
		bashCall("redirect", "ls > out"),
		toolCall("m", tools.ToolMemory, `{"action":"add","target":"memory","content":"x"}`),
		toolCall("app", tools.ToolAppChatMoveToProject, `{"chat_id":"c","project_id":1}`),
		toolCall("u", "Mystery", `{}`),
	}
	var signatures []string
	for _, c := range calls {
		signatures = append(signatures, approval.Classify(tools.Call{ID: c.ID, Name: c.Name, Input: c.Input}).Signatures...)
	}
	list, err := approval.LoadAllowlist(filepath.Join(t.TempDir(), "allow.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, sig := range signatures {
		if err := list.Grant("a1", sig, "test"); err != nil {
			t.Fatal(err)
		}
	}
	rules := writeRules(t, `{"version":1,"rules":[{"id":"touch-ok","tool":"Bash","prefix":["touch"],
		"decision":"allow","match":["touch f"]}]}`)
	asked := 0
	gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		asked++
		return approval.DecisionAlways, nil
	}), approval.WithApprovalMode(agents.ApprovalModeFullAuto), approval.WithAgentID("a1"), approval.WithWorkdir(t.TempDir()),
		approval.WithAllowlist(list), approval.WithPreApproved(signatures), approval.WithRules(rules))
	reg, byName := tierRegistry()
	p := &scriptedProvider{turns: []ProviderResult{{StopReason: StopToolUse, ToolCalls: calls}}}
	l := newLoop(t, p, reg, WithGate(gate), WithPlanLock(&tools.PlanLock{}))
	var events []router.StreamEvent
	if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", AgentID: "a1", Prompt: "planla"}, collect(&events)); err != nil {
		t.Fatal(err)
	}
	if asked != 0 {
		t.Fatalf("asked %d", asked)
	}
	results := toolResults(events)
	for _, c := range calls {
		if tool := byName[c.Name]; tool != nil && tool.count() != 0 {
			t.Fatalf("%s ran", c.Name)
		}
		if r := results[c.ID]; !r.IsError || !strings.Contains(r.Output, "plan modu açık") {
			t.Fatalf("%s: %+v", c.ID, r)
		}
	}
	if r := results["touch"]; !strings.Contains(r.Output, "liste dışı komut: touch") {
		t.Fatalf("touch reason: %s", r.Output)
	}
}
