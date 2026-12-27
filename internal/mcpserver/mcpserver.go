// Package mcpserver exposes Amadeus's tool set over MCP, so a wrapped CLI can
// use Amadeus's tools instead of its own (Amadeus#20's bridge engine).
//
// This is the path that gives a Claude Pro subscription the approval gate and
// tool-level receipts. Anthropic's subscription credential cannot drive the
// native engine - it rejects any request carrying `tools` - so the loop stays
// inside `claude`, but the tools it calls come from here. Tool execution,
// approval and receipts move to Amadeus without the credential ever leaving
// the CLI.
//
// Protocol shapes were captured live on 2026-09-02 against Claude Code 2.1.258
// with a probe server, not assumed:
//
//   - The client opens with `initialize` advertising protocolVersion
//     "2025-11-25" and clientInfo {name: "claude-code"}. Echoing the client's
//     own version back is what keeps this working when Claude Code bumps it.
//   - Then `notifications/initialized` (a notification - no id, no reply),
//     then `tools/list`, then `tools/call` per invocation.
//   - `tools/call` params carry `_meta` with claudecode/toolUseId and a
//     progressToken. Unknown fields are ignored rather than rejected.
//   - A result is {content: [{type: "text", text: ...}], isError: bool}.
//
// One finding that changed the plan: `--allowedTools ""` does NOT disable the
// CLI's built-in tools. It is a permission list ("don't ask before these"), not
// a capability list. Measured directly - with only an MCP tool in
// --allowedTools, Claude still used its own Read and returned the file's
// contents. Disabling the built-ins requires `--disallowedTools` with an
// explicit list; see ClaudeArgs.
package mcpserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
	"amadeus/internal/mcpapproval"
	"amadeus/internal/mcpbridge"
)

// ProtocolVersion is the version this server implements. The client's own
// version is echoed back when it sends one, so a newer Claude Code keeps
// working without a change here.
const ProtocolVersion = "2025-11-25"

// ServerName identifies Amadeus in the client's server list.
const ServerName = "amadeus"

// JSON-RPC 2.0 error codes used by this server.
const (
	codeParseError     = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInternalError  = -32603
)

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

// isNotification reports whether this message expects no reply. A
// notification has no id - replying to one is a protocol violation that some
// clients treat as a hard error.
func (r rpcRequest) isNotification() bool {
	return len(r.ID) == 0 || string(r.ID) == "null"
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Server answers MCP requests from Amadeus's tool registry.
//
// The registry and the gate are the same instances the native engine uses -
// that is the point. A tool behaves identically whichever engine invoked it,
// and one approval decision covers both.
// ExternalDispatcher routes a tool call this server's native registry does
// not own to an OA-02 mediation layer - *internal/mcpbridge.Mediation
// implements this. Dispatch's ok=false means "not one of mine"; the
// server then falls back to its native registry, the same
// recognize-or-fall-through shape approval.Gate's own ExternalClassifier
// uses.
type ExternalDispatcher interface {
	ExternalTools() []mcpbridge.ExternalTool
	Dispatch(ctx context.Context, rec mcpapproval.AuditRecorder, req mcpbridge.DispatchRequest) (tools.Result, bool, error)
}

type Server struct {
	registry *tools.Registry
	gate     *approval.Gate
	// sessionID attributes approvals and receipts to the harness session that
	// spawned this CLI.
	sessionID string
	external  ExternalDispatcher
	audit     mcpapproval.AuditRecorder
	// planLock and planApprover are set on a plan-mode bridge only (WithPlanMode).
	planLock     *PlanLock
	planApprover PlanApprover
	planFiles    *PlanFiles
	planFallback PlanTextFallback

	mu       sync.Mutex
	clientID string
}

// Option configures a Server.
type Option func(*Server)

// WithGate routes every tools/call through the approval gate. Without it
// tools run unchecked, which is only acceptable in tests.
func WithGate(g *approval.Gate) Option { return func(s *Server) { s.gate = g } }

// WithSessionID ties approvals and receipts to a harness session.
func WithSessionID(id string) Option { return func(s *Server) { s.sessionID = id } }

// WithExternalTools lets this server dispatch a mediation alias to an
// external MCP server instead of failing with "unknown tool" - the alias
// is also advertised in tools/list alongside the native registry.
// rec receives every mediated call's begin/end audit events (design doc
// 5.3); a nil rec would make mcpapproval.AuditedCall refuse to forward
// anything, so this option is only useful paired with a real recorder.
//
// This server's gate should also be built with the SAME dispatcher's
// classifier (approval.WithExternalClassifier) - the caller
// (internal/httpapi's startHarnessBridge) is responsible for that
// pairing; this package has no way to enforce it from here.
func WithExternalTools(dispatcher ExternalDispatcher, rec mcpapproval.AuditRecorder) Option {
	return func(s *Server) { s.external, s.audit = dispatcher, rec }
}

// New builds a Server over registry.
func New(registry *tools.Registry, opts ...Option) (*Server, error) {
	if registry == nil {
		return nil, fmt.Errorf("mcpserver: tool registry is required")
	}
	s := &Server{registry: registry}
	for _, opt := range opts {
		opt(s)
	}
	return s, nil
}

// ClientInfo returns the name the connected client reported, for diagnostics.
func (s *Server) ClientInfo() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.clientID
}

