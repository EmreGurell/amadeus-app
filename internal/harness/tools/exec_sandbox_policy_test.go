package tools

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"amadeus/internal/harness/sandbox"
)

func hasRule(rules []sandbox.Rule, op sandbox.Op, kind sandbox.Kind, value string) bool {
	for _, r := range rules {
		if r.Op == op && r.Kind == kind && r.Value == value {
			return true
		}
	}
	return false
}

func ruleIndex(rules []sandbox.Rule, op sandbox.Op, kind sandbox.Kind, value string) int {
	for i, r := range rules {
		if r.Op == op && r.Kind == kind && r.Value == value {
			return i
		}
	}
	return -1
}

func TestSandboxPolicyWriteRootsFollowTheSession(t *testing.T) {
	fakeHome(t)
	w, root := newTestWorkdir(t)
	granted, _ := filepath.EvalSymlinks(t.TempDir())
	readOnly, _ := filepath.EvalSymlinks(t.TempDir())
	allowed, _ := filepath.EvalSymlinks(t.TempDir())
	w.grants = map[string]bool{granted: true, readOnly: false}
	w.readOnlyRoots = []string{readOnly}
	w.ConfigurePathAccess([]string{allowed, filepath.Join(t.TempDir(), "missing")})

	p := w.sandboxPolicy(sandbox.KeychainDeny)
	got := map[string]bool{}
	for _, r := range p.WriteRoots {
		got[r] = true
	}
	for _, want := range []string{root, granted, allowed} {
		if !got[want] {
			t.Errorf("write roots %v lack %s", p.WriteRoots, want)
		}
	}
	if got[readOnly] {
		t.Errorf("a read-only root %s became writable", readOnly)
	}
	for r := range got {
		if strings.Contains(r, "missing") {
			t.Errorf("a root that does not exist was listed: %s", r)
		}
	}
}

// "~/Documents,~": a session may be opened anywhere under home, while its
// commands do not get the whole of home to write in.
func TestSandboxPolicyWiderRootIsNotAWriteRoot(t *testing.T) {
	home, _ := filepath.EvalSymlinks(fakeHome(t))
	docs, project := filepath.Join(home, "Documents"), filepath.Join(home, "Projects", "app")
	for _, d := range []string{docs, project} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	w, err := NewWorkdir(project)
	if err != nil {
		t.Fatal(err)
	}
	has := func(want string) bool {
		for _, r := range w.sandboxPolicy(sandbox.KeychainDeny).WriteRoots {
			if r == want {
				return true
			}
		}
		return false
	}
	w.ConfigurePathAccess([]string{docs, home})
	if !has(project) || !has(docs) || has(home) {
		t.Errorf("project %v, documents %v, home %v; want true, true, false", has(project), has(docs), has(home))
	}
	other := filepath.Join(home, "Projects", "other")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := w.GrantRoot(other, true); err != nil || !has(other) {
		t.Errorf("a folder under home cannot be granted: %v", err)
	}
	// Alone, a root keeps its meaning.
	w.ConfigurePathAccess([]string{home})
	if !has(home) {
		t.Error("the only allowed root is no write root")
	}
}

func TestSandboxPolicyDoesNotCarryACallsOneTimeGrant(t *testing.T) {
	fakeHome(t)
	w, _ := newTestWorkdir(t)
	extra, _ := filepath.EvalSymlinks(t.TempDir())
	w.calls = map[string]pathGrant{"call-1": {root: extra, write: true}}
	p := w.sandboxPolicy(sandbox.KeychainDeny)
	for _, r := range p.WriteRoots {
		if r == extra {
			t.Fatalf("a one-time grant for a file tool call reached Bash: %v", p.WriteRoots)
		}
	}
}

