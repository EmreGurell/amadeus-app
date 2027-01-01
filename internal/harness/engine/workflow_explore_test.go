package engine

import (
	"strings"
	"testing"

	"amadeus/internal/harness/tools"
)

// H7.4b: Workflow speaks of explore() only where the chat has Explore.
func TestWorkflowDescribesExploreOnlyWithExplore(t *testing.T) {
	k := kindNamed(t, "native-main")

	without := newSharedTasksFixture(t)
	workflowOn(without)
	plain := schemaOf(t, without.registryOf(t, k), tools.ToolWorkflow)
	// agent() (H7.4c) comes last, in both.
	plain.Description, _, _ = strings.Cut(plain.Description, "\nAyrıca await agent(")
	if strings.Contains(plain.Description, "explore(") {
		t.Fatalf("Explore kapalıyken açıklamada explore: %s", plain.Description)
	}

	with := newSharedTasksFixture(t)
	exploreOn(with)
	workflowOn(with)
	for _, kind := range []string{"native-main", "bridge-main"} {
		got := schemaOf(t, with.registryOf(t, kindNamed(t, kind)), tools.ToolWorkflow)
		extra, ok := strings.CutPrefix(got.Description, plain.Description)
		if !ok || !strings.Contains(extra, "await explore(") || !strings.Contains(extra, `split("\n")`) {
			t.Fatalf("%s: %s", kind, got.Description)
		}
		if string(got.Parameters) != string(plain.Parameters) {
			t.Fatalf("%s: parametreler değişti", kind)
		}
	}
}
