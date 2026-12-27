package vaultsync

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/vaultconfig"
)

// initLocalRepo creates a bare-enough local git repo (not bare - a normal
// working repo is clonable via a file path, no server needed) with one
// commit containing a file with the given content.
func initLocalRepo(t *testing.T, filename, content string) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
	}
	run("init", "-q", "-b", "main")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(dir, filename), []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", filename, err)
	}
	run("add", filename)
	run("commit", "-q", "-m", "commit: "+filename)
	return dir
}

func commitMore(t *testing.T, repoDir, filename, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repoDir, filename), []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", filename, err)
	}
	for _, args := range [][]string{{"add", filename}, {"commit", "-q", "-m", "more: " + filename}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repoDir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
	}
}

func testStore(t *testing.T) *vaultconfig.Store {
	t.Helper()
	return vaultconfig.NewStore(filepath.Join(t.TempDir(), "vault-config.json"))
}

func TestSyncOnceNoOpWithoutConfig(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "clone"), testStore(t), 0)
	if err := s.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce with no config: %v", err)
	}
	if _, err := os.Stat(s.ClonePath); !os.IsNotExist(err) {
		t.Fatalf("ClonePath should not exist when nothing is configured")
	}
	status := s.Status()
	if status.LastAttemptAt == nil || status.LastSuccessAt != nil || status.LastError != "" {
		t.Fatalf("Status without config = %+v; want attempt recorded without success or error", status)
	}
}

func TestSyncOnceClonesThenPulls(t *testing.T) {
	remote := initLocalRepo(t, "hello.md", "v1")
	store := testStore(t)
	if err := store.Save(vaultconfig.Config{RepoURL: remote, OAuthToken: ""}); err != nil {
		t.Fatalf("Save: %v", err)
	}

	clonePath := filepath.Join(t.TempDir(), "clone")
	s := New(clonePath, store, 0)

	if err := s.SyncOnce(context.Background()); err != nil {
		t.Fatalf("first SyncOnce (clone): %v", err)
	}
	got, err := os.ReadFile(filepath.Join(clonePath, "hello.md"))
	if err != nil || string(got) != "v1" {
		t.Fatalf("hello.md = %q, %v, want v1", got, err)
	}

	commitMore(t, remote, "hello.md", "v2")
	if err := s.SyncOnce(context.Background()); err != nil {
		t.Fatalf("second SyncOnce (pull): %v", err)
	}
	got, err = os.ReadFile(filepath.Join(clonePath, "hello.md"))
	if err != nil || string(got) != "v2" {
		t.Fatalf("hello.md after pull = %q, %v, want v2", got, err)
	}
}

func TestSyncOnceReClonesWhenRepoChanges(t *testing.T) {
	remoteA := initLocalRepo(t, "a.md", "from-a")
	remoteB := initLocalRepo(t, "b.md", "from-b")
	store := testStore(t)
	clonePath := filepath.Join(t.TempDir(), "clone")
	s := New(clonePath, store, 0)

	if err := store.Save(vaultconfig.Config{RepoURL: remoteA}); err != nil {
		t.Fatalf("Save A: %v", err)
	}
	if err := s.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce A: %v", err)
	}
	if _, err := os.Stat(filepath.Join(clonePath, "a.md")); err != nil {
		t.Fatalf("a.md missing after cloning remoteA: %v", err)
	}

	if err := store.Save(vaultconfig.Config{RepoURL: remoteB}); err != nil {
		t.Fatalf("Save B: %v", err)
	}
	if err := s.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce B: %v", err)
	}
	if _, err := os.Stat(filepath.Join(clonePath, "b.md")); err != nil {
		t.Fatalf("b.md missing after switching to remoteB: %v", err)
	}
	if _, err := os.Stat(filepath.Join(clonePath, "a.md")); !os.IsNotExist(err) {
		t.Fatalf("a.md should be gone after re-clone to remoteB")
	}
}

