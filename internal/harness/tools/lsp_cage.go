package tools

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"

	"amadeus/internal/gwtemp"
	"amadeus/internal/harness/sandbox"
)

// LSPCagePolicy is the cage of a language server (H8.4a), whatever the Bash
// sandbox setting is: no network, writes only in writeRoot (the server's own
// cache directory), reads like the Bash cage (the hidden home directories, the
// protected path table, the gateway's own files and private directory, the
// keychain stay closed) plus the managed directory's programs.
//
// projectRoot is the project the server works on; "" opens no listing.
//
// A managed directory that holds a hidden home directory (the home itself,
// ~/.amadeus) is refused: reopening it for reading would open the state with it.
func LSPCagePolicy(writeRoot, managedDir, projectRoot string) (sandbox.Policy, error) {
	homes := HomeSpellings()
	var home string
	if len(homes) > 0 {
		home = homes[0]
	}
	managedDir = filepath.Clean(managedDir)
	if !filepath.IsAbs(managedDir) || managedDir == string(filepath.Separator) {
		return sandbox.Policy{}, fmt.Errorf("lsp: the managed directory %q is not a usable path", managedDir)
	}
	for _, h := range homes {
		for _, hidden := range sandbox.HomeHidden {
			if pathWithinRoot(managedDir, filepath.Join(h, filepath.FromSlash(hidden.Rel))) {
				return sandbox.Policy{}, fmt.Errorf("lsp: the managed directory holds %s, which is closed to commands", hidden.Rel)
			}
		}
		if pathsEqual(managedDir, h) {
			return sandbox.Policy{}, fmt.Errorf("lsp: the managed directory is the home directory")
		}
	}
	policy := sandbox.Policy{WriteRoots: []string{writeRoot}, Keychain: sandbox.KeychainDeny}
	if home != "" {
		policy.Home = homes[:1]
	}
	// The programs are read from the managed directory (it may sit under the
	// closed ~/.amadeus); the other projects' caches in it stay closed.
	// The server walks its own paths with lstat, so every directory above the
	// two places it may use must stay statable even where a closed home
	// directory (~/.amadeus) is among them; nothing but metadata is opened.
	for _, place := range []string{managedDir, writeRoot} {
		for dir := filepath.Dir(place); dir != string(filepath.Separator) && dir != "."; dir = filepath.Dir(dir) {
			policy.Rules = append(policy.Rules, sandbox.Rule{Op: sandbox.AllowMeta, Kind: sandbox.Literal, Value: dir})
		}
	}
	policy.Rules = append(policy.Rules, sandbox.Rule{Op: sandbox.AllowRead, Kind: sandbox.Subpath, Value: managedDir})
	// The other projects' caches stay closed: everything under cache/ but this
	// server's own directory (the pattern covers the given and the resolved spelling).
	for _, cache := range lspSpellings(filepath.Join(managedDir, "cache")) {
		policy.Rules = append(policy.Rules, sandbox.Rule{Op: sandbox.DenyRead, Kind: sandbox.Regex,
			Value: "^" + regexp.QuoteMeta(cache) + "/[^/]+(/|$)"})
	}
	policy.Rules = append(policy.Rules, sandbox.Rule{Op: sandbox.AllowRead, Kind: sandbox.Subpath, Value: writeRoot})
	policy.Rules = append(policy.Rules, tableRules(home)...)
	prot := sandbox.CurrentProtection()
	// The gateway lists a custom -lsp-dir among the paths a command must not
	// write, and the profile closes those LAST, which would shut the server's
	// own cache (inside that directory) too. The directory itself is dropped
	// from the list; what it holds stays closed all the same: the cage writes
	// nowhere but the server's own cache directory, and the manifest, the
	// programs and the install's temporary names are denied by name here.
	managedSpellings := lspSpellings(managedDir)
	for _, p := range prot.Write {
		if !slices.ContainsFunc(managedSpellings, func(m string) bool { return pathsEqual(m, p) }) {
			policy.ProtectWrite = append(policy.ProtectWrite, p)
		}
	}
	policy.ProtectAll = prot.All
	// "go list ./..." gives up the whole walk at a directory it cannot list, and
	// the packages after it are silently missing. So the names in the project's
	// closed directories can be listed; what the files hold stays closed. Not for
	// a root that has the home directory in it.
	if real, err := filepath.EvalSymlinks(projectRoot); projectRoot != "" && err == nil && !lspNoListing(real, homes) {
		policy.ListDirs = []string{real}
	}
	for _, m := range managedSpellings {
		for _, name := range []string{"manifest.json", ".manifest.json.new"} {
			policy.Rules = append(policy.Rules, sandbox.Rule{Op: sandbox.DenyWrite, Kind: sandbox.Literal, Value: filepath.Join(m, name)})
		}
		policy.Rules = append(policy.Rules, sandbox.Rule{Op: sandbox.DenyWrite, Kind: sandbox.Subpath, Value: filepath.Join(m, "versions")})
	}
	policy.Private = gwtemp.Path()
	return policy, nil
}

// lspNoListing: root has the home directory in it, or lies in one of its
// closed directories.
func lspNoListing(root string, homes []string) bool {
	closed := rootGuardHomePaths()
	for _, e := range sandbox.HomeHidden {
		closed = append(closed, e.Rel)
	}
	return slices.ContainsFunc(homes, func(h string) bool {
		return pathWithinRoot(root, h) || slices.ContainsFunc(closed, func(rel string) bool {
			return pathWithinRoot(filepath.Join(h, filepath.FromSlash(rel)), root)
		})
	})
}

// lspSpellings is a path as given and, when it differs, with its symbolic
// links resolved (/var is /private/var on macOS: the kernel sees the second).
func lspSpellings(p string) []string {
	out := []string{p}
	if real, err := filepath.EvalSymlinks(p); err == nil && real != p {
		out = append(out, real)
	} else if err != nil {
		// Not created yet: resolve the deepest parent that exists.
		dir, base := filepath.Dir(p), filepath.Base(p)
		if real, err := filepath.EvalSymlinks(dir); err == nil && real != dir {
			out = append(out, filepath.Join(real, base))
		}
	}
	return out
}
