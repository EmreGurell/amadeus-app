// Package secretenv keeps the gateway's own credentials out of the process's
// startup environment.
//
// On macOS any process of the same user can read another process's initial
// environment with sysctl kern.procargs2, and the Seatbelt cage has no narrow
// rule that closes it. A cage-confined agent command could so read
// AMADEUS_GATEWAY_TOKEN and use the gateway API as its owner. The kernel keeps
// that initial block as it was at exec time; os.Setenv does not rewrite it.
//
// So the process execs itself once with a clean environment and gets the
// secrets through an inherited pipe, then puts them back into the in-process
// environment only. Code that reads os.Getenv is unchanged, and the launchers
// (zsh scripts, Docker, systemd) need no change either: an old binary behind a
// new launcher and a new binary behind an old launcher both work.
//
// Out of scope on purpose: the user's own provider keys (OPENAI_API_KEY ...),
// which already reach agent commands by design (see package envfilter).
package secretenv

import (
	"fmt"
	"strings"

	"amadeus/internal/envfilter"
)

const (
	// EnvFD carries the pipe's read-end descriptor number to the re-executed
	// process. It exists only between the exec and the first lines of main.
	EnvFD = "AMADEUS_SECRET_FD"
	// EnvReexec set to 0 turns the whole mechanism off (debugging).
	EnvReexec = "AMADEUS_SECRET_REEXEC"
	// MaxPayload is the most secret bytes a re-exec carries. The writer fills
	// the pipe before anyone reads it, so it must fit the smallest pipe buffer
	// (16 KiB); more than that and the old behaviour is kept.
	MaxPayload = 12 * 1024
)

// isSecret is envfilter's classification, minus this package's own control
// variables: they say SECRET in their names but hold no credential.
func isSecret(name string) bool {
	if name == EnvFD || name == EnvReexec {
		return false
	}
	return envfilter.IsSecretName(name)
}

// split separates environ into the Amadeus secrets (first value per name, which
// is what os.Getenv returns) and everything else.
func split(environ []string) (secrets [][2]string, rest []string) {
	seen := map[string]bool{}
	for _, e := range environ {
		name, value, ok := strings.Cut(e, "=")
		if !ok || name == "" || !isSecret(name) {
			rest = append(rest, e)
			continue
		}
		if !seen[name] {
			seen[name] = true
			secrets = append(secrets, [2]string{name, value})
		}
	}
	return secrets, rest
}

// encode writes NAME=value entries separated by NUL (an environment value
// cannot hold one).
func encode(secrets [][2]string) []byte {
	var b strings.Builder
	for _, s := range secrets {
		b.WriteString(s[0])
		b.WriteByte('=')
		b.WriteString(s[1])
		b.WriteByte(0)
	}
	return []byte(b.String())
}

func decode(data []byte) [][2]string {
	var out [][2]string
	for _, part := range strings.Split(string(data), "\x00") {
		name, value, ok := strings.Cut(part, "=")
		if ok && name != "" && isSecret(name) {
			out = append(out, [2]string{name, value})
		}
	}
	return out
}

func describe(err error) string { return fmt.Sprint(err) }