// Handle processes one JSON-RPC message and returns the response to send, or
// nil for a notification.
func (s *Server) Handle(ctx context.Context, raw []byte) []byte {
	var req rpcRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return mustMarshal(rpcResponse{
			JSONRPC: "2.0", ID: json.RawMessage("null"),
			Error: &rpcError{Code: codeParseError, Message: "geçersiz JSON: " + err.Error()},
		})
	}
	if req.Method == "" {
		if req.isNotification() {
			return nil
		}
		return mustMarshal(rpcResponse{
			JSONRPC: "2.0", ID: req.ID,
			Error: &rpcError{Code: codeInvalidRequest, Message: "method alanı zorunlu"},
		})
	}

	result, rpcErr := s.dispatch(ctx, req)
	if req.isNotification() {
		// notifications/initialized and friends: acknowledged by doing the
		// work and saying nothing.
		return nil
	}
	if rpcErr != nil {
		return mustMarshal(rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: rpcErr})
	}
	return mustMarshal(rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: result})
}

func (s *Server) dispatch(ctx context.Context, req rpcRequest) (any, *rpcError) {
	switch req.Method {
	case "initialize":
		return s.handleInitialize(req.Params), nil

	case "notifications/initialized", "notifications/cancelled":
		return nil, nil

	case "tools/list":
		return s.handleToolsList(), nil

	case "tools/call":
		return s.handleToolsCall(ctx, req.Params, req.ID)

	case "ping":
		return map[string]any{}, nil

	default:
		// Resources and prompts are part of MCP but Amadeus offers neither;
		// saying so plainly beats a silent empty answer.
		return nil, &rpcError{Code: codeMethodNotFound, Message: "desteklenmeyen metod: " + req.Method}
	}
}

