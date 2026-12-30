package skills

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// makeGitRepo builds a real, throwaway local git repo and returns its path
// plus the SHA of its single commit - materialize's cloneAtRef is exercised
// against real git behavior, not mocked (matching the dashboard-backend's
// skill-import.service.spec.ts fixture approach for the same heuristic).
func makeGitRepo(t *testing.T, files map[string]string) (dir, sha string) {
	t.Helper()
	dir = t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
	}
	run("init", "--quiet")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test")
	for rel, content := range files {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", full, err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", full, err)
		}
	}
	run("add", "-A")
	run("commit", "--quiet", "-m", "init")

	out, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatalf("rev-parse HEAD: %v", err)
	}
	sha = string(out)
	sha = sha[:len(sha)-1] // trim trailing newline
	return dir, sha
}

func TestMaterializePromptAuthored(t *testing.T) {
	base := t.TempDir()
	skill := Skill{ID: "s1", Name: "Hello Skill", Description: "Use for hello tasks.", Type: "prompt", Source: "authored", Content: "SKILL_E2E_MARKER"}

	dir, err := Materialize(context.Background(), skill, base)
	if err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	if dir != filepath.Join(base, "s1") {
		t.Fatalf("Materialize dir = %s, want %s", dir, filepath.Join(base, "s1"))
	}

	content, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if err != nil {
		t.Fatalf("read SKILL.md: %v", err)
	}
	if !strings.Contains(string(content), "name: hello-skill") || !strings.Contains(string(content), "SKILL_E2E_MARKER") {
		t.Fatalf("SKILL.md content = %q, want canonical frontmatter and body", content)
	}
	nested, err := os.ReadFile(filepath.Join(dir, "skills", "hello-skill", "SKILL.md"))
	if err != nil || string(nested) != string(content) {
		t.Fatalf("nested Claude skill = %q, %v; want canonical document", nested, err)
	}
	manifest, err := os.ReadFile(filepath.Join(dir, ".claude-plugin", "plugin.json"))
	if err != nil || !strings.Contains(string(manifest), `"name": "hello-skill"`) {
		t.Fatalf("Claude manifest = %q, %v; want hello-skill", manifest, err)
	}
}

func TestMaterializePromptPreservesValidCanonicalDocument(t *testing.T) {
	base := t.TempDir()
	document := "---\nname: evidence-research\ndescription: Use for cited research.\n---\n\n# Evidence Research\n\nBody\n"
	skill := Skill{ID: "s9", Name: "Evidence Research", Description: "Use for cited research.", Type: "prompt", Source: "authored", Content: document}

	dir, err := Materialize(context.Background(), skill, base)
	if err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if err != nil || string(got) != document {
		t.Fatalf("SKILL.md = %q, %v; want canonical document preserved", got, err)
	}
}

func TestMaterializePromptRejectsMalformedFrontmatter(t *testing.T) {
	base := t.TempDir()
	skill := Skill{ID: "s10", Name: "Bad", Type: "prompt", Source: "authored", Content: "---\nname: Bad Name\n---\nbody"}

	if _, err := Materialize(context.Background(), skill, base); err == nil {
		t.Fatal("Materialize malformed frontmatter = nil error, want error")
	}
}

func TestMaterializedAuthoredSkillValidatesAsClaudePlugin(t *testing.T) {
	if _, err := exec.LookPath("claude"); err != nil {
		t.Skip("claude CLI not on PATH")
	}
	base := t.TempDir()
	skill := Skill{
		ID: "release-123abc", Name: "Release", Description: "Use for release workflows.",
		Type: "prompt", Source: "authored", Content: "Verify the target before release.",
	}
	dir, err := Materialize(context.Background(), skill, base)
	if err != nil {
		t.Fatalf("Materialize: %v", err)
	}

	cmd := exec.Command("claude", "plugin", "validate", dir)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("claude plugin validate: %v\n%s", err, output)
	}
}

func TestMaterializePromptGithubPinnedRef(t *testing.T) {
	repo, sha := makeGitRepo(t, map[string]string{"SKILL.md": "# from repo\nSKILL_E2E_MARKER_repo"})

	base := t.TempDir()
	skill := Skill{ID: "s2", Name: "X", Type: "prompt", Source: "github", RepoURL: repo, Ref: sha}

	dir, err := Materialize(context.Background(), skill, base)
	if err != nil {
		t.Fatalf("Materialize: %v", err)
	}

	content, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if err != nil {
		t.Fatalf("read cloned SKILL.md: %v", err)
	}
	if string(content) != "# from repo\nSKILL_E2E_MARKER_repo" {
		t.Fatalf("cloned SKILL.md content = %q", content)
	}

	// Cloned working tree's HEAD must actually be pinned to the resolved SHA,
	// not just "whatever the default branch currently is".
	out, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatalf("rev-parse HEAD in materialized dir: %v", err)
	}
	if got := string(out[:len(out)-1]); got != sha {
		t.Fatalf("materialized HEAD = %s, want pinned ref %s", got, sha)
	}
}

