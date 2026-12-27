// Package vaultsync keeps a local git clone of the vault repo selected via
// the dashboard's repo picker (see internal/vaultconfig) up to date. The
// gateway never assumes which repo - it re-clones when the configured repo_url
// changes or the clone is missing, and otherwise just pulls.
package vaultsync

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"amadeus/internal/envfilter"
	"amadeus/internal/vaultconfig"
)

const (
	activeRepoMarkerSuffix      = ".active-repo"
	activeTokenHashMarkerSuffix = ".active-token-hash"
	// activeAuthModeMarkerSuffix records how the clone authenticates. Clones made
	// before the credential helper kept the token in .git/config's remote URL;
	// a missing or different marker makes the next sync scrub that URL.
	activeAuthModeMarkerSuffix = ".active-auth-mode"
	authModeHelper             = "credential-helper-v1"
	tokenFileSuffix            = ".git-token"
	runSyncTimeout             = 5 * time.Minute
)

// ErrSyncLockWaitCanceled identifies an operation canceled before it could
// acquire the semaphore shared by sync and vault-write operations.
var ErrSyncLockWaitCanceled = errors.New("vaultsync: sync lock wait canceled")

// ErrCloneNotReady means the local clone does not match the currently
// configured repository and token.
var ErrCloneNotReady = errors.New("vaultsync: clone does not match configured repository")

// Syncer clones/pulls the configured vault repo into ClonePath.
type Syncer struct {
	ClonePath   string
	ConfigStore *vaultconfig.Store
	Interval    time.Duration
	syncSem     chan struct{}
	statusMu    sync.RWMutex
	status      Status
}

// Status is the in-memory result of the most recent sync attempt.
type Status struct {
	LastAttemptAt *time.Time `json:"last_attempt_at"`
	LastSuccessAt *time.Time `json:"last_success_at"`
	LastError     string     `json:"last_error"`
	InProgress    bool       `json:"in_progress"`
}

// New returns a Syncer. interval <= 0 falls back to 5 minutes.
func New(clonePath string, store *vaultconfig.Store, interval time.Duration) *Syncer {
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	return &Syncer{ClonePath: clonePath, ConfigStore: store, Interval: interval, syncSem: make(chan struct{}, 1)}
}

func (s *Syncer) markerPath() string {
	return s.ClonePath + activeRepoMarkerSuffix
}

func (s *Syncer) tokenHashPath() string {
	return s.ClonePath + activeTokenHashMarkerSuffix
}

func (s *Syncer) authModePath() string {
	return s.ClonePath + activeAuthModeMarkerSuffix
}

// tokenFilePath holds the OAuth token (0600) for the clone's credential helper.
// It lives next to the clone, not inside it, so it never appears in .git/config.
func (s *Syncer) tokenFilePath() string {
	return s.ClonePath + tokenFileSuffix
}

// credentialHelper is a git credential helper that answers with the token file's
// content. Git runs "!..." helpers through the shell, so the path is single-quoted.
func credentialHelper(tokenFile string) string {
	quoted := "'" + strings.ReplaceAll(tokenFile, "'", `'\''`) + "'"
	return `!f() { echo username=x-access-token; printf 'password=%s\n' "$(cat ` + quoted + `)"; }; f`
}

// writeTokenFile stores the token for the credential helper. Only https remotes
// with a token use it; anything else (local paths) needs no credentials.
func (s *Syncer) writeTokenFile(cfg vaultconfig.Config) error {
	if cfg.OAuthToken == "" || !strings.HasPrefix(cfg.RepoURL, "https://") {
		if err := os.Remove(s.tokenFilePath()); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("vaultsync: remove token file: %w", err)
		}
		return nil
	}
	if err := os.WriteFile(s.tokenFilePath(), []byte(cfg.OAuthToken), 0o600); err != nil {
		return fmt.Errorf("vaultsync: write token file: %w", err)
	}
	return nil
}

// configureAuth points origin at the token-free URL and installs the clone's own
// credential helper (after an empty entry, so a system helper such as the macOS
// keychain cannot answer first). Plain "git pull" / "git push" in the clone then
// authenticate without the token ever being part of a URL or an argument.
func (s *Syncer) configureAuth(ctx context.Context, cfg vaultconfig.Config) error {
	if err := s.writeTokenFile(cfg); err != nil {
		return err
	}
	git := func(args ...string) ([]byte, error) {
		return envfilter.CommandContext(ctx, "git", append([]string{"-C", s.ClonePath}, args...)...).CombinedOutput()
	}
	if out, err := git("remote", "set-url", "origin", cfg.RepoURL); err != nil {
		return fmt.Errorf("vaultsync: git remote set-url: %w (%s)", err, redact(string(out), cfg.OAuthToken))
	}
	// Exit status 5 = nothing to unset; not an error here.
	_, _ = git("config", "--local", "--unset-all", "credential.helper")
	if cfg.OAuthToken != "" && strings.HasPrefix(cfg.RepoURL, "https://") {
		for _, value := range []string{"", credentialHelper(s.tokenFilePath())} {
			if out, err := git("config", "--local", "--add", "credential.helper", value); err != nil {
				return fmt.Errorf("vaultsync: git config credential.helper: %w (%s)", err, redact(string(out), cfg.OAuthToken))
			}
		}
	}
	if err := os.WriteFile(s.authModePath(), []byte(authModeHelper), 0o600); err != nil {
		return fmt.Errorf("vaultsync: write auth mode: %w", err)
	}
	return nil
}

