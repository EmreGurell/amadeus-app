// Package tools holds Amadeus's own tool set - the one every provider sees,
// regardless of brand. It exists because the wrapper layer's feature surface
// otherwise collapses to the intersection of the CLIs it wraps: the same
// "give the agent a tool" idea needed two separate mechanisms per brand
// (--plugin-dir/--mcp-config for claude, --profile for codex, see Amadeus#13).
// Writing the tools once here means the native loop, the MCP bridge and the
// approval gate all speak one vocabulary (Amadeus#20).
//
// Two rules shape every tool in this package:
//
//   - A tool NEVER returns a Go error for anything the model could have caused.
//     Bad input, a missing file, a timeout, a denied approval - all of those come
//     back as a Result with IsError set, so the loop keeps running and the model
//     can read what went wrong and correct itself. Go errors are reserved for
//     programming faults in the harness itself.
//   - Every failure names its class (the Class* constants below) as the first
//     token of the output, so tests can assert on the class instead of on prose
//     and the model gets a stable vocabulary to react to.
package tools

import (
	"context"
	"encoding/json"
	"fmt"

	"amadeus/internal/harness/filechange"
	"amadeus/internal/harness/memory"
)

// Error classes. These are part of the tool contract: the string appears
// verbatim at the start of a failing Result's Output, and tests assert on it.
// Adding a class is a spec change, not an implementation detail.
const (
	// ClassNotFound - the requested path/resource does not exist.
	ClassNotFound = "not_found"
	// ClassOutsideWorkdir - the resolved path escapes the session's workdir.
	ClassOutsideWorkdir = "outside_workdir"
	// ClassNoMatch - Edit's old_string matched nothing.
	ClassNoMatch = "no_match"
	// ClassMultipleMatches - Edit's old_string matched more than once
	// without replace_all.
	ClassMultipleMatches = "multiple_matches"
	// ClassTimeout - the operation exceeded its time budget.
	ClassTimeout = "timeout"
	// ClassBlocked - the approval gate's blocklist refused this outright.
	ClassBlocked = "blocked"
	// ClassDenied - the user denied this call at the approval gate.
	ClassDenied = "denied"
	// ClassBudgetExceeded - a Katman 0 memory file would exceed its character
	// budget. Deliberately an error rather than a silent truncation: the agent
	// has to consolidate before it can write again (Hermes's rule).
	ClassBudgetExceeded = "budget_exceeded"
	// ClassNetwork - WebFetch could not reach or read the URL.
	ClassNetwork = "network"
	// ClassInvalidInput - the input did not match the tool's schema, or a
	// value was outside its documented range.
	ClassInvalidInput = "invalid_input"
	// ClassNotRead - Edit or Write targets an existing file this session has
	// not read (H2.5a). Read it first; then the same call works.
	ClassNotRead = "not_read"
	// ClassStaleFile - the file was read in this session but has changed
	// since (the user, a formatter, Bash, another agent). Read it again.
	ClassStaleFile = "stale_file"
	// ClassCommandFailed - a well-formed command ran and exited non-zero, or
	// could not be started at all (H2.3a). Not invalid_input: `go test`
	// exiting 1 is data about the code, not a sign the call was written
	// wrong, and labelling it invalid_input made models rewrite a correct
	// command instead of reading its output.
	ClassCommandFailed = "command_failed"
)

// Error/provenance codes (OA-12, 2026-09-13 audit; scoped per the OA-02
// mediation design doc's own §6: "a small shared envelope, not all of
// OA-12's UI and legacy provider conversion"). Distinct from the Class*
// constants above: a Class says WHAT kind of failure this is to the native
// tool contract (a string prefix every native tool and test already
// depends on); a Code says WHERE in the call chain it came from - Amadeus's
// own approval gate, an external MCP server, or the tool's own logic -
// which is what lets a UI show the right next action (open the approval
// card, retry the connection, tool-specific detail) instead of guessing
// from prose, and what OA-12's live incident was actually missing (a
// Designer session guessed "Penpot plugin not connected" when the real
// cause was a Claude permission denial - unrelated systems, indistinguishable
// from the error text alone).
//
// Deliberately small and only set where a real, already-validated signal
// exists to derive it from - never backfilled from guessing free text.
// Left empty (the zero value) for every native tool's own Fail(), and for
// two codes the source design table names but this pass does not implement:
// provider_cli_permission_denied (would need pattern-matching a CLI's raw
// stdout for its own permission refusal - no validated wire-level signal
// exists yet to build that on, and a wrong guess here is worse than an
// absent Code) and plugin_binding_required (Penpot-specific, same problem).
// An absent Code is honest; a wrong one actively misleads.
const (
	// CodeApprovalDenied - Amadeus's own approval gate refused this call,
	// whether by an explicit user "deny" (Gate.Apply's DecisionDeny) or by
	// failing to obtain a decision at all (Gate.Evaluate: the asker errored
	// or its channel died) - both mean "this call is not going to run,"
	// the same actionable outcome from the caller's side.
	CodeApprovalDenied = "amadeus_approval_denied"
	// CodeUpstreamMCPUnreachable - AuditedCall's own upstream.CallTool
	// failed at the transport/protocol level (spawn, connect, TLS, a
	// malformed response Amadeus could not even parse) - the call never
	// produced a real tool answer, mediation's "protocol_error" bucket
	// surfaced to the model/UI instead of staying audit-log-only.
	CodeUpstreamMCPUnreachable = "upstream_mcp_unreachable"
	// CodeToolError - the upstream MCP server responded normally and
	// reported its OWN failure (CallToolResult.IsError) - the transport
	// worked, the tool's own logic did not.
	CodeToolError = "tool_error"
)

