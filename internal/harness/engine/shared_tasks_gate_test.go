package engine

import (
	"encoding/json"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

// H6.2d: on the bridge path, in an asking permission mode, the board tools of the
// main chat and of a worker (the claiming TaskUpdate too) open no approval card.
func TestBoardToolsOpenNoCardOnTheBridgeInAskMode(t *testing.T) {
	f := newSharedTasksFixture(t)
	sharedTasksOn(f)
	inputs := map[string]string{
		tools.ToolTaskCreate: `{"subject":"x","description":"y"}`,
		tools.ToolTaskGet:    `{"taskId":"1"}`,
		tools.ToolTaskList:   `{}`,
		tools.ToolTaskUpdate: `{"taskId":"1","status":"in_progress"}`,
	}
	for _, name := range []string{"bridge-main", "bridge-worker"} {
		k := kindNamed(t, name)
		req := k.req(f)
		req.ApprovalMode = agents.ApprovalModeAsk
		b, err := f.d.BuildBridge(req)
		if err != nil {
			t.Fatal(err)
		}
		seen := 0
		for tool, in := range inputs {
			if _, ok := b.Registry.Get(tool); !ok {
				continue
			}
			seen++
			if _, ask := b.Gate.WouldAsk(tools.Call{ID: "c", Name: tool, Input: json.RawMessage(in)}); ask {
				t.Errorf("%s: %s opens a card in ask mode", name, tool)
			}
		}
		want := map[string]int{"bridge-main": 4, "bridge-worker": 3}[name]
		if seen != want {
			t.Errorf("%s: %d board tools on the bridge, want %d", name, seen, want)
		}
	}
}
