package localprobe

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"sync/atomic"
	"testing"
)

func TestIsLocalAddr(t *testing.T) {
	for addr, want := range map[string]bool{
		"127.0.0.1":          true,
		"127.8.9.10":         true,
		"::1":                true,
		"10.0.0.5":           true,
		"172.16.4.2":         true,
		"172.31.255.1":       true,
		"192.168.1.20":       true,
		"169.254.1.1":        true,
		"fe80::1":            true,
		"fe80::1%en0":        true,
		"fd00::5":            true,
		"fc00::1":            true,
		"::ffff:127.0.0.1":   true,
		"::ffff:10.1.2.3":    true,
		"::ffff:8.8.8.8":     false,
		"8.8.8.8":            false,
		"203.0.113.7":        false,
		"172.32.0.1":         false,
		"100.64.0.1":         true, // CGNAT 100.64.0.0/10 (Tailscale and the like)
		"100.100.5.5":        true,
		"100.127.255.254":    true,
		"::ffff:100.100.5.5": true,
		"100.63.255.255":     false,
		"100.128.0.1":        false,
		"::ffff:100.128.0.1": false,
		"0.0.0.0":            false,
		"::":                 false,
		"2001:4860::8888":    false,
		"224.0.0.251":        false,
		"ff02::fb":           false,
	} {
		a, err := netip.ParseAddr(addr)
		if err != nil {
			t.Fatalf("%s: %v", addr, err)
		}
		if got := IsLocalAddr(a); got != want {
			t.Errorf("IsLocalAddr(%s) = %v, want %v", addr, got, want)
		}
	}
}

