//go:build !linux

package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"amadeus/internal/gwtemp"
)

// execPath is the system's sandbox-exec; a fixed absolute path so a planted
// binary earlier on PATH cannot stand in for it.
const execPath = "/usr/bin/sandbox-exec"

// Wrap returns the argv that runs `shell -c command` inside the cage the
// policy describes, and a cleanup to call once the process is over (a no-op
// unless the profile had to go through a file). The profile is passed with -p;
// one too large for the argument list goes to a 0600 temporary file instead.
func Wrap(p Policy, shell, command string) (argv []string, cleanup func(), err error) {
	return wrapArgv(p, shell, "-c", command)
}

// WrapArgv is Wrap for a program run directly: argv[0] is an absolute path and
// no shell, so no text is joined into a command line (H8.4a).
func WrapArgv(p Policy, argv ...string) (full []string, cleanup func(), err error) {
	if len(argv) == 0 || !filepath.IsAbs(argv[0]) {
		return nil, nil, fmt.Errorf("sandbox: program %q is not an absolute path", firstArg(argv))
	}
	return wrapArgv(p, argv...)
}

func firstArg(argv []string) string {
	if len(argv) == 0 {
		return ""
	}
	return argv[0]
}

func wrapArgv(p Policy, tail ...string) (argv []string, cleanup func(), err error) {
	profile, err := Profile(p)
	if err != nil {
		return nil, nil, err
	}
	if len(profile) <= maxInlineProfile {
		return append([]string{execPath, "-p", profile}, tail...), func() {}, nil
	}
	// In the gateway's private directory, which the cage itself cannot read.
	private, err := gwtemp.Dir()
	if err != nil {
		return nil, nil, fmt.Errorf("sandbox: profile file: %w", err)
	}
	f, err := os.CreateTemp(private, "amadeus-sbpl-*.sb")
	if err != nil {
		return nil, nil, fmt.Errorf("sandbox: profile file: %w", err)
	}
	// CreateTemp already makes the file 0600; say so anyway, the profile lists
	// every protected path.
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return nil, nil, fmt.Errorf("sandbox: profile file: %w", err)
	}
	if _, err := f.WriteString(profile); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return nil, nil, fmt.Errorf("sandbox: profile file: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(f.Name())
		return nil, nil, fmt.Errorf("sandbox: profile file: %w", err)
	}
	name := f.Name()
	var once sync.Once
	return append([]string{execPath, "-f", name}, tail...), func() { once.Do(func() { _ = os.Remove(name) }) }, nil
}