func (s *Server) handleInitialize(params json.RawMessage) any {
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
		ClientInfo      struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"clientInfo"`
	}
	_ = json.Unmarshal(params, &p)

	s.mu.Lock()
	if p.ClientInfo.Name != "" {
		s.clientID = p.ClientInfo.Name + "/" + p.ClientInfo.Version
	}
	s.mu.Unlock()

	// Echo the client's version rather than pinning our own: Claude Code
	// bumped this to 2025-11-25, and a server that insists on an older string
	// forces a code change every time the client moves.
	version := p.ProtocolVersion
	if version == "" {
		version = ProtocolVersion
	}
	return map[string]any{
		"protocolVersion": version,
		"capabilities":    map[string]any{"tools": map[string]any{}},
		"serverInfo":      map[string]any{"name": ServerName, "version": "1.0.0"},
	}
}

type mcpTool struct {
	Name        string           `json:"name"`
	Description string           `json:"description"`
	InputSchema json.RawMessage  `json:"inputSchema"`
	Annotations *toolAnnotations `json:"annotations,omitempty"`
}

type toolAnnotations struct {
	ReadOnlyHint bool `json:"readOnlyHint"`
}

func (s *Server) handleToolsList() any {
	schemas := s.registry.Schemas()
	out := make([]mcpTool, 0, len(schemas))
	for _, sc := range schemas {
		t := mcpTool{
			Name:        sc.Name,
			Description: sc.Description,
			// MCP spells it inputSchema; the value is the same JSON Schema the
			// native providers receive, so the two engines cannot drift.
			InputSchema: sc.Parameters,
		}
		// Claude's CLI refuses an MCP tool in plan mode unless it carries
		// readOnlyHint (measured against claude 2.1.310), so a plan-mode chat
		// could not even read the file it was asked to plan for.
		if tool, ok := s.registry.Get(sc.Name); ok && tools.IsReadOnly(tool) {
			t.Annotations = &toolAnnotations{ReadOnlyHint: true}
		}
		out = append(out, t)
	}
	if s.planApprover != nil {
		out = append(out, s.planApprovalTool())
	}
	if s.external != nil {
		// Appended after the native tools, in whatever order Prepare
		// discovered them - no ordering guarantee is part of this
		// contract, same as the native registry's own registration order.
		for _, ext := range s.external.ExternalTools() {
			out = append(out, mcpTool{Name: ext.Alias, Description: ext.Description, InputSchema: ext.InputSchema})
		}
	}
	return map[string]any{"tools": out}
}

func (s *Server) handleToolsCall(ctx context.Context, params json.RawMessage, requestID json.RawMessage) (any, *rpcError) {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
		Meta      struct {
			ToolUseID string          `json:"claudecode/toolUseId"`
			CallID    json.RawMessage `json:"callId"`
			ItemID    json.RawMessage `json:"itemId"`
			ThreadID  json.RawMessage `json:"threadId"`
		} `json:"_meta"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &rpcError{Code: codeInvalidRequest, Message: "params çözümlenemedi: " + err.Error()}
	}
	if p.Name == "" {
		return nil, &rpcError{Code: codeInvalidRequest, Message: "tool adı zorunlu"}
	}
	if len(p.Arguments) == 0 {
		p.Arguments = json.RawMessage("{}")
	}

	// Prefer the provider's durable call ID: transport IDs can change on
	// retry. Other clients use the JSON-RPC request ID, scoped by the room
	// tool to its caller session and turn so a later CLI run can reuse it.
	callID := p.Meta.ToolUseID
	if callID == "" {
		callID = "rpc:" + string(requestID)
		// Codex's own ids of the call ride along for matching only: the id
		// above is the one clients see and it stays what it was.
		ctx = approval.WithClientCall(ctx, approval.ClientCall{
			CallID: clientID(p.Meta.CallID), ItemID: clientID(p.Meta.ItemID), ThreadID: clientID(p.Meta.ThreadID),
		})
	}
	call := tools.Call{ID: callID, Name: p.Name, Input: p.Arguments}

	if s.planApprover != nil && p.Name == PlanApprovalToolName {
		return toolResult(s.handlePlanApproval(ctx, p.Arguments)), nil
	}
	if s.planLock.Locked() && s.planFiles.Allows(p.Name, p.Arguments) {
		// The plan itself is written before it is approved; this is the one
		// write plan mode lets through, and it bypasses the gate (nothing
		// outside the plans directory can be named).
		return toolResult(s.planFiles.Write(ctx, call)), nil
	}
	if res, refused := s.refusePlanWrite(call); refused {
		return toolResult(res), nil
	}
	if s.planLock.Locked() {
		// As on the native side: a plan-mode Bash call that times out is
		// killed, not handed to the job manager nobody can stop it from.
		ctx = tools.WithoutJobHandoff(ctx)
	}

	// The same gate the native engine uses. A write through the bridge asks
	// the same question, in the same words, and lands in the same audit log -
	// which is the entire reason the bridge exists. Evaluate rather than
	// Check: mediated dispatch below needs the approval id and decision the
	// gate already produced, not just an allowed/refused bool.
	approvalID := approval.NewID()
	decision := approval.DecisionAuto
	if s.gate != nil {
		outcome := s.gate.Evaluate(ctx, s.sessionID, approvalID, call)
		if !outcome.Allowed {
			return toolResult(outcome.Result), nil
		}
		decision = outcome.Decision
		var cleanup func()
		ctx, cleanup = s.gate.CallContext(ctx, approvalID)
		defer cleanup()
	}

	if s.external != nil {
		// The exact canonical bytes the approval signature hashed are what
		// the server gets: decoding into `any` would round a large number
		// through float64 (H3.6h fix 2).
		args, err := mcpapproval.CanonicalArgs(p.Arguments)
		if err != nil && (!json.Valid(p.Arguments) || s.isExternalAlias(p.Name)) {
			return nil, &rpcError{Code: codeInvalidRequest, Message: "arguments çözümlenemedi: " + err.Error()}
		}
		if err != nil {
			// Valid JSON CanonicalArgs refuses (a duplicate key) for a native
			// tool: not an external call, the native registry answers as
			// before.
			res := s.registry.Dispatch(ctx, call)
			return toolResult(res), nil
		}
		res, ok, err := s.external.Dispatch(ctx, s.audit, mcpbridge.DispatchRequest{
			Alias: p.Name, SessionID: s.sessionID, ApprovalID: approvalID,
			ArgsHash: mcpapproval.CanonicalArgsHash(p.Arguments), Decision: decision, Arguments: args,
		})
		if err != nil {
			return nil, &rpcError{Code: codeInternalError, Message: "harici çağrı denetimi başarısız: " + err.Error()}
		}
		if ok {
			// The one call that runs outside the registry: its PostToolUse
			// hooks are asked for here (H8.1b).
			return toolResult(s.registry.AfterHook(ctx, call, res)), nil
		}
		// ok=false: p.Name is not a mediation alias, fall through to the
		// native registry exactly like Gate.classify falls through to the
		// native Classify.
	}

	res := s.registry.Dispatch(ctx, call)
	return toolResult(res), nil
}

