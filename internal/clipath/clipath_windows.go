//go:build windows

package clipath

import (
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/sys/windows/registry"
)

var mu sync.Mutex

func refresh() {
	mu.Lock()
	defer mu.Unlock()
	var dirs []string
	home, _ := os.UserHomeDir()
	if home != "" {
		dirs = append(dirs, filepath.Join(home, ".local", "bin"))
	}
	dirs = append(dirs, filepath.SplitList(os.Getenv("PATH"))...)
	dirs = append(dirs, registryPath(registry.CURRENT_USER, `Environment`)...)
	dirs = append(dirs, registryPath(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`)...)
	if local := os.Getenv("LOCALAPPDATA"); local != "" {
		dirs = append(dirs,
			filepath.Join(local, "Programs", "OpenAI", "Codex", "bin"),
			filepath.Join(local, "agy", "bin"),
			filepath.Join(local, "Microsoft", "WinGet", "Links"))
	}
	if roaming := os.Getenv("APPDATA"); roaming != "" {
		dirs = append(dirs, filepath.Join(roaming, "npm"))
	}
	next := strings.Join(arrange(dirs), string(os.PathListSeparator))
	if next != "" && next != os.Getenv("PATH") {
		_ = os.Setenv("PATH", next)
	}
}

func registryPath(root registry.Key, name string) []string {
	key, err := registry.OpenKey(root, name, registry.QUERY_VALUE)
	if err != nil {
		return nil
	}
	defer key.Close()
	value, kind, err := key.GetStringValue("Path")
	if err != nil {
		return nil
	}
	if kind == registry.EXPAND_SZ {
		if full, err := registry.ExpandString(value); err == nil {
			value = full
		}
	}
	return filepath.SplitList(value)
}
