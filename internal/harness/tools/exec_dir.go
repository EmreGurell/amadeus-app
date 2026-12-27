package tools

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// errNotDirectory marks a Bash workdir that exists but is a file.
var errNotDirectory = errors.New("tools: not a directory")

// ExecDirPath is where a Bash command given this workdir argument really
// runs: path joined onto root (or taken as absolute), lexically cleaned, then
// symlink-resolved. joined is the pre-resolution path (set whenever path is
// usable, even if resolving fails); real is the directory the shell starts
// in. No scope or type check happens here.
//
// It is the ONE resolution shared by the tool (ResolveExecDir) and the
// approval gate's risk check (approval.RiskyIn): judging a command from a
// different directory than the one it runs in would put `..` somewhere else
// (x/link -> root: `cd ..` is x/ lexically, root's parent really).
func ExecDirPath(root, path string) (joined, real string, err error) {
	if strings.TrimSpace(path) == "" {
		return "", "", errors.New("tools: path is required")
	}
	if filepath.IsAbs(path) {
		joined = filepath.Clean(path)
	} else {
		joined = filepath.Join(root, filepath.Clean(path))
	}
	real, err = filepath.EvalSymlinks(joined)
	if err != nil {
		return joined, "", err
	}
	return joined, real, nil
}

// ResolveExecDir maps Bash's workdir argument to a directory a command may
// run in: relative to the session root or absolute, existing, a directory,
// and inside the session's WRITABLE scope (the root or a granted read-write
// root). Read-only roots - including the spill directory - are refused: a
// command run there could write into them.
//
// Same resolution as the file tools: the check runs on the symlink-resolved
// path, so `link -> /etc` is outside even though "link" is inside.
func (w *Workdir) ResolveExecDir(path string) (string, error) {
	joined, real, err := ExecDirPath(w.root, path)
	if joined == "" {
		return "", err
	}
	if err := w.checkSecretPath(joined, joined); err != nil {
		return "", err
	}
	if err != nil {
		return "", err
	}
	if err := w.checkSecretPath(joined, real); err != nil {
		return "", err
	}
	if !w.writablePath(joined, real) {
		return "", ErrOutsideWorkdir
	}
	info, err := os.Stat(real)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errNotDirectory
	}
	return real, nil
}
