package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
)

type stubExternal struct{ name string }

func (s stubExternal) Name() string { return s.name }
func (s stubExternal) Schema() tools.Schema {
	return tools.Schema{Name: s.name, Description: "dış", Parameters: json.RawMessage(`{"type":"object","properties":{}}`)}
}
func (s stubExternal) Execute(context.Context, json.RawMessage) tools.Result { return tools.Ok("ok") }

// H3.6h: an ExternalTools slot changes nothing until it is filled: the tool
// list is byte for byte the one without a slot, and the gate classifies as
// before. Install adds the tools last (after ExitPlanMode), in the order
// given, skips a taken name, and the slot answers at the gate only for what
// it installed.
func TestExternalToolsSlot(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	wd := t.TempDir()
	build := func(slot *ExternalTools, plan bool) Built {
		req := Request{SessionID: "s1", AgentID: "hera", WorkDir: wd, Questioner: testQuestioner, ExternalTools: slot}
		if plan {
			req.PlanApprover = testPlanApprover
		}
		built, err := d.Build(req)
		if err != nil {
			t.Fatal(err)
		}
		return built
	}
	without, _ := json.Marshal(build(nil, false).Registry.Schemas())
	empty := &ExternalTools{}
	emptyBuilt := build(empty, false)
	if _, err := empty.Install(nil, nil); err != nil {
		t.Fatal(err)
	}
	with, _ := json.Marshal(emptyBuilt.Registry.Schemas())
	if !bytes.Equal(without, with) {
		t.Fatal("an empty slot changed the tool list")
	}

	slot := &ExternalTools{}
	if _, err := slot.Install(nil, nil); err == nil {
		t.Fatal("Install before Build succeeded")
	}
	built := build(slot, true)
	classifier := approval.ExternalClassifierFunc(func(call tools.Call) (approval.Request, bool) {
		return approval.Request{Tool: call.Name, Risk: approval.RiskExternal, Summary: "dış"}, true
	})
	skipped, err := slot.Install(classifier, []tools.Tool{stubExternal{"ext_b"}, stubExternal{"ext_a"}, stubExternal{tools.ToolBash}, stubExternal{"ext_b"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(skipped) != 2 || skipped[0] != tools.ToolBash || skipped[1] != "ext_b" {
		t.Fatalf("skipped %v", skipped)
	}
	names := built.Registry.Names()
	if got := names[len(names)-3:]; got[0] != tools.ToolExitPlanMode || got[1] != "ext_b" || got[2] != "ext_a" {
		t.Fatalf("tail %v", got)
	}
	if _, err := slot.Install(classifier, nil); err == nil {
		t.Fatal("a second Install succeeded")
	}
	if req, ok := slot.ClassifyExternal(tools.Call{Name: "ext_a"}); !ok || req.Summary != "dış" {
		t.Fatalf("installed tool classified as %+v %v", req, ok)
	}
	if _, ok := slot.ClassifyExternal(tools.Call{Name: tools.ToolBash}); ok {
		t.Fatal("the slot answered for a native tool")
	}
	// The gate asks for the external tool through the slot.
	if req, ask := built.Gate.WouldAsk(tools.Call{Name: "ext_a", Input: json.RawMessage(`{}`)}); !ask || !req.External {
		t.Fatalf("gate: %+v ask=%v", req, ask)
	}
}
