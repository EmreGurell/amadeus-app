package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

const testLoopbackAddr = "127.0.0.1:8080"

func TestValidateSecurityConfigRejectsMissingSecureValues(t *testing.T) {
	for _, tc := range []struct {
		name, token, roots, origins, want string
	}{
		{"token", "", "/srv/amadeus", "https://dashboard.example.com", "AMADEUS_GATEWAY_TOKEN"},
		{"workdir roots", "secret", "", "https://dashboard.example.com", "-allowed-workdir-roots"},
		{"origins", "secret", "/srv/amadeus", "", "-allowed-origins"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := validateSecurityConfig(tc.token, tc.roots, "", tc.origins, testLoopbackAddr, "", "", false, false)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %s error", err, tc.want)
			}
		})
	}
}

func TestValidateSecurityConfigAllowsEmptyDevelopmentConfig(t *testing.T) {
	config, err := validateSecurityConfig("", "", "", "", testLoopbackAddr, "", "", false, true)
	if err != nil {
		t.Fatalf("validateSecurityConfig: %v", err)
	}
	if config.bearerToken != "" || len(config.allowedWorkdirRoots) != 0 || len(config.allowedProjectRoots) != 0 || len(config.allowedOrigins) != 0 {
		t.Fatalf("development config = %+v, want empty restrictions", config)
	}
}

func TestValidateSecurityConfigParsesSecureLists(t *testing.T) {
	config, err := validateSecurityConfig(
		"secret",
		" /srv/amadeus, /srv/projects ",
		" /srv/projects, /srv/other-projects ",
		"https://dashboard.example.com/, http://127.0.0.1:5173, null",
		testLoopbackAddr,
		"",
		"",
		false,
		false,
	)
	if err != nil {
		t.Fatalf("validateSecurityConfig: %v", err)
	}
	if got := strings.Join(config.allowedWorkdirRoots, ","); got != "/srv/amadeus,/srv/projects" {
		t.Errorf("workdir roots = %q", got)
	}
	if got := strings.Join(config.allowedProjectRoots, ","); got != "/srv/projects,/srv/other-projects" {
		t.Errorf("project roots = %q", got)
	}
	if got := strings.Join(config.allowedOrigins, ","); got != "https://dashboard.example.com,http://127.0.0.1:5173,null" {
		t.Errorf("origins = %q", got)
	}
}

// Amadeus#27 6d-1: unlike allowedWorkdirRoots, allowedProjectRoots must NOT
// be required in secure mode - nothing consumes it yet (6d-2 will), so
// demanding it now would break every already-secured deployment's startup
// for a feature that doesn't exist.
func TestValidateSecurityConfigDoesNotRequireProjectRootsInSecureMode(t *testing.T) {
	config, err := validateSecurityConfig(
		"secret", "/srv/amadeus", "", "https://dashboard.example.com", testLoopbackAddr, "", "", false, false,
	)
	if err != nil {
		t.Fatalf("validateSecurityConfig: %v", err)
	}
	if len(config.allowedProjectRoots) != 0 {
		t.Fatalf("allowedProjectRoots = %v, want empty", config.allowedProjectRoots)
	}
}

func TestValidateSecurityConfigRejectsNonAbsoluteProjectRoot(t *testing.T) {
	_, err := validateSecurityConfig(
		"secret", "/srv/amadeus", "relative/path", "https://dashboard.example.com", testLoopbackAddr, "", "", false, false,
	)
	if err == nil || !strings.Contains(err.Error(), "-allowed-project-roots entries must be absolute") {
		t.Fatalf("error = %v, want non-absolute project root error", err)
	}
}

func TestValidateSecurityConfigAllowsNoBrowserOrigins(t *testing.T) {
	config, err := validateSecurityConfig(
		"secret", "/srv/amadeus", "", "none", testLoopbackAddr, "", "", false, false,
	)
	if err != nil {
		t.Fatalf("validateSecurityConfig: %v", err)
	}
	if got := strings.Join(config.allowedOrigins, ","); got != "none" {
		t.Fatalf("allowed origins = %q, want none", got)
	}
}

func TestValidateSecurityConfigRejectsNoBrowserOriginsMixedWithOrigin(t *testing.T) {
	_, err := validateSecurityConfig(
		"secret", "/srv/amadeus", "", "none,https://dashboard.example.com", testLoopbackAddr, "", "", false, false,
	)
	if err == nil || !strings.Contains(err.Error(), "cannot be combined") {
		t.Fatalf("error = %v, want mixed none/origin error", err)
	}
}

func TestValidateSecurityConfigRejectsNonLoopbackWithoutTLS(t *testing.T) {
	_, err := validateSecurityConfig(
		"secret", "/srv/amadeus", "", "https://dashboard.example.com",
		"0.0.0.0:8080", "", "", false, false,
	)
	if err == nil || !strings.Contains(err.Error(), "non-loopback -addr requires -tls-cert/-tls-key") {
		t.Fatalf("error = %v, want non-loopback TLS error", err)
	}
}

