package skills

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// requireCodex skips the test if the codex CLI isn't on PATH - unlike git,
// codex is a specific project dependency (not a universal dev tool), so
// tests degrade gracefully instead of failing on a machine without it.
func requireCodex(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("codex"); err != nil {
		t.Skip("codex CLI not on PATH - skipping (see requireCodex)")
	}
}

// isolatedCodexHome returns a fresh temp dir for CODEX_HOME - every test
// gets its own account-scoped sandbox, exactly like a real accounts.yaml
// entry's ConfigPath, and never touches the developer's real ~/.codex.
func isolatedCodexHome(t *testing.T) string {
	t.Helper()
	return t.TempDir()
}

// makeCodexTestMarketplace builds a real, minimal, single-plugin codex
// marketplace on disk - the exact schema verified live against codex
// v0.147.0 (2026-08-23): a repo-root .agents/plugins/marketplace.json
// declaring the marketplace's own name (codex derives the name from here,
// Amadeus cannot dictate it) plus one plugins/<name>/.codex-plugin/
// plugin.json. pluginName becomes both the marketplace's declared name and
// the plugin's name, for a predictable "<pluginName>@<pluginName>" id in
// tests.
func makeCodexTestMarketplace(t *testing.T, pluginName string) (repoDir string) {
	t.Helper()
	dir := t.TempDir()

	mustMkdirAll(t, filepath.Join(dir, ".agents", "plugins"))
	mustMkdirAll(t, filepath.Join(dir, "plugins", pluginName, ".codex-plugin"))
	mustMkdirAll(t, filepath.Join(dir, "plugins", pluginName, "skills", pluginName+"-skill"))

	manifest := map[string]any{
		"name": pluginName,
		"plugins": []map[string]any{
			{
				"name":   pluginName,
				"source": map[string]any{"source": "local", "path": "./plugins/" + pluginName},
			},
		},
	}
	mustWriteJSON(t, filepath.Join(dir, ".agents", "plugins", "marketplace.json"), manifest)

	pluginManifest := map[string]any{
		"name":        pluginName,
		"version":     "0.0.1",
		"description": "test plugin",
		"skills":      "./skills/",
	}
	mustWriteJSON(t, filepath.Join(dir, "plugins", pluginName, ".codex-plugin", "plugin.json"), pluginManifest)

	mustWriteFile(t,
		filepath.Join(dir, "plugins", pluginName, "skills", pluginName+"-skill", "SKILL.md"),
		"# "+pluginName+"-skill\nSKILL_E2E_MARKER_"+pluginName,
	)

	return dir
}

func mustMkdirAll(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
}

func mustWriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func mustWriteJSON(t *testing.T, path string, v any) {
	t.Helper()
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatalf("marshal %s: %v", path, err)
	}
	mustWriteFile(t, path, string(data))
}

func TestInstallRemoveCodexPluginRealCLI(t *testing.T) {
	requireCodex(t)
	repoDir := makeCodexTestMarketplace(t, "amadeushello")
	codexHome := isolatedCodexHome(t)

	skill := Skill{ID: "s1", Name: "Amadeus Hello", Type: "prompt", Source: "github", RepoURL: repoDir}

	pluginID, err := InstallCodexPlugin(context.Background(), "CODEX_HOME", codexHome, skill)
	if err != nil {
		t.Fatalf("InstallCodexPlugin: %v", err)
	}
	if pluginID != "amadeushello@amadeushello" {
		t.Fatalf("pluginID = %q, want amadeushello@amadeushello", pluginID)
	}

	// The plugin must actually be installed, scoped to this isolated
	// CODEX_HOME (not the developer's real ~/.codex).
	out, err := runCodex(context.Background(), codexEnv("CODEX_HOME", codexHome), "plugin", "list", "--json")
	if err != nil {
		t.Fatalf("plugin list after install: %v", err)
	}
	ids, err := parsePluginIDs(out)
	if err != nil {
		t.Fatalf("parsePluginIDs: %v", err)
	}
	if !contains(ids, pluginID) {
		t.Fatalf("plugin list after install = %v, want it to contain %q", ids, pluginID)
	}

	if err := RemoveCodexPlugin(context.Background(), "CODEX_HOME", codexHome, pluginID); err != nil {
		t.Fatalf("RemoveCodexPlugin: %v", err)
	}

	// Both the plugin AND its marketplace must be gone after removal.
	out, err = runCodex(context.Background(), codexEnv("CODEX_HOME", codexHome), "plugin", "list", "--json")
	if err != nil {
		t.Fatalf("plugin list after remove: %v", err)
	}
	ids, _ = parsePluginIDs(out)
	if contains(ids, pluginID) {
		t.Fatalf("plugin list after remove = %v, want %q gone", ids, pluginID)
	}

	mpOut, err := runCodex(context.Background(), codexEnv("CODEX_HOME", codexHome), "plugin", "marketplace", "list", "--json")
	if err != nil {
		t.Fatalf("marketplace list after remove: %v", err)
	}
	var mp struct {
		Marketplaces []struct {
			Name string `json:"name"`
		} `json:"marketplaces"`
	}
	if err := json.Unmarshal(mpOut, &mp); err != nil {
		t.Fatalf("unmarshal marketplace list: %v", err)
	}
	for _, m := range mp.Marketplaces {
		if m.Name == "amadeushello" {
			t.Fatalf("marketplace %q still registered after RemoveCodexPlugin", m.Name)
		}
	}
}

