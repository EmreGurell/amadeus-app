package mcpapproval

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFileRecorderAppendsJSONLLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "audit.jsonl")
	r := NewFileRecorder(path)

	if err := r.Record(AuditEvent{Time: time.Now(), Phase: "begin", Alias: "ext_a"}); err != nil {
		t.Fatalf("Record (begin): %v", err)
	}
	if err := r.Record(AuditEvent{Time: time.Now(), Phase: "end", Alias: "ext_a", ResultClass: "ok"}); err != nil {
		t.Fatalf("Record (end): %v", err)
	}

	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open written file: %v", err)
	}
	defer f.Close()

	var phases []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var e AuditEvent
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatalf("line is not valid JSON: %v (%s)", err, sc.Text())
		}
		phases = append(phases, e.Phase)
	}
	if len(phases) != 2 || phases[0] != "begin" || phases[1] != "end" {
		t.Fatalf("phases = %v, want [begin end]", phases)
	}
}

func TestFileRecorderCreatesMissingParentDirectories(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a", "b", "c", "audit.jsonl")
	if err := NewFileRecorder(path).Record(AuditEvent{Phase: "begin"}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("file was not created: %v", err)
	}
}

func TestFileRecorderEmptyPathFailsRatherThanPanicking(t *testing.T) {
	if err := NewFileRecorder("").Record(AuditEvent{Phase: "begin"}); err == nil {
		t.Fatal("Record with an empty path succeeded, want an error")
	}
}
