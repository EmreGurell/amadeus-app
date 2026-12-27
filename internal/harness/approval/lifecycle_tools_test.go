package approval

import (
	"encoding/json"
	"testing"

	"amadeus/internal/harness/tools"
)

// H6.1b+c: ListAgents only looks; InterruptAgent, CloseAgent and ResumeAgent
// change what runs and ask exactly like CloseRoom and InviteAgent do.
func TestLifecycleToolsApprovalClasses(t *testing.T) {
	input := json.RawMessage(`{"room_id":"rm-1","agent_id":"w1"}`)
	if req := Classify(tools.Call{Name: tools.ToolListAgents, Input: json.RawMessage(`{}`)}); req.NeedsApproval() {
		t.Fatalf("ListAgents asked: %+v", req)
	}
	closeRoom := Classify(tools.Call{Name: tools.ToolCloseRoom, Input: json.RawMessage(`{"summary":"x"}`)})
	if !closeRoom.NeedsApproval() {
		t.Fatalf("CloseRoom no longer asks, so there is nothing to match: %+v", closeRoom)
	}
	for _, name := range []string{tools.ToolInterruptAgent, tools.ToolCloseAgent, tools.ToolResumeAgent} {
		req := Classify(tools.Call{Name: name, Input: input})
		if !req.NeedsApproval() || req.Risk != closeRoom.Risk {
			t.Errorf("%s: risk %q (asks %v), want CloseRoom's %q", name, req.Risk, req.NeedsApproval(), closeRoom.Risk)
		}
		if len(req.Signatures) != 1 || req.Signatures[0] != name+":*" {
			t.Errorf("%s signatures = %v, want [%s:*]", name, req.Signatures, name)
		}
	}
}
