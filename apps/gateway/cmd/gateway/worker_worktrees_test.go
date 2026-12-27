package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWorkerWorktreesSwitch(t *testing.T) {
	env := func(value string) func(string) string {
		return func(name string) string {
			if name != workerWorktreesEnv {
				t.Fatalf("read %s", name)
			}
			return value
		}
	}
	for _, c := range []struct {
		name string
		flag bool
		env  string
		want bool
	}{
		{"default is off", false, "", false},
		{"flag", true, "", true},
		{"env 1", false, "1", true},
		{"env true", false, "true", true},
		{"env 0", false, "0", false},
		{"flag wins over env 0", true, "0", true},
		{"either one is enough", true, "1", true},
	} {
		if got := workerWorktreesEnabled(c.flag, env(c.env)); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestWorkerWorktreesConfig(t *testing.T) {
	if workerWorktreesConfig(false, "/base", "", nil) != nil {
		t.Fatal("a switch that is off must give no config")
	}
	root := t.TempDir()
	cfg := workerWorktreesConfig(true, filepath.Join(root, "work"), "", []string{root})
	if cfg == nil || cfg.BaseDir != filepath.Join(root, "work") {
		t.Fatalf("cfg = %+v", cfg)
	}
	inside := filepath.Join(root, "work", "workers", "x")
	if err := os.MkdirAll(inside, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.ValidateDir(inside); err != nil {
		t.Fatalf("a dir under an allowed root was refused: %v", err)
	}
	if _, err := cfg.ValidateDir(t.TempDir()); err == nil {
		t.Fatal("a dir outside the allowed roots was accepted")
	}
}

func TestWorkerWorktreeDirSetting(t *testing.T) {
	env := func(value string) func(string) string {
		return func(name string) string {
			if name != workerWorktreeDirEnv {
				t.Fatalf("read %s", name)
			}
			return value
		}
	}
	for _, c := range []struct{ name, flag, env, want string }{
		{"neither: the base dir's workers", "", "", ""},
		{"flag", "/flag", "", "/flag"},
		{"env", "", "/env", "/env"},
		{"flag wins over env", "/flag", "/env", "/flag"},
		{"blanks are empty", "  ", "  ", ""},
		{"trimmed", " /flag ", "", "/flag"},
	} {
		if got := workerWorktreeDirSetting(c.flag, env(c.env)); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestWorkerWorktreesConfigCarriesTheWorkersDir(t *testing.T) {
	root := t.TempDir()
	cfg := workerWorktreesConfig(true, filepath.Join(root, "work"), filepath.Join(root, "mine"), []string{root})
	if cfg == nil || cfg.WorkersDir != filepath.Join(root, "mine") {
		t.Fatalf("cfg = %+v", cfg)
	}
}

// The cleanup finds the worktrees an earlier run made whatever the switch says.
func TestWorkerWorktreesDirIsKnownWithTheSwitchOff(t *testing.T) {
	if got := workerWorktreesDir("/data/work", ""); got != "/data/work/workers" {
		t.Fatalf("default: %q", got)
	}
	if got := workerWorktreesDir("/data/work", "/elsewhere/w"); got != "/elsewhere/w" {
		t.Fatalf("setting: %q", got)
	}
	if got := workerWorktreesDir("", ""); got != "" {
		t.Fatalf("nothing known: %q", got)
	}
}
