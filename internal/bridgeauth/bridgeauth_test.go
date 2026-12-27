package bridgeauth

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"amadeus/internal/envfilter"
)

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })
}

func do(t *testing.T, h http.Handler, host, auth, origin string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "http://"+host+"/", strings.NewReader("{}"))
	r.Host = host
	if auth != "" {
		r.Header.Set("Authorization", auth)
	}
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestTokenIsRandomAndLong(t *testing.T) {
	a, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := NewToken()
	if a == b || len(a) < 43 { // 32 bytes base64url, unpadded
		t.Fatalf("tokens %q %q", a, b)
	}
}

func TestWrapRequiresTheBearerToken(t *testing.T) {
	h := Wrap(okHandler(), "s3cret-token", 4242)
	host := "127.0.0.1:4242"
	for name, auth := range map[string]string{"none": "", "wrong": "Bearer other", "other scheme": "Basic s3cret-token", "bare": "s3cret-token", "prefix": "Bearer s3cret-toke"} {
		w := do(t, h, host, auth, "")
		if w.Code != http.StatusUnauthorized || w.Body.Len() != 0 {
			t.Errorf("%s: code=%d body=%q, want 401 empty", name, w.Code, w.Body.String())
		}
	}
	if w := do(t, h, host, "Bearer s3cret-token", ""); w.Code != 200 || w.Body.String() != "ok" {
		t.Fatalf("right token: %d %q", w.Code, w.Body.String())
	}
}

func TestWrapChecksHostAndOrigin(t *testing.T) {
	h := Wrap(okHandler(), "t", 4242)
	good := "Bearer t"
	for _, host := range []string{"127.0.0.1:4242", "localhost:4242"} {
		if w := do(t, h, host, good, ""); w.Code != 200 {
			t.Errorf("host %s: %d", host, w.Code)
		}
	}
	for _, host := range []string{"evil.example:4242", "127.0.0.1:9999", "127.0.0.1", "localhost.evil.com:4242"} {
		if w := do(t, h, host, good, ""); w.Code != http.StatusForbidden || w.Body.Len() != 0 {
			t.Errorf("host %s: %d %q, want 403 empty", host, w.Code, w.Body.String())
		}
	}
	if w := do(t, h, "127.0.0.1:4242", good, "http://evil.example"); w.Code != http.StatusForbidden {
		t.Errorf("origin: %d, want 403", w.Code)
	}
}

func TestTokenDoesNotWorkOnAnotherListener(t *testing.T) {
	a, b := Wrap(okHandler(), "token-a", 1), Wrap(okHandler(), "token-b", 2)
	if w := do(t, b, "127.0.0.1:2", "Bearer token-a", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("code %d", w.Code)
	}
	if w := do(t, a, "127.0.0.1:1", "Bearer token-a", ""); w.Code != 200 {
		t.Fatalf("code %d", w.Code)
	}
}

func TestRegistryAddsTheTokenOnlyForARegisteredBridgeURL(t *testing.T) {
	forget := Register("127.0.0.1:5151", "tok-5151")
	args := []string{"-c", `mcp_servers.amadeus.url="http://127.0.0.1:5151"`, "-c", `mcp_servers.amadeus.bearer_token_env_var="` + EnvName + `"`}
	got := AppendEnv([]string{"A=1", EnvName + "=forged"}, args)
	want := []string{"A=1", EnvName + "=tok-5151"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("env = %v", got)
	}
	for _, other := range [][]string{nil, {"-c", `mcp_servers.amadeus.url="http://127.0.0.1:6000"`}, {"-c", `mcp_servers.other.url="http://127.0.0.1:5151"`}} {
		if env := AppendEnv([]string{"A=1", EnvName + "=forged"}, other); strings.Join(env, "|") != "A=1" {
			t.Errorf("args %v: env = %v, want the forged value dropped and nothing added", other, env)
		}
	}
	forget()
	if env := AppendEnv([]string{"A=1"}, args); len(env) != 1 {
		t.Fatalf("after forget: %v", env)
	}
}

// A child Bash must never inherit the token, even if one slipped into the
// gateway's environment.
func TestEnvNameIsClassifiedAsASecret(t *testing.T) {
	if !envfilter.IsSecretName(EnvName) {
		t.Fatalf("%s is not classified as a secret", EnvName)
	}
}

func TestHostCheckIgnoresCaseButNothingElse(t *testing.T) {
	h := Wrap(okHandler(), "t", 4242)
	for _, host := range []string{"LOCALHOST:4242", "LocalHost:4242"} {
		if w := do(t, h, host, "Bearer t", ""); w.Code != 200 {
			t.Errorf("host %s: %d, want 200", host, w.Code)
		}
	}
	// The listener is IPv4 only, and a trailing dot is another name.
	for _, host := range []string{"[::1]:4242", "localhost.:4242", "127.0.0.1.:4242"} {
		if w := do(t, h, host, "Bearer t", ""); w.Code != http.StatusForbidden || w.Body.Len() != 0 {
			t.Errorf("host %s: %d %q, want 403 empty", host, w.Code, w.Body.String())
		}
	}
}

func TestRejectionHookSeesOnlyUnauthorizedRequests(t *testing.T) {
	var n int
	h := WrapNotify(okHandler(), "t", 4242, func() { n++ })
	do(t, h, "127.0.0.1:4242", "Bearer t", "")
	do(t, h, "evil.example:4242", "", "")
	if n != 0 {
		t.Fatalf("hook ran %d times for good and misdirected requests", n)
	}
	do(t, h, "127.0.0.1:4242", "", "")
	do(t, h, "127.0.0.1:4242", "Bearer wrong", "")
	if n != 2 {
		t.Fatalf("hook ran %d times, want 2", n)
	}
}

func TestUnauthorizedLoggerWritesOneTokenFreeLinePerTurn(t *testing.T) {
	var buf strings.Builder
	log := UnauthorizedLogger(func(format string, args ...any) { fmt.Fprintf(&buf, format+"\n", args...) })
	for i := 0; i < 3; i++ {
		log()
	}
	out := buf.String()
	if strings.Count(out, "\n") != 1 {
		t.Fatalf("lines = %q, want one", out)
	}
	if !strings.Contains(out, "bearer_token_env_var") || !strings.Contains(out, "kimliksiz reddedildi") {
		t.Fatalf("line = %q", out)
	}
}

func TestCodexConfigKeyIsOneConstant(t *testing.T) {
	if CodexConfigKey != "bearer_token_env_var" {
		t.Fatalf("CodexConfigKey = %q", CodexConfigKey)
	}
}
