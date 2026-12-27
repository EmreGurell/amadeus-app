// Package bridgeauth protects the per-turn loopback MCP listener a CLI turn
// talks to. Any local process (a Bash command the agent ran, say) can connect
// to a loopback port, so the listener demands a random bearer token that only
// the CLI is given: Claude through the headers of its private --mcp-config
// file, Codex through a headers helper (the gateway's own mcp-headers
// sub-command reading a 0600 file), or, for a CLI too old to know that, an
// environment variable named in its config. The token itself never reaches an
// argv, where `ps` would show it.
package bridgeauth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
)

// EnvName is the variable the Codex process reads the bearer token from.
const EnvName = "AMADEUS_MCP_BRIDGE_TOKEN"

// CodexConfigKey is the mcp_servers.<name> key that tells Codex which
// environment variable holds the bearer token. One place, so the argv builder
// and the 401 hint name the same key.
const CodexConfigKey = "bearer_token_env_var"

// UnauthorizedLogger returns a function that writes one line, the first time
// it is called, saying the bridge refused a request for lack of a valid token.
// Make one per turn. The line never carries the token.
func UnauthorizedLogger(logf func(format string, args ...any)) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			logf("köprü isteği kimliksiz reddedildi (401); CLI sürümü %s / %s desteklemiyor olabilir", HelperKey, CodexConfigKey)
		})
	}
}

// NewToken returns 32 random bytes, base64url without padding.
func NewToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// Wrap lets a request through only when it is addressed to this listener's own
// loopback name (a rebinding page reaches the port under its own host name),
// carries no Origin (a browser always sends one on a cross-site POST) and
// presents token. Refusals have no body, so nothing about the token leaks.
func Wrap(next http.Handler, token string, port int) http.Handler {
	return WrapNotify(next, token, port, nil)
}

// WrapNotify is Wrap that also calls onUnauthorized (when not nil) for each
// request refused with 401, so a turn can say once that its CLI sent no token.
func WrapNotify(next http.Handler, token string, port int, onUnauthorized func()) http.Handler {
	suffix := ":" + strconv.Itoa(port)
	want := []byte(token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Host names are case-insensitive; a trailing dot or the IPv6 literal
		// is a different name (the listener is IPv4 only) and stays refused.
		if host := strings.ToLower(r.Host); host != "127.0.0.1"+suffix && host != "localhost"+suffix {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.Header.Get("Origin") != "" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || subtle.ConstantTimeCompare([]byte(got), want) != 1 {
			if onUnauthorized != nil {
				onUnauthorized()
			}
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

var (
	mu     sync.Mutex
	tokens = map[string]string{} // host:port of a bridge URL -> token
)

// Register remembers the token for the bridge reachable at hostPort and
// returns the function that forgets it (the turn's end).
func Register(hostPort, token string) func() {
	mu.Lock()
	tokens[hostPort] = token
	mu.Unlock()
	return func() {
		mu.Lock()
		if tokens[hostPort] == token {
			delete(tokens, hostPort)
		}
		mu.Unlock()
	}
}

// Lookup returns the token registered for hostPort.
func Lookup(hostPort string) (string, bool) {
	mu.Lock()
	defer mu.Unlock()
	t, ok := tokens[hostPort]
	return t, ok
}

// AppendEnv returns env for a Codex process started with args: any inherited
// EnvName is dropped, and, only when args name the variable (CodexConfigKey,
// the route for a CLI without the headers helper), the token of the registered
// bridge named by mcp_servers.amadeus.url is added. With the helper route the
// Codex process gets no token at all.
func AppendEnv(env, args []string) []string {
	out := make([]string, 0, len(env)+1)
	for _, e := range env {
		if !strings.HasPrefix(e, EnvName+"=") {
			out = append(out, e)
		}
	}
	if argIndex(args, CodexConfigKey) < 0 {
		return out
	}
	i := argIndex(args, "url")
	if i < 0 {
		return out
	}
	raw, err := strconv.Unquote(strings.TrimPrefix(args[i], serverPrefix+"url="))
	if err != nil {
		return out
	}
	u, err := url.Parse(raw)
	if err != nil {
		return out
	}
	if token, ok := Lookup(u.Host); ok {
		return append(out, EnvName+"="+token)
	}
	return out
}
