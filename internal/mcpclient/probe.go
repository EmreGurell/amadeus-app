package mcpclient

import (
	"context"
	"net/http"
	"os/exec"
	"sync/atomic"
	"time"
)

// ProbeResult is what Probe found.
type ProbeResult string

const (
	ProbeOK ProbeResult = "ok"
	// ProbeDenied: the server answered 401 or 403 (a wrong or missing key).
	ProbeDenied ProbeResult = "denied"
	// ProbeMissing: the program is not on this computer.
	ProbeMissing ProbeResult = "missing"
	// ProbeFailed: no answer, or not an MCP server.
	ProbeFailed ProbeResult = "failed"
)

var probeTimeout = 10 * time.Second

// Probe opens an http connection for real (the initialize handshake) and
// closes it: a reachable address with a wrong key is not a connection. No tool
// is listed or called. For a person's own "test this connection", never a
// periodic check.
func Probe(ctx context.Context, connection map[string]any) ProbeResult {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	seen := &deniedRecorder{}
	s, err := dialHTTPVia(ctx, "test", connection, seen)
	if err != nil {
		if seen.denied.Load() {
			return ProbeDenied
		}
		return ProbeFailed
	}
	_ = s.Close()
	return ProbeOK
}

// startTimeout is long: npx downloads a package the first time.
var startTimeout = 90 * time.Second

// Start opens a stdio connection for real and closes it. It runs the program,
// so it is for a person connecting it now, never for a status check.
func Start(ctx context.Context, connection map[string]any) ProbeResult {
	command, _ := connection["command"].(string)
	if _, err := exec.LookPath(command); err != nil {
		return ProbeMissing
	}
	ctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	s, err := dialStdio(ctx, "test", connection)
	if err != nil {
		return ProbeFailed
	}
	defer s.Close()
	if _, err := s.ListTools(ctx); err != nil {
		return ProbeFailed
	}
	return ProbeOK
}

// deniedRecorder remembers a 401 or 403.
type deniedRecorder struct{ denied atomic.Bool }

func (d *deniedRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err == nil && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
		d.denied.Store(true)
	}
	return resp, err
}
