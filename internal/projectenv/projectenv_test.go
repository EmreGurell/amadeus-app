package projectenv

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// initBareRepo creates a real bare git repo with one commit on "main" and
// a second branch "feature" - Ensure clones from this over a file:// URL
// (withToken is a no-op for non-https URLs, matching production's own
// "local paths used in tests are returned unchanged" behaviour).
func initBareRepo(t *testing.T) string {
	t.Helper()
	work := t.TempDir()
	run := func(dir string, args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run(work, "init", "-q", "-b", "main")
	run(work, "config", "user.email", "test@example.com")
	run(work, "config", "user.name", "test")
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(work, "add", "-A")
	run(work, "commit", "-q", "-m", "initial")
	run(work, "checkout", "-q", "-b", "feature")
	if err := os.WriteFile(filepath.Join(work, "feature.txt"), []byte("f"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(work, "add", "-A")
	run(work, "commit", "-q", "-m", "feature commit")
	run(work, "checkout", "-q", "main")

	bare := t.TempDir()
	run(work, "clone", "-q", "--bare", work, bare)
	return bare
}

func currentBranch(t *testing.T, dir string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--abbrev-ref", "HEAD").CombinedOutput()
	if err != nil {
		t.Fatalf("rev-parse: %v: %s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestEnsureIsANoOpWhenTheDirectoryAlreadyExists(t *testing.T) {
	called := false
	err := Ensure(context.Background(), "/does/not/matter", func(string) bool { return true }, nil,
		func(context.Context) (Credential, error) {
			called = true
			return Credential{}, nil
		})
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if called {
		t.Fatal("fetchCredential was called even though the directory already exists")
	}
}

func TestEnsureRefusesToCloneOutsideAllowedRoots(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "outside", "repo")

	err := Ensure(context.Background(), target, func(string) bool { return false }, []string{filepath.Join(base, "allowed")},
		func(context.Context) (Credential, error) {
			t.Fatal("fetchCredential should not be called for a disallowed target")
			return Credential{}, nil
		})
	if !errors.Is(err, ErrNotAllowedRoot) {
		t.Fatalf("err = %v, want ErrNotAllowedRoot", err)
	}
}

func TestEnsureRefusesToCloneWithEmptyAllowedRoots(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "repo")

	err := Ensure(context.Background(), target, func(string) bool { return false }, nil,
		func(context.Context) (Credential, error) {
			t.Fatal("fetchCredential should not be called with no allowed roots configured")
			return Credential{}, nil
		})
	if !errors.Is(err, ErrNotAllowedRoot) {
		t.Fatalf("err = %v, want ErrNotAllowedRoot (empty allowedRoots means cloning disabled)", err)
	}
}

func TestEnsureClonesUnderAnAllowedRootAndChecksOutTheDefaultBranch(t *testing.T) {
	bare := initBareRepo(t)
	base := t.TempDir()
	target := filepath.Join(base, "allowed", "nested", "repo")

	err := Ensure(context.Background(), target, func(string) bool { return false }, []string{filepath.Join(base, "allowed")},
		func(context.Context) (Credential, error) {
			return Credential{RepoURL: bare, DefaultBranch: "feature"}, nil
		})
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if _, err := os.Stat(filepath.Join(target, ".git")); err != nil {
		t.Fatalf("clone did not land at %s: %v", target, err)
	}
	if got := currentBranch(t, target); got != "feature" {
		t.Fatalf("checked-out branch = %q, want feature", got)
	}
}

func TestEnsureClonesWithoutCheckoutWhenNoDefaultBranchGiven(t *testing.T) {
	bare := initBareRepo(t)
	base := t.TempDir()
	target := filepath.Join(base, "allowed", "repo")

	err := Ensure(context.Background(), target, func(string) bool { return false }, []string{filepath.Join(base, "allowed")},
		func(context.Context) (Credential, error) {
			return Credential{RepoURL: bare}, nil
		})
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if got := currentBranch(t, target); got != "main" {
		t.Fatalf("checked-out branch = %q, want main (repo's own default HEAD)", got)
	}
}

func TestEnsurePropagatesACredentialFetchFailure(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "allowed", "repo")
	boom := errors.New("boom")

	err := Ensure(context.Background(), target, func(string) bool { return false }, []string{filepath.Join(base, "allowed")},
		func(context.Context) (Credential, error) {
			return Credential{}, boom
		})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want it to wrap the credential fetch failure", err)
	}
}

func TestEnsurePropagatesACloneFailureAndRedactsTheToken(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "allowed", "repo")

	err := Ensure(context.Background(), target, func(string) bool { return false }, []string{filepath.Join(base, "allowed")},
		func(context.Context) (Credential, error) {
			return Credential{RepoURL: "https://github.com/nonexistent-org-xyz/nonexistent-repo-xyz.git", OAuthToken: "ghu_supersecret"}, nil
		})
	if err == nil {
		t.Fatal("Ensure: want an error cloning a nonexistent repo")
	}
	if strings.Contains(err.Error(), "ghu_supersecret") {
		t.Fatalf("error leaks the oauth token: %v", err)
	}
}