// SyncOnce clones if the configured repo changed or nothing is cloned yet.
// Token changes update the existing clone's origin before pulling. A nil
// config is a no-op.
func (s *Syncer) SyncOnce(ctx context.Context) error {
	return s.withSyncLock(ctx, func() error {
		attemptAt := time.Now()
		s.statusMu.Lock()
		s.status.LastAttemptAt = &attemptAt
		s.status.LastError = ""
		s.status.InProgress = true
		s.statusMu.Unlock()
		defer func() {
			s.statusMu.Lock()
			s.status.InProgress = false
			s.statusMu.Unlock()
		}()

		configured, err := s.syncConfiguredRepo(ctx)
		s.statusMu.Lock()
		if err != nil {
			s.status.LastError = err.Error()
			s.statusMu.Unlock()
			return err
		}
		if configured {
			successAt := time.Now()
			s.status.LastSuccessAt = &successAt
		}
		s.statusMu.Unlock()
		return nil
	})
}

// WithReadyClone serializes a vault write with sync operations and only calls
// fn when the clone markers match the repository and token currently in config.
func (s *Syncer) WithReadyClone(ctx context.Context, fn func(string) error) error {
	return s.withSyncLock(ctx, func() error {
		if s.ConfigStore == nil {
			return ErrCloneNotReady
		}
		cfg, err := s.ConfigStore.Load()
		if err != nil {
			return fmt.Errorf("vaultsync: load config: %w", err)
		}
		if cfg == nil {
			return ErrCloneNotReady
		}

		activeRepo, repoErr := os.ReadFile(s.markerPath())
		activeTokenHash, tokenErr := os.ReadFile(s.tokenHashPath())
		if repoErr != nil || tokenErr != nil || string(activeRepo) != cfg.RepoURL || string(activeTokenHash) != tokenHash(cfg.OAuthToken) || !isGitRepo(s.ClonePath) {
			return ErrCloneNotReady
		}
		return fn(s.ClonePath)
	})
}

func (s *Syncer) withSyncLock(ctx context.Context, fn func() error) error {
	select {
	case s.syncSem <- struct{}{}:
		defer func() { <-s.syncSem }()
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("%w: %w", ErrSyncLockWaitCanceled, err)
		}
		return fn()
	case <-ctx.Done():
		return fmt.Errorf("%w: %w", ErrSyncLockWaitCanceled, ctx.Err())
	}
}

// SyncNow is the request-oriented name for SyncOnce.
func (s *Syncer) SyncNow(ctx context.Context) error {
	return s.SyncOnce(ctx)
}

// Status returns a read-only snapshot of the latest attempt.
func (s *Syncer) Status() Status {
	s.statusMu.RLock()
	defer s.statusMu.RUnlock()
	status := s.status
	if status.LastAttemptAt != nil {
		attemptAt := *status.LastAttemptAt
		status.LastAttemptAt = &attemptAt
	}
	if status.LastSuccessAt != nil {
		successAt := *status.LastSuccessAt
		status.LastSuccessAt = &successAt
	}
	return status
}

func (s *Syncer) syncConfiguredRepo(ctx context.Context) (bool, error) {
	cfg, err := s.ConfigStore.Load()
	if err != nil {
		return false, fmt.Errorf("vaultsync: load config: %w", err)
	}
	if cfg == nil {
		return false, nil
	}

	activeRepo, _ := os.ReadFile(s.markerPath())
	activeTokenHash, _ := os.ReadFile(s.tokenHashPath())
	activeAuthMode, _ := os.ReadFile(s.authModePath())
	needsClone := string(activeRepo) != cfg.RepoURL || !isGitRepo(s.ClonePath)

	if needsClone {
		return true, s.clone(ctx, *cfg)
	}
	if string(activeTokenHash) != tokenHash(cfg.OAuthToken) || string(activeAuthMode) != authModeHelper {
		if err := s.updateRemoteToken(ctx, *cfg); err != nil {
			return false, err
		}
	}
	return true, s.pull(ctx, cfg.OAuthToken)
}

