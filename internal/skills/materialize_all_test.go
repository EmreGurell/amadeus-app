package skills

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMaterializeAllWritesEverySkill(t *testing.T) {
	table := New()
	if err := table.Add(Skill{ID: "s1", Name: "A", Type: "prompt", Source: "authored", Content: "a"}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := table.Add(Skill{ID: "s2", Name: "B", Type: "mcp", Connection: map[string]any{"transport": "stdio", "command": "npx"}}); err != nil {
		t.Fatalf("Add: %v", err)
	}

	base := t.TempDir()
	var logged []string
	MaterializeAll(context.Background(), table, base, func(format string, args ...any) {
		// The closing "N skills materialized in ..." summary is not a failure.
		if strings.Contains(format, "failed") {
			logged = append(logged, format)
		}
	})

	if _, err := os.Stat(filepath.Join(base, "s1", "SKILL.md")); err != nil {
		t.Fatalf("expected s1 materialized: %v", err)
	}
	if _, err := os.Stat(filepath.Join(base, "s2", "mcp-config.json")); err != nil {
		t.Fatalf("expected s2 materialized: %v", err)
	}
	if len(logged) != 0 {
		t.Fatalf("logged = %v, want no failures", logged)
	}
}

func TestMaterializeAllContinuesPastOneFailure(t *testing.T) {
	table := New()
	if err := table.Add(Skill{ID: "bad", Name: "Bad", Type: "prompt", Source: "github", RepoURL: t.TempDir()}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := table.Add(Skill{ID: "good", Name: "Good", Type: "prompt", Source: "authored", Content: "x"}); err != nil {
		t.Fatalf("Add: %v", err)
	}

	base := t.TempDir()
	failures := 0
	MaterializeAll(context.Background(), table, base, func(format string, args ...any) {
		// The closing "N skills materialized in ..." summary is not a failure.
		if strings.Contains(format, "failed") {
			failures++
		}
	})

	if failures != 1 {
		t.Fatalf("failures logged = %d, want 1 (only the bad skill)", failures)
	}
	if _, err := os.Stat(filepath.Join(base, "good", "SKILL.md")); err != nil {
		t.Fatalf("expected good skill still materialized despite bad's failure: %v", err)
	}
}
