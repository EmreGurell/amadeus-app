package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

func TestMCPEndpointCarriesSessionAndWorkdir(t *testing.T) {
	got, err := mcpEndpoint("http://127.0.0.1:8080", "s1", "/tmp/work")
	if err != nil {
		t.Fatalf("mcpEndpoint: %v", err)
	}
	u, err := url.Parse(got)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if u.Path != "/v1/mcp" {
		t.Errorf("path = %q", u.Path)
	}
	if u.Query().Get("session") != "s1" || u.Query().Get("workdir") != "/tmp/work" {
		t.Errorf("sorgu = %q", u.RawQuery)
	}
}

func TestMCPEndpointTolerantOfTrailingSlashAndBasePath(t *testing.T) {
	got, err := mcpEndpoint("http://gw.local:9000/api/", "s1", "/w")
	if err != nil {
		t.Fatalf("mcpEndpoint: %v", err)
	}
	if !strings.HasPrefix(got, "http://gw.local:9000/api/v1/mcp?") {
		t.Errorf("endpoint = %q", got)
	}
}

func TestMCPEndpointRejectsGarbage(t *testing.T) {
	for _, bad := range []string{"", "   ", "not a url", "/relative/only", "127.0.0.1:8080"} {
		if _, err := mcpEndpoint(bad, "s1", "/w"); err == nil {
			t.Errorf("mcpEndpoint(%q) kabul edildi", bad)
		}
	}
}

func TestMCPServeWarnsForInsecureRemoteGateway(t *testing.T) {
	for _, tc := range []struct {
		name, gateway string
		wantWarning   bool
	}{
		{name: "remote HTTP", gateway: "http://gateway.example.com:8080", wantWarning: true},
		{name: "remote HTTPS", gateway: "https://gateway.example.com"},
		{name: "IPv4 loopback HTTP", gateway: "http://127.0.0.1:8080"},
		{name: "IPv6 loopback HTTP", gateway: "http://[::1]:8080"},
		{name: "localhost HTTP", gateway: "http://localhost:8080"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var errOut strings.Builder
			err := runMCPServe(
				context.Background(),
				[]string{"-gateway", tc.gateway, "-workdir", "/tmp/work", "-session", "s1"},
				strings.NewReader(""), io.Discard, &errOut,
			)
			if err != nil {
				t.Fatalf("runMCPServe: %v", err)
			}
			gotWarning := strings.Contains(errOut.String(), "HTTPS kullanmıyor")
			if gotWarning != tc.wantWarning {
				t.Fatalf("warning = %q, wantWarning = %v", errOut.String(), tc.wantWarning)
			}
		})
	}
}

// proxyStdio's whole job: whatever the client writes goes to the gateway
// verbatim, and whatever comes back goes to the client verbatim. Anything it
// reinterpreted would be a second protocol implementation to keep in sync.
func TestProxyStdioForwardsMessagesBothWays(t *testing.T) {
	var (
		mu   sync.Mutex
		seen []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, string(body))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`)
	}))
	defer srv.Close()

	in := strings.NewReader("{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/list\"}\n")
	var out, errOut strings.Builder

	if err := proxyStdio(context.Background(), srv.Client(), srv.URL, "", in, &out, &errOut); err != nil {
		t.Fatalf("proxyStdio: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 || !strings.Contains(seen[0], `"tools/list"`) {
		t.Fatalf("gateway'e giden = %v", seen)
	}
	if strings.TrimSpace(out.String()) != `{"jsonrpc":"2.0","id":1,"result":{"ok":true}}` {
		t.Errorf("istemciye dönen = %q", out.String())
	}
}

// A notification gets 202 and no body. Writing anything back would desync the
// client's request/response bookkeeping.
func TestProxyStdioWritesNothingForANotification(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	in := strings.NewReader("{\"jsonrpc\":\"2.0\",\"method\":\"notifications/initialized\"}\n")
	var out, errOut strings.Builder

	if err := proxyStdio(context.Background(), srv.Client(), srv.URL, "", in, &out, &errOut); err != nil {
		t.Fatalf("proxyStdio: %v", err)
	}
	if out.String() != "" {
		t.Errorf("bildirime yanıt yazıldı: %q", out.String())
	}
}

func TestProxyStdioSendsTheBearerToken(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Authorization")
		io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	}))
	defer srv.Close()

	var out, errOut strings.Builder
	if err := proxyStdio(context.Background(), srv.Client(), srv.URL, "gizli",
		strings.NewReader("{\"id\":1}\n"), &out, &errOut); err != nil {
		t.Fatalf("proxyStdio: %v", err)
	}
	if got != "Bearer gizli" {
		t.Errorf("Authorization = %q", got)
	}
}

// A transport failure is reported on stderr and the loop keeps going: the
// client may still send a message the gateway can answer, and fabricating a
// JSON-RPC error for something that might have been a notification would
// confuse its bookkeeping.
func TestProxyStdioReportsATransportFailureAndContinues(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			http.Error(w, "geçici hata", http.StatusBadGateway)
			return
		}
		io.WriteString(w, `{"jsonrpc":"2.0","id":2,"result":{}}`)
	}))
	defer srv.Close()

	in := strings.NewReader("{\"id\":1}\n{\"id\":2}\n")
	var out, errOut strings.Builder

	if err := proxyStdio(context.Background(), srv.Client(), srv.URL, "", in, &out, &errOut); err != nil {
		t.Fatalf("proxyStdio: %v", err)
	}
	if !strings.Contains(errOut.String(), "502") {
		t.Errorf("hata stderr'a yazılmadı: %q", errOut.String())
	}
	if !strings.Contains(out.String(), `"id":2`) {
		t.Errorf("ikinci mesaj işlenmedi: %q", out.String())
	}
}

func TestProxyStdioSkipsBlankLines(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		io.WriteString(w, `{"id":1}`)
	}))
	defer srv.Close()

	var out, errOut strings.Builder
	if err := proxyStdio(context.Background(), srv.Client(), srv.URL, "",
		strings.NewReader("\n\n   \n{\"id\":1}\n\n"), &out, &errOut); err != nil {
		t.Fatalf("proxyStdio: %v", err)
	}
	if calls != 1 {
		t.Errorf("gateway'e %d istek gitti, want 1", calls)
	}
}

func TestProxyStdioStopsOnContextCancel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"id":1}`)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var out, errOut strings.Builder
	err := proxyStdio(ctx, srv.Client(), srv.URL, "", strings.NewReader("{\"id\":1}\n"), &out, &errOut)
	if err == nil {
		t.Error("iptal edilmiş context'te hata bekleniyordu")
	}
}

