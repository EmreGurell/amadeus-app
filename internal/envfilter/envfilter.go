// Package envfilter decides which of the gateway's own environment variables a
// child process may see. The gateway's environment holds real credentials (its
// bearer token, the dashboard token), and every command an agent runs through
// the Bash tool used to receive all of it.
//
// Three modes, fixed for the life of the gateway:
//
//   - Scrub (default): removes the GATEWAY'S OWN secrets (IsSecretName) and
//     nothing else. The user's session variables pass through on purpose:
//     OPENAI_API_KEY, GITHUB_TOKEN, proxy credentials (HTTP_PROXY with
//     user:pass@), and tokens inside NPM_CONFIG_* all reach the command, because
//     on a desktop the gateway starts from the user's session and their
//     development commands may need them. A model that can run commands can read
//     them. Use Allowlist to keep them out.
//   - Allowlist: only a fixed set of names passes (Base plus common development
//     variables plus the operator's -bash-env-allow names). Inside that set,
//     NPM_CONFIG_* names that say TOKEN, AUTH or PASSWORD and a GOPROXY value
//     with credentials in it are still dropped.
//   - Inherit: the whole environment, the behaviour before this package existed.
//
// Every other process the gateway starts for itself (git, test runs, login
// helpers) gets the scrubbed environment through Command / CommandContext /
// HelperEnviron; a test fails on a direct exec.Command that bypasses them.
//
// Which names are secrets is decided in one place (IsSecretName): a naming rule
// (AMADEUS_ plus TOKEN, SECRET, PASSWORD or KEY) plus the explicit constants
// below, which the gateway itself reads its credentials through. Tests scan the
// source and the deploy files for every AMADEUS_ name and fail on one nobody
// classified.
package envfilter

import (
	"fmt"
	"os"
	"regexp"
	"runtime"
	"strings"
	"sync"
)

// caseInsensitive is true where environment names ignore case (Windows), so
// amadeus_gateway_token cannot slip past a check written for the upper-case
// spelling. A variable only so tests can exercise both worlds.
var caseInsensitive = runtime.GOOS == "windows"

// fold is the comparison form of an environment name.
func fold(name string) string {
	if caseInsensitive {
		return strings.ToUpper(name)
	}
	return name
}

// The credential variables the gateway reads from its own environment. The
// gateway takes the names from here so that adding a credential means adding it
// to this list, where the filter sees it.
const (
	EnvGatewayToken = "AMADEUS_GATEWAY_TOKEN"
	EnvTasksToken   = "AMADEUS_TASKS_TOKEN"
	EnvCenterToken  = "AMADEUS_CENTER_TOKEN"
)

// SecretNames are dropped in every filtering mode even if a name rule were to
// miss them.
var SecretNames = []string{EnvGatewayToken, EnvTasksToken, EnvCenterToken}

// envSecretsDir names a directory, not a credential, and says SECRET in its
// name; it is the one deliberate exception to the naming rule.
const envSecretsDir = "AMADEUS_SECRETS_DIR"

// secretWords make an AMADEUS_ variable a secret by name, so a credential added
// tomorrow is covered before anyone remembers to list it. KEY also catches
// AMADEUS_APNS_KEY_PATH: the path says where the signing key lives.
var secretWords = []string{"TOKEN", "SECRET", "PASSWORD", "KEY"}

// IsSecretName reports whether name is one of the gateway's own credentials.
// Names the user set themselves (OPENAI_API_KEY) are not: see the package doc.
func IsSecretName(name string) bool {
	name = fold(name)
	for _, n := range SecretNames {
		if name == fold(n) {
			return true
		}
	}
	if !strings.HasPrefix(name, "AMADEUS_") || name == envSecretsDir {
		return false
	}
	upper := strings.ToUpper(name)
	for _, w := range secretWords {
		if strings.Contains(upper, w) {
			return true
		}
	}
	return false
}

// base is what a CLI process (claude, codex) and the npx servers it starts
// need to run at all: find binaries and a home directory, behave for locale
// and terminal. cliexec uses it as its whole allowlist.
var base = []string{
	"PATH", "HOME", "USER", "LOGNAME", "SHELL", "TMPDIR", "TEMP", "TZ", "LANG", "LC_ALL", "LC_CTYPE", "TERM",
}

// windowsNames are what base lacks on Windows: the folders of the user and of
// the system, which programs there find through the environment only (without
// SYSTEMROOT not even a network connection opens), and what cmd and PowerShell
// need to start.
var windowsNames = []string{
	"USERPROFILE", "HOMEDRIVE", "HOMEPATH", "USERNAME", "APPDATA", "LOCALAPPDATA", "PROGRAMDATA",
	"PROGRAMFILES", "PROGRAMFILES(X86)", "PROGRAMW6432", "SYSTEMROOT", "WINDIR", "SYSTEMDRIVE",
	"COMSPEC", "PATHEXT", "PSMODULEPATH", "TMP", "OS", "NUMBER_OF_PROCESSORS", "PROCESSOR_ARCHITECTURE",
	"CLAUDE_CODE_GIT_BASH_PATH",
}

func init() {
	if runtime.GOOS == "windows" {
		base = append(base, windowsNames...)
	}
}

// BaseNames returns a copy of the base allowlist, in its fixed order.
func BaseNames() []string { return append([]string(nil), base...) }

// devNames and devPrefixes are what Allowlist mode adds for development tools.
var devNames = []string{
	"GOPATH", "GOFLAGS", "GOCACHE", "GOMODCACHE", "GOPROXY", "GOPRIVATE", "GONOSUMDB",
	"CARGO_HOME", "RUSTUP_HOME", "NVM_DIR", "PNPM_HOME", "SSH_AUTH_SOCK",
	"EDITOR", "PAGER", "COLORTERM", "NO_COLOR", "FORCE_COLOR", "CI",
}