func TestSyncOnceKeepsCloneWhenTokenMarkerNeedsRefresh(t *testing.T) {
	const (
		token   = "new-token"
		repoURL = "https://github.com/example/vault.git"
	)
	remote := initLocalRepo(t, "hello.md", "v1")
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("find git: %v", err)
	}
	clonePath := filepath.Join(t.TempDir(), "clone")
	if out, err := exec.Command(realGit, "clone", "-q", remote, clonePath).CombinedOutput(); err != nil {
		t.Fatalf("clone test repo: %v (%s)", err, out)
	}
	runGit := func(args ...string) {
		t.Helper()
		if out, err := exec.Command(realGit, args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
	}
	// A clone from before the credential helper: the token sits in the remote URL.
	runGit("-C", clonePath, "remote", "set-url", "origin", "https://old-token@github.com/example/vault.git")
	if err := os.WriteFile(clonePath+activeRepoMarkerSuffix, []byte(repoURL), 0o600); err != nil {
		t.Fatalf("write active repo marker: %v", err)
	}
	sentinel := filepath.Join(clonePath, "local-only.md")
	if err := os.WriteFile(sentinel, []byte("keep this clone"), 0o600); err != nil {
		t.Fatalf("write sentinel: %v", err)
	}
	store := testStore(t)
	if err := store.Save(vaultconfig.Config{RepoURL: repoURL, OAuthToken: token}); err != nil {
		t.Fatalf("Save config: %v", err)
	}
	s := New(clonePath, store, 0)
	called := false
	if err := s.WithReadyClone(context.Background(), func(string) error { called = true; return nil }); !errors.Is(err, ErrCloneNotReady) || called {
		t.Fatalf("WithReadyClone before token update = %v, called = %v; want ErrCloneNotReady without callback", err, called)
	}

	pullCalled := filepath.Join(t.TempDir(), "pull-called")
	t.Setenv("REAL_GIT_BIN", realGit)
	t.Setenv("SYNC_EXPECTED_HASH", tokenHash(token))
	t.Setenv("SYNC_EXPECTED_REMOTE", repoURL)
	t.Setenv("SYNC_EXPECTED_TOKEN", token)
	t.Setenv("SYNC_PULL_CALLED", pullCalled)
	installFakeGit(t, `
if [ "$1" = "-C" ] && { [ "$3" = "remote" ] || [ "$3" = "config" ]; }; then
  exec "$REAL_GIT_BIN" "$@"
fi
if [ "$1" = "-C" ] && [ "$3" = "pull" ] && [ "$4" = "--ff-only" ]; then
  [ "$(cat "$2.active-token-hash")" = "$SYNC_EXPECTED_HASH" ] || { echo token marker not updated before pull; exit 1; }
  [ "$("$REAL_GIT_BIN" -C "$2" config --get remote.origin.url)" = "$SYNC_EXPECTED_REMOTE" ] || { echo remote URL not scrubbed before pull; exit 1; }
  [ "$(cat "$2.git-token")" = "$SYNC_EXPECTED_TOKEN" ] || { echo token file not updated before pull; exit 1; }
  touch "$SYNC_PULL_CALLED"
  exit 0
fi
exec "$REAL_GIT_BIN" "$@"
`)
	if err := s.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce after token marker loss: %v", err)
	}
	if got, err := os.ReadFile(sentinel); err != nil || string(got) != "keep this clone" {
		t.Fatalf("sentinel after sync = %q, %v; want clone preserved", got, err)
	}
	if _, err := os.Stat(pullCalled); err != nil {
		t.Fatalf("normal pull was not called after token update: %v", err)
	}
	assertStoredTokenHash(t, s, token)

	const rotatedToken = "rotated-token"
	if err := os.WriteFile(s.tokenHashPath(), []byte(tokenHash(token)), 0o600); err != nil {
		t.Fatalf("write stale token hash: %v", err)
	}
	if err := store.Save(vaultconfig.Config{RepoURL: repoURL, OAuthToken: rotatedToken}); err != nil {
		t.Fatalf("Save second rotated token: %v", err)
	}
	called = false
	if err := s.WithReadyClone(context.Background(), func(string) error { called = true; return nil }); !errors.Is(err, ErrCloneNotReady) || called {
		t.Fatalf("WithReadyClone before stale token update = %v, called = %v; want ErrCloneNotReady without callback", err, called)
	}
	if err := os.Remove(pullCalled); err != nil {
		t.Fatalf("remove first pull marker: %v", err)
	}
	t.Setenv("SYNC_EXPECTED_HASH", tokenHash(rotatedToken))
	t.Setenv("SYNC_EXPECTED_TOKEN", rotatedToken)
	if err := s.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce after stale token marker: %v", err)
	}
	if got, err := os.ReadFile(sentinel); err != nil || string(got) != "keep this clone" {
		t.Fatalf("sentinel after stale token sync = %q, %v; want clone preserved", got, err)
	}
	if _, err := os.Stat(pullCalled); err != nil {
		t.Fatalf("normal pull was not called after stale token update: %v", err)
	}
	assertStoredTokenHash(t, s, rotatedToken)
	var readyPath string
	if err := s.WithReadyClone(context.Background(), func(path string) error { readyPath = path; return nil }); err != nil || readyPath != clonePath {
		t.Fatalf("WithReadyClone after token update = %q, %v; want %q and success", readyPath, err, clonePath)
	}
}

