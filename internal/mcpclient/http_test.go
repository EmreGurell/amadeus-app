package mcpclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func newHTTPTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	impl := &mcp.Implementation{Name: "test-http-server", Version: "0.0.1"}
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		server := mcp.NewServer(impl, nil)
		mcp.AddTool(server, &mcp.Tool{Name: "ping", Description: "pong"},
			func(ctx context.Context, req *mcp.CallToolRequest, args struct{}) (*mcp.CallToolResult, any, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "pong"}}}, nil, nil
			})
		return server
	}, nil)
	return httptest.NewServer(handler)
}

// requireBearerServer wraps a real MCP handler in an outer http.Handler
// that enforces a static Authorization header - the cleanest way to prove
// dialHTTP's bearer_token_env actually reaches the wire, without needing
// to inspect the MCP session layer's request context.
func requireBearerServer(t *testing.T, want string) *httptest.Server {
	t.Helper()
	impl := &mcp.Implementation{Name: "test-http-server", Version: "0.0.1"}
	inner := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		server := mcp.NewServer(impl, nil)
		mcp.AddTool(server, &mcp.Tool{Name: "ping", Description: "pong"},
			func(ctx context.Context, req *mcp.CallToolRequest, args struct{}) (*mcp.CallToolResult, any, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "pong"}}}, nil, nil
			})
		return server
	}, nil)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+want {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		inner.ServeHTTP(w, r)
	}))
}

func TestDialHTTPListAndCallTool(t *testing.T) {
	srv := newHTTPTestServer(t)
	defer srv.Close()

	ctx := context.Background()
	session, err := Dial(ctx, "s1", map[string]any{"transport": "http", "url": srv.URL})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer session.Close()

	tools, err := session.ListTools(ctx)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(tools) != 1 || tools[0].Name != "ping" {
		t.Fatalf("ListTools = %+v, want exactly [ping]", tools)
	}

	res, err := session.CallTool(ctx, "ping", map[string]any{})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if got := textOf(t, res); got != "pong" {
		t.Fatalf("CallTool ping = %q, want %q", got, "pong")
	}
}

func TestDialHTTPSendsResolvedBearerToken(t *testing.T) {
	srv := requireBearerServer(t, "real-secret-token-value")
	defer srv.Close()

	ctx := context.Background()
	session, err := Dial(ctx, "s1", map[string]any{
		"transport":        "http",
		"url":              srv.URL,
		"bearer_token_env": "real-secret-token-value",
	})
	if err != nil {
		t.Fatalf("Dial with correct bearer token failed: %v", err)
	}
	defer session.Close()

	if _, err := session.ListTools(ctx); err != nil {
		t.Fatalf("ListTools with correct bearer token: %v", err)
	}
}

func TestDialHTTPWrongBearerTokenFails(t *testing.T) {
	srv := requireBearerServer(t, "real-secret-token-value")
	defer srv.Close()

	ctx := context.Background()
	_, err := Dial(ctx, "s1", map[string]any{
		"transport":        "http",
		"url":              srv.URL,
		"bearer_token_env": "wrong-token",
	})
	if err == nil {
		t.Fatal("Dial with wrong bearer token succeeded, want an error")
	}
}

func TestDialHTTPMissingURL(t *testing.T) {
	if _, err := Dial(context.Background(), "s1", map[string]any{"transport": "http"}); err == nil {
		t.Fatal("Dial with no url succeeded, want an error")
	}
}

func TestDialHTTPUnreachableEndpointFailsWithoutHanging(t *testing.T) {
	_, err := Dial(context.Background(), "s1", map[string]any{
		"transport": "http",
		"url":       "http://127.0.0.1:1/does-not-exist",
	})
	if err == nil {
		t.Fatal("Dial against an unreachable endpoint succeeded, want an error")
	}
	if !strings.Contains(err.Error(), "s1") {
		t.Fatalf("error = %v, want it to name the skill", err)
	}
}