func TestMaterializePromptGithubNoRefFallsBackToDefaultBranch(t *testing.T) {
	repo, _ := makeGitRepo(t, map[string]string{"SKILL.md": "# default branch"})

	base := t.TempDir()
	skill := Skill{ID: "s3", Name: "X", Type: "prompt", Source: "github", RepoURL: repo}

	dir, err := Materialize(context.Background(), skill, base)
	if err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "SKILL.md")); err != nil {
		t.Fatalf("expected SKILL.md after clone: %v", err)
	}
}

// TestMaterializePromptGithubWithContentSkipsCloneWritesContentDirectly
// covers a real gap found dogfooding (2026-08-23): a github repo that
// bundles many skills nested deep (e.g. skills/<name>/SKILL.md, not a bare
// root SKILL.md) - the dashboard-backend's detect() flow already resolved
// ONE skill's text into skill.Content, and --plugin-dir needs that text at
// the materialized dir's ROOT, not buried in a full clone's subdirectory.
func TestMaterializePromptGithubWithContentSkipsCloneWritesContentDirectly(t *testing.T) {
	base := t.TempDir()
	skill := Skill{
		ID: "s8", Name: "X", Type: "prompt", Source: "github",
		RepoURL: "https://example.com/definitely/not/a/real/repo.git", // never cloned - Content wins
		Content: "# resolved from a nested skills/accessibility/SKILL.md\nSKILL_E2E_MARKER_nested",
	}

	dir, err := Materialize(context.Background(), skill, base)
	if err != nil {
		t.Fatalf("Materialize: %v", err)
	}

	content, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if err != nil {
		t.Fatalf("read SKILL.md: %v", err)
	}
	if !strings.Contains(string(content), "SKILL_E2E_MARKER_nested") || !strings.Contains(string(content), "name: x") {
		t.Fatalf("SKILL.md content = %q, want canonicalized resolved content", content)
	}
}

