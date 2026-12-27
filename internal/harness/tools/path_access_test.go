package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
)

func TestGrantedRootSymlinkEscape(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	work, repo, outside := filepath.Join(base, "work"), filepath.Join(base, "repo"), filepath.Join(base, "outside")
	for _, dir := range []string{work, repo, outside} {
		if err := os.Mkdir(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(outside, "note.txt")
	if err := os.WriteFile(file, []byte("escape needle"), 0644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(repo, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	fileLink := filepath.Join(repo, "note.txt")
	if err := os.Symlink(file, fileLink); err != nil {
		t.Fatal(err)
	}
	wd, err := NewWorkdir(work)
	if err != nil {
		t.Fatal(err)
	}
	wd.ConfigurePathAccess([]string{base})
	for _, root := range []string{repo, outside} {
		if err := wd.GrantRoot(root, true); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{filepath.Join(link, "note.txt"), fileLink, filepath.Join(repo, "..", "unapproved", "note.txt")} {
		if _, err := wd.Resolve(path); err == nil {
			t.Fatal("read escaped its requested root")
		}
		if _, err := wd.ResolveForCreate(path); err == nil {
			t.Fatal("write escaped its requested root")
		}
	}
	input, _ := json.Marshal(map[string]any{"path": repo, "pattern": "needle"})
	if result := NewGrep(wd).Execute(context.Background(), input); result.IsError || result.Output != "\"needle\" ile eşleşme yok (0 dosya tarandı)" {
		t.Fatalf("grep followed escaping file symlink: %+v", result)
	}
}

func TestPathAccessReadOnlyRootsKeepPrecedence(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	work, attachment := filepath.Join(base, "work"), filepath.Join(base, "attachment")
	for _, dir := range []string{work, attachment} {
		if err := os.Mkdir(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	target := filepath.Join(attachment, "note.txt")
	if err := os.WriteFile(target, []byte("attachment"), 0644); err != nil {
		t.Fatal(err)
	}
	wd, err := NewWorkdirWithReadOnlyRoots(work, []string{attachment})
	if err != nil {
		t.Fatal(err)
	}
	wd.ConfigurePathAccess([]string{base})
	input, _ := json.Marshal(map[string]string{"path": target})
	if root, _, err := wd.PathAccessTarget(Call{Name: "Read", Input: input}); root != "" || err != nil {
		t.Fatal("existing read-only root prompted")
	}
	if _, _, err := wd.PathAccessTarget(Call{Name: "Write", Input: input}); err == nil {
		t.Fatal("read-only root upgraded")
	}
	if err := wd.GrantRoot(work, true); err == nil {
		t.Fatal("workdir overlap allowed")
	}
	if err := wd.GrantRoot(base, true); err == nil {
		t.Fatal("workdir ancestor allowed")
	}
	if err := wd.GrantRoot(attachment, true); err == nil {
		t.Fatal("read-only root upgraded")
	}
}

func TestPathAccessForbiddenRootsInsideAllowedBoundary(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, work := filepath.Join(base, "home"), filepath.Join(base, "work")
	for _, dir := range []string{home, work} {
		if err := os.Mkdir(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	wd, err := NewWorkdir(work)
	if err != nil {
		t.Fatal(err)
	}
	wd.ConfigurePathAccess([]string{base})
	for _, name := range []string{".", ".ssh", ".aws", ".gnupg", "Library", ".amadeus/secrets", ".secrets", ".amadeus"} {
		root := filepath.Join(home, name)
		if err := os.MkdirAll(root, 0755); err != nil {
			t.Fatal(err)
		}
		if err := wd.GrantRoot(root, true); err == nil {
			t.Fatalf("forbidden root %s granted", name)
		}
	}
}

func TestPathAccessGitWorktreeMarker(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	work, repo := filepath.Join(base, "work"), filepath.Join(base, "repo")
	for _, dir := range []string{work, filepath.Join(repo, "nested")} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, ".git"), []byte("gitdir: ignored"), 0644); err != nil {
		t.Fatal(err)
	}
	wd, err := NewWorkdir(work)
	if err != nil {
		t.Fatal(err)
	}
	wd.ConfigurePathAccess([]string{base})
	input, _ := json.Marshal(map[string]string{"path": filepath.Join(repo, "nested", "new.txt")})
	root, write, err := wd.PathAccessTarget(Call{Name: "Write", Input: input})
	if err != nil || root != repo || !write {
		t.Fatalf("git worktree scope: %s, %v, %v", root, write, err)
	}
}

func TestPathAccessConcurrentGrantsAndResolution(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	work, repo := filepath.Join(base, "work"), filepath.Join(base, "repo")
	for _, dir := range []string{work, repo} {
		if err := os.Mkdir(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	wd, err := NewWorkdir(work)
	if err != nil {
		t.Fatal(err)
	}
	wd.ConfigurePathAccess([]string{base})
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := wd.GrantRoot(repo, true); err != nil {
				t.Error(err)
			}
			if _, err := wd.Resolve(repo); err != nil {
				t.Error(err)
			}
			if _, err := wd.ResolveForCreate(filepath.Join(repo, "new.txt")); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
}

func TestPathAccessCaseComparisons(t *testing.T) {
	root := filepath.Join(string(filepath.Separator), "Documents")
	for _, fold := range []bool{false, true} {
		for _, tc := range []struct {
			path string
			want bool
		}{
			{root, true},
			{filepath.Join(root, "project"), true},
			{filepath.Join(string(filepath.Separator), "documents"), fold},
			{filepath.Join(string(filepath.Separator), "documents", "project"), fold},
			{root + "-backup", false},
			{filepath.Join(root, "..", "outside"), false},
		} {
			if got := pathWithinRootCase(root, tc.path, fold); got != tc.want {
				t.Fatalf("containment fold=%v: got %v, want %v", fold, got, tc.want)
			}
		}
		if pathNamesEqual("Library", "library", fold) != fold {
			t.Fatal("incorrect name comparison")
		}
		if pathNamesEqual("Σ", "σ", fold) != fold {
			t.Fatal("incorrect Unicode comparison")
		}
	}
}

func TestPathAccessSecretsCaseVariants(t *testing.T) {
	for _, name := range []string{".SECRETS", ".Secrets"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			secret := filepath.Join(root, name)
			if err := os.Mkdir(secret, 0755); err != nil {
				t.Fatal(err)
			}
			if err := rejectSecretsScope(secret); err == nil {
				t.Fatal("secret root accepted")
			}
			if err := rejectSecretsScope(root); err == nil {
				t.Fatal("scope containing secrets accepted")
			}
		})
	}
}

func TestPathAccessDarwinCaseVariants(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("requires Darwin case-insensitive path policy")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, work := filepath.Join(base, "home"), filepath.Join(base, "work")
	for _, dir := range []string{home, work} {
		if err := os.Mkdir(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	wd, err := NewWorkdir(work)
	if err != nil {
		t.Fatal(err)
	}
	wd.ConfigurePathAccess([]string{home})
	for _, name := range []string{".SSH", "library", "Documents"} {
		if err := os.Mkdir(filepath.Join(home, name), 0755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{".SSH", "library"} {
		if err := wd.GrantRoot(filepath.Join(home, name), false); err == nil {
			t.Fatal("protected variant accepted")
		}
	}
	wd.ConfigurePathAccess([]string{filepath.Join(home, "Documents")})
	if err := wd.GrantRoot(filepath.Join(home, "documents"), false); err == nil {
		t.Fatal("allowed root variant accepted as a child")
	}
	project := filepath.Join(home, "project")
	if err := os.MkdirAll(filepath.Join(project, ".secrets"), 0755); err != nil {
		t.Fatal(err)
	}
	wd.ConfigurePathAccess([]string{home})
	for _, name := range []string{".SECRETS", ".Secrets"} {
		input, _ := json.Marshal(map[string]string{"path": filepath.Join(project, name, "key")})
		if _, _, err := wd.PathAccessTarget(Call{Name: "Read", Input: input}); err == nil {
			t.Fatal("secret alias accepted")
		}
	}
}
