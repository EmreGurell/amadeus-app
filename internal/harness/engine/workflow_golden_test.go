package engine

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// H7.4a acceptance 1: with -workflow off every tool list is byte for byte what
// it was before the switch existed. shared_tasks_golden covers the plain kinds;
// these cover a gateway that already has Explore on. They were written from the
// code as it was BEFORE H7.4a (delete the directory to write them again).

const workflowGoldenDir = "testdata/workflow_off_golden"

func TestWorkflowOffKeepsEverySchemaByteForByte(t *testing.T) {
	f := newSharedTasksFixture(t)
	exploreOn(f)
	for _, k := range sharedTasksKinds() {
		t.Run(k.name, func(t *testing.T) {
			got := f.schemasOf(t, k)
			path := filepath.Join(workflowGoldenDir, k.name+".json")
			want, err := os.ReadFile(path)
			if os.IsNotExist(err) {
				if err := os.MkdirAll(workflowGoldenDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, got, 0o644); err != nil {
					t.Fatal(err)
				}
				t.Fatal("altın dosya yoktu, yazıldı; testi yeniden çalıştır")
			}
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(want, got) {
				t.Fatalf("%s: tool schemas changed with -workflow off (%d bytes before, %d now)", k.name, len(want), len(got))
			}
		})
	}
}