func assertStoredTokenHash(t *testing.T, syncer *Syncer, token string) {
	t.Helper()
	got, err := os.ReadFile(syncer.tokenHashPath())
	if err != nil || string(got) != tokenHash(token) || strings.Contains(string(got), token) {
		t.Fatalf("stored token hash = %q, %v; want only the expected token hash", got, err)
	}
}

func TestFailedCloneRemovesOldMarkers(t *testing.T) {
	store := testStore(t)
	if err := store.Save(vaultconfig.Config{RepoURL: filepath.Join(t.TempDir(), "missing-remote"), OAuthToken: "token"}); err != nil {
		t.Fatalf("Save config: %v", err)
	}
	clonePath := filepath.Join(t.TempDir(), "clone")
	if err := os.MkdirAll(filepath.Join(clonePath, ".git"), 0o755); err != nil {
		t.Fatalf("make old clone: %v", err)
	}
	if err := os.WriteFile(clonePath+activeRepoMarkerSuffix, []byte("old-repo"), 0o600); err != nil {
		t.Fatalf("write old repo marker: %v", err)
	}
	if err := os.WriteFile(clonePath+activeTokenHashMarkerSuffix, []byte(tokenHash("old-token")), 0o600); err != nil {
		t.Fatalf("write old token hash: %v", err)
	}

	s := New(clonePath, store, 0)
	if err := s.SyncOnce(context.Background()); err == nil {
		t.Fatal("SyncOnce with a missing remote succeeded")
	}
	for _, marker := range []string{s.markerPath(), s.tokenHashPath()} {
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("marker %q remains after failed clone, stat err = %v", marker, err)
		}
	}
}

// The token must never be part of the remote URL (which lands in .git/config) or of
// an argument; git gets it from the clone's own credential helper.
func TestCredentialHelperAnswersWithTokenFileAndKeepsRemoteTokenFree(t *testing.T) {
	const (
		token   = "ghu_secret_token"
		repoURL = "https://github.com/example/vault.git"
	)
	remote := initLocalRepo(t, "hello.md", "v1")
	clonePath := filepath.Join(t.TempDir(), "clone")
	if out, err := exec.Command("git", "clone", "-q", remote, clonePath).CombinedOutput(); err != nil {
		t.Fatalf("clone test repo: %v (%s)", err, out)
	}
	store := testStore(t)
	cfg := vaultconfig.Config{RepoURL: repoURL, OAuthToken: token}
	if err := store.Save(cfg); err != nil {
		t.Fatalf("Save config: %v", err)
	}
	s := New(clonePath, store, 0)
	if err := s.configureAuth(context.Background(), cfg); err != nil {
		t.Fatalf("configureAuth: %v", err)
	}

	gitConfig, err := os.ReadFile(filepath.Join(clonePath, ".git", "config"))
	if err != nil {
		t.Fatalf("read .git/config: %v", err)
	}
	if strings.Contains(string(gitConfig), token) {
		t.Fatalf(".git/config contains the token:\n%s", gitConfig)
	}
	if got, _ := exec.Command("git", "-C", clonePath, "config", "--get", "remote.origin.url").Output(); strings.TrimSpace(string(got)) != repoURL {
		t.Fatalf("origin URL = %q, want the token-free %q", got, repoURL)
	}
	info, err := os.Stat(s.tokenFilePath())
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("token file = %v, %v; want mode 0600", info, err)
	}

	// Ask real git what credentials it would send for this remote.
	cmd := exec.Command("git", "-C", clonePath, "credential", "fill")
	cmd.Stdin = strings.NewReader("protocol=https\nhost=github.com\npath=example/vault.git\n\n")
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=/bin/false")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git credential fill: %v (%s)", err, out)
	}
	if !strings.Contains(string(out), "username=x-access-token\n") || !strings.Contains(string(out), "password="+token+"\n") {
		t.Fatalf("git credential fill = %q, want x-access-token and the token", out)
	}
}