// isExternalAlias reports whether name is one of the external dispatcher's
// tools.
func (s *Server) isExternalAlias(name string) bool {
	for _, t := range s.external.ExternalTools() {
		if t.Alias == name {
			return true
		}
	}
	return false
}

// maxClientIDLen is well above what Codex sends (exec-<uuid>, ctc_<50 hex>).
const maxClientIDLen = 128

// clientID reads one of the client's ids out of a call's _meta, or "" when it
// is not a plain id: the value is the client's to choose, so anything but a
// short string of id characters is treated as not sent.
func clientID(raw json.RawMessage) string {
	var id string
	if len(raw) == 0 || len(raw) > maxClientIDLen+2 || json.Unmarshal(raw, &id) != nil {
		return ""
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return ""
		}
	}
	return id
}

// toolResult builds an MCP tool result. A failure is reported as isError on a
// successful JSON-RPC response, not as a protocol error: the model should read
// what went wrong and adapt, exactly as it does on the native engine.
//
// Every native tool's Result has no rich content (OA-02, design doc 4.3), so
// this stays the exact plain-text shape it always was for them. A rich
// Result - only ever produced by mcpclient.ToToolResult, not by anything in
// this package today - gets its content blocks passed through verbatim
// instead, plus structuredContent/_meta when present.
func toolResult(res tools.Result) any {
	if !res.HasRichContent() {
		out := map[string]any{
			"content": []map[string]any{{"type": "text", "text": res.Output}},
			"isError": res.IsError,
		}
		// OA-12 (2026-09-13 audit): a machine-readable provenance code
		// travels over the wire too, not just the native StreamEvent path -
		// this is the plain shape a Gate denial (approval.Gate.Apply) takes,
		// and the whole point of the original incident was a mediated
		// EXTERNAL call, exactly this transport.
		if res.Code != "" {
			out["_meta"] = map[string]any{"amadeus_code": res.Code}
		}
		return out
	}
	content := res.Content
	if content == nil {
		content = []json.RawMessage{} // MCP's content field is a required array, never null
	}
	out := map[string]any{"content": content, "isError": res.IsError}
	if len(res.StructuredContent) > 0 {
		out["structuredContent"] = res.StructuredContent
	}
	meta := res.Meta
	if res.Code != "" {
		if meta == nil {
			meta = map[string]any{}
		} else {
			// Copy rather than mutate the caller's own map - res.Meta is an
			// external server's passthrough _meta (OA-02 design doc 4.3),
			// not this package's to own.
			copied := make(map[string]any, len(meta)+1)
			for k, v := range meta {
				copied[k] = v
			}
			meta = copied
		}
		meta["amadeus_code"] = res.Code
	}
	if len(meta) > 0 {
		out["_meta"] = meta
	}
	return out
}

// ServeStdio runs the server over a stdio transport until in is exhausted.
//
// This is the transport verified end to end on 2026-09-02: Claude Code
// connected, listed the tools, called one, and used its result.
func (s *Server) ServeStdio(ctx context.Context, in io.Reader, out io.Writer) error {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	w := bufio.NewWriter(out)

	for sc.Scan() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		resp := s.Handle(ctx, []byte(line))
		if resp == nil {
			continue
		}
		if _, err := w.Write(append(resp, '\n')); err != nil {
			return fmt.Errorf("mcpserver: yanıt yazılamadı: %w", err)
		}
		// Flushed per message: the client is waiting on this line before it
		// sends the next one, so buffering would deadlock the handshake.
		if err := w.Flush(); err != nil {
			return fmt.Errorf("mcpserver: flush: %w", err)
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("mcpserver: girdi okunamadı: %w", err)
	}
	return nil
}

