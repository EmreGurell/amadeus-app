// Package mcpclient is the OA-02 phase 4 downstream client: it opens a
// real connection to one external MCP server (stdio subprocess or HTTP)
// using a skill's resolved Connection, and exposes tool discovery/call
// through the official Go MCP SDK.
//
// This package does no policy/approval work - it has no Gate, no binding
// plan, no alias mapping (that's internal/mcpmediation, which stays
// network-free). It is the thing a future mediation executor calls AFTER
// a Gate decision, or during a network-free-safe discovery preflight that
// only ever lists tools, never calls one - see the invariant on
// Session.ListTools below.
package mcpclient

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// implementation identifies Amadeus to every downstream MCP server during
// the initialize handshake. Not skill/agent-specific - the binding plan
// (internal/mcpmediation) already carries per-binding identity for
// policy/audit purposes; this is just protocol-level client identity.
var implementation = &mcp.Implementation{
	Name:    "amadeus-gateway",
	Version: "0.1.0",
}

// Session is one live downstream MCP connection. Callers must Close it.
type Session struct {
	cs     *mcp.ClientSession
	stderr *boundedBuffer // nil for HTTP transport
}

// Dial opens a connection to the MCP server described by connection - the
// already-secret-resolved shape stored on skills.Skill.Connection
// (transport/command/args/env for stdio; transport/url/bearer_token_env
// for http). Fails closed on any missing/invalid/unsupported field; there
// is no direct/unmediated fallback for a binding this can't dial.
func Dial(ctx context.Context, skillID string, connection map[string]any) (*Session, error) {
	transport, _ := connection["transport"].(string)
	switch transport {
	case "stdio":
		return dialStdio(ctx, skillID, connection)
	case "http":
		return dialHTTP(ctx, skillID, connection)
	case "":
		return nil, fmt.Errorf("mcpclient: %s: connection.transport is required", skillID)
	default:
		return nil, fmt.Errorf("mcpclient: %s: unsupported transport %q", skillID, transport)
	}
}

func connectSession(ctx context.Context, skillID string, t mcp.Transport, stderr *boundedBuffer) (*Session, error) {
	client := mcp.NewClient(implementation, nil)
	cs, err := client.Connect(ctx, t, nil)
	if err != nil {
		return nil, fmt.Errorf("mcpclient: %s: connect: %w", skillID, err)
	}
	return &Session{cs: cs, stderr: stderr}, nil
}

// ListTools returns every tool the server advertises, walking all
// pagination pages before returning - a partial catalog is never handed
// back as if it were complete. This performs discovery only (initialize +
// tools/list); it never calls a tool, so running it as a preflight never
// mutates upstream state.
//
// Bounded (H3.6h fix 8): at most maxToolPages pages and maxListedTools
// tools are read. A server past either is refused whole with
// ErrToolListTooLarge and its remaining pages are never fetched - again no
// partial catalog.
func (s *Session) ListTools(ctx context.Context) ([]*mcp.Tool, error) {
	var tools []*mcp.Tool
	cursor := ""
	for page := 0; ; page++ {
		if page >= maxToolPages {
			return nil, fmt.Errorf("%w (en çok %d sayfa)", ErrToolListTooLarge, maxToolPages)
		}
		res, err := s.cs.ListTools(ctx, &mcp.ListToolsParams{Cursor: cursor})
		if err != nil {
			return nil, fmt.Errorf("mcpclient: list tools: %w", err)
		}
		tools = append(tools, res.Tools...)
		if len(tools) > maxListedTools {
			return nil, fmt.Errorf("%w (en çok %d araç)", ErrToolListTooLarge, maxListedTools)
		}
		if res.NextCursor == "" {
			return tools, nil
		}
		cursor = res.NextCursor
	}
}

// CallTool invokes one upstream tool by its ORIGINAL name (never the
// mediation alias - alias resolution happens one layer up, in the
// mediation executor, not here).
func (s *Session) CallTool(ctx context.Context, name string, arguments any) (*mcp.CallToolResult, error) {
	res, err := s.cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: arguments})
	if err != nil {
		return nil, fmt.Errorf("mcpclient: call tool %q: %w", name, err)
	}
	return res, nil
}

// Close terminates the connection (and, for stdio, the subprocess).
func (s *Session) Close() error {
	return s.cs.Close()
}

// StderrLen reports how many bytes of subprocess stderr were captured.
// Zero for an http-transport session. The content itself is deliberately
// never exposed - a downstream MCP server can echo secret material
// (tokens passed via env) into its own stderr, and this package's errors
// must stay safe to log/audit verbatim. See boundedBuffer.
func (s *Session) StderrLen() int {
	if s.stderr == nil {
		return 0
	}
	return s.stderr.Len()
}

// bearerTransport adds a static Authorization header to every request -
// used for http-transport skills whose connection carries a resolved
// bearer_token_env value (a real token by this point, not an env var
// name or $SECRET: placeholder - resolution already happened in the
// dashboard backend before this Connection ever reached the gateway).
//
// The header is written only on requests to origin (originOf of the
// configured endpoint). Writing it on every request would undo net/http's
// own rule of dropping Authorization on a redirect to another host; the
// redirect policy in dialHTTP refuses such a redirect anyway, this is the
// second wall. An empty token adds nothing.
//
// It also bounds the session-ending DELETE the SDK sends from Session.Close:
// the SDK sends it with no deadline, so a server that holds it open (one still
// busy with a call, say) would make Close - and the turn's cleanup - wait
// forever. Other requests keep the caller's context: the standalone event
// stream is long-lived by design.
type bearerTransport struct {
	token  string
	origin string
	base   http.RoundTripper
}

// closeRequestTimeout bounds the session-ending DELETE (see bearerTransport).
var closeRequestTimeout = 5 * time.Second

func (t *bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx, cancel := req.Context(), context.CancelFunc(func() {})
	if req.Method == http.MethodDelete {
		ctx, cancel = context.WithTimeout(ctx, closeRequestTimeout)
	}
	req = req.Clone(ctx)
	if target, ok := originOf(req.URL); t.token != "" && ok && target == t.origin {
		req.Header.Set("Authorization", "Bearer "+t.token)
	} else {
		req.Header.Del("Authorization")
	}
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	resp, err := base.RoundTrip(req)
	if err != nil {
		cancel()
		return nil, err
	}
	// Every response is read through the message bound (H3.6h fix 8): a
	// JSON body whole, an event stream (the long-lived one included) per
	// event, so a stream of ordinary events is never cut.
	mode := boundWhole
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type"))), "text/event-stream") {
		mode = boundEvent
	}
	resp.Body = cancelOnClose{ReadCloser: readCloser{Reader: &boundedReader{r: resp.Body, max: maxMessageBytes, mode: mode}, Closer: resp.Body}, cancel: cancel}
	return resp, nil
}

type readCloser struct {
	io.Reader
	io.Closer
}

// cancelOnClose releases a bounded request's timer once its body is closed.
type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c cancelOnClose) Close() error {
	err := c.ReadCloser.Close()
	c.cancel()
	return err
}