func TestSandboxPolicyDeniesEverySecretRowFromTheTable(t *testing.T) {
	home := fakeHome(t)
	w, _ := newTestWorkdir(t)
	p := w.sandboxPolicy(sandbox.KeychainDeny)
	// One lock for the table: every secret row anchored at home that applies
	// to paths becomes a read AND write denial. A row added tomorrow is
	// covered without touching the sandbox.
	for _, row := range ProtectedPaths() {
		if row.Class != PathSecret || row.external || row.rootOnly {
			continue
		}
		for _, rel := range row.home {
			full := filepath.Join(home, filepath.FromSlash(rel))
			if !hasRule(p.Rules, sandbox.DenyRead, sandbox.Subpath, full) {
				t.Errorf("row %s: no read denial for %s", row.ID, full)
			}
			if !hasRule(p.Rules, sandbox.DenyWrite, sandbox.Subpath, full) {
				t.Errorf("row %s: no write denial for %s", row.ID, full)
			}
		}
	}
	// Spot checks named in the brief.
	for _, rel := range []string{".ssh", ".aws", ".gnupg", ".kube", ".config/gh", ".netrc", ".amadeus/secrets"} {
		if !hasRule(p.Rules, sandbox.DenyRead, sandbox.Subpath, filepath.Join(home, filepath.FromSlash(rel))) {
			t.Errorf("no read denial for ~/%s", rel)
		}
	}
	// The macOS user library is only an access-root guard, not a path rule:
	// denying it whole would break every toolchain.
	if hasRule(p.Rules, sandbox.DenyRead, sandbox.Subpath, filepath.Join(home, "Library")) {
		t.Error("~/Library must not be denied whole")
	}
}

func TestSandboxPolicySSHKeepsKnownHostsConfigAndPublicKeysReadable(t *testing.T) {
	fakeHome(t)
	w, _ := newTestWorkdir(t)
	p := w.sandboxPolicy(sandbox.KeychainDeny)
	var deny, allow = -1, -1
	for i, r := range p.Rules {
		if r.Op == sandbox.DenyRead && r.Kind == sandbox.Subpath && strings.HasSuffix(r.Value, "/.ssh") {
			deny = i
		}
		if r.Op == sandbox.AllowRead && r.Kind == sandbox.Regex && strings.Contains(r.Value, "known_hosts") {
			allow = i
		}
	}
	if deny < 0 || allow < 0 || allow < deny {
		t.Fatalf("ssh: the read denial (%d) must come before the known_hosts/config allowance (%d)", deny, allow)
	}
}

func TestSandboxPolicyProtectedFilesAreWriteDeniedAfterTheRootAllows(t *testing.T) {
	home := fakeHome(t)
	w, _ := newTestWorkdir(t)
	p := w.sandboxPolicy(sandbox.KeychainDeny)
	for _, rel := range []string{".zshrc", ".zshenv", ".zprofile", ".bashrc", ".bash_profile", ".profile", ".gitconfig"} {
		if !hasRule(p.Rules, sandbox.DenyWrite, sandbox.Literal, filepath.Join(home, rel)) {
			t.Errorf("no write denial for ~/%s", rel)
		}
	}
	var patterns []string
	for _, r := range p.Rules {
		if r.Op == sandbox.DenyWrite && r.Kind == sandbox.Regex {
			patterns = append(patterns, r.Value)
		}
	}
	denied := func(path string) bool {
		for _, pat := range patterns {
			// The patterns use only constructs Go's regexp shares with Seatbelt's.
			if ok, err := regexp.MatchString(pat, path); err == nil && ok {
				return true
			}
		}
		return false
	}
	// What must be closed, in every letter case, at any depth.
	for _, path := range []string{
		"/r/.git/hooks/pre-commit", "/r/.git/hooks", "/r/.git/config", "/r/.git/config.worktree",
		"/r/.GIT/hooks/x", "/r/.Git/Config", "/r/sub/.git/HOOKS/x",
		"/r/.git/worktrees/w/config", "/r/.git/worktrees/w/hooks/x", "/r/.git/modules/m/hooks/x", "/r/.git/modules/a/b/config",
		"/r/.git", "/r/sub/.git", "/r/.GIT", "/r/x/.gIt",
		"/r/.claude/settings.json", "/r/.codex/config.toml", "/r/.mcp.json",
	} {
		if !denied(path) {
			t.Errorf("writing %s is not denied", path)
		}
	}
	// .git as a whole stays writable (index, objects, refs): only hooks, config
	// and the entry itself are closed; look-alike names are not touched.
	for _, path := range []string{
		"/r/.git/index", "/r/.git/index.lock", "/r/.git/objects/ab/cdef", "/r/.git/refs/heads/main", "/r/.git/HEAD",
		"/r/.gitignore", "/r/.github/workflows/ci.yml", "/r/.gitattributes", "/r/x.git", "/r/.git/logs/HEAD",
	} {
		if denied(path) {
			t.Errorf("writing %s is denied; git add/commit would break", path)
		}
	}
}

