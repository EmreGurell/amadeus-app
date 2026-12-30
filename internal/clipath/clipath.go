// Package clipath keeps the gateway's PATH fit for finding the claude, codex
// and agy commands on Windows. Elsewhere it only adds the folder of a Node.js
// that a version manager put where a shell alone looks.
//
// Three things go wrong on Windows without it. An installer writes its folder to
// the user's PATH in the registry, which a program that is already running
// never sees. npm installs a batch file, and a batch file's arguments go
// through cmd.exe, which mangles the quotes and line breaks of a prompt; the
// real program lies deeper in the package. And the Claude desktop app may
// register a claude.exe of its own among the store's aliases.
package clipath

import (
	"os"
	"path/filepath"
	"strings"
)

// Refresh brings the process's PATH up to date. Cheap enough to be called
// whenever a command was not found or a login is about to start.
func Refresh() { refresh() }

// arrange is the search order: every folder once, a folder with an npm batch
// file behind the folder of the program it stands for, the store's aliases last.
func arrange(dirs []string) []string {
	var out, last []string
	seen := map[string]bool{}
	add := func(list *[]string, dir string) {
		if key := strings.ToLower(filepath.Clean(dir)); !seen[key] {
			seen[key] = true
			*list = append(*list, dir)
		}
	}
	for _, dir := range dirs {
		dir = strings.Trim(strings.TrimSpace(dir), `"`)
		if dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		if strings.EqualFold(filepath.Base(dir), "WindowsApps") {
			add(&last, dir)
			continue
		}
		for _, native := range npmPrograms(dir) {
			add(&out, native)
		}
		add(&out, dir)
	}
	return append(out, last...)
}

// npmPrograms are the folders of the real programs behind dir's batch files.
func npmPrograms(dir string) []string {
	modules := filepath.Join(dir, "node_modules")
	var out []string
	for _, tool := range []struct{ batch, program string }{
		{"claude.cmd", filepath.Join(modules, "@anthropic-ai", "claude-code", "bin", "claude.exe")},
		{"codex.cmd", filepath.Join(modules, "@openai", "codex", "node_modules", "@openai", "codex-win32-*", "vendor", "*", "bin", "codex.exe")},
		{"codex.cmd", filepath.Join(modules, "@openai", "codex-win32-*", "vendor", "*", "bin", "codex.exe")},
	} {
		if info, err := os.Stat(filepath.Join(dir, tool.batch)); err != nil || !info.Mode().IsRegular() {
			continue
		}
		found, _ := filepath.Glob(tool.program)
		for _, program := range found {
			// The package leaves a small placeholder where its download failed.
			if info, err := os.Stat(program); err == nil && info.Mode().IsRegular() && info.Size() > 64<<10 {
				out = append(out, filepath.Dir(program))
			}
		}
	}
	return out
}
