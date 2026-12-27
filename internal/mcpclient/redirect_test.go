package mcpclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
)

// authSeen is an http.Handler that records every Authorization header it
// receives - the "other origin" a redirect must not hand the token to.
type authSeen struct {
	mu      sync.Mutex
	headers []string
	hits    int
}

func (a *authSeen) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	a.hits++
	if h := r.Header.Get("Authorization"); h != "" {
		a.headers = append(a.headers, h)
	}
	a.mu.Unlock()
	w.WriteHeader(http.StatusNotFound)
}

func (a *authSeen) snapshot() (int, []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.hits, append([]string(nil), a.headers...)
}

// İ2: a server that redirects the MCP POST to another origin (here another
// loopback port, so another origin) must not receive the bearer token.
func TestDialHTTPDoesNotSendBearerAcrossOriginRedirect(t *testing.T) {
	other := &authSeen{}
	otherSrv := httptest.NewServer(other)
	defer otherSrv.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, otherSrv.URL+"/collect", http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()

	_, err := Dial(context.Background(), "s1", map[string]any{
		"transport": "http", "url": redirector.URL + "/mcp", "bearer_token_env": "real-secret-token-value",
	})
	if err == nil {
		t.Fatal("Dial through a cross-origin redirect succeeded, want an error")
	}
	hits, headers := other.snapshot()
	if len(headers) != 0 {
		t.Fatalf("other origin received Authorization %q", headers)
	}
	if hits != 0 {
		t.Fatalf("other origin received %d request(s); a cross-origin redirect is not followed", hits)
	}
}

// A redirect inside the configured origin keeps working, token included.
func TestDialHTTPFollowsSameOriginRedirectWithBearer(t *testing.T) {
	inner := requireBearerServer(t, "real-secret-token-value")
	defer inner.Close()
	mux := http.NewServeMux()
	mux.HandleFunc("/old", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/mcp", http.StatusPermanentRedirect)
	})
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		inner.Config.Handler.ServeHTTP(w, r)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx := context.Background()
	session, err := Dial(ctx, "s1", map[string]any{
		"transport": "http", "url": srv.URL + "/old", "bearer_token_env": "real-secret-token-value",
	})
	if err != nil {
		t.Fatalf("Dial through a same-origin redirect: %v", err)
	}
	defer session.Close()
	if _, err := session.ListTools(ctx); err != nil {
		t.Fatalf("ListTools after a same-origin redirect: %v", err)
	}
}

// A port configured with a leading zero is the same origin as its plain
// form: a redirect to the plain form is followed and keeps the token.
func TestDialHTTPLeadingZeroPortIsSameOrigin(t *testing.T) {
	inner := requireBearerServer(t, "real-secret-token-value")
	defer inner.Close()
	var srvURL string
	mux := http.NewServeMux()
	mux.HandleFunc("/old", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, srvURL+"/mcp", http.StatusPermanentRedirect)
	})
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		inner.Config.Handler.ServeHTTP(w, r)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	srvURL = srv.URL
	u := mustParse(t, srv.URL)
	configured := "http://" + u.Hostname() + ":0" + u.Port() + "/old"

	ctx := context.Background()
	session, err := Dial(ctx, "s1", map[string]any{
		"transport": "http", "url": configured, "bearer_token_env": "real-secret-token-value",
	})
	if err != nil {
		t.Fatalf("Dial with a leading-zero port through a same-origin redirect: %v", err)
	}
	defer session.Close()
	if _, err := session.ListTools(ctx); err != nil {
		t.Fatalf("ListTools: %v", err)
	}
}

func TestSameOrigin(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"https://mcp.example.test/x", "https://MCP.example.test:443/y", true},
		{"http://mcp.example.test/x", "http://mcp.example.test:80/y", true},
		{"https://mcp.example.test/x", "http://mcp.example.test/x", false},
		{"https://mcp.example.test/x", "https://mcp.example.test:8443/x", false},
		{"https://mcp.example.test/x", "https://evil.example.test/x", false},
		{"https://mcp.example.test/x", "https://mcp.example.test.evil.test/x", false},
		// The port is a number: leading zeros and the default written out
		// are the same origin.
		{"https://h:0443/x", "https://h/y", true},
		{"https://h:0443/x", "https://h:443/y", true},
		{"https://h/x", "https://h:443/y", true},
		{"http://h:80/x", "http://h/y", true},
		{"http://h:0080/x", "http://h:80/y", true},
		{"https://h:8443/x", "https://h/y", false},
		{"https://h:08443/x", "https://h:8443/y", true},
		{"http://h:443/x", "https://h:443/y", false},
		{"http://h/x", "https://h/y", false},
		{"https://[::1]:443/x", "https://[::1]/y", true},
		{"https://[::1]:0443/x", "https://[::1]:443/y", true},
		{"https://[::1]:8443/x", "https://[::1]/y", false},
		{"https://[::1]/x", "https://[::2]/y", false},
		// No valid port, no origin: nothing matches it, not even itself.
		{"https://h:99999/x", "https://h:99999/y", false},
		{"https://h:0/x", "https://h:0/y", false},
		{"https://h:70000/x", "https://h:4464/y", false},
	}
	for _, c := range cases {
		a, b := mustParse(t, c.a), mustParse(t, c.b)
		oa, okA := originOf(a)
		ob, okB := originOf(b)
		if got := okA && okB && oa == ob; got != c.want {
			t.Errorf("same origin %s vs %s = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func mustParse(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}