func TestProvisionCodexAuthoredSkill(t *testing.T) {
	base := t.TempDir()
	codexHome := t.TempDir()
	skill := Skill{
		ID: "evidence-research-123abc", Name: "Evidence Research",
		Description: "Use for evidence-backed research.", Type: "prompt", Source: "authored",
		Content: "Check dates and cite primary sources.",
	}
	if _, err := Materialize(context.Background(), skill, base); err != nil {
		t.Fatalf("Materialize: %v", err)
	}

	name, err := ProvisionCodexAuthoredSkill(codexHome, base, skill)
	if err != nil {
		t.Fatalf("ProvisionCodexAuthoredSkill: %v", err)
	}
	if name != "evidence-research" {
		t.Fatalf("ProvisionCodexAuthoredSkill name = %q, want evidence-research (the directory it wrote)", name)
	}
	content, err := os.ReadFile(filepath.Join(codexHome, "skills", "evidence-research", "SKILL.md"))
	if err != nil {
		t.Fatalf("read provisioned skill: %v", err)
	}
	if !strings.Contains(string(content), "name: evidence-research") || !strings.Contains(string(content), "cite primary sources") {
		t.Fatalf("provisioned skill = %q, want canonical document", content)
	}
}

func TestInstallCodexPluginRejectsMultiPluginRepo(t *testing.T) {
	requireCodex(t)
	dir := t.TempDir()
	mustMkdirAll(t, filepath.Join(dir, ".agents", "plugins"))
	mustMkdirAll(t, filepath.Join(dir, "plugins", "one", ".codex-plugin"))
	mustMkdirAll(t, filepath.Join(dir, "plugins", "two", ".codex-plugin"))

	mustWriteJSON(t, filepath.Join(dir, ".agents", "plugins", "marketplace.json"), map[string]any{
		"name": "multi-test",
		"plugins": []map[string]any{
			{"name": "one", "source": map[string]any{"source": "local", "path": "./plugins/one"}},
			{"name": "two", "source": map[string]any{"source": "local", "path": "./plugins/two"}},
		},
	})
	mustWriteJSON(t, filepath.Join(dir, "plugins", "one", ".codex-plugin", "plugin.json"), map[string]any{"name": "one", "version": "0.0.1"})
	mustWriteJSON(t, filepath.Join(dir, "plugins", "two", ".codex-plugin", "plugin.json"), map[string]any{"name": "two", "version": "0.0.1"})

	codexHome := isolatedCodexHome(t)
	skill := Skill{ID: "s2", Name: "Multi", Type: "prompt", Source: "github", RepoURL: dir}

	_, err := InstallCodexPlugin(context.Background(), "CODEX_HOME", codexHome, skill)
	if err == nil {
		t.Fatal("InstallCodexPlugin(multi-plugin repo) = nil error, want error (v1 supports single-plugin repos only)")
	}

	// The marketplace must have been cleaned up, not left dangling, after
	// the "wrong plugin count" rejection.
	mpOut, mpErr := runCodex(context.Background(), codexEnv("CODEX_HOME", codexHome), "plugin", "marketplace", "list", "--json")
	if mpErr != nil {
		t.Fatalf("marketplace list after rejected install: %v", mpErr)
	}
	var mp struct {
		Marketplaces []struct {
			Name string `json:"name"`
		} `json:"marketplaces"`
	}
	_ = json.Unmarshal(mpOut, &mp)
	for _, m := range mp.Marketplaces {
		if m.Name == "multi-test" {
			t.Fatal("marketplace left dangling after a rejected multi-plugin install")
		}
	}
}

func TestInstallCodexPluginInvalidRepo(t *testing.T) {
	requireCodex(t)
	codexHome := isolatedCodexHome(t)
	skill := Skill{ID: "s3", Name: "Bad", Type: "prompt", Source: "github", RepoURL: t.TempDir()}

	_, err := InstallCodexPlugin(context.Background(), "CODEX_HOME", codexHome, skill)
	if err == nil {
		t.Fatal("InstallCodexPlugin(invalid manifest) = nil error, want error")
	}
}

func TestMarketplaceFromPluginID(t *testing.T) {
	cases := map[string]string{
		"hello@amadeus-test": "amadeus-test",
		"hello":              "",
		"":                   "",
		"a@b@c":              "b@c",
	}
	for in, want := range cases {
		if got := marketplaceFromPluginID(in); got != want {
			t.Fatalf("marketplaceFromPluginID(%q) = %q, want %q", in, got, want)
		}
	}
}

func contains(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}
