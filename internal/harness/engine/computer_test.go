package engine

import (
	"slices"
	"testing"

	"amadeus/internal/computer"
	"amadeus/internal/harness/tools"
)

// H9.1g: a main chat of a bot the person chose, and nobody else.
func TestComputerOnlyForChosenBots(t *testing.T) {
	f := newSharedTasksFixture(t)
	s := computer.New(computer.Config{Dir: t.TempDir()})
	t.Cleanup(s.Close)
	f.d.Computer = &ComputerDeps{Service: s, Dir: t.TempDir()}
	has := func(names []string) bool {
		return slices.Contains(names, tools.ToolComputer) || slices.Contains(names, tools.ToolComputerAct)
	}
	for _, k := range sharedTasksKinds() {
		if has(namesOf(f.registryOf(t, k))) {
			t.Fatal(k.name, "has the computer with no bot chosen")
		}
	}
	for _, k := range sharedTasksKinds() {
		req := k.req(f)
		if req.AgentID != "" {
			if err := s.AllowAgent(req.AgentID, true); err != nil {
				t.Fatal(err)
			}
		}
		names := namesOf(f.registryOf(t, k))
		want := k.name == "native-main" || k.name == "native-main-task-tools" || k.name == "bridge-main"
		if slices.Contains(names, tools.ToolComputer) != want || slices.Contains(names, tools.ToolComputerAct) != want {
			t.Fatalf("%s: %v, want %v", k.name, names, want)
		}
	}
	// As a main chat's sub-agent (H9.1j), by the gateway's word for it; a
	// search worker not even then.
	for _, name := range []string{"native-worker", "bridge-worker"} {
		k := kindNamed(t, name)
		plain := k.req
		k.req = func(f *sharedTasksFixture) Request { r := plain(f); r.SubagentOf = "chat-1"; return r }
		if names := namesOf(f.registryOf(t, k)); !slices.Contains(names, tools.ToolComputer) || !slices.Contains(names, tools.ToolComputerAct) {
			t.Fatalf("%s: no computer for a chosen sub-agent: %v", name, names)
		}
	}
	worker := f.seatWorker(t, "explore-aaaa111111")
	worker.SubagentOf = "chat-1"
	_ = s.AllowAgent(worker.AgentID, true)
	if stripExploreRequest(worker).SubagentOf != "" {
		t.Fatal("a search worker keeps it")
	}
	req := kindNamed(t, "bridge-main").req(f)
	req.PlanMode = true
	b, err := f.d.BuildBridge(req)
	if err != nil {
		t.Fatal(err)
	}
	if names := b.Registry.Names(); !slices.Contains(names, tools.ToolComputer) || slices.Contains(names, tools.ToolComputerAct) {
		t.Fatal("plan mode:", names)
	}
}
