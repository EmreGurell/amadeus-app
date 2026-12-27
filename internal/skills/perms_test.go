package skills

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// İ3: every file the gateway writes that can carry a resolved secret (an MCP
// skill's env value or bearer token) is private to this user.

func secretMCPSkill() Skill {
	return Skill{
		ID: "remote", Name: "Remote", Type: "mcp",
		Connection: map[string]any{"transport": "stdio", "command": "srv", "env": map[string]any{"API_TOKEN": "resolved-secret-value"}},
	}
}

func modeOf(t *testing.T, path string) fs.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return info.Mode().Perm()
}

func TestSaveCacheWritesOwnerOnlyFile(t *testing.T) {
	table := New()
	if err := table.Add(secretMCPSkill()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "skills.cache.yaml")
	if err := SaveCache(table, path); err != nil {
		t.Fatalf("SaveCache: %v", err)
	}
	if got := modeOf(t, path); got != 0o600 {
		t.Fatalf("skills cache mode = %o, want 600", got)
	}
}

// An older gateway left the cache world-readable; the next write tightens it,
// and so does a start that only reads the cache.
func TestSaveCacheTightensExistingFileAndLeftoverTemp(t *testing.T) {
	table := New()
	if err := table.Add(secretMCPSkill()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "skills.cache.yaml")
	if err := os.WriteFile(path, []byte("skills: []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A leftover from an older gateway's fixed tmp name, world-readable and
	// holding a secret: it is removed, never written into.
	if err := os.WriteFile(path+".tmp", []byte("token: "+secretValue+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	watchSecretNeverWide(t, filepath.Dir(path))
	if err := SaveCache(table, path); err != nil {
		t.Fatalf("SaveCache: %v", err)
	}
	if got := modeOf(t, path); got != 0o600 {
		t.Fatalf("skills cache mode after rewrite = %o, want 600", got)
	}
	if _, err := os.Stat(path + ".tmp"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("leftover cache tmp still there (stat err %v)", err)
	}
	assertNoWideSecret(t, filepath.Dir(path))
}

const secretValue = "resolved-secret-value"

// assertNoWideSecret fails if any file in dir with a mode wider than 0600
// holds the secret.
func assertNoWideSecret(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		p := filepath.Join(dir, e.Name())
		if modeOf(t, p)&^0o600 == 0 {
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), secretValue) {
			t.Fatalf("%s (mode %o) holds the secret", e.Name(), modeOf(t, p))
		}
	}
}

// watchSecretNeverWide checks dir at the one moment the secret is on disk
// but not yet renamed into place: the temp file holding it must already be
// 0600 and no wider file may hold it.
func watchSecretNeverWide(t *testing.T, dir string) {
	t.Helper()
	seen := 0
	testHookBeforePrivateRename = func(tmp string) {
		seen++
		if got := modeOf(t, tmp); got != 0o600 {
			t.Errorf("temp file holding the secret has mode %o, want 600", got)
		}
		assertNoWideSecret(t, dir)
	}
	t.Cleanup(func() {
		testHookBeforePrivateRename = nil
		if seen == 0 {
			t.Error("the secret was never written through a private temp file")
		}
	})
}

// A cache whose mode cannot be narrowed is not read at all: the start goes
// on without it, and the log names neither the path nor a secret.
func TestBootstrapSkipsCacheThatCannotBeNarrowed(t *testing.T) {
	table := New()
	if err := table.Add(secretMCPSkill()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "skills.cache.yaml")
	if err := SaveCache(table, path); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	old := chmodCache
	chmodCache = func(string, fs.FileMode) error { return fs.ErrPermission }
	t.Cleanup(func() { chmodCache = old })

	var logs []string
	got := Bootstrap(context.Background(), "", "", path, func(format string, args ...any) {
		logs = append(logs, fmt.Sprintf(format, args...))
	})
	if got.Len() != 0 {
		t.Fatalf("Bootstrap loaded %d skills from a cache it could not narrow, want 0", got.Len())
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "cache not loaded") {
		t.Fatalf("logs %q, want the refusal said out loud", joined)
	}
	if strings.Contains(joined, path) || strings.Contains(joined, secretValue) {
		t.Fatalf("refusal log %q names the path or the secret", joined)
	}
}

// A cache already owner-only, or narrowed with no trouble, still loads.
func TestBootstrapLoadsOwnerOnlyCacheWithoutChmod(t *testing.T) {
	table := New()
	if err := table.Add(secretMCPSkill()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "skills.cache.yaml")
	if err := SaveCache(table, path); err != nil {
		t.Fatal(err)
	}
	old := chmodCache
	chmodCache = func(string, fs.FileMode) error { t.Error("chmod on an owner-only cache"); return nil }
	t.Cleanup(func() { chmodCache = old })
	if got := Bootstrap(context.Background(), "", "", path, func(string, ...any) {}); got.Len() != 1 {
		t.Fatalf("Bootstrap loaded %d skills, want 1", got.Len())
	}
}

// An mcp-config.json an older gateway left 0644 is replaced, never written
// into.
func TestMaterializeMCPReplacesWideConfig(t *testing.T) {
	base := t.TempDir()
	path := MaterializedMCPConfigPath(base, "remote")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	watchSecretNeverWide(t, filepath.Dir(path))
	if _, err := Materialize(context.Background(), secretMCPSkill(), base); err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	if got := modeOf(t, path); got != 0o600 {
		t.Fatalf("mcp-config.json mode = %o, want 600", got)
	}
	assertNoWideSecret(t, filepath.Dir(path))
}

// The same for a codex agent profile left 0644.
func TestWriteCodexProfileReplacesWideProfile(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, CodexProfileName("coder")+".config.toml")
	if err := os.WriteFile(path, []byte("# old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	watchSecretNeverWide(t, home)
	if err := writeCodexProfile("coder", []Skill{secretMCPSkill()}, home, CodexAllowed{}, func() (string, error) { return t.TempDir(), nil }); err != nil {
		t.Fatalf("writeCodexProfile: %v", err)
	}
	if got := modeOf(t, path); got != 0o600 {
		t.Fatalf("codex profile mode = %o, want 600", got)
	}
	assertNoWideSecret(t, home)
}

func TestBootstrapFromCacheTightensCacheMode(t *testing.T) {
	table := New()
	if err := table.Add(secretMCPSkill()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "skills.cache.yaml")
	if err := SaveCache(table, path); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	got := Bootstrap(context.Background(), "", "", path, func(string, ...any) {})
	if got.Len() != 1 {
		t.Fatalf("Bootstrap from cache loaded %d skills, want 1", got.Len())
	}
	if mode := modeOf(t, path); mode != 0o600 {
		t.Fatalf("skills cache mode after a cache-only start = %o, want 600", mode)
	}
}

func TestMaterializeMCPWritesOwnerOnlyConfigAndDirectory(t *testing.T) {
	base := t.TempDir()
	dir, err := Materialize(context.Background(), secretMCPSkill(), base)
	if err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	if got := modeOf(t, MaterializedMCPConfigPath(base, "remote")); got != 0o600 {
		t.Fatalf("mcp-config.json mode = %o, want 600", got)
	}
	if got := modeOf(t, dir); got != 0o700 {
		t.Fatalf("mcp skill directory mode = %o, want 700", got)
	}
}

func TestWriteCodexProfileWritesOwnerOnlyFile(t *testing.T) {
	home := t.TempDir()
	if err := writeCodexProfile("coder", []Skill{secretMCPSkill()}, home, CodexAllowed{}, func() (string, error) { return t.TempDir(), nil }); err != nil {
		t.Fatalf("writeCodexProfile: %v", err)
	}
	path := filepath.Join(home, CodexProfileName("coder")+".config.toml")
	if got := modeOf(t, path); got != 0o600 {
		t.Fatalf("codex profile mode = %o, want 600", got)
	}
}