func TestValidateSecurityConfigAllowsNonLoopbackWithTLS(t *testing.T) {
	_, err := validateSecurityConfig(
		"secret", "/srv/amadeus", "", "https://dashboard.example.com",
		"0.0.0.0:8080", "/etc/amadeus/tls.crt", "/etc/amadeus/tls.key", false, false,
	)
	if err != nil {
		t.Fatalf("validateSecurityConfig: %v", err)
	}
}

func TestValidateSecurityConfigRejectsIncompleteTLS(t *testing.T) {
	_, err := validateSecurityConfig(
		"secret", "/srv/amadeus", "", "https://dashboard.example.com",
		testLoopbackAddr, "/etc/amadeus/tls.crt", "", false, false,
	)
	if err == nil || !strings.Contains(err.Error(), "-tls-cert and -tls-key must be provided together") {
		t.Fatalf("error = %v, want incomplete TLS error", err)
	}
}

func TestValidateSecurityConfigRejectsProxyDeclarationOnNonLoopback(t *testing.T) {
	_, err := validateSecurityConfig(
		"secret", "/srv/amadeus", "", "https://dashboard.example.com",
		"0.0.0.0:8080", "/etc/amadeus/tls.crt", "/etc/amadeus/tls.key", true, false,
	)
	if err == nil || !strings.Contains(err.Error(), "-behind-tls-proxy requires -addr to use a loopback host") {
		t.Fatalf("error = %v, want proxy loopback error", err)
	}
}

func TestValidateSecurityConfigAllowInsecureBypassesTransportChecks(t *testing.T) {
	for _, tc := range []struct {
		name, cert, key string
		behind          bool
	}{
		{name: "non-loopback without TLS"},
		{name: "certificate only", cert: "/etc/amadeus/tls.crt"},
		{name: "proxy declaration on non-loopback", behind: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := validateSecurityConfig("", "", "", "", "0.0.0.0:8080", tc.cert, tc.key, tc.behind, true)
			if err != nil {
				t.Fatalf("validateSecurityConfig: %v", err)
			}
		})
	}
}

func TestRunHTTPServerReturnsAfterShutdown(t *testing.T) {
	listener := newShutdownTestListener()
	srv := &http.Server{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- runHTTPServer(ctx, srv, func() error { return srv.Serve(listener) }, func(string, ...any) {})
	}()

	select {
	case <-listener.started:
	case <-time.After(time.Second):
		t.Fatal("HTTP server did not start accepting connections")
	}
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runHTTPServer: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("HTTP server did not return after shutdown")
	}
}

func TestTasksSourceEmptyDoesNotBuildRunner(t *testing.T) {
	runner, err := buildServerTaskRunner(serverTaskRunnerConfig{})
	if err != nil {
		t.Fatalf("buildServerTaskRunner: %v", err)
	}
	if runner != nil {
		t.Fatal("-tasks-source boşken runner oluşturuldu")
	}
}

func TestTasksSourceRejectsFlagLikeValue(t *testing.T) {
	_, err := buildServerTaskRunner(serverTaskRunnerConfig{SourceURL: "-runner-label"})
	if err == nil || !strings.Contains(err.Error(), "flag-like value") {
		t.Fatalf("error = %v, want flag-like -tasks-source rejection", err)
	}
}

func TestTasksSourceRejectsInvalidURL(t *testing.T) {
	for _, source := range []string{"dashboard.internal", "://broken", "ftp://dashboard.internal"} {
		t.Run(source, func(t *testing.T) {
			_, err := buildServerTaskRunner(serverTaskRunnerConfig{SourceURL: source})
			if err == nil || !strings.Contains(err.Error(), "absolute HTTP(S) URL") {
				t.Fatalf("error = %v, want invalid -tasks-source URL rejection", err)
			}
		})
	}
}

type shutdownTestListener struct {
	started chan struct{}
	closed  chan struct{}
	once    sync.Once
}

func newShutdownTestListener() *shutdownTestListener {
	return &shutdownTestListener{started: make(chan struct{}), closed: make(chan struct{})}
}

func (l *shutdownTestListener) Accept() (net.Conn, error) {
	l.once.Do(func() { close(l.started) })
	<-l.closed
	return nil, errors.New("listener closed")
}

func (l *shutdownTestListener) Close() error {
	select {
	case <-l.closed:
	default:
		close(l.closed)
	}
	return nil
}

func (*shutdownTestListener) Addr() net.Addr { return shutdownTestAddr("test") }

type shutdownTestAddr string

func (a shutdownTestAddr) Network() string { return string(a) }
func (a shutdownTestAddr) String() string  { return string(a) }

func TestRunHTTPServerStopsOwnedTurnsOnSignalAndServeError(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "signal", true: "serve-error"}[fail], func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			listener := newShutdownTestListener()
			srv := &http.Server{}
			serve := func() error { return srv.Serve(listener) }
			if fail {
				serve = func() error { return errors.New("serve failed") }
			} else {
				cancel()
			}
			calls := 0
			err := runHTTPServer(ctx, srv, serve, func(string, ...any) {}, func() { calls++ })
			if calls != 1 {
				t.Fatalf("owned turns shutdown called %d times", calls)
			}
			if fail && err == nil {
				t.Fatal("serve error lost")
			}
		})
	}
}
