package providers

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCatalogLiveBrandsAndComingSoon(t *testing.T) {
	if err := Err(); err != nil {
		t.Fatalf("catalog: %v", err)
	}
	claude, ok := Lookup("claude")
	if !ok || claude.Kind != KindCloudCLI || claude.ConfigEnv != "CLAUDE_CONFIG_DIR" {
		t.Fatalf("claude = %+v ok=%v", claude, ok)
	}
	if _, ok := Lookup("codex"); !ok || !RequiresLogin("codex") {
		t.Fatalf("codex lookup ok=%v requiresLogin=%v", ok, RequiresLogin("codex"))
	}
	ollama, ok := Lookup("ollama")
	if !ok || ollama.Kind != KindLocal || RequiresLogin("ollama") {
		t.Fatalf("ollama = %+v", ollama)
	}
	copilot, ok := Lookup("copilot")
	if !ok || copilot.Kind != KindComingSoon {
		t.Fatalf("copilot should be coming_soon, got %+v ok=%v", copilot, ok)
	}
	if _, ok := Lookup("not-a-brand"); ok {
		t.Fatal("unknown id must miss")
	}

	var live, soon int
	for _, p := range List() {
		switch p.Kind {
		case KindComingSoon:
			soon++
			if p.Command != "" || len(p.LoginArgs) != 0 {
				t.Fatalf("coming_soon %q must not carry a login command", p.ID)
			}
		case KindCloudCLI, KindLocal:
			live++
		}
	}
	if live != 4 {
		t.Fatalf("live providers = %d, want 4 (claude/codex/ollama/antigravity)", live)
	}
	if soon < 1 {
		t.Fatal("expected at least one coming_soon row")
	}
}

func TestNestCatalogCopyMatchesEmbed(t *testing.T) {
	nest := filepath.Join("..", "..", "apps", "dashboard", "backend", "src", "providers", "catalog.data.json")
	got, err := os.ReadFile(nest)
	if err != nil {
		t.Fatalf("read nest copy: %v", err)
	}
	if string(got) != string(catalogJSON) {
		t.Fatal("apps/dashboard/backend/src/providers/catalog.data.json drifted from internal/providers/catalog.json — copy the Go file")
	}
}
