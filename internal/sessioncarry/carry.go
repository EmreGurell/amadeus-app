// Package sessioncarry keeps an account's CLI chats across a new login.
//
// Every login gets a config directory of its own (<base>/<placeholder>), and
// the account's record is then pointed at it. The CLI keeps a chat's file in
// the config directory it ran with, so after a new login the chats stayed in
// the earlier directory and resuming one ended with "No conversation found
// with session ID". Ensure runs before a chat is resumed: when the chat's file
// is not in the account's directory, it is copied from an earlier directory of
// the SAME login identity. It looks at the moment of need, so chats left behind
// by any earlier login are found as well.
package sessioncarry

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// sessionID is the shape of a Claude session and a Codex thread id. It holds no
// character that means something in a path or a glob pattern.
var sessionID = regexp.MustCompile(`^[a-fA-F0-9-]{16,64}$`)

// mu lets one copy run at a time.
var mu sync.Mutex

// Ensure makes sure that the chat id of brand has its file in configDir. It
// copies the newest one found in the other directories under baseDir that are
// logged in as the same person and organization, and reports whether it did. No
// file anywhere is not an error: the CLI then answers for itself. The source is
// only read, and a file already in configDir is never replaced.
func Ensure(brand, baseDir, configDir, id string) (bool, error) {
	if (brand != "claude" && brand != "codex") || baseDir == "" || !sessionID.MatchString(id) {
		return false, nil
	}
	mu.Lock()
	defer mu.Unlock()
	if len(find(brand, configDir, id)) > 0 {
		return false, nil
	}
	who := identity(brand, configDir)
	if who == "" {
		return false, nil
	}
	base, err := filepath.Abs(baseDir)
	if err != nil {
		return false, err
	}
	siblings, err := os.ReadDir(base)
	if err != nil {
		return false, err
	}
	var newest session
	for _, entry := range siblings {
		dir := filepath.Join(base, entry.Name())
		if !entry.IsDir() || dir == filepath.Clean(configDir) { // a link is not a directory here
			continue
		}
		for _, s := range find(brand, dir, id) {
			if (newest.path == "" || s.mod.After(newest.mod)) && identity(brand, dir) == who {
				newest = s
			}
		}
	}
	if newest.path == "" {
		return false, nil
	}
	if err := copyNew(newest, filepath.Join(configDir, newest.rel)); err != nil {
		return false, err
	}
	return true, nil
}

type session struct {
	path string
	rel  string // where the CLI looks for it, below a config directory
	mod  time.Time
}

// find lists the chat's regular files in a config directory. A Codex agent's
// own home (accounts.CodexAgentHome) lies inside the account's; a chat from
// there is carried to the account's home, where such a chat is resumed when the
// agent's home does not have it.
func find(brand, dir, id string) []session {
	roots, pattern := []string{dir}, filepath.Join("projects", "*", id+".jsonl")
	if brand == "codex" {
		pattern = filepath.Join("sessions", "*", "*", "*", "rollout-*-"+id+".jsonl")
		if homes, err := os.ReadDir(filepath.Join(dir, ".amadeus-agents")); err == nil {
			for _, home := range homes {
				if home.IsDir() {
					roots = append(roots, filepath.Join(dir, ".amadeus-agents", home.Name()))
				}
			}
		}
	}
	var out []session
	for _, root := range roots {
		// fs.Glob over the root, so nothing in the directory's own path is
		// read as a pattern.
		names, err := fs.Glob(os.DirFS(root), filepath.ToSlash(pattern))
		if err != nil {
			continue
		}
		for _, name := range names {
			rel := filepath.FromSlash(name)
			path := filepath.Join(root, rel)
			if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() {
				out = append(out, session{path: path, rel: rel, mod: info.ModTime()})
			}
		}
	}
	return out
}

// identity names who a config directory is logged in as: the person and the
// organization. Empty when either is unknown, and then nothing is carried: one
// login's chats must not reach another's.
func identity(brand, dir string) string {
	var person, org string
	if brand == "claude" {
		var file struct {
			Account struct {
				Email string `json:"emailAddress"`
				Org   string `json:"organizationUuid"`
			} `json:"oauthAccount"`
		}
		if !readJSON(filepath.Join(dir, ".claude.json"), &file) {
			return ""
		}
		person, org = file.Account.Email, file.Account.Org
	} else {
		var file struct {
			Tokens struct {
				IDToken   string `json:"id_token"`
				AccountID string `json:"account_id"`
			} `json:"tokens"`
		}
		if !readJSON(filepath.Join(dir, "auth.json"), &file) {
			return ""
		}
		parts := strings.Split(file.Tokens.IDToken, ".")
		if len(parts) != 3 {
			return ""
		}
		payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
		if err != nil {
			return ""
		}
		var claims struct {
			Email string `json:"email"`
		}
		if json.Unmarshal(payload, &claims) != nil {
			return ""
		}
		person, org = claims.Email, file.Tokens.AccountID
	}
	if person == "" || org == "" {
		return ""
	}
	return strings.ToLower(person) + "\n" + org
}

func readJSON(path string, into any) bool {
	data, err := os.ReadFile(path)
	return err == nil && json.Unmarshal(data, into) == nil
}

// copyNew writes the file under a temporary name next to target and then links
// it to its own: the CLI never sees half a chat, and a file that appeared
// meanwhile stays as it is.
func copyNew(from session, target string) error {
	in, err := os.Open(from.path)
	if err != nil {
		return err
	}
	defer in.Close()
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	out, err := os.CreateTemp(dir, ".carry-*.tmp") // 0600
	if err != nil {
		return err
	}
	defer os.Remove(out.Name())
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Sync()
	}
	if err = errors.Join(err, out.Close()); err != nil {
		return err
	}
	if err := os.Chtimes(out.Name(), from.mod, from.mod); err != nil {
		return err
	}
	if err := os.Link(out.Name(), target); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return nil
}
