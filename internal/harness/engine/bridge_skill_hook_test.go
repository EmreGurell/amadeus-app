//go:build !windows

package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

// The bridge gate runs PreToolUse hooks on Skill as on any other tool.
func TestHookSeesBridgeSkillCall(t *testing.T) {
	agent := nativeAgent("hera", "ollama")
	agent.SkillIDs = []string{"memory-curation"}
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{agent})
	d.Skills = promptSkillTable(t)
	hookOn(t, d, "Skill")
	bridge, err := d.BuildBridge(Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	ok, res := bridge.Gate.Check(context.Background(), "s1",
		tools.Call{ID: "c", Name: tools.ToolSkill, Input: json.RawMessage(`{"skill":"Memory curation"}`)})
	if ok || !strings.Contains(res.Output, `Hook "guard"`) {
		t.Fatalf("Skill passed the hook: ok=%v %s", ok, res.Output)
	}
}