func TestCredentialHelperQuotesPathsWithSingleQuotes(t *testing.T) {
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "it's a token")
	if err := os.WriteFile(tokenFile, []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	helper := strings.TrimPrefix(credentialHelper(tokenFile), "!")
	out, err := exec.Command("sh", "-c", helper).CombinedOutput()
	if err != nil || string(out) != "username=x-access-token\npassword=tok\n" {
		t.Fatalf("helper output = %q, %v", out, err)
	}
}

func TestNoCredentialsForLocalRemotesOrEmptyToken(t *testing.T) {
	remote := initLocalRepo(t, "hello.md", "v1")
	clonePath := filepath.Join(t.TempDir(), "clone")
	store := testStore(t)
	cfg := vaultconfig.Config{RepoURL: remote, OAuthToken: "tok"}
	if err := store.Save(cfg); err != nil {
		t.Fatal(err)
	}
	s := New(clonePath, store, 0)
	if err := s.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce: %v", err)
	}
	if _, err := os.Stat(s.tokenFilePath()); !os.IsNotExist(err) {
		t.Fatalf("a local-path remote should not get a token file, stat err = %v", err)
	}
	if out, _ := exec.Command("git", "-C", clonePath, "config", "--local", "--get-all", "credential.helper").Output(); len(out) != 0 {
		t.Fatalf("local-path remote got credential.helper %q", out)
	}
}

func TestRedactStripsToken(t *testing.T) {
	if got := redact("error at https://ghu_secret@github.com/a/b.git", "ghu_secret"); got != "error at https://***@github.com/a/b.git" {
		t.Fatalf("redact = %q", got)
	}
}

func TestSyncOnceSerializesConcurrentAttemptsAndCopiesStatus(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "git-pull-lock")
	installFakeGit(t, `
if ! mkdir "$SYNC_TEST_LOCK" 2>/dev/null; then
  echo overlapping pull
  exit 1
fi
sleep 0.1
rmdir "$SYNC_TEST_LOCK"
`)
	t.Setenv("SYNC_TEST_LOCK", lockPath)
	s := configuredPullSyncer(t, "test-token")

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- s.SyncOnce(context.Background()) }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("SyncOnce: %v", err)
		}
	}

	status := s.Status()
	if status.LastAttemptAt == nil || status.LastSuccessAt == nil || status.LastError != "" {
		t.Fatalf("Status after successful concurrent attempts = %+v", status)
	}
	*status.LastSuccessAt = time.Time{}
	if s.Status().LastSuccessAt.IsZero() {
		t.Fatal("Status returned a pointer into the syncer's internal state")
	}
}

func TestSyncOnceCanceledWhileWaitingForLockDoesNotRecordAttempt(t *testing.T) {
	lastAttempt := time.Now().Add(-time.Minute)
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	deadlineCtx, cancelDeadline := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	t.Cleanup(cancelDeadline)
	tests := []struct {
		name    string
		ctx     context.Context
		wantErr error
	}{
		{
			name:    "canceled",
			ctx:     canceledCtx,
			wantErr: context.Canceled,
		},
		{
			name:    "deadline exceeded",
			ctx:     deadlineCtx,
			wantErr: context.DeadlineExceeded,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := New(filepath.Join(t.TempDir(), "clone"), testStore(t), 0)
			s.status = Status{LastAttemptAt: &lastAttempt, InProgress: true}
			s.syncSem <- struct{}{}

			err := s.SyncOnce(tc.ctx)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("SyncOnce error = %v, want %v", err, tc.wantErr)
			}
			status := s.Status()
			if status.LastAttemptAt == nil || !status.LastAttemptAt.Equal(lastAttempt) || status.LastError != "" || !status.InProgress {
				t.Fatalf("status changed while waiting for the lock: %+v", status)
			}
		})
	}
}

