package httpapi

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"amadeus/internal/harness/tools"
	"amadeus/internal/harness/workflow"
	"amadeus/internal/receipt"
)

// The test binary is the Workflow tool's child, as the gateway is.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == workflow.Command {
		os.Exit(workflow.ChildMain(os.Args[2:], os.Stdin, os.Stdout))
	}
	os.Exit(m.Run())
}

// H7.4b: what a script's search spends is the chat's, as an Explore's is: the
// worker's turn has a receipt line and counts in the room's usage.
func TestWorkflowExploreSpendIsCountedInTheChatsRoom(t *testing.T) {
	script := func(idx int, req fakeOllamaRequest) string {
		if role, _ := lastMessage(req); role == "tool" {
			return finalTurn("tamam")
		}
		return toolTurn("ReturnResult", exploreOKResult)
	}
	parent, child := &scriptedOllama{respond: script}, &scriptedOllama{respond: script}
	f, _ := startResultFixture(t, parent, child)
	f.deps.EnableExplore()
	dir := t.TempDir()
	f.deps.Engine.Receipts = receipt.NewWriter(dir)
	wd, err := tools.NewWorkdir(f.workDir)
	if err != nil {
		t.Fatal(err)
	}
	gate := f.deps.exploreGate()
	t.Cleanup(func() { gate.Shutdown(5 * time.Second) })
	explore := tools.NewExplore(tools.ExploreConfig{
		Store: f.deps.Engine.Room, Dispatcher: exploreDispatcher{events: f.deps.Events, deps: f.deps}, Control: f.deps,
		Accounts: f.deps.Engine.Accounts, Agents: f.deps.Engine.Agents, Gate: gate, Workdir: wd,
		AgentID: "pilot", SessionID: "s-pilot", TurnID: "turn-main", MaxTurns: 10, MaxCostUSD: 5,
		IdleGrace: 20 * time.Second,
	})
	wf := tools.NewWorkflow(tools.WorkflowConfig{
		Host: workflow.NewHost(), SessionID: "s-pilot", Explore: explore,
		Inner: func() (*tools.Registry, tools.WorkflowCheck, error) {
			return tools.NewRegistry(), func(context.Context, string, tools.Call) (tools.Result, bool) { return tools.Result{}, true }, nil
		},
	})
	input, _ := json.Marshal(map[string]string{"script": `return (await explore("where is a.go")).status`, "title": "deneme"})
	res := wf.Execute(context.Background(), input)
	if res.IsError || !strings.Contains(res.Output, `"result":"ok"`) || !strings.Contains(res.Output, `"explores":1`) {
		t.Fatalf("%s", res.Output)
	}
	gate.Wait()

	roomID := mustRoomID(t, f)
	usage, err := f.deps.Engine.Receipts.RoomUsage(roomID, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if usage.Total.InputTokens == 0 || usage.Total.OutputTokens == 0 || len(usage.BySession) != 1 {
		t.Fatalf("usage = %+v", usage)
	}
}
