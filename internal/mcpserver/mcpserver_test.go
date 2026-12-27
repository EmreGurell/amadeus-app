package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
	"amadeus/internal/mcpapproval"
	"amadeus/internal/mcpbridge"
)

func newTestServer(t *testing.T, opts ...Option) (*Server, *tools.Workdir, string) {
	t.Helper()
	dir := t.TempDir()
	wd, err := tools.NewWorkdir(dir)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(tools.NewCoreRegistry(wd), opts...)
	if err != nil {
		t.Fatal(err)
	}
	return s, wd, wd.Root()
}

// call sends one JSON-RPC message and decodes the response.
func call(t *testing.T, s *Server, msg string) map[string]any {
	t.Helper()
	raw := s.Handle(context.Background(), []byte(msg))
	if raw == nil {
		return nil
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("response is not JSON: %v (%s)", err, raw)
	}
	return out
}

// TestInitializeEchoesTheClientVersion: Claude Code advertises 2025-11-25
// today and will bump it. Echoing what the client sent means that bump does
// not require a change here; pinning our own string would.
func TestInitializeEchoesTheClientVersion(t *testing.T) {
	s, _, _ := newTestServer(t)

	resp := call(t, s, `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{
		"protocolVersion":"2026-99-99",
		"capabilities":{"roots":{"listChanged":true},"elicitation":{}},
		"clientInfo":{"name":"claude-code","title":"Claude Code","version":"2.1.258"}}}`)

	result := resp["result"].(map[string]any)
	if result["protocolVersion"] != "2026-99-99" {
		t.Fatalf("protocolVersion = %v, want the client's own", result["protocolVersion"])
	}
	if _, ok := result["capabilities"].(map[string]any)["tools"]; !ok {
		t.Fatalf("capabilities = %v, want tools advertised", result["capabilities"])
	}
	if s.ClientInfo() != "claude-code/2.1.258" {
		t.Fatalf("ClientInfo = %q", s.ClientInfo())
	}
}

func TestInitializeWithoutVersionFallsBackToOurs(t *testing.T) {
	s, _, _ := newTestServer(t)

	resp := call(t, s, `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{}}`)

	if got := resp["result"].(map[string]any)["protocolVersion"]; got != ProtocolVersion {
		t.Fatalf("protocolVersion = %v, want %q", got, ProtocolVersion)
	}
}

// TestNotificationGetsNoReply: replying to a notification is a protocol
// violation some clients treat as fatal. notifications/initialized is sent on
// every connection, so getting this wrong breaks every session.
func TestNotificationGetsNoReply(t *testing.T) {
	s, _, _ := newTestServer(t)

	for _, msg := range []string{
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`,
	} {
		if raw := s.Handle(context.Background(), []byte(msg)); raw != nil {
			t.Fatalf("notification %q produced a reply: %s", msg, raw)
		}
	}
}

// TestToolsListMatchesTheNativeEngine is the guarantee the bridge exists for:
// the CLI sees exactly the tools the native loop would, from the same
// registry, with the same schemas.
func TestToolsListMatchesTheNativeEngine(t *testing.T) {
	s, wd, _ := newTestServer(t)

	resp := call(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)

	listed := resp["result"].(map[string]any)["tools"].([]any)
	registry := tools.NewCoreRegistry(wd)
	if len(listed) != registry.Len() {
		t.Fatalf("listed %d tools, registry has %d", len(listed), registry.Len())
	}
	for i, item := range listed {
		tool := item.(map[string]any)
		want := registry.Schemas()[i]
		if tool["name"] != want.Name {
			t.Fatalf("tools[%d] = %v, want %q (order must match)", i, tool["name"], want.Name)
		}
		if tool["description"] == "" {
			t.Fatalf("%s has no description", want.Name)
		}
		// MCP spells it inputSchema; the value is the same JSON Schema the
		// native providers get, so the engines cannot drift.
		schema, ok := tool["inputSchema"].(map[string]any)
		if !ok || schema["type"] != "object" {
			t.Fatalf("%s inputSchema = %v", want.Name, tool["inputSchema"])
		}
	}
}

// TestToolsListMarksReadOnlyTools: Claude's CLI runs an MCP tool in plan mode
// only when it carries readOnlyHint, so observing tools must carry it and
// mutating ones must not.
func TestToolsListMarksReadOnlyTools(t *testing.T) {
	s, _, _ := newTestServer(t)

	resp := call(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)

	hints := map[string]bool{}
	for _, item := range resp["result"].(map[string]any)["tools"].([]any) {
		tool := item.(map[string]any)
		annotations, _ := tool["annotations"].(map[string]any)
		hint, _ := annotations["readOnlyHint"].(bool)
		hints[tool["name"].(string)] = hint
	}
	for name, want := range map[string]bool{
		"Read": true, "Glob": true, "Grep": true,
		"Write": false, "Edit": false, "Bash": false,
	} {
		got, listed := hints[name]
		if !listed {
			t.Fatalf("%s not listed", name)
		}
		if got != want {
			t.Errorf("%s readOnlyHint = %v, want %v", name, got, want)
		}
	}
}

func TestToolsCallRunsTheTool(t *testing.T) {
	s, _, root := newTestServer(t)
	if err := os.WriteFile(filepath.Join(root, "notlar.txt"), []byte("merhaba"), 0o644); err != nil {
		t.Fatal(err)
	}

	resp := call(t, s, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{
		"name":"Read","arguments":{"path":"notlar.txt"},
		"_meta":{"claudecode/toolUseId":"toolu_01","progressToken":2}}}`)

	result := resp["result"].(map[string]any)
	if result["isError"] != false {
		t.Fatalf("isError = %v, want false", result["isError"])
	}
	content := result["content"].([]any)[0].(map[string]any)
	if content["type"] != "text" || !strings.Contains(content["text"].(string), "merhaba") {
		t.Fatalf("content = %v", content)
	}
}