func TestIsLocalHost(t *testing.T) {
	for host, want := range map[string]bool{
		"localhost":           true,
		"LOCALHOST":           true,
		"localhost.":          true,
		"studio.local":        true,
		"STUDIO.LOCAL.":       true,
		"127.0.0.1":           true,
		"::1":                 true,
		"[::1]":               false, // a host, not a bracketed URL authority
		"fd00::5":             true,
		"::ffff:127.0.0.1":    true,
		"::ffff:8.8.8.8":      false,
		"8.8.8.8":             false,
		"100.64.0.1":          true, // CGNAT / Tailscale range
		"100.100.5.5":         true,
		"100.127.255.254":     true,
		"100.63.255.255":      false,
		"100.128.0.1":         false,
		"169.254.1.1":         false, // the name check keeps to loopback and private
		"fe80::1":             false,
		"localhost.example":   false,
		"ollama.example.com":  false,
		"intranet":            false,
		"":                    false,
		"local":               false,
		"evil.local.example":  false,
		"localhost.localhost": false,
	} {
		if got := IsLocalHost(host); got != want {
			t.Errorf("IsLocalHost(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestURL(t *testing.T) {
	for _, tc := range []struct{ base, path, want string }{
		{"http://127.0.0.1:11434", "/api/show", "http://127.0.0.1:11434/api/show"},
		{"http://127.0.0.1:11434/", "/api/show", "http://127.0.0.1:11434/api/show"},
		{"http://user:secret@127.0.0.1:11434", "/api/version", "http://127.0.0.1:11434/api/version"},
		{"http://user:secret@127.0.0.1:9000/ollama/?k=v#f", "/api/show", "http://127.0.0.1:9000/ollama/api/show"},
		{"https://[fd00::5]:11434", "/api/version", "https://[fd00::5]:11434/api/version"},
	} {
		got, err := URL(tc.base, tc.path)
		if err != nil || got != tc.want {
			t.Errorf("URL(%q, %q) = %q %v, want %q", tc.base, tc.path, got, err, tc.want)
		}
	}
	for _, bad := range []string{"", "ftp://127.0.0.1", "http://", "not a url", "unix:///tmp/x"} {
		if got, err := URL(bad, "/api/show"); err == nil {
			t.Errorf("URL(%q) = %q, want an error", bad, got)
		}
	}
}

// counting is a local server counting its requests.
func counting(t *testing.T, h http.HandlerFunc) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

// A probe never follows a redirect: the 3xx itself is the answer, and the
// host it names is never asked.
func TestClientDoesNotFollowRedirects(t *testing.T) {
	other, hits := counting(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"version":"1"}`) })
	first, _ := counting(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/api/version", http.StatusFound)
	})
	for name, base := range map[string]*http.Client{"nil": nil, "server's": first.Client(), "custom": {Transport: http.DefaultTransport}} {
		resp, err := Client(base).Get(first.URL + "/api/version")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusFound {
			t.Fatalf("%s: status %d, want the redirect itself", name, resp.StatusCode)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("the redirect target was asked %d times", n)
	}
}

type countingRT struct{ n atomic.Int32 }

func (c *countingRT) RoundTrip(r *http.Request) (*http.Response, error) {
	c.n.Add(1)
	return nil, errors.New("test: must not be reached")
}

// A transport that is not an *http.Transport cannot be given the address
// guard, so nothing is sent through it: not the base's own, not
// http.DefaultTransport replaced by one (a nil base).
func TestClientRefusesUnknownTransport(t *testing.T) {
	rt := &countingRT{}
	if _, err := Client(&http.Client{Transport: rt}).Get("http://127.0.0.1:1/api/version"); !errors.Is(err, ErrNotLocal) {
		t.Fatalf("custom transport: err = %v, want ErrNotLocal", err)
	}
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	http.DefaultTransport = rt
	if _, err := Client(nil).Get("http://127.0.0.1:1/api/version"); !errors.Is(err, ErrNotLocal) {
		t.Fatalf("replaced default: err = %v, want ErrNotLocal", err)
	}
	if n := rt.n.Load(); n != 0 {
		t.Fatalf("unknown transport was used %d times", n)
	}
}

// The test-only injection point lets a test's own transport through.
func TestClientAllowsInjectedTransportInTests(t *testing.T) {
	old := allowUnknownTransport
	allowUnknownTransport = true
	t.Cleanup(func() { allowUnknownTransport = old })
	rt := &countingRT{}
	_, _ = Client(&http.Client{Transport: rt}).Get("http://127.0.0.1:1/api/version")
	if rt.n.Load() != 1 {
		t.Fatal("injected transport not used")
	}
}

// The base client is not changed: a chat request keeps its own behavior.
func TestClientLeavesTheBaseAlone(t *testing.T) {
	tr := &http.Transport{}
	base := &http.Client{Transport: tr}
	_ = Client(base)
	if base.CheckRedirect != nil || base.Transport != tr || tr.DialContext != nil {
		t.Fatal("the base client was changed")
	}
}

// withLookup makes the dialer resolve names through m for the test.
func withLookup(t *testing.T, m map[string][]string) {
	t.Helper()
	old := lookup
	lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
		var out []netip.Addr
		for _, s := range m[host] {
			out = append(out, netip.MustParseAddr(s))
		}
		if len(out) == 0 {
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		}
		return out, nil
	}
	t.Cleanup(func() { lookup = old })
}

// noPublicSocket makes the last step before a socket opens fail the test when
// it is asked for a non-local address, so no test of a refusal can reach a
// real network even when the guard it tests is broken.
func noPublicSocket(t *testing.T) {
	t.Helper()
	old := rawDial
	rawDial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, _ := net.SplitHostPort(addr)
		if a, err := netip.ParseAddr(host); err != nil || !IsLocalAddr(a) {
			t.Errorf("a socket was asked for %s", addr)
			return nil, errors.New("test: no public socket")
		}
		return old(ctx, network, addr)
	}
	t.Cleanup(func() { rawDial = old })
}

// ConfiguredClient is for a server the user named as the one to talk to: its
// transport is kept (a "public" address is reached, through the base's own
// dialer), the redirect is still not followed, and the base is not changed.
func TestConfiguredClientKeepsTheTransportButNotRedirects(t *testing.T) {
	other, hits := counting(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "other") })
	srv, _ := counting(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/moved" {
			http.Redirect(w, r, other.URL, http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, "ok")
	})
	var dialed []string
	tr := &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialed = append(dialed, addr)
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}}
	base := &http.Client{Transport: tr}
	c := ConfiguredClient(base)

	resp, err := c.Get("http://ollama.example.test:11434/x")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if len(dialed) != 1 || dialed[0] != "ollama.example.test:11434" {
		t.Fatalf("base dialer saw %v", dialed)
	}
	resp, err = c.Get("http://ollama.example.test:11434/moved")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound || hits.Load() != 0 {
		t.Fatalf("status %d, redirect target asked %d times", resp.StatusCode, hits.Load())
	}
	if base.CheckRedirect != nil || base.Transport != tr {
		t.Fatal("the base client was changed")
	}
	if ConfiguredClient(nil) == nil {
		t.Fatal("nil base")
	}
}

// The address a name resolves to when the connection is made is what is
// checked: a local-looking name on a public address is never connected to.
func TestClientConnectsOnlyToLocalAddresses(t *testing.T) {
	srv, hits := counting(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	u, _ := url.Parse(srv.URL)
	port := u.Port()
	withLookup(t, map[string][]string{
		"studio.local":  {"127.0.0.1"},
		"public.local":  {"8.8.8.8"},
		"mixed.local":   {"127.0.0.1", "8.8.8.8"},
		"mapped.local":  {"::ffff:8.8.8.8"},
		"localhost.":    {"127.0.0.1"},
		"rebinds.local": {"203.0.113.7"},
	})
	noPublicSocket(t)
	get := func(host string) error {
		resp, err := Client(nil).Get("http://" + net.JoinHostPort(host, port) + "/")
		if err == nil {
			_ = resp.Body.Close()
		}
		return err
	}
	for _, host := range []string{"studio.local", "localhost.", "127.0.0.1"} {
		if err := get(host); err != nil {
			t.Fatalf("%s: %v", host, err)
		}
	}
	for _, host := range []string{"public.local", "mixed.local", "mapped.local", "rebinds.local", "8.8.8.8", "::ffff:8.8.8.8", "203.0.113.7"} {
		err := get(host)
		if err == nil || !errors.Is(err, ErrNotLocal) {
			t.Fatalf("%s: %v, want ErrNotLocal", host, err)
		}
	}
	if n := hits.Load(); n != 3 {
		t.Fatalf("server asked %d times, want 3", n)
	}
}

// The dial-time check holds whatever the name: the socket's own address is
// checked before it connects.
func TestControlRefusesAPublicAddress(t *testing.T) {
	for addr, ok := range map[string]bool{
		"127.0.0.1:80":       true,
		"[::1]:80":           true,
		"[fe80::1%en0]:80":   true,
		"192.168.1.2:11434":  true,
		"100.100.5.5:11434":  true,
		"100.128.0.1:11434":  false,
		"8.8.8.8:80":         false,
		"[::ffff:8.8.8.8]:1": false,
		"garbage":            false,
	} {
		err := control("tcp", addr, nil)
		if (err == nil) != ok {
			t.Errorf("control(%s) = %v, want ok %v", addr, err, ok)
		}
	}
}