// Amadeus#27 6d-2, P1 found in independent review: a clone killed partway
// through (task context cancelled - loop.go's processLoop - a network
// drop, or the gateway process dying) must never leave repoDir in a
// half-written state that Ensure's own `exists` check would then treat as
// "already cloned" forever after, silently skipping fetchCredential on
// every future attempt. A failed checkout (branch doesn't exist) is a
// deterministic way to force a failure AFTER the clone step has already
// written real files - if repoDir were the clone's direct target (the bug,
// before the temp-dir+rename fix), it would exist and look valid despite
// the operation as a whole having failed.
func TestCloneAndCheckoutLeavesNoPartialDirectoryWhenCheckoutFails(t *testing.T) {
	bare := initBareRepo(t)
	base := t.TempDir()
	target := filepath.Join(base, "allowed", "repo")

	err := Ensure(context.Background(), target, func(string) bool { return false }, []string{filepath.Join(base, "allowed")},
		func(context.Context) (Credential, error) {
			return Credential{RepoURL: bare, DefaultBranch: "does-not-exist"}, nil
		})
	if err == nil {
		t.Fatal("Ensure: want an error for a checkout of a nonexistent branch")
	}
	if _, statErr := os.Stat(target); !os.IsNotExist(statErr) {
		t.Fatalf("target = %s exists after a failed checkout (stat err = %v) - a retry would wrongly treat this as already cloned", target, statErr)
	}
	entries, readErr := os.ReadDir(filepath.Join(base, "allowed"))
	if readErr != nil {
		t.Fatalf("ReadDir: %v", readErr)
	}
	if len(entries) != 0 {
		t.Fatalf("allowed root has leftover entries after a failed clone: %v (temp clone directory was not cleaned up)", entries)
	}
}

func TestWithTokenInsertsCredentialsOnlyForHTTPS(t *testing.T) {
	if got := withToken("https://github.com/a/b.git", "tok"); got != "https://tok@github.com/a/b.git" {
		t.Fatalf("withToken = %q", got)
	}
	if got := withToken("/local/path", "tok"); got != "/local/path" {
		t.Fatalf("withToken should leave non-https URLs (e.g. local paths) unchanged, got %q", got)
	}
	if got := withToken("https://github.com/a/b.git", ""); got != "https://github.com/a/b.git" {
		t.Fatalf("withToken should leave the URL unchanged with no token, got %q", got)
	}
}

func TestUnderAllowedRootRejectsASiblingDirectoryWithASharedPrefix(t *testing.T) {
	// "/srv/projects-evil" must NOT be treated as under "/srv/projects" just
	// because the strings share a prefix - a naive strings.HasPrefix(target,
	// root) without the separator check would let this through.
	if underAllowedRoot("/srv/projects-evil/repo", []string{"/srv/projects"}) {
		t.Fatal("underAllowedRoot allowed a sibling directory with a shared string prefix")
	}
	if !underAllowedRoot("/srv/projects/repo", []string{"/srv/projects"}) {
		t.Fatal("underAllowedRoot rejected a genuine child of the allowed root")
	}
	if !underAllowedRoot("/srv/projects", []string{"/srv/projects"}) {
		t.Fatal("underAllowedRoot rejected the allowed root itself")
	}
}
