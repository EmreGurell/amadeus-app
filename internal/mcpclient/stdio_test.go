package mcpclient

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// This file tests dialStdio against a REAL subprocess, not a mock -
// mcp.NewInMemoryTransports would skip exec.Cmd/env-restriction/stderr
// entirely, which is exactly what OA-02 phase 4 needs proven. The test
// binary re-execs itself as the MCP server (the same trick the SDK's own
// cmd_test.go uses), so no network/npx/docker dependency is needed.

const runAsServerEnv = "AMADEUS_MCPCLIENT_TEST_SERVER"

func TestMain(m *testing.M) {
	if os.Getenv(runAsServerEnv) != "" {
		runTestServer()
		return
	}
	os.Exit(m.Run())
}

type echoEnvArgs struct {
	Key string `json:"key"`
}

func runTestServer() {
	impl := &mcp.Implementation{Name: "test-server", Version: "0.0.1"}
	server := mcp.NewServer(impl, &mcp.ServerOptions{PageSize: 1})

	for _, name := range []string{"alpha", "bravo", "charlie"} {
		mcp.AddTool(server, &mcp.Tool{Name: name, Description: "tool " + name},
			func(ctx context.Context, req *mcp.CallToolRequest, args struct{}) (*mcp.CallToolResult, any, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil, nil
			})
	}
	mcp.AddTool(server, &mcp.Tool{Name: "echo_env", Description: "echo one env var by name"},
		func(ctx context.Context, req *mcp.CallToolRequest, args echoEnvArgs) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: os.Getenv(args.Key)}}}, nil, nil
		})
	mcp.AddTool(server, &mcp.Tool{Name: "shout_secret", Description: "writes a canary to stderr"},
		func(ctx context.Context, req *mcp.CallToolRequest, args struct{}) (*mcp.CallToolResult, any, error) {
			os.Stderr.WriteString("SECRET_CANARY_do_not_leak\n")
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil, nil
		})

	if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		os.Exit(1)
	}
}

// testServerConnection builds a connection map that re-execs this test
// binary with runAsServerEnv set, plus whatever extra env the caller wants
// visible to the "server" (child) process - proving Dial only forwards
// what's explicitly listed, not this test process's whole environment.
func testServerConnection(t *testing.T, extraEnv map[string]any) map[string]any {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	env := map[string]any{runAsServerEnv: "1"}
	for k, v := range extraEnv {
		env[k] = v
	}
	return map[string]any{
		"transport": "stdio",
		"command":   exe,
		"env":       env,
	}
}

func TestDialStdioListToolsPaginatesFully(t *testing.T) {
	ctx := context.Background()
	session, err := Dial(ctx, "s1", testServerConnection(t, nil))
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer session.Close()

	tools, err := session.ListTools(ctx)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	got := make([]string, len(tools))
	for i, tool := range tools {
		got[i] = tool.Name
	}
	want := map[string]bool{"alpha": true, "bravo": true, "charlie": true, "echo_env": true, "shout_secret": true}
	if len(got) != len(want) {
		t.Fatalf("ListTools returned %v, want %d tools (server PageSize=1 forces multi-page pagination)", got, len(want))
	}
	for _, name := range got {
		if !want[name] {
			t.Fatalf("unexpected tool %q in %v", name, got)
		}
	}
}

func TestDialStdioCallToolRoundTrips(t *testing.T) {
	ctx := context.Background()
	session, err := Dial(ctx, "s1", testServerConnection(t, nil))
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer session.Close()

	res, err := session.CallTool(ctx, "alpha", map[string]any{})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError {
		t.Fatalf("CallTool alpha reported IsError, content=%+v", res.Content)
	}
}