func TestSandboxPolicyPrivateKeyNamesAreDeniedEverywhereButPublicHalvesStayReadable(t *testing.T) {
	fakeHome(t)
	w, _ := newTestWorkdir(t)
	p := w.sandboxPolicy(sandbox.KeychainDeny)
	var deny, allow = -1, -1
	for i, r := range p.Rules {
		if r.Kind != sandbox.Regex {
			continue
		}
		if r.Op == sandbox.DenyRead && strings.Contains(r.Value, "id_") {
			deny = i
		}
		if r.Op == sandbox.AllowRead && strings.Contains(r.Value, "pub") && strings.Contains(r.Value, "id_") {
			allow = i
		}
	}
	if deny < 0 || allow < deny {
		t.Fatalf("private key read denial at %d, public half allowance at %d", deny, allow)
	}
}

func TestSandboxPolicyStateRootIsClosedAndItsScratchWorkdirReopened(t *testing.T) {
	fakeHome(t)
	state, _ := filepath.EvalSymlinks(t.TempDir())
	scratch := filepath.Join(state, "chat", "workspaces")
	own := filepath.Join(scratch, "chat-1")
	if err := os.MkdirAll(own, 0o755); err != nil {
		t.Fatal(err)
	}
	w, err := NewWorkdir(own)
	if err != nil {
		t.Fatal(err)
	}
	w.ProtectStateRootForWrites(state, scratch)
	p := w.sandboxPolicy(sandbox.KeychainDeny)
	closeW := ruleIndex(p.Rules, sandbox.DenyWrite, sandbox.Subpath, state)
	closeR := ruleIndex(p.Rules, sandbox.DenyRead, sandbox.Subpath, state)
	openW := ruleIndex(p.Rules, sandbox.AllowWrite, sandbox.Subpath, w.Root())
	openR := ruleIndex(p.Rules, sandbox.AllowRead, sandbox.Subpath, w.Root())
	if closeW < 0 || closeR < 0 {
		t.Fatalf("state root not closed (write %d, read %d): %v", closeW, closeR, p.Rules)
	}
	if openW < closeW || openR < closeR {
		t.Fatalf("the scratch workdir must be reopened AFTER the state root is closed (write %d>%d, read %d>%d)", openW, closeW, openR, closeR)
	}
}

func TestSandboxPolicyStateRootStaysClosedToAWorkdirOutsideScratch(t *testing.T) {
	fakeHome(t)
	state, _ := filepath.EvalSymlinks(t.TempDir())
	scratch := filepath.Join(state, "chat", "workspaces")
	other := filepath.Join(state, "memory")
	for _, d := range []string{scratch, other} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	w, err := NewWorkdir(other)
	if err != nil {
		t.Fatal(err)
	}
	w.ProtectStateRootForWrites(state, scratch)
	p := w.sandboxPolicy(sandbox.KeychainDeny)
	if hasRule(p.Rules, sandbox.AllowWrite, sandbox.Subpath, w.Root()) {
		t.Fatal("a workdir elsewhere in the state root was reopened")
	}
}