// TestUnknownMetaFieldsAreIgnored: the live capture showed _meta with
// claudecode-specific keys. Rejecting unknown fields would break on the next
// thing the client decides to attach.
func TestUnknownMetaFieldsAreIgnored(t *testing.T) {
	s, _, root := newTestServer(t)
	os.WriteFile(filepath.Join(root, "a.txt"), []byte("x"), 0o644)

	resp := call(t, s, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{
		"name":"Read","arguments":{"path":"a.txt"},
		"_meta":{"claudecode/toolUseId":"t","progressToken":1,"gelecekteki/alan":true},
		"bilinmeyenAlan":123}}`)

	if resp["error"] != nil {
		t.Fatalf("unknown fields rejected: %v", resp["error"])
	}
}

// TestFailingToolIsIsErrorNotAProtocolError: the model should read what went
// wrong and adapt, exactly as it does on the native engine. A JSON-RPC error
// would look like a broken server instead.
func TestFailingToolIsIsErrorNotAProtocolError(t *testing.T) {
	s, _, _ := newTestServer(t)

	resp := call(t, s, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{
		"name":"Read","arguments":{"path":"yok.txt"}}}`)

	if resp["error"] != nil {
		t.Fatalf("a tool failure became a protocol error: %v", resp["error"])
	}
	result := resp["result"].(map[string]any)
	if result["isError"] != true {
		t.Fatalf("isError = %v, want true", result["isError"])
	}
	text := result["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.HasPrefix(text, tools.ClassNotFound+":") {
		t.Fatalf("text = %q, want the tool's own error class", text)
	}
}

