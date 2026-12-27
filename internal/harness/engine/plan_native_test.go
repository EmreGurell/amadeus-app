package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

var testPlanApprover = tools.PlanApproverFunc(func(context.Context, string, json.RawMessage) (tools.PlanVerdict, error) {
	return tools.PlanVerdict{}, nil
})

// H3.6g, H5.1d acceptance 5: a chat with a plan switch (PlanSwitch, the
// native main chat) gets ExitPlanMode at the end of the native registry on
// every turn, so plan mode on and off send the model the same tool
// definitions byte for byte (N4); only the plan-mode turn (PlanApprover) has
// a plan lock. A session without the switch keeps its list without the tool.
// The bridge never gets it.
func TestPlanModeKeepsTheToolList(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	wd := t.TempDir()
	build := func(planSwitch bool, p tools.PlanApprover) (Request, []byte, *tools.PlanLock) {
		req := Request{SessionID: "s1", AgentID: "hera", WorkDir: wd, Questioner: testQuestioner, PlanSwitch: planSwitch, PlanApprover: p}
		built, err := d.Build(req)
		if err != nil {
			t.Fatal(err)
		}
		schemas, err := json.Marshal(built.Registry.Schemas())
		if err != nil {
			t.Fatal(err)
		}
		return req, schemas, built.PlanLock
	}
	_, off, offLock := build(true, nil)
	req, on, onLock := build(true, testPlanApprover)
	if offLock != nil || onLock == nil || !onLock.Locked() {
		t.Fatalf("locks %v %v", offLock, onLock)
	}
	if !bytes.Equal(off, on) {
		t.Fatalf("plan mode changed the tool definitions:\noff %s\non  %s", off, on)
	}
	// H5.1f: a turn out of plan mode that may enter it has the same list.
	entryReq := Request{SessionID: "s1", AgentID: "hera", WorkDir: wd, Questioner: testQuestioner, PlanSwitch: true,
		PlanApprover: testPlanApprover, PlanOff: true, PlanEntered: func(context.Context, string) error { return nil }}
	entry, err := d.Build(entryReq)
	if err != nil {
		t.Fatal(err)
	}
	if entry.PlanLock == nil || entry.PlanLock.Locked() {
		t.Fatalf("entry lock %v", entry.PlanLock)
	}
	if !bytes.Equal(mustJSON(t, entry.Registry.Schemas()), on) {
		t.Fatal("a turn that may enter plan mode changed the tool definitions")
	}
	var names []tools.Schema
	if err := json.Unmarshal(on, &names); err != nil {
		t.Fatal(err)
	}
	if names[len(names)-2].Name != tools.ToolEnterPlanMode || names[len(names)-1].Name != tools.ToolExitPlanMode {
		t.Fatalf("last tools %s %s", names[len(names)-2].Name, names[len(names)-1].Name)
	}
	if !slices.ContainsFunc(names, func(s tools.Schema) bool { return s.Name == tools.ToolBash }) {
		t.Fatal("Bash is not in the plan-mode list")
	}
	// No switch: the list every other session had, without the two plan tools.
	_, plain, _ := build(false, nil)
	var plainNames []tools.Schema
	if err := json.Unmarshal(plain, &plainNames); err != nil {
		t.Fatal(err)
	}
	if len(plainNames) != len(names)-2 || !bytes.Equal(mustJSON(t, plainNames), mustJSON(t, names[:len(names)-2])) {
		t.Fatal("without the switch the list is not the old one")
	}
	bridge, err := d.BuildBridge(req)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{tools.ToolExitPlanMode, tools.ToolEnterPlanMode} {
		if _, ok := bridge.Registry.Get(name); ok {
			t.Fatalf("the bridge registry got %s", name)
		}
	}
}

