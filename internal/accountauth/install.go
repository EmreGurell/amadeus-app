package accountauth

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"amadeus/internal/clipath"
	"amadeus/internal/envfilter"
	"amadeus/internal/providers"
)

// installers are the vendors' own one-line installers, as their pages give
// them. One runs only when the user asked for it (JobTable.StartInstall); the
// request names a brand and never a command.
var installers = map[string]struct{ windows, unix string }{
	"claude":      {"irm https://claude.ai/install.ps1 | iex", "curl -fsSL https://claude.ai/install.sh | bash"},
	"codex":       {"irm https://chatgpt.com/codex/install.ps1 | iex", "curl -fsSL https://chatgpt.com/codex/install.sh | sh"},
	"antigravity": {"irm https://antigravity.google/cli/install.ps1 | iex", "curl -fsSL https://antigravity.google/cli/install.sh | bash"},
}

func installCommand(brand, goos string) string {
	if goos == "windows" {
		return installers[brand].windows
	}
	return installers[brand].unix
}

type installerBuilder func(ctx context.Context, line string) *exec.Cmd

// installerProcess runs the line in the shell it is written for, with nobody
// there to answer a question.
func installerProcess(ctx context.Context, line string) *exec.Cmd {
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		shell := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
		// Windows PowerShell may still offer the server only older TLS versions.
		tls := "[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor 3072; "
		cmd = envfilter.CommandContext(ctx, shell, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command",
			"$ErrorActionPreference = 'Stop'; "+tls+line)
	} else {
		// A download that failed must not count as a finished installation.
		cmd = envfilter.CommandContext(ctx, "/bin/bash", "-c", "set -o pipefail; "+line)
	}
	// PowerShell 7 leaves its own module folders to what it starts; Windows
	// PowerShell then does not find its basic commands. Without the name it
	// uses its own folders.
	cmd.Env = append(slices.DeleteFunc(envfilter.HelperEnviron(), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return strings.EqualFold(name, "PSModulePath")
	}), "CODEX_NON_INTERACTIVE=1")
	return cmd
}

// Install runs the vendor's installer without a login after it. Only for a user
// who asked for it.
func Install(ctx context.Context, brand string) error {
	t := &JobTable{installer: installerProcess, timeout: installLimit}
	ctx, cancel := context.WithTimeout(ctx, t.timeout)
	defer cancel()
	return t.install(ctx, brand)
}

const installLimit = 5 * time.Minute

func (t *JobTable) install(ctx context.Context, brand string) error {
	line := installCommand(brand, runtime.GOOS)
	if line == "" {
		return fmt.Errorf("accountauth: brand %q has no installer", brand)
	}
	said := &tail{}
	cmd := t.installer(ctx, line)
	cmd.Stdout, cmd.Stderr = said, said
	cmd.WaitDelay = pipeGrace
	if err := cmd.Run(); err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		if ctx.Err() == context.DeadlineExceeded {
			return fmt.Errorf("installation timed out after %s", t.timeout)
		}
		return errors.New(said.explain(err))
	}
	clipath.Refresh()
	return nil
}

// OutdatedError: the installed CLI is older than what Amadeus needs.
type OutdatedError struct{ Label, Version string }

func (e *OutdatedError) Error() string {
	return fmt.Sprintf("%s %s is too old", e.Label, e.Version)
}

// oldest are the first versions Amadeus can work with. Claude Code 2.1.41 has
// "auth login"; an older one takes these words for a prompt.
var oldest = map[string][3]int{"claude": {2, 1, 41}}

var versionRe = regexp.MustCompile(`\b(\d+)\.(\d+)\.(\d+)\b`)

// outdated is the installed version if it is too old, else "". A CLI that is
// missing or does not say its version is left to the login itself.
func outdated(ctx context.Context, p providers.Provider) string {
	need, ok := oldest[p.ID]
	if !ok {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, statusCheckTimeout)
	defer cancel()
	cmd := envfilter.CommandContext(ctx, p.Command, "--version")
	cmd.Env = envfilter.HelperEnviron()
	cmd.WaitDelay = pipeGrace
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	found := versionRe.FindStringSubmatch(string(out))
	if found == nil {
		return ""
	}
	for i, least := range need {
		if have, _ := strconv.Atoi(found[i+1]); have != least {
			if have < least {
				return found[0]
			}
			return ""
		}
	}
	return ""
}
