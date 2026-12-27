package mcpapproval

import (
	"context"
	"fmt"
	"time"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
	"amadeus/internal/mcpclient"
	"amadeus/internal/mcpmediation"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// AuditEvent is one line of the begin/end audit trail design doc 5.3 asks
// for, bracketing an already Gate-approved external call: tool/binding,
// session/agent, policy revision, approval id, argument hash, result/error
// class, duration and execution state.
//
// The Gate's own audit (approval.Gate's WithAudit JSONL) already records
// the DECISION (signature, risk, once/session/always/deny) - AuditEvent
// deliberately does not duplicate that, only what happens around the
// actual upstream call the decision authorized.
type AuditEvent struct {
	Time    time.Time
	Phase   string // "begin" | "end"
	Session string
	AgentID string

	Alias            string // the mediation alias the model called
	SkillID          string
	UpstreamServerID string
	OriginalTool     string
	PolicyRevision   string
	ApprovalID       string
	ArgsHash         string
	Decision         approval.Decision

	// ResultClass and ExecutionState are set on "end" only.
	//
	// ExecutionState is "completed" whenever AuditedCall itself writes the
	// end record - the call definitively returned, whether it succeeded or
	// failed. It never writes "unknown" itself: that is a later
	// reconciliation's interpretation of a begin row with no matching end
	// (process died mid-call), the same shape of problem OA-08's
	// stale-approval sweep solved for pending approvals - a repair pass
	// over this audit log is a separate, not-yet-built piece of work.
	// Surface is "resource" for a resource read (SurfaceResource), absent for a
	// tool call.
	Surface string `json:",omitempty"`

	ResultClass    string // "ok" | "tool_error" | "protocol_error"
	ExecutionState string
	DurationMs     int64
	Err            string
}

// AuditRecorder persists one AuditEvent. Implementations decide their own
// durability (a JSONL file, mirroring approval.Gate's own audit
// convention, is the obvious one - not built in this slice since nothing
// calls AuditedCall from a live path yet).
type AuditRecorder interface {
	Record(AuditEvent) error
}

// Upstream is the minimal surface AuditedCall needs from a live MCP
// session - satisfied by *mcpclient.Session. Accepting an interface
// (rather than *mcpclient.Session directly) is what lets this package's
// own tests assert call counts against a fake instead of spawning a real
// subprocess or HTTP server for every scenario.
type Upstream interface {
	CallTool(ctx context.Context, name string, arguments any) (*mcp.CallToolResult, error)
}

// UpstreamFunc adapts a function to Upstream.
type UpstreamFunc func(ctx context.Context, name string, arguments any) (*mcp.CallToolResult, error)

// CallTool calls f.
func (f UpstreamFunc) CallTool(ctx context.Context, name string, arguments any) (*mcp.CallToolResult, error) {
	return f(ctx, name, arguments)
}

// CallMeta is everything AuditedCall needs to know about one already
// Gate-approved call, beyond the arguments themselves. ArgsHash should be
// CanonicalArgsHash(call.Input) - the same value Classifier folded into
// the approval signature, so the audit trail and the approval decision
// correlate on one hash, not two independently computed ones.
type CallMeta struct {
	SessionID      string
	AgentID        string
	Alias          string
	Key            mcpmediation.ToolKey
	PolicyRevision string
	ApprovalID     string
	ArgsHash       string
	Decision       approval.Decision
	// Surface is copied onto both records (SurfaceResource); empty for a tool.
	Surface string
}

// AuditedCall wraps one already Gate-approved external call with a
// begin/end audit record, forwards it to upstream.CallTool, and converts
// the result via mcpclient.ToToolResult.
//
// If the begin record cannot be written, the call is never forwarded -
// design doc 5.3: "External çağrıda begin/decision audit yazılamıyorsa
// forward yapılmaz". That failure comes back as a Go error, matching
// tools.go's own contract split (a Go error is for a fault in the harness
// itself, not something the model caused) - everything downstream of a
// successful begin write comes back as a tools.Result instead, including
// an upstream protocol failure, so the model can read what happened and
// react.
//
// An end-record write failure, by contrast, never blocks anything - the
// call has already happened by the time end is written, so refusing the
// result back to the model over an audit-write failure would only make
// the situation worse. This mirrors approval.Gate.record's own established
// convention.
func AuditedCall(ctx context.Context, rec AuditRecorder, meta CallMeta, arguments any, upstream Upstream) (tools.Result, error) {
	base := AuditEvent{
		Session: meta.SessionID, AgentID: meta.AgentID,
		Alias: meta.Alias, SkillID: meta.Key.SkillID, UpstreamServerID: meta.Key.UpstreamServerID,
		OriginalTool: meta.Key.OriginalToolName, PolicyRevision: meta.PolicyRevision,
		ApprovalID: meta.ApprovalID, ArgsHash: meta.ArgsHash, Decision: meta.Decision,
		Surface: meta.Surface,
	}

	begin := base
	begin.Time = time.Now()
	begin.Phase = "begin"
	if err := rec.Record(begin); err != nil {
		return tools.Result{}, fmt.Errorf("mcpapproval: begin audit failed, call not forwarded: %w", err)
	}

	start := time.Now()
	callRes, callErr := upstream.CallTool(ctx, meta.Key.OriginalToolName, arguments)
	elapsed := time.Since(start)

	end := base
	end.Time = time.Now()
	end.Phase = "end"
	end.DurationMs = elapsed.Milliseconds()
	end.ExecutionState = "completed" // the call returned - success or failure, either way it is known, not unknown

	var result tools.Result
	if callErr != nil {
		end.ResultClass = "protocol_error"
		end.Err = callErr.Error()
		result = tools.FailWithCode(tools.CodeUpstreamMCPUnreachable, tools.ClassNetwork, "harici mcp çağrısı başarısız: %v", callErr)
	} else if converted, convErr := mcpclient.ToToolResult(callRes); convErr != nil {
		end.ResultClass = "protocol_error"
		end.Err = convErr.Error()
		result = tools.FailWithCode(tools.CodeUpstreamMCPUnreachable, tools.ClassNetwork, "harici mcp sonucu işlenemedi: %v", convErr)
	} else {
		result = converted
		if converted.IsError {
			end.ResultClass = "tool_error"
			result.Code = tools.CodeToolError
		} else {
			end.ResultClass = "ok"
		}
	}

	_ = rec.Record(end) // best-effort: see doc comment above

	return result, nil
}