// Result is what a tool call produced. Output is what the model sees; IsError
// marks it as a failure so the provider adapter can flag the tool_result
// accordingly. There is no separate error field on purpose - a failing tool
// still has to explain itself in text the model can act on.
//
// Content, StructuredContent and Meta are OA-02's addition (design doc
// section 4.3): rich MCP content an external tool call returned - image,
// audio, resource, or a structured value beyond plain text. Every native
// tool in this package leaves them nil; Output/IsError alone remain the
// complete native contract, unchanged. Only mcpclient.ToToolResult
// populates them, converting an external server's *mcp.CallToolResult.
//
// Each element of Content is one content block already wire-shaped exactly
// as MCP expects ({"type":"text",...}, {"type":"image",...}, etc.) - a
// verbatim passthrough of the external server's own JSON encoding, not
// re-modeled as Go types here, so a content variant this package has never
// heard of still round-trips to the calling CLI untouched.
type Result struct {
	Output      string
	IsError     bool
	FileChanges []filechange.Change

	Content           []json.RawMessage
	StructuredContent json.RawMessage
	Meta              map[string]any

	// Code is OA-12's machine-readable provenance code (the Code* constants
	// above) - empty for the plain native contract every existing tool and
	// test already has, set only at the handful of boundaries with a real
	// signal to derive one from.
	Code string

	// Memory is set by a Memory write that changed a file (H4.1b): the
	// layer, the file and its digests right before and after the write, taken
	// under the store's lock. The loop learns its own writes from it; it
	// never reaches a client or the wire: it carries the whole file, so it is
	// left out of any JSON a Result is turned into.
	Memory *memory.Change `json:"-"`
}

// HasRichContent reports whether this Result carries anything beyond the
// native Output/IsError contract - the signal a wire-level result builder
// (internal/mcpserver) uses to choose between the plain-text shape every
// existing test/CLI already expects and the rich MCP shape.
func (r Result) HasRichContent() bool {
	return len(r.Content) > 0 || len(r.StructuredContent) > 0
}

// Ok builds a successful Result.
func Ok(output string) Result { return Result{Output: output} }

// Fail builds a failing Result whose output starts with class, e.g.
// "not_found: internal/router/nope.go". Callers pass a Class* constant.
func Fail(class, format string, args ...any) Result {
	return Result{Output: class + ": " + fmt.Sprintf(format, args...), IsError: true}
}

// FailWithCode is Fail plus a machine-readable Code (OA-12) - used only at
// call sites that have a real, already-validated signal to derive one from
// (see Code*'s own doc). Every other Fail call site is left alone; Code
// stays empty there, which is the honest answer, not a gap to backfill.
func FailWithCode(code, class, format string, args ...any) Result {
	r := Fail(class, format, args...)
	r.Code = code
	return r
}

// Schema describes one tool to a model. Parameters is a JSON Schema object;
// every tool in this package sets "additionalProperties": false so a provider
// that validates strictly (and a model that hallucinates an extra field) fails
// loudly here rather than silently ignoring the field.
type Schema struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// Call is one tool invocation coming back from a provider. ID is the
// provider's own correlation id, echoed back with the result.
//
// Tagged because a call awaiting approval is written to disk verbatim (the
// pending-session file a restart resumes from), and a file a human may have to
// read should not be spelled in Go field names.
type Call struct {
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input,omitempty"`
	// Via names the proxy the model called this tool through (H2.9d: CallTool
	// for a deferred external tool, Registry.ResolveProxy); empty for a direct
	// call. Name and Input are then the target's own, so the gate, the rules
	// and the plan lock judge the target; Via only travels into the audit
	// line and the receipt.
	Via string `json:"via,omitempty"`
}

// Tool is one capability the harness can execute on the model's behalf.
//
// Execute receives the raw JSON the model produced. Implementations unmarshal
// it themselves (rather than the registry doing it) because each tool owns its
// own validation rules and error messages - a shared unmarshaler could only
// report "bad JSON", not "limit must be between 1 and 2000".
type Tool interface {
	Name() string
	Schema() Schema
	Execute(ctx context.Context, input json.RawMessage) Result
}

