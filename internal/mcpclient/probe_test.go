package mcpclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestProbe(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "t", Version: "1"}, nil)
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer dogru" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer srv.Close()
	page := httptest.NewServer(http.NotFoundHandler())
	defer page.Close()

	for name, tc := range map[string]struct {
		url, token string
		want       ProbeResult
	}{
		"right key":  {srv.URL, "dogru", ProbeOK},
		"wrong key":  {srv.URL, "yanlis", ProbeDenied},
		"no key":     {srv.URL, "", ProbeDenied},
		"not MCP":    {page.URL, "", ProbeFailed},
		"not there":  {"http://127.0.0.1:1", "", ProbeFailed},
		"no address": {"", "", ProbeFailed},
	} {
		got := Probe(context.Background(), map[string]any{"transport": "http", "url": tc.url, "bearer_token_env": tc.token})
		if got != tc.want {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
}

func TestStartRunsTheProgram(t *testing.T) {
	if got := Start(context.Background(), map[string]any{"transport": "stdio", "command": "amadeus-no-such-program"}); got != ProbeMissing {
		t.Fatalf("got %q", got)
	}
	if runtime.GOOS == "windows" {
		t.Skip("a shell script stands in for the server")
	}
	dir := t.TempDir()
	server := func(body string) map[string]any {
		path := filepath.Join(dir, "server")
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
		return map[string]any{"transport": "stdio", "command": path, "env": map[string]any{"GIVEN": "1"}}
	}
	if got := Start(context.Background(), server("exit 3\n")); got != ProbeFailed {
		t.Fatalf("got %q", got)
	}
	// It finds its home folder and what it was given, and nothing of the gateway's.
	t.Setenv("HOME", dir)
	t.Setenv("AMADEUS_GATEWAY_TOKEN", "x")
	t.Setenv("SOME_API_KEY", "x")
	got := Start(context.Background(), server(`[ "$HOME" = "`+dir+`" ] && [ "$GIVEN" = 1 ] && [ -z "$AMADEUS_GATEWAY_TOKEN$SOME_API_KEY" ] || exit 4
while read -r line; do
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
  case "$line" in
    *'"initialize"'*) echo '{"jsonrpc":"2.0","id":'$id',"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"x","version":"1"}}}' ;;
    *'"tools/list"'*) echo '{"jsonrpc":"2.0","id":'$id',"result":{"tools":[]}}' ;;
    *) [ -n "$id" ] && echo '{"jsonrpc":"2.0","id":'$id',"error":{"code":-32601,"message":"no"}}' ;;
  esac
done
`))
	if got != ProbeOK {
		t.Fatalf("got %q", got)
	}
}