func TestSyncOnceRedactsPullErrorsAndTracksFailedAttempt(t *testing.T) {
	const secret = "vault-secret-for-redaction"
	installFakeGit(t, `printf 'remote denied credential %s\n' "$SYNC_TEST_TOKEN"; exit 1`)
	t.Setenv("SYNC_TEST_TOKEN", secret)
	s := configuredPullSyncer(t, secret)

	err := s.SyncOnce(context.Background())
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("SyncOnce error = %v, want a token-redacted failure", err)
	}
	status := s.Status()
	if status.LastAttemptAt == nil || status.LastSuccessAt != nil || status.LastError == "" || strings.Contains(status.LastError, secret) {
		t.Fatalf("Status after failed pull = %+v", status)
	}
}

func TestSyncOnceClearsPreviousErrorAndReportsInProgress(t *testing.T) {
	progressFile := filepath.Join(t.TempDir(), "sync-in-progress")
	installFakeGit(t, `if [ "$SYNC_TEST_FAIL" = "1" ]; then echo denied; exit 1; fi; touch "$SYNC_IN_PROGRESS"; sleep 0.2`)
	t.Setenv("SYNC_IN_PROGRESS", progressFile)
	t.Setenv("SYNC_TEST_FAIL", "1")
	s := configuredPullSyncer(t, "test-token")
	if err := s.SyncOnce(context.Background()); err == nil {
		t.Fatal("first SyncOnce succeeded; want test failure")
	}
	if s.Status().LastError == "" {
		t.Fatal("failed attempt did not record an error")
	}

	t.Setenv("SYNC_TEST_FAIL", "0")
	finished := make(chan error, 1)
	go func() { finished <- s.SyncOnce(context.Background()) }()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		status := s.Status()
		if status.InProgress {
			if status.LastError != "" {
				t.Fatalf("previous error remained during a new attempt: %+v", status)
			}
			break
		}
		time.Sleep(time.Millisecond)
	}
	if !s.Status().InProgress {
		t.Fatal("sync status never reported in_progress")
	}
	if err := <-finished; err != nil {
		t.Fatalf("second SyncOnce: %v", err)
	}
	if status := s.Status(); status.InProgress || status.LastError != "" {
		t.Fatalf("status after successful retry = %+v", status)
	}
}

func configuredPullSyncer(t *testing.T, token string) *Syncer {
	t.Helper()
	store := testStore(t)
	const repoURL = "https://github.com/example/vault.git"
	if err := store.Save(vaultconfig.Config{RepoURL: repoURL, OAuthToken: token}); err != nil {
		t.Fatalf("Save config: %v", err)
	}
	clonePath := filepath.Join(t.TempDir(), "clone")
	if err := os.MkdirAll(filepath.Join(clonePath, ".git"), 0o755); err != nil {
		t.Fatalf("make fake clone: %v", err)
	}
	if err := os.WriteFile(clonePath+activeRepoMarkerSuffix, []byte(repoURL), 0o600); err != nil {
		t.Fatalf("write active-repo marker: %v", err)
	}
	if err := os.WriteFile(clonePath+activeTokenHashMarkerSuffix, []byte(tokenHash(token)), 0o600); err != nil {
		t.Fatalf("write active-token-hash marker: %v", err)
	}
	if err := os.WriteFile(clonePath+activeAuthModeMarkerSuffix, []byte(authModeHelper), 0o600); err != nil {
		t.Fatalf("write active-auth-mode marker: %v", err)
	}
	return New(clonePath, store, 0)
}

