package roles

import (
	"os"
	"path/filepath"
	"testing"
)

func writeTemp(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "roles.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write temp roles.yaml: %v", err)
	}
	return path
}

func TestLoadValid(t *testing.T) {
	path := writeTemp(t, `
roles:
  - id: ceo
    brand: claude
    extra_args: ["--model", "opus"]
  - id: coder
    brand: claude
    extra_args: ["--model", "sonnet"]
  - id: qa
    brand: codex
`)

	table, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got, want := len(table.Roles), 3; got != want {
		t.Fatalf("len(Roles) = %d, want %d", got, want)
	}

	ceo, ok := table.Resolve("ceo")
	if !ok {
		t.Fatal("Resolve(ceo): not found")
	}
	if ceo.Brand != "claude" {
		t.Fatalf("ceo.Brand = %q, want claude", ceo.Brand)
	}
	if got, want := ceo.ExtraArgs, []string{"--model", "opus"}; !equalSlices(got, want) {
		t.Fatalf("ceo.ExtraArgs = %v, want %v", got, want)
	}

	qa, ok := table.Resolve("qa")
	if !ok {
		t.Fatal("Resolve(qa): not found")
	}
	if len(qa.ExtraArgs) != 0 {
		t.Fatalf("qa.ExtraArgs = %v, want empty (omitted in yaml)", qa.ExtraArgs)
	}
}

func TestResolveUnknown(t *testing.T) {
	path := writeTemp(t, `
roles:
  - id: ceo
    brand: claude
`)
	table, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, ok := table.Resolve("does-not-exist"); ok {
		t.Fatal("Resolve(does-not-exist): expected not found, got a match")
	}
}

func TestLoadMissingFields(t *testing.T) {
	cases := map[string]string{
		"missing id": `
roles:
  - brand: claude
`,
		"missing brand": `
roles:
  - id: ceo
`,
		"duplicate id": `
roles:
  - id: dup
    brand: claude
  - id: dup
    brand: codex
`,
	}

	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			path := writeTemp(t, content)
			if _, err := Load(path); err == nil {
				t.Fatalf("Load(%s): expected error, got nil", name)
			}
		})
	}
}

func TestLoadMissingFile(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "does-not-exist.yaml")); err == nil {
		t.Fatal("Load: expected error for missing file, got nil")
	}
}

func equalSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