func TestUnknownToolIsRecoverable(t *testing.T) {
	s, _, _ := newTestServer(t)

	resp := call(t, s, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"deploy","arguments":{}}}`)

	result := resp["result"].(map[string]any)
	if result["isError"] != true {
		t.Fatalf("isError = %v", result["isError"])
	}
	if resp["error"] != nil {
		t.Fatal("an unknown tool must not be a protocol error")
	}
}

// TestGateAppliesOnTheBridge is the whole reason this server exists: a write
// through the CLI asks the same question, from the same gate, as one through
// the native loop.
func TestGateAppliesOnTheBridge(t *testing.T) {
	var asked []approval.Request
	gate := approval.NewGate(approval.AskerFunc(func(_ context.Context, req approval.Request) (approval.Decision, error) {
		asked = append(asked, req)
		return approval.DecisionDeny, nil
	}))
	s, _, root := newTestServer(t, WithGate(gate), WithSessionID("bridge-1"))

	resp := call(t, s, `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{
		"name":"Write","arguments":{"path":"yeni.txt","content":"x"}}}`)

	result := resp["result"].(map[string]any)
	if result["isError"] != true {
		t.Fatalf("a denied call reported success: %v", result)
	}
	if len(asked) != 1 {
		t.Fatalf("gate consulted %d times, want 1", len(asked))
	}
	if asked[0].Signatures[0] != "Write:*" {
		t.Fatalf("signature = %v, want the same one the native engine produces", asked[0].Signatures)
	}
	if _, err := os.Stat(filepath.Join(root, "yeni.txt")); err == nil {
		t.Fatal("the denied write happened anyway")
	}
}

func TestReadOnlyToolSkipsTheGateOnTheBridgeToo(t *testing.T) {
	var asked int
	gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		asked++
		return approval.DecisionDeny, nil
	}))
	s, _, root := newTestServer(t, WithGate(gate))
	os.WriteFile(filepath.Join(root, "a.txt"), []byte("x"), 0o644)

	call(t, s, `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"Read","arguments":{"path":"a.txt"}}}`)

	if asked != 0 {
		t.Fatal("a read-only tool asked for approval on the bridge")
	}
}

// TestBlocklistHoldsOnTheBridge: the bridge must not become a way around the
// hardline list.
func TestBlocklistHoldsOnTheBridge(t *testing.T) {
	gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		return approval.DecisionAlways, nil
	}))
	s, _, _ := newTestServer(t, WithGate(gate))

	resp := call(t, s, `{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{
		"name":"Bash","arguments":{"command":"rm -rf /"}}}`)

	result := resp["result"].(map[string]any)
	text := result["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.HasPrefix(text, tools.ClassBlocked+":") {
		t.Fatalf("text = %q, want %s", text, tools.ClassBlocked)
	}
}

func TestUnsupportedMethodIsNamed(t *testing.T) {
	s, _, _ := newTestServer(t)

	resp := call(t, s, `{"jsonrpc":"2.0","id":9,"method":"resources/list"}`)

	rpcErr := resp["error"].(map[string]any)
	if int(rpcErr["code"].(float64)) != codeMethodNotFound {
		t.Fatalf("code = %v", rpcErr["code"])
	}
	// Amadeus offers no resources or prompts; saying so beats an empty answer
	// the client would treat as "there are none right now".
	if !strings.Contains(rpcErr["message"].(string), "resources/list") {
		t.Fatalf("message = %v", rpcErr["message"])
	}
}

func TestMalformedJSONIsAParseError(t *testing.T) {
	s, _, _ := newTestServer(t)

	resp := call(t, s, `{bozuk`)

	rpcErr := resp["error"].(map[string]any)
	if int(rpcErr["code"].(float64)) != codeParseError {
		t.Fatalf("code = %v, want %d", rpcErr["code"], codeParseError)
	}
}

func TestPing(t *testing.T) {
	s, _, _ := newTestServer(t)

	resp := call(t, s, `{"jsonrpc":"2.0","id":10,"method":"ping"}`)

	if resp["error"] != nil {
		t.Fatalf("ping failed: %v", resp["error"])
	}
}

// TestServeStdioHandshake replays the exact sequence captured from Claude Code
// on 2026-09-02.
func TestServeStdioHandshake(t *testing.T) {
	s, _, root := newTestServer(t)
	os.WriteFile(filepath.Join(root, "a.txt"), []byte("içerik"), 0o644)

	in := strings.NewReader(strings.Join([]string{
		`{"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{"roots":{"listChanged":true},"elicitation":{}},"clientInfo":{"name":"claude-code","version":"2.1.258"}},"jsonrpc":"2.0","id":0}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"method":"tools/list","jsonrpc":"2.0","id":1}`,
		`{"method":"tools/call","params":{"name":"Read","arguments":{"path":"a.txt"},"_meta":{"claudecode/toolUseId":"toolu_01","progressToken":2}},"jsonrpc":"2.0","id":2}`,
	}, "\n") + "\n")

	var out bytes.Buffer
	if err := s.ServeStdio(context.Background(), in, &out); err != nil {
		t.Fatalf("ServeStdio: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	// Three replies, not four: the notification is answered with silence.
	if len(lines) != 3 {
		t.Fatalf("got %d replies, want 3 (the notification must get none):\n%s", len(lines), out.String())
	}
	var last map[string]any
	if err := json.Unmarshal([]byte(lines[2]), &last); err != nil {
		t.Fatal(err)
	}
	text := last["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, "içerik") {
		t.Fatalf("tool result = %q", text)
	}
}

func TestHTTPHandler(t *testing.T) {
	s, _, _ := newTestServer(t)
	srv := httptest.NewServer(s.HTTPHandler())
	defer srv.Close()

	resp, err := http.Post(srv.URL, "application/json",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	if out["result"] == nil {
		t.Fatalf("body = %v", out)
	}

	// A notification has no body to return.
	resp2, err := http.Post(srv.URL, "application/json",
		strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusAccepted {
		t.Fatalf("notification status = %d, want 202", resp2.StatusCode)
	}
}

func TestHTTPHandlerRejectsGET(t *testing.T) {
	s, _, _ := newTestServer(t)
	srv := httptest.NewServer(s.HTTPHandler())
	defer srv.Close()

	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

// TestClaudeArgsDisablesBuiltinsWithDisallowedTools locks in the measured
// finding. Amadeus#20's plan said `--allowedTools ""` would disable the CLI's
// own tools; it does not - with only an MCP tool allowed, Claude still used
// its own Read and returned the file's contents. Only --disallowedTools
// removes the capability.
func TestClaudeArgsDisablesBuiltinsWithDisallowedTools(t *testing.T) {
	args := ClaudeArgs("/tmp/mcp.json", []string{"Read", "Bash"})
	joined := strings.Join(args, " ")

	if !strings.Contains(joined, "--disallowedTools") {
		t.Fatalf("args = %v, want --disallowedTools (--allowedTools does not remove capability)", args)
	}
	for _, builtin := range []string{"Read", "Bash", "WebFetch", "Task"} {
		if !strings.Contains(joined, builtin) {
			t.Fatalf("args = %v, want the builtin %q disabled", args, builtin)
		}
	}
	// --strict-mcp-config keeps a personal MCP server in the user's settings
	// from appearing next to Amadeus's tools.
	if !strings.Contains(joined, "--strict-mcp-config") {
		t.Fatalf("args = %v, want --strict-mcp-config", args)
	}
	// allowedTools is still needed: without it an MCP call raises a permission
	// prompt that -p mode cannot answer.
	if !strings.Contains(joined, "mcp__amadeus__Read") {
		t.Fatalf("args = %v, want the MCP tools pre-permitted", args)
	}
}

func TestMCPToolName(t *testing.T) {
	if got := MCPToolName("Read"); got != "mcp__amadeus__Read" {
		t.Fatalf("MCPToolName = %q", got)
	}
}

func TestConfigRendering(t *testing.T) {
	stdio, err := StdioConfig("amadeus", []string{"mcp-serve", "--session", "s1"}, map[string]string{"AMADEUS_TOKEN": "x"})
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(stdio, &parsed); err != nil {
		t.Fatalf("stdio config is not valid JSON: %v", err)
	}
	server := parsed["mcpServers"].(map[string]any)[ServerName].(map[string]any)
	if server["command"] != "amadeus" {
		t.Fatalf("stdio config = %s", stdio)
	}

	httpCfg, err := HTTPConfig("http://127.0.0.1:8787/v1/mcp", map[string]string{"Authorization": "Bearer t"})
	if err != nil {
		t.Fatal(err)
	}
	json.Unmarshal(httpCfg, &parsed)
	server = parsed["mcpServers"].(map[string]any)[ServerName].(map[string]any)
	if server["type"] != "http" || server["url"] == "" {
		t.Fatalf("http config = %s", httpCfg)
	}
}

func TestNewRequiresRegistry(t *testing.T) {
	if _, err := New(nil); err == nil {
		t.Fatal("New(nil) = nil error")
	}
}

// TestToolResultPlainNativeShapeIsUnchanged pins the exact byte shape every
// native tool's result has always had (OA-02, design doc 4.3's "mevcut
// native text testleri değişmeden geçmeli") - a Result with no rich content
// must keep producing this, regardless of anything added for external MCP
// results.
func TestToolResultPlainNativeShapeIsUnchanged(t *testing.T) {
	got := toolResult(tools.Ok("merhaba"))
	want := map[string]any{
		"content": []map[string]any{{"type": "text", "text": "merhaba"}},
		"isError": false,
	}
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(want)
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("toolResult(plain) = %s, want %s", gotJSON, wantJSON)
	}
}

// TestToolResultRichContentPassesThroughVerbatim covers the OA-02 addition:
// a Result carrying external MCP content (as mcpclient.ToToolResult would
// build it) must reach the wire with its content blocks, structuredContent
// and _meta intact - not flattened to Output text.
func TestToolResultRichContentPassesThroughVerbatim(t *testing.T) {
	res := tools.Result{
		Output:            "diagram description",
		IsError:           false,
		Content:           []json.RawMessage{[]byte(`{"type":"image","data":"YWJj","mimeType":"image/png"}`)},
		StructuredContent: json.RawMessage(`{"nodes":3}`),
		Meta:              map[string]any{"vendor/hint": "penpot"},
	}
	got := toolResult(res).(map[string]any)

	if got["isError"] != false {
		t.Fatalf("isError = %v, want false", got["isError"])
	}
	content := got["content"].([]json.RawMessage)
	if len(content) != 1 || !strings.Contains(string(content[0]), `"type":"image"`) {
		t.Fatalf("content = %s, want the image block untouched", content)
	}
	if string(got["structuredContent"].(json.RawMessage)) != `{"nodes":3}` {
		t.Fatalf("structuredContent = %v", got["structuredContent"])
	}
	meta := got["_meta"].(map[string]any)
	if meta["vendor/hint"] != "penpot" {
		t.Fatalf("_meta = %v", meta)
	}
	// Output is deliberately not part of the wire shape for a rich result -
	// the model reads content/structuredContent, not a redundant summary.
	if _, ok := got["output"]; ok {
		t.Fatalf("wire result leaked an Output field: %v", got)
	}
}

// TestToolResultRichContentNeverNullContentArray guards the MCP contract
// (content is a required array) against a Result whose rich flag is set
// only via StructuredContent, with a nil Content slice.
func TestToolResultRichContentNeverNullContentArray(t *testing.T) {
	res := tools.Result{StructuredContent: json.RawMessage(`{"ok":true}`)}
	got := toolResult(res).(map[string]any)
	content, ok := got["content"].([]json.RawMessage)
	if !ok || content == nil {
		t.Fatalf("content = %v (%T), want a non-nil (possibly empty) slice", got["content"], got["content"])
	}
	if len(content) != 0 {
		t.Fatalf("content = %v, want empty", content)
	}
}

// --- ExternalDispatcher wiring (OA-02 phase 7b) ---

type fakeDispatcher struct {
	mu         sync.Mutex
	toolList   []mcpbridge.ExternalTool
	dispatchFn func(req mcpbridge.DispatchRequest) (tools.Result, bool, error)
	calls      []mcpbridge.DispatchRequest
}

func (f *fakeDispatcher) ExternalTools() []mcpbridge.ExternalTool { return f.toolList }

func (f *fakeDispatcher) Dispatch(_ context.Context, _ mcpapproval.AuditRecorder, req mcpbridge.DispatchRequest) (tools.Result, bool, error) {
	f.mu.Lock()
	f.calls = append(f.calls, req)
	f.mu.Unlock()
	return f.dispatchFn(req)
}

func (f *fakeDispatcher) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type noopAuditRecorder struct{}

func (noopAuditRecorder) Record(mcpapproval.AuditEvent) error { return nil }

func TestToolsListIncludesExternalToolsAlongsideNative(t *testing.T) {
	dispatcher := &fakeDispatcher{toolList: []mcpbridge.ExternalTool{
		{Alias: "ext_abc_ping", Description: "pings penpot", InputSchema: json.RawMessage(`{"type":"object"}`)},
	}}
	s, _, _ := newTestServer(t, WithExternalTools(dispatcher, noopAuditRecorder{}))

	resp := call(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	list := resp["result"].(map[string]any)["tools"].([]any)

	var names []string
	for _, raw := range list {
		names = append(names, raw.(map[string]any)["name"].(string))
	}
	if !strings.Contains(strings.Join(names, ","), "ext_abc_ping") {
		t.Fatalf("tools/list = %v, want it to include the external alias", names)
	}
	if !strings.Contains(strings.Join(names, ","), "Read") {
		t.Fatalf("tools/list = %v, want native tools still present", names)
	}
}

func TestToolsListUnaffectedWhenNoExternalDispatcherConfigured(t *testing.T) {
	s, _, _ := newTestServer(t)
	resp := call(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	// Same assertion TestToolsListMatchesTheNativeEngine already makes,
	// restated here to pin it right next to the external-dispatcher tests
	// as an explicit "nothing changed by default" regression check.
	list := resp["result"].(map[string]any)["tools"].([]any)
	if len(list) == 0 {
		t.Fatal("tools/list returned nothing")
	}
}

func TestToolsCallRoutesRecognizedAliasToExternalDispatcher(t *testing.T) {
	dispatcher := &fakeDispatcher{dispatchFn: func(req mcpbridge.DispatchRequest) (tools.Result, bool, error) {
		return tools.Ok("external says hi"), true, nil
	}}
	s, _, _ := newTestServer(t, WithExternalTools(dispatcher, noopAuditRecorder{}))

	resp := call(t, s, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"ext_abc_ping","arguments":{}}}`)
	result := resp["result"].(map[string]any)
	content := result["content"].([]any)[0].(map[string]any)
	if content["text"] != "external says hi" {
		t.Fatalf("content = %v, want the dispatcher's own result, not a native \"unknown tool\" failure", content)
	}
	if dispatcher.callCount() != 1 {
		t.Fatalf("dispatcher called %d times, want 1", dispatcher.callCount())
	}
}

func TestToolsCallFallsThroughToNativeWhenDispatcherDeclines(t *testing.T) {
	dispatcher := &fakeDispatcher{dispatchFn: func(req mcpbridge.DispatchRequest) (tools.Result, bool, error) {
		return tools.Result{}, false, nil
	}}
	s, _, root := newTestServer(t, WithExternalTools(dispatcher, noopAuditRecorder{}))
	os.WriteFile(filepath.Join(root, "a.txt"), []byte("merhaba"), 0o644)

	resp := call(t, s, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"Read","arguments":{"path":"a.txt"}}}`)
	result := resp["result"].(map[string]any)
	content := result["content"].([]any)[0].(map[string]any)
	if !strings.Contains(content["text"].(string), "merhaba") {
		t.Fatalf("a native call did not reach the native registry when the dispatcher declined it: %v", content)
	}
	if dispatcher.callCount() != 1 {
		t.Fatalf("dispatcher was consulted %d times, want 1 (it should still be asked, just decline)", dispatcher.callCount())
	}
}

func TestToolsCallExternalDispatchErrorBecomesAnRPCErrorNotAToolResult(t *testing.T) {
	dispatcher := &fakeDispatcher{dispatchFn: func(req mcpbridge.DispatchRequest) (tools.Result, bool, error) {
		return tools.Result{}, true, errors.New("begin audit failed")
	}}
	s, _, _ := newTestServer(t, WithExternalTools(dispatcher, noopAuditRecorder{}))

	resp := call(t, s, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"ext_abc_ping","arguments":{}}}`)
	if resp["error"] == nil {
		t.Fatalf("resp = %v, want a JSON-RPC error for an infra-level dispatch failure", resp)
	}
}

func TestToolsCallPassesApprovalIDAndArgsHashToDispatcher(t *testing.T) {
	dispatcher := &fakeDispatcher{dispatchFn: func(req mcpbridge.DispatchRequest) (tools.Result, bool, error) {
		return tools.Ok("x"), true, nil
	}}
	s, _, _ := newTestServer(t, WithExternalTools(dispatcher, noopAuditRecorder{}))

	call(t, s, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"ext_abc_ping","arguments":{"a":1}}}`)
	if len(dispatcher.calls) != 1 {
		t.Fatalf("dispatcher.calls = %v, want exactly one", dispatcher.calls)
	}
	got := dispatcher.calls[0]
	if got.ApprovalID == "" {
		t.Fatal("ApprovalID was empty")
	}
	if got.ArgsHash == "" {
		t.Fatal("ArgsHash was empty")
	}
	// H3.6h fix 2: the canonical bytes the signature hashed, not a value
	// decoded through float64.
	if raw, ok := got.Arguments.(json.RawMessage); !ok || string(raw) != `{"a":1}` {
		t.Fatalf("Arguments = %v, want the canonical call arguments", got.Arguments)
	}
}

// H3.6h fix 2 on the bridge: a large number reaches the dispatcher as the
// literal the client sent; a duplicate key for an external tool is refused.
func TestToolsCallForwardsExactNumbers(t *testing.T) {
	dispatcher := &fakeDispatcher{dispatchFn: func(req mcpbridge.DispatchRequest) (tools.Result, bool, error) {
		return tools.Ok("x"), true, nil
	}}
	s, _, _ := newTestServer(t, WithExternalTools(dispatcher, noopAuditRecorder{}))
	call(t, s, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"ext_abc_ping","arguments":{"n":9007199254740993,"f":1.0,"e":1e400}}}`)
	if len(dispatcher.calls) != 1 {
		t.Fatalf("dispatcher.calls = %v", dispatcher.calls)
	}
	if raw, _ := dispatcher.calls[0].Arguments.(json.RawMessage); string(raw) != `{"e":1e400,"f":1.0,"n":9007199254740993}` {
		t.Fatalf("Arguments = %s", raw)
	}
	if dispatcher.calls[0].ArgsHash != mcpapproval.CanonicalArgsHash(json.RawMessage(`{"f":1.0,"e":1e400,"n":9007199254740993}`)) {
		t.Fatal("ArgsHash is not the canonical hash")
	}

	dispatcher.toolList = []mcpbridge.ExternalTool{{Alias: "ext_abc_ping", InputSchema: json.RawMessage(`{"type":"object"}`)}}
	resp := call(t, s, `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"ext_abc_ping","arguments":{"n":1,"n":2}}}`)
	if dispatcher.callCount() != 1 || !strings.Contains(fmt.Sprint(resp), "iki kez") {
		t.Fatalf("duplicate key: resp %v, calls %d", resp, dispatcher.callCount())
	}
}

func TestToolsCallGateDenialNeverReachesTheExternalDispatcher(t *testing.T) {
	dispatcher := &fakeDispatcher{dispatchFn: func(req mcpbridge.DispatchRequest) (tools.Result, bool, error) {
		return tools.Ok("should not run"), true, nil
	}}
	classifier := approval.ExternalClassifierFunc(func(c tools.Call) (approval.Request, bool) {
		return approval.Request{Tool: c.Name, Risk: approval.RiskBlocked, Reason: "denied by policy"}, true
	})
	gate := approval.NewGate(approval.DenyAll, approval.WithExternalClassifier(classifier))
	s, _, _ := newTestServer(t, WithGate(gate), WithExternalTools(dispatcher, noopAuditRecorder{}))

	resp := call(t, s, `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"ext_abc_ping","arguments":{}}}`)
	result := resp["result"].(map[string]any)
	if result["isError"] != true {
		t.Fatalf("result = %v, want isError=true", result)
	}
	if dispatcher.callCount() != 0 {
		t.Fatal("a policy-blocked external call still reached the dispatcher")
	}
}

// H6.2c: the board tools reach the Claude CLI as mcp__amadeus__Task*, while the
// CLI's own TaskCreate and friends stay denied under their bare names, so the
// two never collide.
func TestClaudeArgsAllowBoardToolsWhileDenyingTheCLIsOwn(t *testing.T) {
	names := []string{"TaskCreate", "TaskGet", "TaskList", "TaskUpdate"}
	args := ClaudeArgs("/tmp/mcp.json", names)
	var deny, allow []string
	mode := ""
	for _, a := range args {
		if strings.HasPrefix(a, "--") {
			mode = a
			continue
		}
		switch mode {
		case "--disallowedTools":
			deny = append(deny, a)
		case "--allowedTools":
			allow = append(allow, a)
		}
	}
	for _, n := range names {
		if !slices.Contains(deny, n) {
			t.Errorf("the CLI's own %s is no longer denied", n)
		}
		if !slices.Contains(allow, "mcp__amadeus__"+n) {
			t.Errorf("mcp__amadeus__%s is not allowed", n)
		}
		if slices.Contains(deny, "mcp__amadeus__"+n) || slices.Contains(allow, n) {
			t.Errorf("%s collides: the bare name is allowed or the prefixed one denied", n)
		}
	}
}