// Run calls SyncOnce immediately, then on every Interval, until ctx is done.
// Errors are non-fatal - they're returned to onError so the caller can log
// them without killing the loop over a transient network blip.
func (s *Syncer) Run(ctx context.Context, onError func(error)) {
	if err := s.runSyncOnce(ctx); err != nil && onError != nil {
		onError(err)
	}
	ticker := time.NewTicker(s.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.runSyncOnce(ctx); err != nil && onError != nil {
				onError(err)
			}
		}
	}
}

func (s *Syncer) runSyncOnce(ctx context.Context) error {
	syncCtx, cancel := context.WithTimeout(ctx, runSyncTimeout)
	defer cancel()
	return s.SyncOnce(syncCtx)
}

func (s *Syncer) clone(ctx context.Context, cfg vaultconfig.Config) error {
	for _, marker := range []string{s.markerPath(), s.tokenHashPath(), s.authModePath(), s.tokenFilePath()} {
		if err := os.Remove(marker); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("vaultsync: remove clone marker: %w", err)
		}
	}
	if err := os.RemoveAll(s.ClonePath); err != nil {
		return fmt.Errorf("vaultsync: clean clone path: %w", err)
	}

	// The helper is passed per command for the clone itself; configureAuth makes it permanent.
	if err := s.writeTokenFile(cfg); err != nil {
		return err
	}
	args := []string{}
	if _, err := os.Stat(s.tokenFilePath()); err == nil {
		args = append(args, "-c", "credential.helper=", "-c", "credential.helper="+credentialHelper(s.tokenFilePath()))
	}
	args = append(args, "clone", cfg.RepoURL, s.ClonePath)
	cmd := envfilter.CommandContext(ctx, "git", args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		_ = os.Remove(s.tokenFilePath())
		return fmt.Errorf("vaultsync: git clone: %w (%s)", err, redact(string(out), cfg.OAuthToken))
	}
	if err := s.configureAuth(ctx, cfg); err != nil {
		return err
	}

	if err := os.WriteFile(s.tokenHashPath(), []byte(tokenHash(cfg.OAuthToken)), 0o600); err != nil {
		return fmt.Errorf("vaultsync: write token hash: %w", err)
	}
	if err := os.WriteFile(s.markerPath(), []byte(cfg.RepoURL), 0o600); err != nil {
		return fmt.Errorf("vaultsync: write marker: %w", err)
	}
	return nil
}

// updateRemoteToken refreshes an existing clone after a token rotation, and moves
// a clone that still has the token in its remote URL to the credential helper.
func (s *Syncer) updateRemoteToken(ctx context.Context, cfg vaultconfig.Config) error {
	if err := s.configureAuth(ctx, cfg); err != nil {
		return err
	}
	if err := os.WriteFile(s.tokenHashPath(), []byte(tokenHash(cfg.OAuthToken)), 0o600); err != nil {
		return fmt.Errorf("vaultsync: write token hash: %w", err)
	}
	return nil
}

func tokenHash(token string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(token)))
}

func (s *Syncer) pull(ctx context.Context, token string) error {
	git := func(args ...string) (string, error) {
		out, err := envfilter.CommandContext(ctx, "git", append([]string{"-C", s.ClonePath}, args...)...).CombinedOutput()
		return redact(strings.TrimSpace(string(out)), token), err
	}
	// A note written here whose commit failed is staged already. Only that: a
	// file the gateway did not write is never sent.
	if _, err := git("diff", "--cached", "--quiet"); err != nil {
		if out, err := git("commit", "-m", "chore(vault): amadeus"); err != nil {
			return fmt.Errorf("vaultsync: git commit: %w (%s)", err, out)
		}
	}
	// Notes committed here that an earlier push could not send go on top of
	// what the remote has, and are sent now.
	ahead, err := git("rev-list", "--count", "@{upstream}..HEAD")
	if err != nil || ahead == "0" {
		if out, err := git("pull", "--ff-only"); err != nil {
			return fmt.Errorf("vaultsync: git pull: %w (%s)", err, out)
		}
		return nil
	}
	if out, err := git("pull", "--rebase"); err != nil {
		_, _ = envfilter.Command("git", "-C", s.ClonePath, "rebase", "--abort").CombinedOutput()
		return fmt.Errorf("vaultsync: git pull: %w (%s)", err, out)
	}
	if out, err := git("push"); err != nil {
		return fmt.Errorf("vaultsync: git push: %w (%s)", err, out)
	}
	return nil
}

func isGitRepo(path string) bool {
	info, err := os.Stat(path + "/.git")
	return err == nil && info != nil
}

// redact strips a token from command output before it reaches an error
// message or log line.
func redact(s, token string) string {
	if token == "" {
		return s
	}
	return strings.ReplaceAll(s, token, "***")
}
