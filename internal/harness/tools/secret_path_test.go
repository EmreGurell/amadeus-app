package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSecretPathPolicy(t *testing.T) {
	for _, path := range []string{".env", ".env.production", ".ENV", "x.pem", "x.KEY", "x.p12", "x.pfx", "x.keystore", "x.kdbx", "credentials", "credentials.json", ".netrc", ".npmrc", ".pypirc", ".git-credentials", "service-account-test.json"} {
		if !SecretPath(path, true) || SecretPath(path, false) {
			t.Errorf("scope policy: %s", path)
		}
	}
	for _, path := range []string{"a/b/id_rsa", "ID_RSA", "id_ed25519", "id_ecdsa_backup", "id_dsa", ".ssh/config", ".AWS/config", ".gnupg/a", ".secrets/a"} {
		if !SecretPath(path, true) || !SecretPath(path, false) {
			t.Errorf("universal policy: %s", path)
		}
	}
	for _, path := range []string{".env.example", ".ENV.SAMPLE", ".env.template", "id_rsa.pub", "ID_ED25519.PUB", "normal.txt"} {
		if SecretPath(path, true) || SecretPath(path, false) {
			t.Errorf("allowed: %s", path)
		}
	}
}

func secretTestWorkdir(t *testing.T) (*Workdir, string) {
	t.Helper()
	base := t.TempDir()
	work, external := filepath.Join(base, "work"), filepath.Join(base, "external")
	for _, dir := range []string{work, external} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	wd, err := NewWorkdir(work)
	if err != nil {
		t.Fatal(err)
	}
	external, err = filepath.EvalSymlinks(external)
	if err != nil {
		t.Fatal(err)
	}
	wd.ConfigurePathAccess([]string{base})
	if err := wd.GrantRoot(external, true); err != nil {
		t.Fatal(err)
	}
	return wd, external
}

func runSecretTool(t *testing.T, tool Tool, path string) Result {
	t.Helper()
	in := map[string]any{"path": path}
	switch tool.Name() {
	case "Write":
		in["content"] = "changed"
	case "Edit":
		in["old_string"] = "fixture"
		in["new_string"] = "changed"
	case "Glob":
		in["pattern"] = "**/*"
	case "Grep":
		in["pattern"] = "fixture"
	}
	raw, _ := json.Marshal(in)
	return tool.Execute(context.Background(), raw)
}