// A tools/call that waits on a human (the approval gate parks until someone
// answers) must not look idle to the client. Claude Code aborts any plain HTTP
// response it has not started receiving after 60 seconds with "The operation
// timed out." - measured 2026-10-10 against Claude Code 2.1.296 with a probe
// server holding a tools/call for 75s: a plain JSON reply timed out at ~60s,
// the same call answered as an SSE stream with a comment line every 10s
// completed. So a slow tools/call is answered as a stream and kept alive.
const (
	// Fast calls keep the plain JSON reply; only a call still running after
	// this grace period is upgraded to a stream.
	streamUpgradeAfter = 3 * time.Second
	// Well under the client's 60s limit.
	streamKeepaliveEvery = 15 * time.Second
)

// HTTPHandler serves the same protocol over HTTP, one JSON-RPC message per
// POST, for mounting on the gateway at /v1/mcp.
func (s *Server) HTTPHandler() http.Handler {
	return httpHandler(s.Handle, streamUpgradeAfter, streamKeepaliveEvery)
}

func httpHandler(handle func(context.Context, []byte) []byte, upgradeAfter, keepalive time.Duration) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "only POST is supported", http.StatusMethodNotAllowed)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 8*1024*1024))
		if err != nil {
			http.Error(w, "body okunamadı", http.StatusBadRequest)
			return
		}

		if !isToolsCall(body) || !acceptsEventStream(r) {
			writeJSONRPCResponse(w, handle(r.Context(), body))
			return
		}

		done := make(chan []byte, 1) // buffered: a client that left must not strand the goroutine
		go func() {
			// net/http recovers a panic on the handler's own goroutine, not
			// on this one: unrecovered, a panic here ends the whole gateway.
			// A panicking tool is already turned into an error result by the
			// registry; this covers everything else on the way (the gate, an
			// external dispatch, serialization).
			defer func() {
				if p := recover(); p != nil {
					log.Printf("mcpserver: tools/call işlenirken panik: %v\n%s", p, debug.Stack())
					done <- internalErrorFor(body)
				}
			}()
			done <- handle(r.Context(), body)
		}()

		grace := time.NewTimer(upgradeAfter)
		defer grace.Stop()
		select {
		case resp := <-done:
			writeJSONRPCResponse(w, resp)
			return
		case <-r.Context().Done():
			return
		case <-grace.C:
		}

		flusher, ok := w.(http.Flusher)
		if !ok {
			// Cannot stream; waiting is all that is left.
			writeJSONRPCResponse(w, <-done)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, ": open\n\n")
		flusher.Flush()

		ticker := time.NewTicker(keepalive)
		defer ticker.Stop()
		token := progressToken(body)
		ticks := 0
		for {
			select {
			case resp := <-done:
				if resp != nil {
					var compact bytes.Buffer
					if json.Compact(&compact, resp) == nil {
						resp = compact.Bytes()
					}
					fmt.Fprintf(w, "event: message\ndata: %s\n\n", resp)
					flusher.Flush()
				}
				return
			case <-ticker.C:
				ticks++
				if token != nil {
					fmt.Fprintf(w, "event: message\ndata: %s\n\n", progressNotification(token, ticks))
				} else {
					fmt.Fprint(w, ": keepalive\n\n")
				}
				flusher.Flush()
			case <-r.Context().Done():
				return
			}
		}
	})
}

// progressToken is the tools/call's params._meta.progressToken when the client
// sent one (a string or an integer, per MCP), nil otherwise.
//
// A comment line keeps the HTTP stream open but is not a message, so Claude
// Code's tool silence limit (300s on HTTP servers) does not see it; a progress
// notification on the call's token does reset that limit (not the total one).
// It backs up the per-server timeout in HTTPConfig for a CLI or a launcher
// that does not apply it. Without a token nothing may be sent, so the stream
// falls back to comments.
func progressToken(body []byte) json.RawMessage {
	var message struct {
		Params struct {
			Meta struct {
				ProgressToken json.RawMessage `json:"progressToken"`
			} `json:"_meta"`
		} `json:"params"`
	}
	if json.Unmarshal(body, &message) != nil {
		return nil
	}
	token := message.Params.Meta.ProgressToken
	if n := len(token); n == 0 || n > 128 || (token[0] != '"' && token[0] != '-' && (token[0] < '0' || token[0] > '9')) {
		return nil
	}
	return token
}

