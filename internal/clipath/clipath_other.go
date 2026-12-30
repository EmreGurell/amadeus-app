//go:build !windows

package clipath

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

var mu sync.Mutex

// refresh adds the Node.js of nvm or Volta when npx is not found otherwise: both
// put it on the PATH in the shell's own start-up file, which an app opened from
// the Dock never reads. At the end, so it hides no other program.
func refresh() {
	mu.Lock()
	defer mu.Unlock()
	if _, err := exec.LookPath("npx"); err == nil {
		return
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	if dir := managedNode(home); dir != "" {
		_ = os.Setenv("PATH", strings.Trim(os.Getenv("PATH")+string(os.PathListSeparator)+dir, string(os.PathListSeparator)))
	}
}

// managedNode is the folder of the newest nvm Node.js, else Volta's.
func managedNode(home string) string {
	found, _ := filepath.Glob(filepath.Join(home, ".nvm", "versions", "node", "v*", "bin", "npx"))
	best, version := "", [3]int{}
	for _, npx := range found {
		dir := filepath.Dir(npx)
		var v [3]int
		for i, part := range strings.SplitN(strings.TrimPrefix(filepath.Base(filepath.Dir(dir)), "v"), ".", 3) {
			v[i], _ = strconv.Atoi(part)
		}
		if best == "" || v[0] > version[0] || v[0] == version[0] && (v[1] > version[1] || v[1] == version[1] && v[2] > version[2]) {
			best, version = dir, v
		}
	}
	if best != "" {
		return best
	}
	if dir := filepath.Join(home, ".volta", "bin"); exists(filepath.Join(dir, "npx")) {
		return dir
	}
	return ""
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
