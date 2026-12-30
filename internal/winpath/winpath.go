// Package winpath says which folders of a Windows computer are a person's to
// work in. On a Mac that is the home folder; on Windows projects live anywhere
// on the drives (C:\Projects, D:\Code). It only looks at the text of a path, so
// it can be tried on every system.
package winpath

import (
	"os"
	"path/filepath"
	"strings"
)

// EveryDrive, as an allowed root, stands for the ordinary folders of every
// drive. A drive that is added later counts too, and one that is away (a
// network drive) is never touched for another one's folder.
const EveryDrive = `*:\`

// Ordinary says whether real, a full resolved path, is an ordinary folder on a
// drive: not the drive itself, not a hidden folder or one of the system's or of
// the other people, not a network share, and not in home or around it (home has
// rules of its own).
func Ordinary(home, real string) bool {
	home, real = clean(home), clean(real)
	if len(real) < 4 || real[1] != ':' || real[2] != '/' || within(home, real) || within(real, home) {
		return false
	}
	top, _, _ := strings.Cut(real[3:], "/")
	switch top {
	case "windows", "windows.old", "program files", "program files (x86)", "programdata", "documents and settings", "recovery", "boot", "perflogs", "system volume information":
		return false
	case "users":
		return len(home) > 1 && home[:2] != real[:2]
	}
	return !strings.HasPrefix(top, ".") && !strings.HasPrefix(top, "$")
}

// Roots is roots with EveryDrive replaced by the drive of real, when real is an
// ordinary folder on it, and left out otherwise.
func Roots(roots []string, real string) []string {
	out := make([]string, 0, len(roots))
	for _, root := range roots {
		if root != EveryDrive {
			out = append(out, root)
			continue
		}
		home, err := os.UserHomeDir()
		if err != nil {
			continue
		}
		if resolved, err := filepath.EvalSymlinks(home); err == nil {
			home = resolved
		}
		if Ordinary(home, real) {
			out = append(out, real[:2]+`\`)
		}
	}
	return out
}

func clean(p string) string {
	return strings.TrimRight(strings.ReplaceAll(strings.ToLower(p), `\`, "/"), "/")
}

func within(dir, p string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }
