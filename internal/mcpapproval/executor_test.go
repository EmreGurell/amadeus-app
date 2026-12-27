package mcpapproval

import (
	"context"
	"errors"
	"sync"
	"testing"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
	"amadeus/internal/mcpmediation"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// fakeUpstream lets tests assert exactly how many times an external call
// actually reached "the wire" without spawning a real subprocess or HTTP
// server - internal/mcpclient's own tests already cover that the real
// Session does the wire part correctly.
type fakeUpstream struct {
	mu    sync.Mutex
	calls int
	res   *mcp.CallToolResult
	err   error
}

func (f *fakeUpstream) CallTool(ctx context.Context, name string, arguments any) (*mcp.CallToolResult, error) {
	f.mu.Lock()
	f.calls++
	f.mu.Unlock()
	return f.res, f.err
}

func (f *fakeUpstream) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// fakeRecorder stores every AuditEvent, optionally failing on a chosen
// phase to exercise AuditedCall's begin-blocks/end-is-best-effort split.
type fakeRecorder struct {
	mu       sync.Mutex
	events   []AuditEvent
	failOn   string // "" | "begin" | "end"
	failWith error
}

func (r *fakeRecorder) Record(e AuditEvent) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e.Phase == r.failOn {
		return r.failWith
	}
	r.events = append(r.events, e)
	return nil
}

func (r *fakeRecorder) phases() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.events))
	for i, e := range r.events {
		out[i] = e.Phase
	}
	return out
}

func testMeta() CallMeta {
	return CallMeta{
		SessionID: "s1", AgentID: "coder", Alias: "ext_abc_push",
		Key:            mcpmediation.ToolKey{SkillID: "github-mcp-coder-write-access-b0217d", UpstreamServerID: "stdio", OriginalToolName: "push_files"},
		PolicyRevision: "r1", ApprovalID: "ap-1", ArgsHash: "hash1", Decision: approval.DecisionOnce,
	}
}

func TestAuditedCallSuccessRecordsBeginAndEndAndCallsUpstreamOnce(t *testing.T) {
	up := &fakeUpstream{res: &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "done"}}}}
	rec := &fakeRecorder{}

	res, err := AuditedCall(context.Background(), rec, testMeta(), map[string]any{"branch": "main"}, up)
	if err != nil {
		t.Fatalf("AuditedCall: %v", err)
	}
	if res.IsError || res.Output != "done" {
		t.Fatalf("res = %+v, want a successful text result", res)
	}
	if res.Code != "" {
		t.Fatalf("Code = %q, want empty for a successful call (OA-12)", res.Code)
	}
	if up.count() != 1 {
		t.Fatalf("upstream called %d times, want exactly 1", up.count())
	}
	if got := rec.phases(); len(got) != 2 || got[0] != "begin" || got[1] != "end" {
		t.Fatalf("audit phases = %v, want [begin end]", got)
	}
	if rec.events[1].ResultClass != "ok" || rec.events[1].ExecutionState != "completed" {
		t.Fatalf("end event = %+v, want ResultClass=ok ExecutionState=completed", rec.events[1])
	}
}

func TestAuditedCallToolLevelErrorIsStillOneUpstreamCall(t *testing.T) {
	up := &fakeUpstream{res: &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "404"}}}}
	rec := &fakeRecorder{}

	res, err := AuditedCall(context.Background(), rec, testMeta(), map[string]any{}, up)
	if err != nil {
		t.Fatalf("AuditedCall: %v", err)
	}
	if !res.IsError {
		t.Fatalf("res = %+v, want IsError=true (upstream reported a tool-level error)", res)
	}
	if up.count() != 1 {
		t.Fatalf("upstream called %d times, want exactly 1", up.count())
	}
	if rec.events[1].ResultClass != "tool_error" {
		t.Fatalf("end event ResultClass = %q, want tool_error", rec.events[1].ResultClass)
	}
	// OA-12: the audit log's own "tool_error" classification must also
	// reach the model/UI-facing Result, not stay audit-only.
	if res.Code != tools.CodeToolError {
		t.Fatalf("Code = %q, want %q", res.Code, tools.CodeToolError)
	}
}

func TestAuditedCallProtocolFailureIsAResultNotAGoError(t *testing.T) {
	up := &fakeUpstream{err: errors.New("connection reset")}
	rec := &fakeRecorder{}

	res, err := AuditedCall(context.Background(), rec, testMeta(), map[string]any{}, up)
	if err != nil {
		t.Fatalf("AuditedCall returned a Go error for an upstream failure: %v - this must surface as a Result so the model can react", err)
	}
	if !res.IsError {
		t.Fatalf("res = %+v, want IsError=true", res)
	}
	if up.count() != 1 {
		t.Fatalf("upstream called %d times, want exactly 1", up.count())
	}
	if rec.events[1].ResultClass != "protocol_error" || rec.events[1].Err == "" {
		t.Fatalf("end event = %+v, want ResultClass=protocol_error with Err set", rec.events[1])
	}
	// OA-12 (2026-09-13 audit, this fix's own originating incident): a
	// transport-level failure must surface as upstream_mcp_unreachable to
	// the model/UI, not the generic native ClassNetwork alone - the whole
	// point being to distinguish this from Amadeus's own approval gate or
	// the provider CLI's own permission system.
	if res.Code != tools.CodeUpstreamMCPUnreachable {
		t.Fatalf("Code = %q, want %q", res.Code, tools.CodeUpstreamMCPUnreachable)
	}
}

func TestAuditedCallNeverForwardsWhenBeginAuditFails(t *testing.T) {
	up := &fakeUpstream{res: &mcp.CallToolResult{}}
	rec := &fakeRecorder{failOn: "begin", failWith: errors.New("disk full")}

	_, err := AuditedCall(context.Background(), rec, testMeta(), map[string]any{}, up)
	if err == nil {
		t.Fatal("AuditedCall succeeded despite a begin-audit failure, want an error")
	}
	if up.count() != 0 {
		t.Fatalf("upstream was called %d times despite a failed begin audit, want 0 - an unaudited external call must never be forwarded", up.count())
	}
}

func TestAuditedCallStillReturnsResultWhenEndAuditFails(t *testing.T) {
	up := &fakeUpstream{res: &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "done"}}}}
	rec := &fakeRecorder{failOn: "end", failWith: errors.New("disk full")}

	res, err := AuditedCall(context.Background(), rec, testMeta(), map[string]any{}, up)
	if err != nil {
		t.Fatalf("AuditedCall: %v, want no error - a failed end write must not un-happen an already-executed call", err)
	}
	if res.IsError {
		t.Fatalf("res = %+v, want the real successful result despite the end-audit failure", res)
	}
	if up.count() != 1 {
		t.Fatalf("upstream called %d times, want exactly 1", up.count())
	}
}

func TestAuditedCallPassesArgumentsAndOriginalToolNameThrough(t *testing.T) {
	up := &fakeUpstream{res: &mcp.CallToolResult{}}
	rec := &fakeRecorder{}
	meta := testMeta()

	var gotName string
	var gotArgs any
	spy := UpstreamFunc(func(ctx context.Context, name string, arguments any) (*mcp.CallToolResult, error) {
		gotName, gotArgs = name, arguments
		return up.res, nil
	})

	if _, err := AuditedCall(context.Background(), rec, meta, map[string]any{"branch": "main"}, spy); err != nil {
		t.Fatalf("AuditedCall: %v", err)
	}
	if gotName != meta.Key.OriginalToolName {
		t.Fatalf("upstream received tool name %q, want the ORIGINAL tool name %q, never the alias", gotName, meta.Key.OriginalToolName)
	}
	if m, ok := gotArgs.(map[string]any); !ok || m["branch"] != "main" {
		t.Fatalf("upstream received arguments %v, want them forwarded unchanged", gotArgs)
	}
}