// progressNotification reports tick n (1, 2, ...) on token; MCP requires the
// progress value to increase with every notification. No total: how long a
// human takes is not known.
func progressNotification(token json.RawMessage, n int) []byte {
	return []byte(`{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":` + string(token) + `,"progress":` + strconv.Itoa(n) + `}}`)
}

func writeJSONRPCResponse(w http.ResponseWriter, resp []byte) {
	if resp == nil {
		// A notification gets no body. 202 rather than 200 so a client
		// that does expect content sees the difference.
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(resp)
}

func isToolsCall(body []byte) bool {
	var message struct {
		Method string `json:"method"`
	}
	return json.Unmarshal(body, &message) == nil && message.Method == "tools/call"
}

func acceptsEventStream(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "text/event-stream")
}

// ClaudeArgs returns the CLI flags that put `claude` on the bridge engine.
//
// Three flags, and each one is load-bearing for a reason that was measured
// rather than assumed:
//
//   - --mcp-config: points at Amadeus's server.
//   - --strict-mcp-config: ignores every other MCP config on the machine, so a
//     personal server in the user's settings cannot appear alongside Amadeus's
//     tools.
//   - --disallowedTools <builtins>: the one that actually disables the CLI's
//     own tools. The plan in Amadeus#20 said `--allowedTools ""` would do it;
//     it does not. Measured 2026-09-02: with only an MCP tool in
//     --allowedTools, Claude still called its own Read and returned the file's
//     contents. --allowedTools grants permission, it does not remove
//     capability.
//   - --tools "" (ClaudeBuiltinToolArgs): added later as the primary switch;
//     the deny-list above is now the second line of defence.
//
// --allowedTools is still passed, for the opposite reason: without it an MCP
// tool call raises a permission prompt, and in -p mode there is no way to
// answer one (the CLI decides internally and reports a denial). Amadeus's own
// gate is what asks the human; the CLI must not ask a second question it
// cannot receive an answer to.
func ClaudeArgs(configPath string, toolNames []string) []string {
	return ClaudeArgsWithDirectMCPTools(configPath, toolNames, nil)
}

// ClaudeArgsWithDirectMCPTools keeps direct-server permission names separate
// from bridge tools: bridge names need Amadeus's server prefix, while direct
// server names are already fully qualified and must pass through unchanged.
func ClaudeArgsWithDirectMCPTools(configPath string, bridgeToolNames, directServerToolNames []string) []string {
	args := []string{
		"--mcp-config", configPath,
		"--strict-mcp-config",
	}
	// The allow-list comes first and does the real work; the deny-list below
	// stays as a second line for a CLI that ignores --tools. Kept ahead of
	// --allowedTools: the desktop chat rebuilds its argv from --allowedTools
	// onwards and adds its own --tools (H2.9b-0).
	args = append(args, ClaudeBuiltinToolArgs(false)...)
	if len(builtinTools) > 0 {
		args = append(args, "--disallowedTools")
		args = append(args, builtinTools...)
		// H8.4a: the CLI has an LSP tool of its own; where Amadeus serves one
		// the bare name is denied as well (mcp__amadeus__LSP is not touched). Only
		// then: a turn without our tool keeps its argument line byte for byte.
		if slices.Contains(bridgeToolNames, cliLSPTool) {
			args = append(args, cliLSPTool)
		}
	}
	if len(bridgeToolNames)+len(directServerToolNames) > 0 {
		args = append(args, "--allowedTools")
		for _, n := range bridgeToolNames {
			args = append(args, MCPToolName(n))
		}
		args = append(args, directServerToolNames...)
	}
	return args
}

// exploreWebBuiltinTool is the one CLI tool an Explore internet search worker
// keeps (H3.5a): the CLI's own WebSearch.
//
// IT RUNS OUTSIDE AMADEUS'S GATE: no approval card, no receipt line of its own, no
// untrusted-content fence. That is accepted for this worker only, which has no
// project tool to leak anything through and whose question is filtered before it
// goes out (tools exploreWebQuery). The CLI's own WebFetch, Read and Bash stay
// off, and the worker's page reading goes through Amadeus's WebFetch.
const exploreWebBuiltinTool = "WebSearch"

