package approval

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/harness/sandbox"
)

func sandboxAuditRecords(t *testing.T, path string) []Record {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("audit file: %v", err)
	}
	var out []Record
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var r Record
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("audit line %q: %v", line, err)
		}
		out = append(out, r)
	}
	return out
}

// Every Bash command's audit line says whether the cage was on, off or
// unavailable (H5.2b). Only the state, never any content of the command.
func TestAuditLineOfABashCommandNamesTheSandboxState(t *testing.T) {
	t.Cleanup(func() { sandbox.Configure(sandbox.Config{}) })
	for _, tc := range []struct {
		name  string
		cfg   sandbox.Config
		probe func() (bool, string)
		want  string
	}{
		{"off", sandbox.Config{Mode: sandbox.Off}, func() (bool, string) { return true, "" }, ""}, // off: no field, the line is what it always was
		{"on", sandbox.Config{Mode: sandbox.Auto}, func() (bool, string) { return true, "" }, "on"},
		{"auto unavailable", sandbox.Config{Mode: sandbox.Auto}, func() (bool, string) { return false, "no cage" }, "unavailable"},
		{"strict unavailable", sandbox.Config{Mode: sandbox.Strict}, func() (bool, string) { return false, "no cage" }, "unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			restore := sandbox.SetProbeForTest(tc.probe)
			defer restore()
			sandbox.Configure(tc.cfg)
			auditPath := filepath.Join(t.TempDir(), "approvals.jsonl")
			g := NewGate(&recordingAsker{decision: DecisionOnce}, WithAudit(auditPath))
			g.Check(context.Background(), "s1", bashCall(t, "go test ./..."))
			lines := sandboxAuditRecords(t, auditPath)
			if len(lines) != 1 || lines[0].Sandbox != tc.want {
				t.Fatalf("audit = %+v, want sandbox %q", lines, tc.want)
			}
		})
	}
}

func TestAuditLineWithTheSandboxOffHasNoSandboxField(t *testing.T) {
	sandbox.Configure(sandbox.Config{})
	auditPath := filepath.Join(t.TempDir(), "approvals.jsonl")
	g := NewGate(&recordingAsker{decision: DecisionOnce}, WithAudit(auditPath))
	g.Check(context.Background(), "s1", bashCall(t, "go test ./..."))
	data, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "sandbox") {
		t.Fatalf("off must leave the audit line unchanged: %s", data)
	}
}

func TestAuditLineOfOtherToolsHasNoSandboxField(t *testing.T) {
	defer sandbox.SetProbeForTest(func() (bool, string) { return true, "" })()
	t.Cleanup(func() { sandbox.Configure(sandbox.Config{}) })
	sandbox.Configure(sandbox.Config{Mode: sandbox.Strict})
	auditPath := filepath.Join(t.TempDir(), "approvals.jsonl")
	g := NewGate(&recordingAsker{decision: DecisionOnce}, WithAudit(auditPath))
	g.Check(context.Background(), "s1", call(t, "Write", map[string]any{"path": "x", "content": "y"}))
	data, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "sandbox") {
		t.Fatalf("a non-Bash audit line mentions the sandbox: %s", data)
	}
}
