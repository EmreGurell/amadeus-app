package worktree

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

// Two `git worktree add` in one repository at the same time can fail: one reads
// the other's half-written record ("failed to read .git/worktrees/X/commondir").
// Creations and removals asked for at once must all succeed, also when some of
// them name the repository through one of its linked worktrees.
func TestWorktreesOfOneRepositoryAreMadeAndRemovedAtOnce(t *testing.T) {
	repo, base := t.TempDir(), t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	git("init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "a"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "a")
	git("commit", "-q", "-m", "a")
	sha, err := HeadSHA(repo)
	if err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(base, "linked")
	if err := CreateIsolated(repo, linked, "linked", sha, base); err != nil {
		t.Fatal(err)
	}
	// Bursts released together: the window is the moment a record is written.
	const workers, rounds = 8, 25
	errs := make(chan error, 2*workers*rounds)
	burst := func(do func(from, path, name string) error, r int) {
		var wg sync.WaitGroup
		start := make(chan struct{})
		for w := range workers {
			from := repo
			if w%2 == 1 {
				from = linked
			}
			name := fmt.Sprintf("w%d-%d", w, r)
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if err := do(from, filepath.Join(base, name), name); err != nil {
					errs <- err
				}
			}()
		}
		close(start)
		wg.Wait()
	}
	for r := range rounds {
		burst(func(from, path, name string) error { return CreateIsolated(from, path, name, sha, base) }, r)
		burst(func(from, path, name string) error { return RemoveCreated(from, path, name, sha, base) }, r)
	}
	close(errs)
	n := 0
	for err := range errs {
		if n++; n <= 3 {
			t.Error(err)
		}
	}
	if n > 0 {
		t.Fatalf("%d of %d operations failed", n, 2*workers*rounds)
	}
	entries, err := listWorktrees(repo)
	if err != nil || len(entries) != 2 {
		t.Fatalf("worktrees left: %v %v", entries, err)
	}
}