var devPrefixes = []string{"NPM_CONFIG_", "npm_config_", "XDG_", "LC_"}

// Mode selects how much of the gateway's environment a child sees.
type Mode int

const (
	Scrub Mode = iota
	Allowlist
	Inherit
)

func (m Mode) String() string {
	switch m {
	case Allowlist:
		return "allowlist"
	case Inherit:
		return "inherit"
	default:
		return "scrub"
	}
}

// ParseMode reads the -bash-env flag value; empty means the default, Scrub.
func ParseMode(s string) (Mode, error) {
	switch strings.TrimSpace(s) {
	case "", "scrub":
		return Scrub, nil
	case "allowlist":
		return Allowlist, nil
	case "inherit":
		return Inherit, nil
	}
	return Scrub, fmt.Errorf("-bash-env %q geçersiz: scrub, allowlist ya da inherit olmalı", s)
}

var plainName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ValidateExtra checks the -bash-env-allow names: plain names only, no
// patterns, and never one of the gateway's credentials.
func ValidateExtra(names []string) error {
	for _, n := range names {
		switch {
		case strings.TrimSpace(n) == "" || n != strings.TrimSpace(n):
			return fmt.Errorf("-bash-env-allow: boş ya da boşluklu ad %q", n)
		case strings.ContainsAny(n, "*?=[]"):
			return fmt.Errorf("-bash-env-allow: %q kalıp ya da atama içeriyor, yalnız düz değişken adı verilir", n)
		case !plainName.MatchString(n):
			return fmt.Errorf("-bash-env-allow: %q geçerli bir değişken adı değil ([A-Za-z_][A-Za-z0-9_]*)", n)
		case IsSecretName(n):
			return fmt.Errorf("-bash-env-allow: %s gateway'in kendi sırrıdır, komutlara geçirilemez", n)
		}
	}
	return nil
}

func envName(entry string) string {
	if i := strings.IndexByte(entry, '='); i >= 0 {
		return entry[:i]
	}
	return entry
}

// credentialWords in an npm config name mean the value is a login.
var credentialWords = []string{"TOKEN", "AUTH", "PASSWORD"}

// proxyUserinfo matches user[:pass]@ inside a URL of a GOPROXY list.
var proxyUserinfo = regexp.MustCompile(`://[^/?#,|\s]*@`)

// listed reports whether the allowlist passes name=value. Extra names (the
// operator asked for them) pass as they are; the built-in development groups
// are cut where they could carry a login.
func listed(name, value string, extra map[string]bool) bool {
	key := fold(name)
	for _, n := range base {
		if key == fold(n) {
			return true
		}
	}
	if extra[key] {
		return true
	}
	if key == "GOPROXY" && proxyUserinfo.MatchString(value) {
		return false
	}
	for _, n := range devNames {
		if key == fold(n) {
			return true
		}
	}
	for _, p := range devPrefixes {
		if strings.HasPrefix(key, fold(p)) {
			if upper := strings.ToUpper(name); strings.HasPrefix(upper, "NPM_CONFIG_") {
				for _, w := range credentialWords {
					if strings.Contains(upper, w) {
						return false
					}
				}
			}
			return true
		}
	}
	return false
}

// Filter returns env reduced as mode says. Inherit returns env itself. The
// input is never modified. The filtering modes also tidy the list: entries
// with no name or no "=" are dropped and a repeated name keeps its last value
// (the one a child would have seen), so a duplicate cannot smuggle a variable
// past the checks.
func Filter(mode Mode, env []string, extra []string) []string {
	if mode == Inherit {
		return env
	}
	set := make(map[string]bool, len(extra))
	for _, n := range extra {
		set[fold(n)] = true
	}
	last := make(map[string]int, len(env))
	for i, e := range env {
		if name, _, ok := strings.Cut(e, "="); ok && name != "" {
			last[fold(name)] = i
		}
	}
	out := make([]string, 0, len(env))
	for i, e := range env {
		name, value, ok := strings.Cut(e, "=")
		if !ok || name == "" || last[fold(name)] != i || IsSecretName(name) {
			continue
		}
		if mode == Allowlist && !listed(name, value, set) {
			continue
		}
		out = append(out, e)
	}
	return out
}

var (
	policyMu    sync.RWMutex
	policyMode  = Scrub
	policyExtra []string
)

// Configure sets the process-wide policy. The gateway calls it once at start,
// before it serves anything.
func Configure(mode Mode, extra []string) {
	policyMu.Lock()
	defer policyMu.Unlock()
	policyMode = mode
	policyExtra = append([]string(nil), extra...)
}

// CurrentMode is the configured mode.
func CurrentMode() Mode {
	policyMu.RLock()
	defer policyMu.RUnlock()
	return policyMode
}

// Environ is the gateway's environment as the Bash tool's commands see it.
func Environ() []string {
	policyMu.RLock()
	mode, extra := policyMode, policyExtra
	policyMu.RUnlock()
	return Filter(mode, os.Environ(), extra)
}

// HelperEnviron is for processes the gateway starts for itself (git, test
// verification, the graph builder). They never need the gateway's credentials,
// but they do need the user's tooling, so allowlist mode does not narrow them:
// they get the scrubbed environment unless the operator chose inherit.
func HelperEnviron() []string {
	if CurrentMode() == Inherit {
		return os.Environ()
	}
	return Filter(Scrub, os.Environ(), nil)
}
