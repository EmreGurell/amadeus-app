package lsp

import (
	"context"
	"encoding/json"
	"go/build"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"amadeus/internal/harness/sandbox"
)

// RefReport is an answer to References and what is known of its completeness.
type RefReport struct {
	Locations []Location
	// Missing: directories of the project whose Go package the server did not
	// load; uses in them are not in Locations.
	Missing []string
	// Unchecked: whether the whole project was loaded could not be found out.
	Unchecked bool
}

// missingPackages compares the packages gopls holds with the directories that
// have Go files. gopls does not say when its first load stopped half way
// (measured: "go list" gives up at a directory it cannot read, and gopls still
// reports "Finished loading packages."), so the answer cannot be trusted alone.
func (s *server) missingPackages(ctx context.Context, root string) (missing []string, ok bool) {
	s.mu.Lock()
	files, truncated, whole := s.scan, s.scanTruncated, s.whole
	s.mu.Unlock()
	if whole {
		return nil, true
	}
	if truncated {
		return nil, false
	}
	mods := map[string]bool{} // directories with a go.mod
	for f := range files {
		if filepath.Base(f) == "go.mod" {
			mods[filepath.Dir(f)] = true
		}
	}
	var uris []string
	for d := range mods {
		uris = append(uris, fileURI(d))
	}
	if len(uris) == 0 {
		return nil, true // no module: gopls works file by file, there is no whole to miss
	}
	sort.Strings(uris)
	raw, err := s.cl.Call(ctx, "workspace/executeCommand", map[string]any{
		"command": "gopls.packages", "arguments": []any{map[string]any{"Files": uris, "Recursive": true, "Mode": 0}},
	})
	if err != nil {
		return nil, false
	}
	var rep struct {
		Packages []struct{ Path, ModulePath string }
		Module   map[string]struct{ GoMod string }
	}
	if json.Unmarshal(raw, &rep) != nil {
		return nil, false
	}
	loaded := map[string]bool{} // package directories
	known := map[string]bool{}  // modules with at least one package loaded
	for _, p := range rep.Packages {
		mod, ok := pathOfURI(rep.Module[p.ModulePath].GoMod)
		if !ok || p.ModulePath == "" {
			continue
		}
		dir := filepath.Dir(mod)
		known[dir] = true
		if p.Path == p.ModulePath {
			loaded[dir] = true
		} else if rel, ok := strings.CutPrefix(p.Path, p.ModulePath+"/"); ok {
			loaded[filepath.Join(dir, filepath.FromSlash(rel))] = true
		}
	}
	// The members a go.work names belong to the project wherever they are; one
	// outside root was not scanned, so nothing can be said about it.
	outside := false
	for _, use := range directives(filepath.Join(root, "go.work"), "use") {
		dir := filepath.FromSlash(use)
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(root, dir)
		}
		if within(root, dir) {
			known[filepath.Clean(dir)] = true
		} else {
			outside = true
		}
	}
	missing = unloadedDirs(root, files, mods, known, loaded)
	if outside && len(missing) == 0 {
		return nil, false
	}
	if len(missing) == 0 {
		s.mu.Lock()
		s.whole = true
		s.mu.Unlock()
	}
	return missing, true
}

// unloadedDirs are the directories with a Go file this build would compile that
// are not among loaded. A nested module the server does not work on (known) is
// not part of the project.
func unloadedDirs(root string, files map[string]fileStat, mods, known, loaded map[string]bool) []string {
	closed := sandbox.CurrentProtection().All
	bc := build.Default
	bc.CgoEnabled = false // the server's own setting (serverEnv)
	ignored := map[string]func(string) bool{}
	want := map[string]bool{}
	for f := range files {
		dir, name := filepath.Dir(f), filepath.Base(f)
		if want[dir] || loaded[dir] || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		// The gateway's own closed directories: the server cannot read them, and
		// this check does not either.
		if slices.ContainsFunc(closed, func(c string) bool { return inside(c, dir) }) {
			continue
		}
		mod := dir
		for !mods[mod] && within(root, filepath.Dir(mod)) && filepath.Dir(mod) != mod {
			mod = filepath.Dir(mod)
		}
		if !mods[mod] || (mod != root && !known[mod]) {
			continue
		}
		rel, err := filepath.Rel(mod, dir)
		if err != nil || notAPackageDir(rel) {
			continue
		}
		if ignored[mod] == nil {
			ignored[mod] = ignoreDirectives(filepath.Join(mod, "go.mod"))
		}
		if ignored[mod](filepath.ToSlash(rel)) {
			continue
		}
		if match, err := bc.MatchFile(dir, name); err != nil || match {
			want[dir] = true
		}
	}
	out := make([]string, 0, len(want))
	for d := range want {
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}

// notAPackageDir: "./..." does not walk into these.
func notAPackageDir(rel string) bool {
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if part == "testdata" || (part != "." && strings.HasPrefix(part, ".")) || strings.HasPrefix(part, "_") {
			return true
		}
	}
	return false
}

// directives are the paths of one directive (ignore, use) of a go.mod or
// go.work, on a line of its own or in a block.
func directives(file, verb string) []string {
	var pats []string
	data, err := ReadRegular(file, 1<<20)
	if err != nil {
		return nil
	}
	block := false
	for _, line := range strings.Split(string(data), "\n") {
		line, _, _ = strings.Cut(line, "//")
		f := strings.Fields(line)
		switch {
		case len(f) == 0:
		case block && f[0] == ")":
			block = false
		case block:
			pats = append(pats, strings.Trim(f[0], "\"`"))
		case f[0] == verb && len(f) > 1 && f[1] == "(":
			block = true
		case f[0] == verb && len(f) > 1:
			pats = append(pats, strings.Trim(f[1], "\"`"))
		}
	}
	return pats
}

// ignoreDirectives reads the ignore directives of a go.mod: "./x" is x at the
// module's root, "x" is an x at any depth.
func ignoreDirectives(gomod string) func(rel string) bool {
	pats := directives(gomod, "ignore")
	return func(rel string) bool {
		for _, p := range pats {
			c := path.Clean(p)
			if rel == c || strings.HasPrefix(rel, c+"/") {
				return true
			}
			if !strings.HasPrefix(p, "./") && strings.Contains("/"+rel+"/", "/"+c+"/") {
				return true
			}
		}
		return false
	}
}
