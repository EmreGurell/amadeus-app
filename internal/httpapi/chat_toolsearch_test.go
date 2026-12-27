package httpapi

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
	"amadeus/internal/skills"
)

// H2.9d: the native main chat with its external MCP tools deferred
// (-tool-search on): the request carries ToolSearch and CallTool instead of
// the external schemas; ToolSearch hands a schema over; CallTool raises the
// target's own card, reaches the real server only once approved, carries the
// target in its events and its audit records, and a deny tool stays refused.
func TestNativeChatToolSearchEndToEnd(t *testing.T) {
	policy := readPolicy("http", map[string]skills.MCPToolRule{"drop": {Effect: "write", Approval: "deny"}})
	srv := newMCPFake(t, "save", "lookup", "drop")
	f := newMCPChatFixture(t, httpMCPSkill("notes", "Notlar", srv.srv.URL, policy))
	f.deps.ToolSearch = engine.ToolSearchOn
	save, lookup, drop := f.alias(t, "notes", "save"), f.alias(t, "notes", "lookup"), f.alias(t, "notes", "drop")
	f.llm.queue(
		sseTools(llmCall{"s1", tools.ToolToolSearch, `{"query":"save"}`}),
		sseTools(llmCall{"c1", tools.ToolCallTool, `{"name":"` + save + `","arguments":{"q":"a"}}`}),
		sseTools(llmCall{"c2", tools.ToolCallTool, `{"name":"` + drop + `","arguments":{}}`}),
		sseText("bitti"),
	)
	s := f.start(t, nil)
	events := s.expect(t, "session", "tool_use", "tool_result", "tool_use", "approval_request")
	if found := tools.SearchedToolNames(events[2].Output); !slices.Equal(found, []string{save}) || !strings.Contains(events[2].Output, `"q"`) {
		t.Fatalf("ToolSearch result %q", events[2].Output)
	}
	want := router.ToolTarget{Tool: save, Connector: "Notlar", Name: "save"}
	if use := events[3]; use.Tool != tools.ToolCallTool || use.Target == nil || *use.Target != want {
		t.Fatalf("tool_use %+v", use.StreamEvent)
	}
	card := events[4]
	if card.Tool != save || card.Summary != "Notlar bağlayıcısı · save" {
		t.Fatalf("card %+v", card.StreamEvent)
	}
	if _, _, calls := srv.counts(); len(calls) != 0 {
		t.Fatalf("called before the decision: %v", calls)
	}
	f.decide(t, card.ApprovalID, "once")
	events = s.expect(t, "approval.decided", "tool_result", "tool_use", "tool_result", "text", "done")
	if r := events[1]; r.IsError || r.Tool != tools.ToolCallTool || r.Target == nil || *r.Target != want || !strings.Contains(r.Output, "save yanıtı") {
		t.Fatalf("result %+v", r.StreamEvent)
	}
	if r := events[3]; !r.IsError || r.Target == nil || r.Target.Tool != drop {
		t.Fatalf("deny tool through CallTool %+v", r.StreamEvent)
	}
	s.rest(t)

	if _, _, calls := srv.counts(); strings.Join(calls, ",") != "save" {
		t.Fatalf("server calls %v", calls)
	}
	srv.mu.Lock()
	args := append([]string(nil), srv.args...)
	srv.mu.Unlock()
	if len(args) != 1 || args[0] != `{"q":"a"}` {
		t.Fatalf("server args %v", args)
	}
	names := toolNamesOf(t, f.llm.rawTools(t, 0))
	for _, alias := range []string{save, lookup, drop} {
		if slices.Contains(names, alias) {
			t.Fatalf("%s on the tool list %v", alias, names)
		}
	}
	if names[len(names)-2] != tools.ToolToolSearch || names[len(names)-1] != tools.ToolCallTool {
		t.Fatalf("tool list ends %v", names[len(names)-2:])
	}
	// The second request's tools are the first's, byte for byte.
	first, _ := json.Marshal(f.llm.rawTools(t, 0))
	second, _ := json.Marshal(f.llm.rawTools(t, 1))
	if string(first) != string(second) {
		t.Fatal("the tool list changed within the turn")
	}
	audit := f.auditEvents(t)
	if len(audit) != 2 || audit[1].ApprovalID != card.ApprovalID || audit[1].OriginalTool != "save" || audit[1].Decision != "once" {
		t.Fatalf("audit %+v", audit)
	}
	srv.waitClosed(t)
}

// Off by default below the threshold: two tools of a server go on the list
// as before (auto), and with -tool-search off even past it.
func TestNativeChatToolSearchAutoAndOff(t *testing.T) {
	for _, mode := range []engine.ToolSearchMode{"", engine.ToolSearchOff} {
		srv := newMCPFake(t, "save", "lookup")
		f := newMCPChatFixture(t, httpMCPSkill("notes", "Notlar", srv.srv.URL, nil))
		f.deps.ToolSearch = mode
		f.llm.queue(sseText("bitti"))
		s := f.start(t, nil)
		s.expect(t, "session", "text", "done")
		s.rest(t)
		names := toolNamesOf(t, f.llm.rawTools(t, 0))
		if slices.Contains(names, tools.ToolToolSearch) || !slices.Contains(names, f.alias(t, "notes", "save")) {
			t.Fatalf("mode %q: tools %v", mode, names)
		}
	}
}

// The pending-approval listing shows a CallTool call's card with the
// target's own arguments, not the proxy's wrapper.
func TestPendingCallInputShowsTheTargetsArguments(t *testing.T) {
	proxied := tools.Call{Name: tools.ToolCallTool, Input: json.RawMessage(`{"name":"ext_a","arguments":{"q":"a"}}`)}
	if got := pendingCallInput(proxied); string(got) != `{"q":"a"}` {
		t.Fatalf("proxied input %s", got)
	}
	direct := tools.Call{Name: "Write", Input: json.RawMessage(`{"path":"x"}`)}
	if got := pendingCallInput(direct); string(got) != `{"path":"x"}` {
		t.Fatalf("direct input %s", got)
	}
}