// ClaudeArgsExploreWeb is the argv of an Explore internet search worker on the
// bridge: ClaudeArgs with --tools and --allowedTools naming only WebSearch on the
// CLI's side (--tools "WebSearch"; the allow-list holds it first, then the bridge
// tools), and the deny-list left as it is minus WebSearch (a denied tool would win
// over an allowed one). Only the bridge's own tool names (WebFetch, ReturnResult)
// follow it. No --add-dir: the worker's directory is an empty one of its own.
func ClaudeArgsExploreWeb(configPath string, bridgeToolNames []string) []string {
	args := []string{
		"--mcp-config", configPath,
		"--strict-mcp-config",
		// One turn, never resumed, in a directory that is deleted afterwards:
		// without this the CLI leaves a session folder per search behind.
		"--no-session-persistence",
		"--tools", exploreWebBuiltinTool,
		"--disallowedTools",
	}
	for _, n := range builtinTools {
		if n != exploreWebBuiltinTool {
			args = append(args, n)
		}
	}
	args = append(args, "--allowedTools", exploreWebBuiltinTool)
	for _, n := range bridgeToolNames {
		args = append(args, MCPToolName(n))
	}
	return args
}

// builtinTools are the CLI's own tools, disabled on the bridge so the model
// sees exactly one tool set. Anything Amadeus does not replace (Task,
// TodoWrite) is disabled too: a bridge session that quietly gains an
// unaudited capability defeats the point.
//
// KNOWN LIMIT, and it is not a small one: this is a deny-list, so it can only
// disable tools whose names are known here. Measured 2026-09-03 against claude
// 2.1.258 by asking a bridged session to enumerate its own tools - the first
// eleven names below were confirmed gone, but the session still had
// EnterWorktree, CronCreate, Skill, SendMessage and a dozen others, several of
// which write to disk or schedule later work OUTSIDE Amadeus's gate. Those are
// now listed too.
//
// The list cannot be proven complete: the available set depends on the CLI's
// version AND on the user's own configuration (plugins, MCP servers, skills),
// so a new build can introduce a tool this list has never heard of.
// --allowedTools does not help - it grants permission, it does not remove
// capability (measured in Adım 10). Containment on the bridge is therefore
// best-effort; the durable protection is running bridge sessions in a
// throwaway worktree.
//
// To re-derive the list after a CLI upgrade, run a bridged session and ask it:
// "Kullanabildiğin TÜM araçların adlarını listele. Hiçbirini çağırma."
var builtinTools = []string{
	// Confirmed disabled by this flag (2026-09-03, claude 2.1.258).
	"Read", "Write", "Edit", "NotebookEdit", "Bash", "Glob", "Grep",
	"WebFetch", "WebSearch", "Task", "TodoWrite",
	// Observed still reachable in the same session and added afterwards.
	// EnterWorktree/ExitWorktree create and remove directories; Cron* and
	// ScheduleWakeup arrange work that would run outside this session's gate;
	// SendMessage/RemoteTrigger/PushNotification/DesignSync reach other
	// systems; Skill and ToolSearch pull in further capability.
	"ToolSearch", "Skill", "SlashCommand",
	"EnterWorktree", "ExitWorktree",
	"CronCreate", "CronDelete", "CronList",
	"ScheduleWakeup", "Monitor", "TaskOutput", "TaskStop",
	"SendMessage", "RemoteTrigger", "PushNotification", "DesignSync",
	"ListAgents", "ReportFindings",
	"BashOutput", "KillShell", "ExitPlanMode",
	// Offered to a bridged session by claude 2.1.325 (2026-11-22 probe) with
	// only the names above denied. Workflow runs sub-agents, EnterPlanMode
	// changes the session's mode, SendToProject* reach another project, and
	// AskUserQuestion goes to the permission prompt tool when there is one.
	"Workflow", "EnterPlanMode", "SendToProject", "SendToProjectContext", "AskUserQuestion",
	// Claude Code's task list (H2.9f): kept off like TodoWrite. Amadeus's own
	// Task tools exist only in the native main chat, never on the bridge.
	"TaskCreate", "TaskGet", "TaskList", "TaskUpdate",
	// H7.3d-1: Claude Code's own Artifact puts a page on the web and
	// SendUserFile sends files out; the bridge has Amadeus's Artifact and
	// SendFileToUser, which keep both on the person's devices. Denying a bare
	// name leaves mcp__amadeus__Artifact alone.
	"Artifact", "ArtifactComments", "ArtifactData", "ArtifactCheck", "SendUserFile",
}

// cliLSPTool is Claude Code's own language server tool and Amadeus's name for
// its own (tools.ToolLSP).
const cliLSPTool = "LSP"

