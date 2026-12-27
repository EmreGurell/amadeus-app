package lsp

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"amadeus/internal/envfilter"
	"amadeus/internal/harness/sandbox"
)

// StartSpec is what a server start needs.
type StartSpec struct {
	Lang     Lang
	Root     string // project root: the server's working directory
	Dir      string // the managed directory
	CacheDir string // the one place the server may write
	Manifest Manifest
}

// CageFunc builds the policy of a server's cage: writes only in writeRoot,
// reads of the managed directory opened. The caller (the tool layer) owns the
// gateway's protected path rules; this package adds no rule of its own.
type CageFunc func(writeRoot, managedDir, projectRoot string) (sandbox.Policy, error)

// Launcher starts real servers inside the cage.
type Launcher struct {
	Cage CageFunc
	// Getenv reads the gateway's environment for GOMODCACHE only; nil is os.Getenv.
	Getenv func(string) string
}

// Start runs the server of spec.Lang. There is no way to run without the cage:
// a policy that cannot be built, or a cage that cannot be applied, is an error.
func (l *Launcher) Start(spec StartSpec) (*Process, error) {
	if l == nil || l.Cage == nil {
		return nil, errors.New("lsp: no cage configured")
	}
	for _, d := range []string{"tmp", "home", "gocache", "gopls"} {
		if err := os.MkdirAll(filepath.Join(spec.CacheDir, d), 0o700); err != nil {
			return nil, fmt.Errorf("lsp: cache directory: %w", err)
		}
	}
	argv, err := serverArgv(spec)
	if err != nil {
		return nil, err
	}
	policy, err := l.Cage(spec.CacheDir, spec.Dir, spec.Root)
	if err != nil {
		return nil, err
	}
	policy.DenyNetwork, policy.OwnRootsOnly = true, true
	full, cleanup, err := sandbox.WrapArgv(policy, argv...)
	if err != nil {
		return nil, fmt.Errorf("lsp: cage: %w", err)
	}
	cmd := envfilter.Command(full[0], full[1:]...)
	cmd.Env = serverEnv(spec, l.getenv())
	cmd.Dir = spec.Root
	p, err := StartProcess(cmd, cleanup)
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("lsp: start: %w", err)
	}
	return p, nil
}

func (l *Launcher) getenv() func(string) string {
	if l.Getenv != nil {
		return l.Getenv
	}
	return os.Getenv
}

func serverArgv(spec StartSpec) ([]string, error) {
	switch spec.Lang {
	case LangGo:
		return []string{spec.Manifest.Go.Gopls, "serve"}, nil
	case LangTS:
		return []string{spec.Manifest.TypeScript.Node, spec.Manifest.TypeScript.Server, "--stdio"}, nil
	}
	return nil, fmt.Errorf("lsp: unsupported language %q", spec.Lang)
}

// serverEnv builds the environment from nothing: no variable of the gateway
// is passed on (its secrets included); the few values below are all there is.
func serverEnv(spec StartSpec, getenv func(string) string) []string {
	home := filepath.Join(spec.CacheDir, "home")
	tmp := filepath.Join(spec.CacheDir, "tmp")
	env := []string{"HOME=" + home, "TMPDIR=" + tmp, "LANG=en_US.UTF-8", "LC_ALL=en_US.UTF-8"}
	switch spec.Lang {
	case LangGo:
		env = append(env,
			"PATH="+filepath.Dir(spec.Manifest.Go.Go)+":/usr/bin:/bin",
			"GOTOOLCHAIN=local", "GOPROXY=off", "GOFLAGS=-mod=readonly", "GOENV=off", "GOSUMDB=off",
			"CGO_ENABLED=0", "GOPACKAGESDRIVER=off", "GOTELEMETRY=off", "GOMEMLIMIT=1GiB", "GOGC=50",
			"GOCACHE="+filepath.Join(spec.CacheDir, "gocache"),
			"GOPLSCACHE="+filepath.Join(spec.CacheDir, "gopls"),
			"GOPATH="+filepath.Join(spec.CacheDir, "gopath"),
			"GOMODCACHE="+goModCache(getenv),
		)
	case LangTS:
		env = append(env,
			"PATH="+filepath.Dir(spec.Manifest.TypeScript.Node)+":/usr/bin:/bin",
			"NODE_OPTIONS=--max-old-space-size=2048",
		)
	}
	return env
}

// goModCache is where the module cache really is (read only to the server):
// GOMODCACHE, else the first GOPATH entry's pkg/mod, else ~/go/pkg/mod.
func goModCache(getenv func(string) string) string {
	if v := getenv("GOMODCACHE"); filepath.IsAbs(v) {
		return v
	}
	gopath := ""
	if v := getenv("GOPATH"); v != "" {
		gopath = filepath.SplitList(v)[0]
	}
	if !filepath.IsAbs(gopath) {
		home := getenv("HOME")
		if !filepath.IsAbs(home) {
			home, _ = os.UserHomeDir()
		}
		gopath = filepath.Join(home, "go")
	}
	return filepath.Join(gopath, "pkg", "mod")
}

// initOptions are the server-specific initializationOptions.
func initOptions(spec StartSpec) any {
	switch spec.Lang {
	case LangGo:
		return map[string]any{"directoryFilters": goDirectoryFilters(spec.Root)}
	case LangTS:
		return map[string]any{
			// "never": the separate syntax server answers from a half loaded project.
			"tsserver":                          map[string]any{"path": spec.Manifest.TypeScript.Tsserver, "logVerbosity": "off", "useSyntaxServer": "never"},
			"disableAutomaticTypingAcquisition": true,
		}
	}
	return nil
}

// goDirectoryFilters keeps gopls out of node_modules and the hidden folders at
// the project root (build output, tool state, caches): less memory, no noise.
func goDirectoryFilters(root string) []string {
	filters := []string{"-**/node_modules"}
	kids, err := os.ReadDir(root)
	if err != nil {
		return filters
	}
	var hidden []string
	for _, k := range kids {
		if k.IsDir() && strings.HasPrefix(k.Name(), ".") && k.Name() != ".git" {
			hidden = append(hidden, "-"+k.Name())
		}
	}
	sort.Strings(hidden)
	if len(hidden) > 50 {
		hidden = hidden[:50]
	}
	return append(filters, hidden...)
}