// ReadOnlyTool is implemented by tools that only observe: no file, memory,
// room or outside-system state changes. The MCP server advertises them with
// readOnlyHint, which is what lets Claude's CLI call them in plan mode; it
// refuses every MCP tool without the hint there. Claim it only for a tool
// whose every call is free of side effects.
type ReadOnlyTool interface {
	ReadOnly() bool
}

// IsReadOnly reports whether t declares itself read-only.
func IsReadOnly(t Tool) bool {
	ro, ok := t.(ReadOnlyTool)
	return ok && ro.ReadOnly()
}

// ShownInputTool is implemented by a tool whose arguments are not shown or
// kept as the model wrote them (H7.3a fix round 1: NotifyUser): ShownInput is
// what the call's tool_use event, the chat journal and the receipt carry in
// their place - masked, and always a JSON object. The conversation the model
// reads back keeps the call as it made it. A tool without it is shown as is.
type ShownInputTool interface {
	ShownInput(input json.RawMessage) json.RawMessage
}

// ShownInput is t's ShownInput of input, or input itself for a tool that
// does not have one.
func ShownInput(t Tool, input json.RawMessage) json.RawMessage {
	if s, ok := t.(ShownInputTool); ok {
		return s.ShownInput(input)
	}
	return input
}

// ParallelSafeTool is implemented by tools whose calls may run at the same
// time as other parallel-safe calls of the same model turn (H2.6). The native
// loop runs consecutive such calls together; every other tool is a barrier
// and runs alone, in the order the model asked.
//
// Deliberately separate from ReadOnlyTool: read-only is about the outside
// world (plan mode, readOnlyHint), parallel-safe is about racing another call
// of the same session. TodoWrite is read-only and still not parallel-safe -
// two of them would race on the one list - and Monitor moves a job's read
// cursor, so two Monitors on one job would split its output by timing.
// Claim it only for a tool whose every call keeps no state of its own beyond
// what is already safe under concurrent use (a locked store, a shared HTTP
// client) and whose result does not depend on which concurrent call ran first.
type ParallelSafeTool interface {
	ParallelSafe() bool
}

// IsParallelSafe reports whether t declares itself parallel-safe.
func IsParallelSafe(t Tool) bool {
	ps, ok := t.(ParallelSafeTool)
	return ok && ps.ParallelSafe()
}

// Truncate caps output at max characters, appending a marker that tells the
// model how much it lost. Silently cutting would make the model reason about
// a half-file as if it were whole - the marker is the point, not the cut.
func Truncate(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	// Cut on a rune boundary so the output stays valid UTF-8 - a Turkish
	// vault and Turkish source comments make multi-byte runes the norm here,
	// not an edge case.
	cut := max
	for cut > 0 && !utf8RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + fmt.Sprintf("\n\n[... %d karakter kırpıldı, toplam %d]", len(s)-cut, len(s))
}

// utf8RuneStart reports whether b is the first byte of a UTF-8 rune
// (continuation bytes match 0b10xxxxxx).
func utf8RuneStart(b byte) bool { return b&0xC0 != 0x80 }

type toolCallIDKey struct{}

// ToolCallID carries the provider identity through registry dispatch, including
// replay from a persisted pending call. Task dedupe alone cannot identify a retry
// once the original command has finished.
func ToolCallID(ctx context.Context) string {
	id, _ := ctx.Value(toolCallIDKey{}).(string)
	return id
}

type callApprovalKey struct{}

// CallApproval is what the approval gate concluded about the call a tool is
// running for (H3.6h): the approval id the gate evaluated it under and its
// decision ("auto", "once", "session", "always"), the values an external MCP
// call's audit record carries. The native loop puts it on the call's context
// once the gate let the call through (WithCallApproval); a tool that must
// never run unapproved (the external MCP adapter) refuses a call without it.
type CallApproval struct {
	ID       string
	Decision string
	// External reports that the gate classified the call through its
	// external classifier (approval.Request.External), not as an unknown
	// native tool. The external MCP adapter refuses a call without it: a
	// gate whose external classifier was lost on the way (H3.6h fix 1)
	// would otherwise wave an external call through as "unknown tool".
	External bool
}

// WithCallApproval is ctx carrying a, for the tool the call is dispatched to.
func WithCallApproval(ctx context.Context, a CallApproval) context.Context {
	return context.WithValue(ctx, callApprovalKey{}, a)
}

// CallApprovalFrom is the gate's conclusion about the running call, and
// whether the call came through a gate at all.
func CallApprovalFrom(ctx context.Context) (CallApproval, bool) {
	a, ok := ctx.Value(callApprovalKey{}).(CallApproval)
	return a, ok && a.Decision != ""
}
