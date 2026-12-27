package skills

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
)

// How far codex 0.160.1 looks for a SKILL.md below a user-scope root, and how
// many entries this search reads before it gives up. The limit is above
// codex's own (20000 entries): stopping at the same number in another order
// could miss a skill codex found.
const (
	codexSkillScanDepth   = 6
	codexSkillScanEntries = 100_000
)

// codexSkillsConfigArgLimit bounds the one -c skills.config argument (an array
// override replaces, so it cannot be split over several). Linux refuses a
// single argument of 128 KiB; Windows a command line of 32767 characters. A
// list past the limit is an error: a cut list would leave skills on.
func codexSkillsConfigArgLimit() int {
	if runtime.GOOS == "windows" {
		return 24 << 10
	}
	return 120 << 10
}

// CodexBridgeSkillArgs is the -c override that disables, for one bridged Codex
// turn, every user-scope skill the agent was not assigned: what the profile
// does on the ordinary path, where --ignore-user-config does not drop it.
// provisionedHome is the CODEX_HOME the assigned skills were written to ("" for
// a turn with nothing assigned), otherHomes any further one the turn may run on.
//
// allowed holds for provisionedHome alone: a namesake in another root is not
// the skill Amadeus wrote, and is disabled like the rest (a branch of an older
// session runs on the account's home, where it would be live).
//
// The bridge searches deeper than the profile lists: codex follows directory
// symlinks and nested directories, and an account skill it finds that way is
// as unassigned as any other. Project-scope roots are not listed, the profile's
// own call. Nothing to disable yields no argument.
//
// Errors name the kind of root, never its path: they reach the gateway log.
func CodexBridgeSkillArgs(provisionedHome string, otherHomes []string, allowed CodexAllowed) ([]string, error) {
	return codexBridgeSkillArgs(provisionedHome, otherHomes, allowed, os.UserHomeDir)
}

func codexBridgeSkillArgs(provisionedHome string, otherHomes []string, allowed CodexAllowed, userHomeDir func() (string, error)) ([]string, error) {
	var homes []string
	kinds := map[string]string{}
	for _, home := range otherHomes {
		kinds[filepath.Join(home, "skills")] = "account skills"
	}
	if provisionedHome != "" {
		homes = append(homes, provisionedHome)
		kinds[filepath.Join(provisionedHome, "skills")] = "agent skills"
	}
	homes = append(homes, otherHomes...)
	// No names are passed on: which skills stay on is decided below, by file.
	unassigned, err := codexUnassignedSkills(homes, nil, userHomeDir, func(root string, _ map[string]bool) ([]string, error) {
		paths, err := codexSkillFiles(root)
		if err != nil {
			kind, ok := kinds[root]
			if !ok {
				kind = "user skills"
			}
			return nil, fmt.Errorf("scan %s: %w", kind, err)
		}
		return paths, nil
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCodexProfile, err)
	}
	// Codex matches a path rule by the file it resolves to, so an alias of an
	// assigned skill (a symlink in another root) would switch that skill off.
	var provisioned []os.FileInfo
	if provisionedHome != "" {
		for _, name := range allowed.SkillNames {
			if info, err := os.Stat(filepath.Join(provisionedHome, "skills", name)); err == nil {
				provisioned = append(provisioned, info)
			}
		}
	}
	seen := map[string]bool{}
	var rules []string
	for _, path := range unassigned {
		// Every listed SKILL.md is a regular file, so it is the provisioned one
		// exactly when its directory is. The file itself would not do: a hard
		// link in another directory is a path codex treats as another skill.
		if info, err := os.Stat(filepath.Dir(path)); err == nil && sameAsAny(info, provisioned) {
			continue
		}
		key := path
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			key = resolved
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		quoted, err := tomlString(path)
		if err != nil {
			// tomlString's error quotes the value, here a path.
			return nil, fmt.Errorf("%w: the path of an unassigned skill is not valid UTF-8 or contains a control character", ErrCodexProfile)
		}
		rules = append(rules, "{path="+quoted+",enabled=false}")
	}
	if len(rules) == 0 {
		return nil, nil
	}
	value := "skills.config=[" + strings.Join(rules, ",") + "]"
	if limit := codexSkillsConfigArgLimit(); len(value) > limit {
		return nil, fmt.Errorf("%w: disabling %d unassigned skills needs a %d byte argument, over the %d byte limit", ErrCodexProfile, len(rules), len(value), limit)
	}
	return []string{"-c", value}, nil
}

func sameAsAny(info os.FileInfo, others []os.FileInfo) bool {
	for _, other := range others {
		if os.SameFile(info, other) {
			return true
		}
	}
	return false
}

// scanErrorClass is what the operating system said, without the path a
// *fs.PathError carries.
func scanErrorClass(err error) error {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errno
	}
	return errors.New("directory cannot be read")
}

// codexSkillFiles lists every SKILL.md codex would find below root: nested
// directories, directory symlinks, hidden directories skipped. A missing root
// is empty and an unreadable one an error, as in unassignedSkillDirs. Below
// the root a directory this process may not read is one codex, run by the same
// user, cannot read either.
func codexSkillFiles(root string) ([]string, error) {
	type level struct {
		dir   string
		depth int
	}
	visited := map[string]bool{}
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		visited[resolved] = true
	}
	var paths []string
	entriesRead := 0
	for queue := []level{{dir: root}}; len(queue) > 0; queue = queue[1:] {
		current := queue[0]
		entries, err := os.ReadDir(current.dir)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) || (current.depth > 0 && errors.Is(err, fs.ErrPermission)) {
				continue
			}
			return nil, scanErrorClass(err)
		}
		if entriesRead += len(entries); entriesRead > codexSkillScanEntries {
			return nil, fmt.Errorf("more than %d entries", codexSkillScanEntries)
		}
		for _, entry := range entries {
			path := filepath.Join(current.dir, entry.Name())
			isDir := entry.IsDir()
			if entry.Type()&fs.ModeSymlink != 0 {
				info, err := os.Stat(path)
				if err != nil || !info.IsDir() {
					// Dangling, or a symlinked file: codex skips both, and a
					// rule on the link would hit the file it points at.
					continue
				}
				isDir = true
			}
			if !isDir {
				if entry.Name() == "SKILL.md" {
					paths = append(paths, path)
				}
				continue
			}
			if strings.HasPrefix(entry.Name(), ".") || current.depth >= codexSkillScanDepth {
				continue
			}
			resolved, err := filepath.EvalSymlinks(path)
			if err != nil || visited[resolved] {
				continue
			}
			visited[resolved] = true
			queue = append(queue, level{dir: path, depth: current.depth + 1})
		}
	}
	sort.Strings(paths)
	return paths, nil
}
