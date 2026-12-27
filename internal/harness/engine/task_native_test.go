package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

// H2.9f, engine side: Request.Tasks puts the four Task tools where TodoWrite
// was, and TodoWrite goes; without it the list is what it was. Build only:
// the bridge keeps TodoWrite and gets no Task tool.

var taskNames = []string{tools.ToolTaskCreate, tools.ToolTaskGet, tools.ToolTaskList, tools.ToolTaskUpdate}

func schemaNames(list []tools.Schema) []string {
	out := make([]string, len(list))
	for i, s := range list {
		out[i] = s.Name
	}
	return out
}

func TestTaskToolsReplaceTodoWrite(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	store := goalStore(t)
	wd := t.TempDir()
	build := func(tasks *tools.TaskHost) []tools.Schema {
		built, err := d.Build(Request{SessionID: "chat-1", AgentID: "hera", WorkDir: wd, Questioner: testQuestioner, PlanSwitch: true,
			Goals: &tools.GoalHost{SessionID: "chat-1"}, Tasks: tasks})
		if err != nil {
			t.Fatal(err)
		}
		return built.Registry.Schemas()
	}
	off := build(nil)
	on := build(&tools.TaskHost{Store: store, BoardID: "chat-1"})
	again := build(&tools.TaskHost{Store: store, BoardID: "chat-1"})
	noStore := build(&tools.TaskHost{BoardID: "chat-1"})

	offNames, onNames := schemaNames(off), schemaNames(on)
	if !slices.Contains(offNames, tools.ToolTodoWrite) || slices.ContainsFunc(offNames, func(n string) bool { return slices.Contains(taskNames, n) }) {
		t.Fatalf("off: %v", offNames)
	}
	if slices.Contains(onNames, tools.ToolTodoWrite) {
		t.Fatalf("on: TodoWrite is still offered: %v", onNames)
	}
	// The four in TodoWrite's place, everything else as it was, byte for byte.
	at := slices.Index(offNames, tools.ToolTodoWrite)
	if got := onNames[at : at+4]; !slices.Equal(got, taskNames) {
		t.Fatalf("on: %v at TodoWrite's place %d", got, at)
	}
	want := append(append(slices.Clone(off[:at]), on[at:at+4]...), off[at+1:]...)
	if !bytes.Equal(mustJSON(t, want), mustJSON(t, on)) {
		t.Fatalf("on: the rest of the list changed\n got %v\nwant %v", onNames, schemaNames(want))
	}
	// The same list turn after turn, store or not (acceptance 2).
	if !bytes.Equal(mustJSON(t, on), mustJSON(t, again)) || !bytes.Equal(mustJSON(t, on), mustJSON(t, noStore)) {
		t.Fatal("the task tool list differs between builds")
	}
}

// The bridge gets no Task tool and keeps TodoWrite, whatever the request
// carries (acceptance 11); a session without Tasks keeps its gate: the Task
// tools are read-only there too, and simply not registered.
func TestTaskToolsNotOnTheBridge(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	store := goalStore(t)
	b, err := d.BuildBridge(Request{SessionID: "chat-1", AgentID: "hera", WorkDir: t.TempDir(), Questioner: testQuestioner,
		Tasks: &tools.TaskHost{Store: store, BoardID: "chat-1"}})
	if err != nil {
		t.Fatal(err)
	}
	names := b.Registry.Names()
	if !slices.Contains(names, tools.ToolTodoWrite) {
		t.Fatalf("bridge lost TodoWrite: %v", names)
	}
	for _, n := range taskNames {
		if _, ok := b.Registry.Get(n); ok {
			t.Fatalf("bridge has %s", n)
		}
	}
}

// Acceptance 8: in ask mode and under the plan lock the four run without a
// card, and their compaction note is the board's.
func TestTaskToolsPassTheGateAndThePlanLock(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	store := goalStore(t)
	built, err := d.Build(Request{SessionID: "chat-1", AgentID: "hera", WorkDir: t.TempDir(), ApprovalMode: agents.ApprovalModeAsk,
		PlanApprover: testPlanApprover, PlanSwitch: true, Tasks: &tools.TaskHost{Store: store, BoardID: "chat-1"}})
	if err != nil {
		t.Fatal(err)
	}
	if built.PlanLock == nil || !built.PlanLock.Locked() {
		t.Fatal("plan lock not on")
	}
	for _, n := range taskNames {
		if _, ask := built.Gate.WouldAsk(tools.Call{ID: "c", Name: n, Input: json.RawMessage(`{"taskId":"1"}`)}); ask {
			t.Fatalf("%s asks in ask mode", n)
		}
		tool, _ := built.Registry.Get(n)
		if tools.TierOf(tool) != tools.TierRead {
			t.Fatalf("%s is not read tier: the plan lock would refuse it", n)
		}
	}
	tool, _ := built.Registry.Get(tools.ToolTaskCreate)
	if res := tool.Execute(context.Background(), json.RawMessage(`{"subject":"Planla","description":""}`)); res.IsError {
		t.Fatal(res.Output)
	}
	if list, _ := store.BoardTasks(context.Background(), "chat-1"); len(list) != 1 {
		t.Fatalf("board = %+v", list)
	}
}