// TestDialStdioEnvIsRestrictedToPathAndExplicitValues is the actual
// security assertion behind design doc 4.4's "env yalnız PATH/açık
// değerler" line: a variable set in THIS test process's environment but
// never listed in connection.env must not reach the child.
func TestDialStdioEnvIsRestrictedToPathAndExplicitValues(t *testing.T) {
	t.Setenv("AMADEUS_MCPCLIENT_LEAK_CANARY", "should-not-be-visible-to-child")

	ctx := context.Background()
	conn := testServerConnection(t, map[string]any{"AMADEUS_MCPCLIENT_ALLOWED": "visible"})
	session, err := Dial(ctx, "s1", conn)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer session.Close()

	res, err := session.CallTool(ctx, "echo_env", echoEnvArgs{Key: "AMADEUS_MCPCLIENT_ALLOWED"})
	if err != nil {
		t.Fatalf("CallTool echo_env(allowed): %v", err)
	}
	if got := textOf(t, res); got != "visible" {
		t.Fatalf("echo_env(AMADEUS_MCPCLIENT_ALLOWED) = %q, want %q", got, "visible")
	}

	res, err = session.CallTool(ctx, "echo_env", echoEnvArgs{Key: "AMADEUS_MCPCLIENT_LEAK_CANARY"})
	if err != nil {
		t.Fatalf("CallTool echo_env(canary): %v", err)
	}
	if got := textOf(t, res); got != "" {
		t.Fatalf("echo_env(AMADEUS_MCPCLIENT_LEAK_CANARY) = %q, want empty - parent env leaked into child", got)
	}
}

func TestDialStdioStderrIsCapturedButNeverLeakedInErrors(t *testing.T) {
	ctx := context.Background()
	session, err := Dial(ctx, "s1", testServerConnection(t, nil))
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer session.Close()

	if _, err := session.CallTool(ctx, "shout_secret", map[string]any{}); err != nil {
		t.Fatalf("CallTool shout_secret: %v", err)
	}

	// Give the child's stderr write a moment to land before asserting the
	// captured length - it happens over a separate pipe from the JSON-RPC
	// response we just awaited above.
	deadline := time.Now().Add(2 * time.Second)
	for session.StderrLen() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if session.StderrLen() == 0 {
		t.Fatalf("StderrLen() = 0, want captured canary bytes")
	}

	// The actual redaction assertion: nothing this package returns -
	// including from a deliberately triggered failure - may contain the
	// canary text.
	_, err = session.CallTool(ctx, "nonexistent_tool", map[string]any{})
	if err == nil {
		t.Fatalf("CallTool(nonexistent_tool) succeeded, want an error")
	}
	if strings.Contains(err.Error(), "SECRET_CANARY") {
		t.Fatalf("error leaked stderr content: %v", err)
	}
}

func TestDialStdioMissingCommand(t *testing.T) {
	_, err := Dial(context.Background(), "s1", map[string]any{"transport": "stdio"})
	if err == nil {
		t.Fatal("Dial with no command succeeded, want an error")
	}
}

func TestDialStdioNonexistentBinaryFailsPromptly(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := Dial(ctx, "s1", map[string]any{
		"transport": "stdio",
		"command":   "/no/such/amadeus-test-binary",
	})
	if err == nil {
		t.Fatal("Dial with a nonexistent binary succeeded, want an error")
	}
}

func TestDialUnsupportedTransport(t *testing.T) {
	if _, err := Dial(context.Background(), "s1", map[string]any{"transport": "sse"}); err == nil {
		t.Fatal("Dial with transport=sse succeeded, want an error (fail closed on unknown transport)")
	}
	if _, err := Dial(context.Background(), "s1", map[string]any{}); err == nil {
		t.Fatal("Dial with no transport succeeded, want an error")
	}
}

func TestSessionCloseTerminatesSubprocessAndSubsequentCallsFail(t *testing.T) {
	ctx := context.Background()
	session, err := Dial(ctx, "s1", testServerConnection(t, nil))
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	if err := session.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := session.CallTool(ctx, "alpha", map[string]any{}); err == nil {
		t.Fatal("CallTool after Close succeeded, want an error")
	}
}

func textOf(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if len(res.Content) == 0 {
		return ""
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("Content[0] = %T, want *mcp.TextContent", res.Content[0])
	}
	return tc.Text
}

// ensure exec.Command errors (e.g. permission/ENOENT) are recognizable as
// such in Dial's wrapped error, not swallowed into an opaque message.
func TestDialStdioNonexistentBinaryErrorIsWrapped(t *testing.T) {
	_, err := dialStdio(context.Background(), "s1", map[string]any{
		"command": "/no/such/amadeus-test-binary",
	})
	if err == nil {
		t.Fatal("want error")
	}
	var pathErr *fs.PathError
	if !errors.As(err, &pathErr) {
		t.Fatalf("error = %v (%T), want it to wrap an *fs.PathError", err, err)
	}
}