func TestSandboxPolicyReadOnlyRootsInAProtectedStoreStayReadable(t *testing.T) {
	fakeHome(t)
	store, _ := filepath.EvalSymlinks(t.TempDir())
	att := filepath.Join(store, "att-1")
	if err := os.MkdirAll(att, 0o755); err != nil {
		t.Fatal(err)
	}
	w, _ := newTestWorkdir(t)
	w.readOnlyRoots = []string{att}
	w.ProtectRootExceptReadOnlyRoots(store)
	p := w.sandboxPolicy(sandbox.KeychainDeny)
	closeR := ruleIndex(p.Rules, sandbox.DenyRead, sandbox.Subpath, store)
	openR := ruleIndex(p.Rules, sandbox.AllowRead, sandbox.Subpath, att)
	if closeR < 0 || openR < closeR {
		t.Fatalf("protected store read denial %d, attachment reopened at %d", closeR, openR)
	}
	if hasRule(p.Rules, sandbox.AllowWrite, sandbox.Subpath, att) {
		t.Error("a read-only root became writable")
	}
}

func TestSandboxPolicyGitFileLayoutDeniesTheRealGitDirsHooksAndConfig(t *testing.T) {
	fakeHome(t)
	w, root := newTestWorkdir(t)
	// A linked worktree: .git is a file naming the real git dir, which names
	// the common dir whose hooks and config every worktree uses.
	common := filepath.Join(t.TempDir(), "main.git")
	gitdir := filepath.Join(common, "worktrees", "wt")
	for _, d := range []string{gitdir, filepath.Join(common, "hooks")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(gitdir, "commondir"), []byte("../..\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".git"), []byte("gitdir: "+gitdir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := w.sandboxPolicy(sandbox.KeychainDeny)
	realCommon, _ := filepath.EvalSymlinks(common)
	realGit, _ := filepath.EvalSymlinks(gitdir)
	for _, want := range []struct {
		kind  sandbox.Kind
		value string
	}{
		{sandbox.Subpath, filepath.Join(realCommon, "hooks")},
		{sandbox.Literal, filepath.Join(realCommon, "config")},
		{sandbox.Subpath, filepath.Join(realGit, "hooks")},
		{sandbox.Literal, filepath.Join(realGit, "config.worktree")},
	} {
		if !hasRule(p.Rules, sandbox.DenyWrite, want.kind, want.value) {
			t.Errorf("no write denial for %s", want.value)
		}
	}
}

func TestSandboxPolicyRefusesAControlCharacterRoot(t *testing.T) {
	fakeHome(t)
	w, _ := newTestWorkdir(t)
	w.grants = map[string]bool{"/tmp/evil\nroot": true}
	p := w.sandboxPolicy(sandbox.KeychainDeny)
	if _, err := sandbox.Profile(p); err == nil {
		t.Fatal("a root with a newline reached a profile")
	}
}

// The sandbox can turn a table row into a path rule only when the row is made
// of home paths, path components or the private key prefixes. A secret row
// with a name function of its own would silently be left out of the cage, so
// adding one must fail here until the sandbox learns it.
func TestEverySecretRowIsExpressibleAsASandboxRule(t *testing.T) {
	for _, row := range ProtectedPaths() {
		if row.Class != PathSecret || row.external || row.rootOnly || row.grantedOnly {
			continue
		}
		if row.name != nil && row.ID != "private-key" {
			t.Errorf("secret row %q matches by a name function; exec_sandbox.go cannot render it, so the cage would not hide it", row.ID)
		}
		if row.leaf != nil {
			t.Errorf("secret row %q matches by a leaf function; exec_sandbox.go cannot render it", row.ID)
		}
		if len(row.home) == 0 && len(row.components) == 0 && row.name == nil {
			t.Errorf("secret row %q has no home path or component", row.ID)
		}
	}
}