func TestMaterializeMCP(t *testing.T) {
	base := t.TempDir()
	skill := Skill{
		ID:   "s4",
		Name: "MCP Tool",
		Type: "mcp",
		Connection: map[string]any{
			"transport": "stdio",
			"command":   "npx",
			"args":      []any{"-y", "x"},
		},
	}

	dir, err := Materialize(context.Background(), skill, base)
	if err != nil {
		t.Fatalf("Materialize: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(dir, "mcp-config.json"))
	if err != nil {
		t.Fatalf("read mcp-config.json: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal mcp-config.json: %v", err)
	}
	servers, ok := decoded["mcpServers"].(map[string]any)
	if !ok {
		t.Fatalf("mcpServers missing/wrong type: %+v", decoded)
	}
	if _, ok := servers["s4"]; !ok {
		t.Fatalf("mcpServers missing entry for skill id, got %+v", servers)
	}
}

// Claude Code drops an address-based server it cannot read without a word:
// "transport" and "bearer_token_env" mean nothing to it.
func TestMaterializeMCPWritesAnHTTPServerInClaudesWords(t *testing.T) {
	base := t.TempDir()
	read := func(conn map[string]any) any {
		t.Helper()
		dir, err := Materialize(context.Background(), Skill{ID: "s5", Type: "mcp", Connection: conn}, base)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(dir, "mcp-config.json"))
		if err != nil {
			t.Fatal(err)
		}
		var decoded struct {
			Servers map[string]any `json:"mcpServers"`
		}
		if err := json.Unmarshal(data, &decoded); err != nil {
			t.Fatal(err)
		}
		return decoded.Servers["s5"]
	}
	conn := map[string]any{"transport": "http", "url": "https://mcp.example/mcp", "bearer_token_env": "key", "oauth": "signed_in"}
	want := map[string]any{"type": "http", "url": "https://mcp.example/mcp", "headers": map[string]any{"Authorization": "Bearer key"}}
	if got := read(conn); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	delete(conn, "bearer_token_env")
	delete(want, "headers")
	if got := read(conn); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestWriteAgentMCPConfigInjectsScopesWithoutChangingSharedConfig(t *testing.T) {
	base := t.TempDir()
	skill := Skill{
		ID: "vault-reader", Name: "Vault Reader", Type: "mcp", Tags: []string{"vault-scoped"},
		Connection: map[string]any{
			"transport": "stdio", "command": "python", "observe_tool": "list_notes",
			"env": map[string]any{"EXISTING": "preserved"},
		},
	}
	if _, err := Materialize(context.Background(), skill, base); err != nil {
		t.Fatalf("Materialize: %v", err)
	}

	path, err := WriteAgentMCPConfig(skill, base, "../hera", []string{"Daily", "Projects"})
	if err != nil {
		t.Fatalf("WriteAgentMCPConfig: %v", err)
	}
	if filepath.Dir(path) != MaterializedDir(base, skill.ID) || strings.Contains(filepath.Base(path), "../") {
		t.Fatalf("agent config path = %q, want a safe file under the skill directory", path)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat agent config: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("agent config permissions = %o, want 600", info.Mode().Perm())
	}
	decodeEnv := func(configPath string) map[string]any {
		t.Helper()
		data, err := os.ReadFile(configPath)
		if err != nil {
			t.Fatalf("read config %s: %v", configPath, err)
		}
		var config struct {
			MCPServers map[string]map[string]any `json:"mcpServers"`
		}
		if err := json.Unmarshal(data, &config); err != nil {
			t.Fatalf("decode config %s: %v", configPath, err)
		}
		env, ok := config.MCPServers[skill.ID]["env"].(map[string]any)
		if !ok {
			t.Fatalf("server env = %#v, want object", config.MCPServers[skill.ID]["env"])
		}
		return env
	}
	if env := decodeEnv(path); env["OBSIDIAN_ALLOWED_DIRS"] != "Daily,Projects" || env["EXISTING"] != "preserved" {
		t.Fatalf("agent env = %#v, want scopes and existing value", env)
	}

	shared, err := os.ReadFile(MaterializedMCPConfigPath(base, skill.ID))
	if err != nil {
		t.Fatalf("read shared config: %v", err)
	}
	if strings.Contains(string(shared), "OBSIDIAN_ALLOWED_DIRS") || strings.Contains(string(shared), "observe_tool") {
		t.Fatalf("shared config was changed or contains gateway-only data: %s", shared)
	}

	allPath, err := WriteAgentMCPConfig(skill, base, "../hera", nil)
	if err != nil {
		t.Fatalf("WriteAgentMCPConfig with all scopes: %v", err)
	}
	if allPath == path || decodeEnv(allPath)["OBSIDIAN_ALLOWED_DIRS"] != "" {
		t.Fatalf("empty scopes should get an isolated config with an empty env var; path=%q", allPath)
	}
	if skill.Connection["env"].(map[string]any)["OBSIDIAN_ALLOWED_DIRS"] != nil {
		t.Fatal("writing a per-agent config mutated the shared skill")
	}
}

func TestMaterializeMCPStripsObserveTool(t *testing.T) {
	base := t.TempDir()
	skill := Skill{
		ID:   "s4b",
		Name: "MCP Tool",
		Type: "mcp",
		Connection: map[string]any{
			"transport":    "stdio",
			"command":      "npx",
			"observe_tool": "list_unread",
		},
	}
	dir, err := Materialize(context.Background(), skill, base)
	if err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "mcp-config.json"))
	if err != nil {
		t.Fatalf("read mcp-config.json: %v", err)
	}
	if strings.Contains(string(data), "observe_tool") {
		t.Fatalf("mcp-config.json leaked observe_tool: %s", data)
	}
}

func TestMaterializeUnknownType(t *testing.T) {
	base := t.TempDir()
	skill := Skill{ID: "s5", Name: "X", Type: "bogus"}
	if _, err := Materialize(context.Background(), skill, base); err == nil {
		t.Fatal("Materialize(unknown type) = nil error, want error")
	}
}

func TestMaterializeIsIdempotentOnReMaterialize(t *testing.T) {
	base := t.TempDir()
	skill := Skill{ID: "s6", Name: "X", Type: "prompt", Source: "authored", Content: "v1"}
	if _, err := Materialize(context.Background(), skill, base); err != nil {
		t.Fatalf("Materialize v1: %v", err)
	}

	skill.Content = "v2"
	dir, err := Materialize(context.Background(), skill, base)
	if err != nil {
		t.Fatalf("Materialize v2: %v", err)
	}

	content, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if err != nil {
		t.Fatalf("read SKILL.md: %v", err)
	}
	if !strings.Contains(string(content), "v2") || strings.Contains(string(content), "v1") {
		t.Fatalf("SKILL.md content = %q, want canonical v2 without stale v1", content)
	}
}

