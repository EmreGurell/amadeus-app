// Package projectenv makes sure a project's local git clone exists on THIS
// machine before a loop task starts (Amadeus#27 6d-2). Every environment
// that has already worked with a project keeps its existing clone
// untouched - Ensure only ever acts when repoDir does not exist yet, the
// gap 6d-1's design doc found: `internal/worktree.Create` needs repoDir to
// already be a real git repository, and nothing anywhere cloned one.
//
// Deliberately NOT a full sync/pull engine (unlike internal/memory/
// vaultsync, which keeps ONE fixed vault repo current on an interval) -
// once cloned, a project's repo is the loop task's own git operations to
// manage (branch/worktree/PR, Amadeus#27 6e), same as it always was on
// the owner's own PC.
package projectenv

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"amadeus/internal/envfilter"
)

// Credential is what CloneAtRef needs to authenticate the clone - the
// gateway's own POST /projects/:id/clone-credential response
// (dashboard-backend's ProjectsService.cloneCredential).
type Credential struct {
	RepoURL       string
	OAuthToken    string
	DefaultBranch string
}

// CredentialFunc fetches a Credential for one project. Called at most once
// per Ensure - never speculatively, since it costs a real backend round
// trip and (indirectly) proves the caller is a registered environment.
type CredentialFunc func(ctx context.Context) (Credential, error)

// ErrNotAllowedRoot is wrapped into Ensure's error when repoDir does not
// exist and falls outside every allowedRoot - cloning is refused rather
// than picking an unbounded location, matching the gateway's
// -allowed-project-roots flag's own doc comment.
var ErrNotAllowedRoot = fmt.Errorf("projectenv: hedef dizin -allowed-project-roots altında değil")

// Ensure makes repoDir a real local git clone if it is not one already.
// exists reports whether repoDir already looks like a real clone (injected
// so callers reuse internal/worktree.Exists without this package importing
// it just for one predicate - keeps projectenv dependency-free of the
// worktree package's own git-worktree-specific assumptions).
func Ensure(ctx context.Context, repoDir string, exists func(string) bool, allowedRoots []string, fetchCredential CredentialFunc) error {
	if exists(repoDir) {
		return nil
	}
	if !underAllowedRoot(repoDir, allowedRoots) {
		return fmt.Errorf("%w: %s", ErrNotAllowedRoot, repoDir)
	}
	cred, err := fetchCredential(ctx)
	if err != nil {
		return fmt.Errorf("projectenv: clone kimlik bilgisi alınamadı: %w", err)
	}
	return cloneAndCheckout(ctx, repoDir, cred)
}

// cloneAndCheckout clones into a TEMPORARY sibling directory and renames it
// onto repoDir only once the clone (and checkout, if requested) fully
// succeed - repoDir itself never exists in a half-written state. Without
// this, a clone killed partway through (the task's context cancelled by a
// lease loss/cancel request - see loop.go's processLoop - a network drop,
// or the gateway process itself dying) leaves a directory that satisfies
// Ensure's own `exists` check on the next attempt, so the project becomes
// permanently, silently un-cloneable on this environment: fetchCredential
// is never even called again, and the real cause is invisible - it only
// resurfaces later, and confusingly, at worktree.Create.
func cloneAndCheckout(ctx context.Context, repoDir string, cred Credential) error {
	parent := filepath.Dir(repoDir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return fmt.Errorf("projectenv: mkdir %s: %w", parent, err)
	}
	tmpDir, err := os.MkdirTemp(parent, filepath.Base(repoDir)+".tmp-*")
	if err != nil {
		return fmt.Errorf("projectenv: mkdtemp: %w", err)
	}
	succeeded := false
	defer func() {
		if !succeeded {
			_ = os.RemoveAll(tmpDir)
		}
	}()

	authURL := withToken(cred.RepoURL, cred.OAuthToken)
	cmd := envfilter.CommandContext(ctx, "git", "clone", authURL, tmpDir)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("projectenv: git clone: %w (%s)", err, redact(string(out), cred.OAuthToken))
	}
	if cred.DefaultBranch != "" {
		checkout := envfilter.CommandContext(ctx, "git", "-C", tmpDir, "checkout", cred.DefaultBranch)
		if out, err := checkout.CombinedOutput(); err != nil {
			return fmt.Errorf("projectenv: git checkout %s: %w (%s)", cred.DefaultBranch, err, redact(string(out), cred.OAuthToken))
		}
	}
	if err := os.Rename(tmpDir, repoDir); err != nil {
		return fmt.Errorf("projectenv: rename %s -> %s: %w", tmpDir, repoDir, err)
	}
	succeeded = true
	return nil
}

// underAllowedRoot reports whether repoDir (once cloned) would sit inside
// one of allowedRoots - an empty allowedRoots means "cloning disabled",
// the same fail-closed default -allowed-project-roots' own flag help text
// describes, not "anywhere is fine".
func underAllowedRoot(repoDir string, allowedRoots []string) bool {
	target := filepath.Clean(repoDir)
	for _, root := range allowedRoots {
		root = filepath.Clean(root)
		if target == root || strings.HasPrefix(target, root+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// withToken inserts an OAuth token into an https:// GitHub URL for an
// authenticated clone - same shape internal/memory/vaultsync's own
// withToken already uses for the vault repo, duplicated rather than
// exported: vaultsync stays a single-fixed-repo syncer, unrelated to
// arbitrary project cloning.
func withToken(repoURL, token string) string {
	if token == "" || !strings.HasPrefix(repoURL, "https://") {
		return repoURL
	}
	return "https://" + token + "@" + strings.TrimPrefix(repoURL, "https://")
}

// redact strips a token from command output before it reaches an error
// message or log line - the argv itself still carries it for the process
// list's duration (same tradeoff vaultsync's git clone already accepts;
// see docs/specs/06d-proje-ortami-hazirlama-tasarim.md's 6d-2 note).
func redact(s, token string) string {
	if token == "" {
		return s
	}
	return strings.ReplaceAll(s, token, "***")
}
