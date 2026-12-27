package accounts

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var codexFileStore = regexp.MustCompile(`(?m)^\s*cli_auth_credentials_store\s*=\s*["']file["']\s*(?:#.*)?$`)
var codexSessionID = regexp.MustCompile(`^[a-fA-F0-9-]{16,64}$`)

// CodexAgentHome selects an isolated home only for the CLI/file-auth combination
// whose shared-file behavior is known. Unknown versions and storage modes retain
// the account home. Legacy sessions keep using the account's original state.
func CodexAgentHome(base string, account Account, agentID, sessionID string) (ConfigDir, bool, error) {
	dir, err := ResolveConfigDir(base, account)
	if err != nil || !codexHomeOwnershipSupported || account.Brand != "codex" || account.ConfigEnv != "CODEX_HOME" || agentID == "" {
		return dir, false, err
	}
	cfg, err := os.ReadFile(filepath.Join(dir.Path, "config.toml"))
	if err != nil && !os.IsNotExist(err) {
		return dir, false, nil
	}
	top := strings.SplitN(string(cfg), "\n[", 2)[0]
	count := strings.Count(top, "cli_auth_credentials_store")
	if count > 0 && (count != 1 || len(codexFileStore.FindAllString(top, -1)) != 1) {
		return dir, false, nil
	}
	accountRoot, err := filepath.EvalSymlinks(dir.Path)
	if err != nil {
		return dir, false, err
	}
	auth, err := filepath.EvalSymlinks(filepath.Join(accountRoot, "auth.json"))
	if err != nil {
		return dir, false, nil
	}
	rel, err := filepath.Rel(accountRoot, auth)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return dir, false, fmt.Errorf("codex home: auth outside account directory")
	}
	info, err := os.Stat(auth)
	if err != nil || !info.Mode().IsRegular() {
		return dir, false, nil
	}
	if !codexHomeOwnedByCurrentUser(info) {
		return dir, false, fmt.Errorf("codex home: auth owner mismatch")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, account.Command, "--version")
	cmd.Env = []string{}
	for _, key := range []string{"PATH", "HOME", "TMPDIR", "TEMP", "LANG", "LC_ALL", "LC_CTYPE"} {
		if value, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	version, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(version)) != "codex-cli 0.160.1" {
		return dir, false, nil
	}
	sum := sha256.Sum256([]byte(agentID))
	root := filepath.Join(dir.Path, ".amadeus-agents")
	home := filepath.Join(root, fmt.Sprintf("%x", sum))
	if sessionID != "" {
		if !codexSessionID.MatchString(sessionID) {
			return dir, false, nil
		}
		if !hasCodexSession(home, sessionID) {
			return dir, false, nil
		}
	}
	for _, path := range []string{root, home} {
		if err := os.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
			return dir, false, err
		}
		fi, err := os.Lstat(path)
		if err != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
			return dir, false, fmt.Errorf("codex home: unsafe directory")
		}
		if !codexHomeOwnedByCurrentUser(fi) || fi.Mode().Perm()&0077 != 0 {
			return dir, false, fmt.Errorf("codex home: unsafe owner or permissions")
		}
	}
	link := filepath.Join(home, "auth.json")
	if err := os.Symlink(auth, link); err != nil {
		if !os.IsExist(err) {
			return dir, false, err
		}
		target, err := os.Readlink(link)
		if err != nil || target != auth {
			return dir, false, fmt.Errorf("codex home: conflicting auth link")
		}
	}
	dir.Path = home
	return dir, true, nil
}

func hasCodexSession(home, id string) bool {
	for _, name := range []string{"sessions", "archived_sessions"} {
		found := false
		_ = filepath.WalkDir(filepath.Join(home, name), func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), "-"+id+".jsonl") {
				found = true
				return filepath.SkipAll
			}
			return nil
		})
		if found {
			return true
		}
	}
	return false
}