func TestCleanup(t *testing.T) {
	base := t.TempDir()
	skill := Skill{ID: "s7", Name: "X", Type: "prompt", Source: "authored", Content: "x"}
	dir, err := Materialize(context.Background(), skill, base)
	if err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("expected materialized dir to exist: %v", err)
	}

	if err := Cleanup("s7", base); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}

	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("expected dir removed after Cleanup, stat err = %v", err)
	}
}

func TestCleanupNonExistentIsNotAnError(t *testing.T) {
	base := t.TempDir()
	if err := Cleanup("never-materialized", base); err != nil {
		t.Fatalf("Cleanup(never materialized) = %v, want nil (os.RemoveAll is a no-op on missing paths)", err)
	}
}

func TestMaterializePinnedCloneIsKeptWhenRepoAndCommitMatch(t *testing.T) {
	repo, sha := makeGitRepo(t, map[string]string{"SKILL.md": "# from repo"})
	base := t.TempDir()
	skill := Skill{ID: "big", Name: "X", Type: "prompt", Source: "github", RepoURL: repo, Ref: sha}

	dir, err := Materialize(context.Background(), skill, base)
	if err != nil {
		t.Fatalf("first Materialize: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "kept.txt"), []byte("still here"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The source is gone: a second call that touched the network would fail.
	if err := os.RemoveAll(repo); err != nil {
		t.Fatal(err)
	}

	if _, err := Materialize(context.Background(), skill, base); err != nil {
		t.Fatalf("second Materialize: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "kept.txt")); err != nil {
		t.Fatalf("the matching clone was rebuilt instead of kept: %v", err)
	}
}

func TestMaterializePinnedCloneIsRebuiltWhenTheCommitChanges(t *testing.T) {
	repo, sha := makeGitRepo(t, map[string]string{"SKILL.md": "# v1"})
	base := t.TempDir()
	skill := Skill{ID: "big", Name: "X", Type: "prompt", Source: "github", RepoURL: repo, Ref: sha}
	dir, err := Materialize(context.Background(), skill, base)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stale.txt"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "SKILL.md"), []byte("# v2"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("commit", "--quiet", "-am", "v2")
	out, err := exec.Command("git", "-C", repo, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	skill.Ref = strings.TrimSpace(string(out))

	if _, err := Materialize(context.Background(), skill, base); err != nil {
		t.Fatalf("Materialize new commit: %v", err)
	}
	content, _ := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if string(content) != "# v2" {
		t.Fatalf("SKILL.md = %q, want the new commit", content)
	}
	if _, err := os.Stat(filepath.Join(dir, "stale.txt")); !os.IsNotExist(err) {
		t.Fatalf("a file of the old clone survived the rebuild (stat err = %v)", err)
	}
	assertNoStaging(t, base)
}

func TestMaterializePinnedCloneFailureKeepsTheWorkingCopy(t *testing.T) {
	repo, sha := makeGitRepo(t, map[string]string{"SKILL.md": "# works"})
	base := t.TempDir()
	skill := Skill{ID: "big", Name: "X", Type: "prompt", Source: "github", RepoURL: repo, Ref: sha}
	dir, err := Materialize(context.Background(), skill, base)
	if err != nil {
		t.Fatal(err)
	}

	skill.Ref = "0000000000000000000000000000000000000000" // not in the repo
	if _, err := Materialize(context.Background(), skill, base); err == nil {
		t.Fatal("Materialize of an unknown commit succeeded")
	}

	content, readErr := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if readErr != nil || string(content) != "# works" {
		t.Fatalf("the working copy was destroyed by a failed refresh: %q, %v", content, readErr)
	}
	assertNoStaging(t, base)
}

func TestMaterializeUnpinnedCloneStillTracksTheDefaultBranch(t *testing.T) {
	repo, _ := makeGitRepo(t, map[string]string{"SKILL.md": "# default"})
	base := t.TempDir()
	skill := Skill{ID: "floating", Name: "X", Type: "prompt", Source: "github", RepoURL: repo}
	dir, err := Materialize(context.Background(), skill, base)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stale.txt"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := Materialize(context.Background(), skill, base); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "stale.txt")); !os.IsNotExist(err) {
		t.Fatalf("an unpinned clone must still be refreshed, stat err = %v", err)
	}
}

func TestMaterializePinnedCloneWithoutMarkerIsAdoptedWhenAlreadyAtTheCommit(t *testing.T) {
	repo, sha := makeGitRepo(t, map[string]string{"SKILL.md": "# from repo"})
	base := t.TempDir()
	skill := Skill{ID: "big", Name: "X", Type: "prompt", Source: "github", RepoURL: repo, Ref: sha}
	dir, err := Materialize(context.Background(), skill, base)
	if err != nil {
		t.Fatal(err)
	}
	// What a clone made before the marker existed looks like.
	if err := os.Remove(filepath.Join(dir, cloneMarker)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "kept.txt"), []byte("still here"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(repo); err != nil {
		t.Fatal(err)
	}

	if _, err := Materialize(context.Background(), skill, base); err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "kept.txt")); err != nil {
		t.Fatalf("a clone already at the pinned commit was downloaded again: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, cloneMarker)); err != nil {
		t.Fatalf("the adopted clone was not marked: %v", err)
	}
}

func assertNoStaging(t *testing.T, base string) {
	t.Helper()
	leftovers, _ := filepath.Glob(filepath.Join(base, stagingPrefix+"*"))
	if len(leftovers) != 0 {
		t.Fatalf("staging directories were left behind: %v", leftovers)
	}
}

func TestMaterializeMovingRefIsRefreshedNotFrozen(t *testing.T) {
	repo, _ := makeGitRepo(t, map[string]string{"SKILL.md": "# v1"})
	base := t.TempDir()
	skill := Skill{ID: "moving", Name: "X", Type: "prompt", Source: "github", RepoURL: repo, Ref: "HEAD"}
	dir, err := Materialize(context.Background(), skill, base)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stale.txt"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := Materialize(context.Background(), skill, base); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "stale.txt")); !os.IsNotExist(err) {
		t.Fatalf("a branch/tag ref was frozen by the clone marker (stat err = %v)", err)
	}
}

func TestMaterializeStagingNeverTouchesASiblingSkillDirectory(t *testing.T) {
	repo, sha := makeGitRepo(t, map[string]string{"SKILL.md": "# big"})
	base := t.TempDir()
	sibling := Skill{ID: "big.tmp", Name: "Sibling", Type: "prompt", Source: "authored", Content: "sibling content"}
	siblingDir, err := Materialize(context.Background(), sibling, base)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := Materialize(context.Background(), Skill{ID: "big", Name: "X", Type: "prompt", Source: "github", RepoURL: repo, Ref: sha}, base); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(siblingDir, "SKILL.md")); err != nil {
		t.Fatalf("rebuilding big destroyed the big.tmp skill: %v", err)
	}
}

func TestMaterializeAllRemovesStagingLeftByAKilledGateway(t *testing.T) {
	base := t.TempDir()
	leftover := filepath.Join(base, stagingPrefix+"abc")
	if err := os.MkdirAll(leftover, 0o755); err != nil {
		t.Fatal(err)
	}

	MaterializeAll(context.Background(), New(), base, func(string, ...any) {})

	if _, err := os.Stat(leftover); !os.IsNotExist(err) {
		t.Fatalf("stale staging directory survived startup (stat err = %v)", err)
	}
}

func TestMaterializeMovingRefFailureKeepsTheWorkingCopy(t *testing.T) {
	repo, _ := makeGitRepo(t, map[string]string{"SKILL.md": "# works"})
	base := t.TempDir()
	skill := Skill{ID: "moving", Name: "X", Type: "prompt", Source: "github", RepoURL: repo, Ref: "HEAD"}
	dir, err := Materialize(context.Background(), skill, base)
	if err != nil {
		t.Fatal(err)
	}

	skill.RepoURL = filepath.Join(t.TempDir(), "gone") // the network is down
	if _, err := Materialize(context.Background(), skill, base); err == nil {
		t.Fatal("Materialize from an unreachable repo succeeded")
	}

	if content, readErr := os.ReadFile(filepath.Join(dir, "SKILL.md")); readErr != nil || string(content) != "# works" {
		t.Fatalf("a failed refresh destroyed the working copy: %q, %v", content, readErr)
	}
	assertNoStaging(t, base)
}

func TestMaterializeAllKeepsARealSkillWhoseIdLooksLikeStaging(t *testing.T) {
	base := t.TempDir()
	table := New()
	if err := table.Add(Skill{ID: stagingPrefix + "real", Name: "Real", Type: "prompt", Source: "authored", Content: "x"}); err != nil {
		t.Fatal(err)
	}
	// Materialized once, then the next start must not mistake it for scratch.
	MaterializeAll(context.Background(), table, base, func(string, ...any) {})
	keep := filepath.Join(base, stagingPrefix+"real", "SKILL.md")
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("setup: %v", err)
	}
	removeStaleStaging(base, table.List())

	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("a registered skill was deleted as stale staging: %v", err)
	}
}
