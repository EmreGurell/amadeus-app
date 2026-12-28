package approval

import (
	"os"
	"path/filepath"
	"strings"

	"amadeus/internal/harness/tools"
)

func riskyDirectoryChange(segment shellSegment, root, cwd string) bool {
	if len(segment.words) != 2 || segment.words[0] != "cd" || segment.redirected || strings.HasPrefix(segment.words[1], "-") {
		return true
	}
	if segment.words[1] == "" || strings.ContainsAny(segment.words[1], "$~*?[]") {
		return true
	}
	target := filepath.Clean(absoluteTarget(segment.words[1], cwd))
	if outsideWriteRoot(target, root, cwd) {
		return true
	}
	info, err := os.Stat(target)
	return err != nil || !info.IsDir()
}

// cdState is where a shell stands after a chain of cd (N11). logical is $PWD,
// what `cd ..` walks back from under the default -L; physical has symlinks
// resolved, what a relative file name is opened from (and what `cd -P ..`
// walks back from). The two differ once a cd goes through a symlink, and a
// later cd is judged under both readings.
type cdState struct{ logical, physical string }

// cdTo is the state after `cd target` from s. ok is false - the cd escapes or
// cannot be followed - when the target is not plain text, or when under
// either reading the result is not an existing directory inside root's write
// scope (outsideWriteRoot, the same scope RiskyIn judges writes by).
func cdTo(s cdState, target, root string) (cdState, bool) {
	if target == "" || strings.HasPrefix(target, "-") || strings.ContainsAny(target, "$~*?[]") {
		return s, false
	}
	logical := filepath.Clean(absoluteTarget(target, s.logical))
	physical, err := filepath.EvalSymlinks(absoluteTarget(target, s.physical))
	if err != nil {
		return s, false
	}
	for _, p := range []string{logical, physical} {
		if outsideWriteRoot(p, root, root) {
			return s, false
		}
		if info, err := os.Stat(p); err != nil || !info.IsDir() {
			return s, false
		}
	}
	return cdState{logical: logical, physical: physical}, true
}

func outsideWriteRoot(target, root, cwd string) bool {
	if target == "" || strings.ContainsAny(target, "$~*?[]") {
		return true
	}
	target = shellPath(target)
	if !filepath.IsAbs(target) {
		realCwd, err := filepath.EvalSymlinks(cwd)
		if err != nil {
			return true
		}
		target = absoluteTarget(target, realCwd)
	}
	path, err := tools.ResolvePathForCreate(target)
	if err != nil {
		return true
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return true
	}
	if underPath(path, realRoot) {
		return false
	}
	for _, tmp := range []string{"/tmp", os.TempDir()} {
		if realTmp, err := filepath.EvalSymlinks(tmp); err == nil && underPath(path, realTmp) {
			return false
		}
	}
	return true
}

func absoluteTarget(target, cwd string) string {
	target = shellPath(target)
	if filepath.IsAbs(target) {
		return target
	}
	return cwd + string(filepath.Separator) + target
}

func underPath(path, root string) bool {
	relative, err := filepath.Rel(root, path)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func riskyMovePaths(words []string, root, cwd string) bool {
	paths, target, ok := movePaths(words[1:])
	if !ok || outsideWriteRoot(target, root, cwd) {
		return true
	}
	for _, path := range paths {
		if outsideWriteRoot(path, root, cwd) {
			return true
		}
	}
	return false
}

func movePaths(words []string) ([]string, string, bool) {
	var paths []string
	target := ""
	options := true
	for index := 0; index < len(words); index++ {
		word := words[index]
		switch {
		case options && word == "--":
			options = false
		case options && (word == "-t" || word == "--target-directory"):
			index++
			if index >= len(words) {
				return nil, "", false
			}
			target = words[index]
		case options && strings.HasPrefix(word, "--target-directory="):
			target = strings.TrimPrefix(word, "--target-directory=")
			if target == "" {
				return nil, "", false
			}
		case options && strings.HasPrefix(word, "-"):
			if !knownMoveOption(word) {
				return nil, "", false
			}
		default:
			paths = append(paths, word)
		}
	}
	if target != "" {
		return paths, target, len(paths) > 0
	}
	if len(paths) < 2 {
		return nil, "", false
	}
	return paths[:len(paths)-1], paths[len(paths)-1], true
}

func knownMoveOption(word string) bool {
	switch word {
	case "--force", "--interactive", "--no-clobber", "--verbose", "--no-target-directory", "--update", "--backup", "--strip-trailing-slashes":
		return true
	}
	return !strings.HasPrefix(word, "--") && len(word) > 1 && strings.Trim(word[1:], "finvTub") == ""
}
