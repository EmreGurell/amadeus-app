package mcpclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// resourceServer is a real SDK server over loopback HTTP with n resources and
// one template.
func resourceServer(t *testing.T, n int, withResources bool) *httptest.Server {
	t.Helper()
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		server := mcp.NewServer(&mcp.Implementation{Name: "res", Version: "0.0.1"}, &mcp.ServerOptions{PageSize: 10})
		if !withResources {
			return server
		}
		read := func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, Text: "içerik " + req.Params.URI}}}, nil
		}
		for i := 0; i < n; i++ {
			server.AddResource(&mcp.Resource{URI: fmt.Sprintf("mem://r/%03d", i), Name: fmt.Sprintf("r%03d", i)}, read)
		}
		server.AddResourceTemplate(&mcp.ResourceTemplate{URITemplate: "mem://t/{id}", Name: "t"}, read)
		return server
	}, nil)
	srv := httptest.NewServer(handler)
	// Registered before any session's cleanup, so it runs after them.
	t.Cleanup(srv.Close)
	return srv
}

func dialTest(t *testing.T, srv *httptest.Server) *Session {
	t.Helper()
	s, err := Dial(context.Background(), "s1", map[string]any{"transport": "http", "url": srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestResourcesSupportedFollowsTheInitializeAnswer(t *testing.T) {
	with, without := resourceServer(t, 1, true), resourceServer(t, 0, false)
	if !dialTest(t, with).ResourcesSupported() {
		t.Fatal("a server that has resources must report support")
	}
	if dialTest(t, without).ResourcesSupported() {
		t.Fatal("a server without resources must not report support")
	}
}

func TestListResourcesPagesAndBounds(t *testing.T) {
	srv := resourceServer(t, 7, true)
	s := dialTest(t, srv)

	got, truncated, err := s.ListResources(context.Background(), 100)
	if err != nil || truncated || len(got) != 7 {
		t.Fatalf("all = %d truncated=%v err=%v", len(got), truncated, err)
	}
	got, truncated, err = s.ListResources(context.Background(), 5)
	if err != nil || !truncated || len(got) != 5 {
		t.Fatalf("capped = %d truncated=%v err=%v, want 5 and truncated", len(got), truncated, err)
	}
	tpl, truncated, err := s.ListResourceTemplates(context.Background(), 50)
	if err != nil || truncated || len(tpl) != 1 || tpl[0].URITemplate != "mem://t/{id}" {
		t.Fatalf("templates = %+v truncated=%v err=%v", tpl, truncated, err)
	}
}

func TestListResourcesStopsAtThePageLimit(t *testing.T) {
	// The SDK server pages by its own page size; a low page limit cuts the walk.
	old := maxToolPages
	maxToolPages = 1
	t.Cleanup(func() { maxToolPages = old })
	srv := resourceServer(t, 300, true)
	s := dialTest(t, srv)
	got, truncated, err := s.ListResources(context.Background(), 1000)
	if err != nil || !truncated || len(got) == 0 || len(got) >= 300 {
		t.Fatalf("got %d truncated=%v err=%v, want a cut list", len(got), truncated, err)
	}
}

func TestReadResource(t *testing.T) {
	srv := resourceServer(t, 1, true)
	s := dialTest(t, srv)
	res, err := s.ReadResource(context.Background(), "mem://r/000")
	if err != nil || len(res.Contents) != 1 || res.Contents[0].Text != "içerik mem://r/000" {
		t.Fatalf("read = %+v err=%v", res, err)
	}
	if _, err := s.ReadResource(context.Background(), ""); err == nil {
		t.Fatal("an empty uri must fail before it is sent")
	}
}

func TestResourceErrorMarksMethodNotFound(t *testing.T) {
	err := resourceError("list resource templates", &jsonrpc.Error{Code: jsonrpc.CodeMethodNotFound, Message: "no"})
	if !errors.Is(err, ErrMethodNotFound) {
		t.Fatalf("err = %v, want ErrMethodNotFound", err)
	}
	if err := resourceError("x", &jsonrpc.Error{Code: -32000, Message: "boom"}); errors.Is(err, ErrMethodNotFound) {
		t.Fatalf("another code must not read as method not found: %v", err)
	}
}