// H5.1f acceptance 5, engine side: EnterPlanMode exists only where the
// session has a plan switch (the gateway's native main chat). Every other
// session - queued and room turns, sub-agents, the task runner, a direct
// /v1/harness turn, `amadeus chat` - is built without it: the tool is not in
// its list, a call of it is the unknown tool it is there (and asks like
// one), and no lock is made. A switch's turn without a person (a compaction,
// the gateway's own resume) has the tool, refusing, and no lock.
func TestEnterPlanModeOnlyWithAPerson(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	call := tools.Call{ID: "e", Name: tools.ToolEnterPlanMode, Input: json.RawMessage(`{"reason":"x"}`)}
	headless, err := d.Build(Request{SessionID: "q1", AgentID: "hera", WorkDir: t.TempDir(), ApprovalMode: agents.ApprovalModeAsk})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := headless.Registry.Get(tools.ToolEnterPlanMode); ok || headless.PlanLock != nil {
		t.Fatalf("headless session has EnterPlanMode or a lock (%v)", headless.PlanLock)
	}
	if res := headless.Registry.Dispatch(context.Background(), call); !res.IsError {
		t.Fatalf("headless call %+v", res)
	}
	if _, ask := headless.Gate.WouldAsk(call); !ask {
		t.Fatal("the headless gate let an unknown EnterPlanMode through")
	}

	nobody, err := d.Build(Request{SessionID: "c1", AgentID: "hera", WorkDir: t.TempDir(), PlanSwitch: true, ApprovalMode: agents.ApprovalModeFullAuto})
	if err != nil {
		t.Fatal(err)
	}
	if nobody.PlanLock != nil {
		t.Fatal("a lock without a person")
	}
	if _, ask := nobody.Gate.WouldAsk(call); ask {
		t.Fatal("the gate would ask about EnterPlanMode")
	}
	if res := nobody.Registry.Dispatch(context.Background(), call); !res.IsError || !strings.Contains(res.Output, "plan onaylayacak kullanıcı yok") {
		t.Fatalf("result %+v", res)
	}
}

// With a person, EnterPlanMode passes the gate without a card in every mode
// and closes the turn's lock; the hook hears the reason.
func TestEnterPlanModeClosesTheBuiltLock(t *testing.T) {
	for _, mode := range []agents.ApprovalMode{agents.ApprovalModeAsk, agents.ApprovalModeAutoRisky, agents.ApprovalModeFullAuto} {
		d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
		var reasons []string
		built, err := d.Build(Request{SessionID: "c1", AgentID: "hera", WorkDir: t.TempDir(), ApprovalMode: mode, PlanSwitch: true,
			PlanApprover: testPlanApprover, PlanOff: true, PlanEntered: func(_ context.Context, r string) error { reasons = append(reasons, r); return nil }})
		if err != nil {
			t.Fatal(err)
		}
		call := tools.Call{ID: "e", Name: tools.ToolEnterPlanMode, Input: json.RawMessage(`{"reason":"riskli"}`)}
		if _, ask := built.Gate.WouldAsk(call); ask {
			t.Fatalf("%s: the gate would ask", mode)
		}
		if res := built.Registry.Dispatch(context.Background(), call); res.IsError || !built.PlanLock.Locked() || len(reasons) != 1 || reasons[0] != "riskli" {
			t.Fatalf("%s: %+v locked=%v reasons=%v", mode, res, built.PlanLock.Locked(), reasons)
		}
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Out of plan mode the switch's ExitPlanMode passes the gate without a card
// (as on a plan turn) and refuses, pointing the model back to the task.
func TestExitPlanModeOutsidePlanRefusesWithoutACard(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	built, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir(), Questioner: testQuestioner, PlanSwitch: true})
	if err != nil {
		t.Fatal(err)
	}
	call := tools.Call{ID: "p", Name: tools.ToolExitPlanMode, Input: json.RawMessage(`{"plan":"x"}`)}
	if _, ask := built.Gate.WouldAsk(call); ask {
		t.Fatal("the gate would ask about ExitPlanMode")
	}
	res := built.Registry.Dispatch(context.Background(), call)
	if !res.IsError || !strings.Contains(res.Output, "plan modu bu turda kapalı") {
		t.Fatalf("result %+v", res)
	}
}

// The plan lock reads each call's tier (approval.CallTier), whose read is
// tools.IsReadOnly for every tool but Bash: the native registry's real tools
// say what the plan allows. Reads (and the plan tool) are open; writes,
// TaskStop and Memory are not, and Bash only for a read-only command.
func TestNativeToolsReadOnlyForPlanMode(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	built, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir(), Questioner: testQuestioner, PlanApprover: testPlanApprover})
	if err != nil {
		t.Fatal(err)
	}
	open := []string{tools.ToolRead, tools.ToolReadMediaFile, tools.ToolGrep, tools.ToolGlob, tools.ToolWebFetch, tools.ToolTodoWrite,
		tools.ToolMonitor, tools.ToolAskUserQuestion, tools.ToolExitPlanMode}
	closed := []string{tools.ToolWrite, tools.ToolEdit, tools.ToolBash, tools.ToolTaskStop, tools.ToolMemory}
	names := built.Registry.Names()
	for _, name := range append(slices.Clone(open), closed...) {
		tool, ok := built.Registry.Get(name)
		if !ok {
			if name == tools.ToolMemory || name == tools.ToolMonitor || name == tools.ToolTaskStop {
				continue // no memory store or job runner in these deps
			}
			t.Fatalf("%s not registered: %v", name, names)
		}
		if tools.IsReadOnly(tool) != slices.Contains(open, name) {
			t.Fatalf("%s read-only=%v", name, tools.IsReadOnly(tool))
		}
	}
}
