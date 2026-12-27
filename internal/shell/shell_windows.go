//go:build windows

package shell

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
)

// ErrNoShell is what a command gets on a Windows without Git.
var ErrNoShell = errors.New("bu bilgisayarda komut kabuğu yok; Git for Windows kur (git-scm.com) ve yeniden dene")

// Path is the shell commands are run with: the one of Git for Windows, which
// Claude Code needs there too. Its bin\sh.exe sets the PATH of the Unix tools
// up; the sh.exe beside them does not. bash.exe of Windows itself (WSL) is
// another system with other paths, so the PATH is searched for git, not sh.
func Path() (string, error) {
	var roots []string
	if git, err := exec.LookPath("git.exe"); err == nil && filepath.IsAbs(git) {
		// <root>\cmd\git.exe, or <root>\bin\git.exe
		roots = append(roots, filepath.Dir(filepath.Dir(git)))
	}
	for _, base := range []string{os.Getenv("ProgramFiles"), filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs"), os.Getenv("ProgramFiles(x86)")} {
		if filepath.IsAbs(base) {
			roots = append(roots, filepath.Join(base, "Git"))
		}
	}
	for _, root := range roots {
		sh := filepath.Join(root, "bin", "sh.exe")
		if info, err := os.Stat(sh); err == nil && info.Mode().IsRegular() {
			return sh, nil
		}
	}
	return "", ErrNoShell
}