// PlanModeBuiltinTool is the one CLI tool a plan-mode turn keeps: the plan
// card is built from its call, and the CLI asks the permission prompt tool
// about it.
const PlanModeBuiltinTool = "ExitPlanMode"

// ClaudeBuiltinToolArgs is the --tools allow-list for a bridged Claude turn:
// none of the CLI's own tools, or only ExitPlanMode in plan mode. Unlike
// --disallowedTools it also removes tools this package has never heard of
// (a deny-list cannot), so a CLI upgrade cannot widen a bridged session.
// MCP tools are not affected by --tools.
func ClaudeBuiltinToolArgs(planMode bool) []string {
	if planMode {
		return []string{"--tools", PlanModeBuiltinTool}
	}
	return []string{"--tools", ""}
}

// BridgeToolTimeoutMS is the per-server "timeout" put in the --mcp-config of
// the bridge. A tool call on the bridge may wait on a human (an approval card,
// a plan) and that wait has no limit by design, so the CLI must not give up
// first. Claude Code applies a 300s silence limit to HTTP servers (SSE comments
// do not reset it; measured 2026-11-22, claude 2.1.325) and a total limit of
// about 27.8h; this field raises both - the CLI takes max(default idle limit,
// timeout) as the silence limit and the timeout as the total. Seven days is
// above the CLI's own total default (so the field never shortens a wait), well
// under setTimeout's 2^31-1 ms ceiling the CLI clamps to, and long enough for
// a card left over a weekend. The turn's own cancellation still ends the call.
const BridgeToolTimeoutMS = 7 * 24 * 60 * 60 * 1000

// BridgeToolTimeoutSec is BridgeToolTimeoutMS for Codex, whose per-server
// mcp_servers.<name>.tool_timeout_sec is in seconds (a float; default 300, no
// upper bound of its own - codex-rs config/src/mcp_types.rs).
const BridgeToolTimeoutSec = BridgeToolTimeoutMS / 1000

// MCPToolName renders a tool name the way the CLI addresses it in permission
// flags: mcp__<server>__<tool>.
func MCPToolName(tool string) string {
	return "mcp__" + ServerName + "__" + tool
}

// StdioConfig renders an --mcp-config document that launches command as a
// stdio server.
func StdioConfig(command string, args []string, env map[string]string) ([]byte, error) {
	server := map[string]any{"command": command}
	if len(args) > 0 {
		server["args"] = args
	}
	if len(env) > 0 {
		server["env"] = env
	}
	return json.MarshalIndent(map[string]any{
		"mcpServers": map[string]any{ServerName: server},
	}, "", "  ")
}

// HTTPConfig renders an --mcp-config document pointing at an HTTP server.
// Every HTTP bridge config carries BridgeToolTimeoutMS.
func HTTPConfig(url string, headers map[string]string) ([]byte, error) {
	server := map[string]any{"type": "http", "url": url, "timeout": BridgeToolTimeoutMS}
	if len(headers) > 0 {
		server["headers"] = headers
	}
	return json.MarshalIndent(map[string]any{
		"mcpServers": map[string]any{ServerName: server},
	}, "", "  ")
}

// internalErrorFor is the JSON-RPC internal error reply to the request in
// body, carrying its id so the client can pair it (null when unreadable).
func internalErrorFor(body []byte) []byte {
	var req struct {
		ID json.RawMessage `json:"id"`
	}
	_ = json.Unmarshal(body, &req)
	// JSON-RPC allows a string or a number as id; anything else (missing,
	// an object, an oversized value) is answered with null rather than
	// echoed back.
	id := json.RawMessage("null")
	if n := len(req.ID); n > 0 && n <= 128 && (req.ID[0] == '"' || req.ID[0] == '-' || (req.ID[0] >= '0' && req.ID[0] <= '9')) {
		id = req.ID
	}
	return []byte(`{"jsonrpc":"2.0","id":` + string(id) + `,"error":{"code":-32603,"message":"istek işlenirken beklenmedik bir hata oluştu"}}`)
}

func mustMarshal(v any) []byte {
	data, err := json.Marshal(v)
	if err != nil {
		// Only reachable if a tool result is not serializable, which would be
		// a bug here rather than a client error.
		return []byte(`{"jsonrpc":"2.0","id":null,"error":{"code":-32603,"message":"yanıt serileştirilemedi"}}`)
	}
	return data
}