func installFakeGit(t *testing.T, script string) {
	t.Helper()
	binDir := t.TempDir()
	path := filepath.Join(binDir, "git")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatalf("write fake git: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// A clone made before the credential helper has the right token hash but no auth-mode
// marker; the next sync must take the token out of its remote URL.
func TestSyncOnceScrubsTokenFromLegacyCloneRemote(t *testing.T) {
	const token = "legacy-token"
	remote := initLocalRepo(t, "hello.md", "v1")
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("find git: %v", err)
	}
	s := configuredPullSyncer(t, token)
	if err := os.RemoveAll(s.ClonePath); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(realGit, "clone", "-q", remote, s.ClonePath).CombinedOutput(); err != nil {
		t.Fatalf("clone test repo: %v (%s)", err, out)
	}
	legacyURL := "https://" + token + "@github.com/example/vault.git"
	if out, err := exec.Command(realGit, "-C", s.ClonePath, "remote", "set-url", "origin", legacyURL).CombinedOutput(); err != nil {
		t.Fatalf("set legacy remote: %v (%s)", err, out)
	}
	if err := os.WriteFile(s.markerPath(), []byte("https://github.com/example/vault.git"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(s.authModePath()); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REAL_GIT_BIN", realGit)
	installFakeGit(t, `
if [ "$1" = "-C" ] && [ "$3" = "pull" ]; then exit 0; fi
exec "$REAL_GIT_BIN" "$@"
`)
	if err := s.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce: %v", err)
	}
	config, err := os.ReadFile(filepath.Join(s.ClonePath, ".git", "config"))
	if err != nil || strings.Contains(string(config), token) {
		t.Fatalf(".git/config after sync = %q, %v; want the token gone", config, err)
	}
	if got, _ := os.ReadFile(s.authModePath()); string(got) != authModeHelper {
		t.Fatalf("auth-mode marker = %q, want %q", got, authModeHelper)
	}
}

// A note whose push failed waits in the clone as a commit. The next sync puts
// it on top of what others sent meanwhile, and sends it.
func TestSyncOnceSendsWaitingCommits(t *testing.T) {
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
		return string(out)
	}
	work := initLocalRepo(t, "hello.md", "v1")
	remote := filepath.Join(t.TempDir(), "remote.git")
	git(work, "clone", "-q", "--bare", work, remote)
	git(work, "remote", "add", "origin", remote)
	store := testStore(t)
	if err := store.Save(vaultconfig.Config{RepoURL: remote}); err != nil {
		t.Fatal(err)
	}
	clone := filepath.Join(t.TempDir(), "clone")
	s := New(clone, store, 0)
	if err := s.SyncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	git(clone, "config", "user.email", "test@example.com")
	git(clone, "config", "user.name", "Test")
	commitMore(t, clone, "waiting.md", "bekleyen")
	for _, name := range []string{"uncommitted.md", "foreign.md"} {
		if err := os.WriteFile(filepath.Join(clone, name), []byte("kayıtsız"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git(clone, "add", "uncommitted.md")
	commitMore(t, work, "other.md", "öteki")
	git(work, "push", "-q", "origin", "main")

	if err := s.SyncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := git(remote, "show", "main:waiting.md") + git(remote, "show", "main:other.md") + git(remote, "show", "main:uncommitted.md"); got != "bekleyenötekikayıtsız" {
		t.Fatalf("%q", got)
	}

	if got := git(remote, "ls-tree", "--name-only", "main"); strings.Contains(got, "foreign") {
		t.Fatalf("a file nobody asked for was sent: %q", got)
	}
	if err := os.Remove(filepath.Join(clone, "foreign.md")); err != nil {
		t.Fatal(err)
	}

	// Two versions of one line: nothing is thrown away, the clone stays usable.
	commitMore(t, clone, "hello.md", "benim")
	commitMore(t, work, "hello.md", "onun")
	git(work, "pull", "-q", "--rebase", "origin", "main")
	git(work, "push", "-q", "origin", "main")
	if err := s.SyncOnce(context.Background()); err == nil {
		t.Fatal("a conflict was not reported")
	}
	if got := git(clone, "show", "main:hello.md"); got != "benim" {
		t.Fatalf("%q", got)
	}
	if got := git(clone, "status", "--porcelain"); got != "" {
		t.Fatalf("the clone was left half way: %q", got)
	}
}