func TestSecretPathTools(t *testing.T) {
	wd, external := secretTestWorkdir(t)
	blocked := []string{".env", ".env.production", "a/b/id_rsa", "x.pem", ".ENV", "ID_RSA", ".ssh/config", ".aws/config", ".gnupg/key"}
	allowed := []string{".env.example", "id_rsa.pub"}
	for _, name := range append(blocked, allowed...) {
		path := filepath.Join(external, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(external, "link")
	if err := os.Symlink(filepath.Join(external, ".env"), link); err != nil {
		t.Fatal(err)
	}
	blocked = append(blocked, "link")
	for _, name := range blocked {
		path := filepath.Join(external, name)
		for _, tool := range []Tool{NewReadFile(wd), NewWriteFile(wd), NewEditFile(wd), NewGrep(wd), NewGlob(wd)} {
			if res := runSecretTool(t, tool, path); !res.IsError || res.Code != CodeApprovalDenied {
				t.Errorf("%s %s: %+v", tool.Name(), name, res)
			}
			raw, _ := json.Marshal(map[string]string{"path": path})
			if _, _, err := wd.PathAccessTarget(Call{Name: tool.Name(), Input: raw}); !errors.Is(err, ErrSecretPath) {
				t.Errorf("gate %s %s: %v", tool.Name(), name, err)
			}
		}
	}
	for _, name := range allowed {
		if _, err := wd.Resolve(filepath.Join(external, name)); err != nil {
			t.Fatal(err)
		}
		if _, err := wd.ResolveForCreate(filepath.Join(external, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, tool := range []Tool{NewGlob(wd), NewGrep(wd)} {
		res := runSecretTool(t, tool, external)
		if res.IsError {
			t.Fatalf("%s: %+v", tool.Name(), res)
		}
		for _, name := range blocked {
			if strings.Contains(res.Output, filepath.Join(external, name)+":") || strings.Contains(res.Output, filepath.Join(external, name)+"\n") {
				t.Errorf("leaked %s: %s", name, res.Output)
			}
		}
		if strings.Contains(res.Output, "link") || !strings.Contains(res.Output, ".env.example") {
			t.Errorf("search filtering: %s", res.Output)
		}
	}
	for _, path := range []string{"new/.env", "new/.ssh/key"} {
		if _, err := wd.ResolveForCreate(filepath.Join(external, path)); !errors.Is(err, ErrSecretPath) {
			t.Errorf("missing write: %v", err)
		}
	}
}

func TestSecretPathWorkdirEnv(t *testing.T) {
	wd, _ := secretTestWorkdir(t)
	path := filepath.Join(wd.Root(), ".env")
	for _, tool := range []Tool{NewWriteFile(wd), NewReadFile(wd)} {
		if res := runSecretTool(t, tool, path); res.IsError {
			t.Fatalf("workdir env: %+v", res)
		}
	}
	if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if res := runSecretTool(t, NewEditFile(wd), path); res.IsError {
		t.Fatalf("workdir env edit: %+v", res)
	}
	for _, tool := range []Tool{NewGlob(wd), NewGrep(wd)} {
		raw, _ := json.Marshal(map[string]string{"path": wd.Root(), "pattern": map[string]string{"Glob": "*", "Grep": "changed"}[tool.Name()]})
		res := tool.Execute(context.Background(), raw)
		if res.IsError || !strings.Contains(res.Output, ".env") {
			t.Fatalf("workdir env search: %+v", res)
		}
	}
	for _, path := range []string{".ssh/config", ".aws/config", ".gnupg/key", ".secrets/key", "id_rsa", "ID_RSA"} {
		if _, err := wd.ResolveForCreate(path); !errors.Is(err, ErrSecretPath) {
			t.Errorf("workdir deny %s: %v", path, err)
		}
	}
	if err := os.Symlink(filepath.Join(wd.Root(), "id_rsa"), filepath.Join(wd.Root(), "alias")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wd.Root(), "id_rsa"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := wd.Resolve("alias"); !errors.Is(err, ErrSecretPath) {
		t.Errorf("workdir alias: %v", err)
	}
}

func TestSecretPathCallGrantAndReadOnly(t *testing.T) {
	base, resolveErr := filepath.EvalSymlinks(t.TempDir())
	if resolveErr != nil {
		t.Fatal(resolveErr)
	}
	work, repo, trusted := filepath.Join(base, "work"), filepath.Join(base, "repo"), filepath.Join(base, "trusted")
	for _, root := range []string{work, repo, trusted} {
		if err := os.Mkdir(root, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".env"), []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	wd, err := NewWorkdirWithReadOnlyRoots(work, []string{trusted})
	if err != nil {
		t.Fatal(err)
	}
	wd.ConfigurePathAccess([]string{base})
	if _, err := wd.Resolve(filepath.Join(trusted, ".env")); err != nil {
		t.Fatal("trusted root policy changed", err)
	}
	raw, _ := json.Marshal(map[string]string{"path": filepath.Join(repo, ".env")})
	if _, _, err := wd.PathAccessTarget(Call{Name: "Read", Input: raw}); !errors.Is(err, ErrSecretPath) {
		t.Fatal("unopened secret prompted", err)
	}
	if err := wd.GrantCallRoot(repo, true, "secret-call"); err != nil {
		t.Fatal(err)
	}
	ctx, cleanup := wd.CallContext(context.Background(), "secret-call")
	defer cleanup()
	scoped := wd.ForContext(ctx)
	for _, resolve := range []func(string) (string, error){scoped.Resolve, scoped.ResolveForCreate} {
		if _, err := resolve(filepath.Join(repo, ".env")); !errors.Is(err, ErrSecretPath) {
			t.Fatal("call grant bypassed policy", err)
		}
	}
}
