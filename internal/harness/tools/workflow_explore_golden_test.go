package tools

import (
	"bytes"
	"os"
	"testing"
)

const workflowNoExploreGolden = "testdata/workflow_schema_no_explore.golden.json"

// H7.4b: with no Explore, Workflow's schema and description are byte for byte
// what H7.4a shipped (the golden was written from that code; delete the file to
// write it again).
func TestWorkflowWithoutExploreSchemaIsTheGolden(t *testing.T) {
	got := goldenSchemaJSON(t, NewWorkflow(WorkflowConfig{}).Schema())
	want, err := os.ReadFile(workflowNoExploreGolden)
	if os.IsNotExist(err) {
		if err := os.WriteFile(workflowNoExploreGolden, got, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Fatal("altın dosya yoktu, yazıldı; testi yeniden çalıştır")
	}
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(want, got) {
		t.Fatalf("Workflow schema changed without Explore:\n%s", got)
	}
}