func TestEnvOr(t *testing.T) {
	t.Setenv("AMADEUS_TEST_VAR", "  değer  ")
	if got := envOr("AMADEUS_TEST_VAR", "yedek"); got != "değer" {
		t.Errorf("envOr = %q", got)
	}
	t.Setenv("AMADEUS_TEST_VAR", "   ")
	if got := envOr("AMADEUS_TEST_VAR", "yedek"); got != "yedek" {
		t.Errorf("boş env için envOr = %q", got)
	}
}

// A flag's default is printed by -help: it must not be the token from the
// environment, which is read only after parsing.
func TestMCPServeHelpDoesNotPrintTheTokenFromTheEnvironment(t *testing.T) {
	const fake = "fake-env-token-5b8c"
	t.Setenv("AMADEUS_TOKEN", fake)
	var errOut strings.Builder
	_ = runMCPServe(context.Background(), []string{"-help"}, strings.NewReader(""), io.Discard, &errOut)
	if strings.Contains(errOut.String(), fake) {
		t.Fatalf("-help shows the token:\n%s", errOut.String())
	}
	if !strings.Contains(errOut.String(), "AMADEUS_TOKEN") {
		t.Fatalf("-help should still name the variable:\n%s", errOut.String())
	}
}

func TestMCPServeTokenComesFromTheFlagThenTheEnvironment(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		env  string
		want string
	}{
		{"environment", nil, "env-token", "Bearer env-token"},
		{"flag wins", []string{"-token", "flag-token"}, "env-token", "Bearer flag-token"},
		{"none", nil, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AMADEUS_TOKEN", tc.env)
			got := make(chan string, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				select {
				case got <- r.Header.Get("Authorization"):
				default:
				}
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
			}))
			defer srv.Close()
			args := append([]string{"-gateway", srv.URL, "-workdir", "/tmp/work", "-session", "s1"}, tc.args...)
			in := strings.NewReader("{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/list\"}\n")
			if err := runMCPServe(context.Background(), args, in, io.Discard, io.Discard); err != nil {
				t.Fatal(err)
			}
			if auth := <-got; auth != tc.want {
				t.Fatalf("Authorization = %q, want %q", auth, tc.want)
			}
		})
	}
}

// A value given on the command line shows in the process list: -help says so
// and a run with the flag warns once, never printing the value.
func TestMCPServeTokenFlagWarnsAndHelpPointsAtTheEnvironment(t *testing.T) {
	const fake = "fake-flag-token-77e1"
	var help strings.Builder
	_ = runMCPServe(context.Background(), []string{"-help"}, strings.NewReader(""), io.Discard, &help)
	if !strings.Contains(help.String(), "süreç listesinde") {
		t.Fatalf("-help does not warn about the process list:\n%s", help.String())
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	}))
	defer srv.Close()
	in := "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/list\"}\n"
	base := []string{"-gateway", srv.URL, "-workdir", "/tmp/work", "-session", "s1"}

	t.Setenv("AMADEUS_TOKEN", "env-token")
	var withFlag strings.Builder
	if err := runMCPServe(context.Background(), append(base, "-token", fake), strings.NewReader(in), io.Discard, &withFlag); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(withFlag.String(), "süreç listesinde"); n != 1 {
		t.Fatalf("want one warning line, got %d:\n%s", n, withFlag.String())
	}
	if strings.Contains(withFlag.String(), fake) {
		t.Fatalf("the warning shows the token:\n%s", withFlag.String())
	}
	var viaEnv strings.Builder
	if err := runMCPServe(context.Background(), base, strings.NewReader(in), io.Discard, &viaEnv); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(viaEnv.String(), "süreç listesinde") {
		t.Fatalf("a run without the flag warned:\n%s", viaEnv.String())
	}
}
