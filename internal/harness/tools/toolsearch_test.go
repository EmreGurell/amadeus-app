package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

// fakeExternal is an external MCP tool as the deferred set sees it: a name,
// a schema, and where it came from (ExternalOrigin).
type fakeExternal struct {
	name, connector, server, about, params string
}

func (f fakeExternal) Name() string { return f.name }
func (f fakeExternal) Schema() Schema {
	params := f.params
	if params == "" {
		params = `{"type":"object","properties":{"q":{"type":"string"}}}`
	}
	return Schema{Name: f.name, Description: "Dış bağlayıcı \"" + f.connector + "\" aracı: " + f.about, Parameters: json.RawMessage(params)}
}
func (f fakeExternal) Execute(context.Context, json.RawMessage) Result { return Ok("dış:" + f.name) }
func (f fakeExternal) Connector() string                               { return f.connector }
func (f fakeExternal) ServerToolName() string                          { return f.server }
func (f fakeExternal) ServerDescription() string                       { return f.about }

func deferredRegistry(t *testing.T, ext ...Tool) *Registry {
	t.Helper()
	r := NewRegistry()
	r.Register(NewTodoWrite())
	for _, e := range ext {
		r.RegisterDeferred(e)
	}
	r.Register(NewToolSearch(r.Deferred()))
	r.Register(NewCallTool())
	return r
}

func githubTools() []Tool {
	return []Tool{
		fakeExternal{name: "ext_aa_search_issues", connector: "github", server: "search_issues", about: "Search issues and pull requests by keyword"},
		fakeExternal{name: "ext_aa_create_issue", connector: "github", server: "create_issue", about: "Create a new issue in a repository",
			params: `{"type":"object","properties":{"title":{"type":"string"},"body":{"type":"string"}},"required":["title"]}`},
		fakeExternal{name: "ext_bb_send_message", connector: "slack", server: "send_message", about: "Post a message to a channel"},
		fakeExternal{name: "ext_bb_list_channels", connector: "slack", server: "list_channels", about: "List the workspace's channels"},
	}
}

// H2.9d: a deferred tool is dispatchable by name (Get, TierOf, Dispatch) but
// is not on the tool list (Schemas, Names); Deferred lists them by name.
func TestRegistryDeferredTools(t *testing.T) {
	r := deferredRegistry(t, githubTools()...)
	for _, s := range r.Schemas() {
		if strings.HasPrefix(s.Name, "ext_") {
			t.Fatalf("deferred %s on the tool list", s.Name)
		}
	}
	if got := strings.Join(r.Names(), ","); got != "TodoWrite,ToolSearch,CallTool" {
		t.Fatalf("names %s", got)
	}
	if _, ok := r.Get("ext_aa_create_issue"); !ok || !r.IsDeferred("ext_aa_create_issue") || r.IsDeferred(ToolTodoWrite) {
		t.Fatal("deferred tool not found by name")
	}
	var names []string
	for _, d := range r.Deferred() {
		names = append(names, d.Name())
	}
	if got := strings.Join(names, ","); got != "ext_aa_create_issue,ext_aa_search_issues,ext_bb_list_channels,ext_bb_send_message" {
		t.Fatalf("deferred order %s", got)
	}
	if res := r.Dispatch(context.Background(), Call{Name: "ext_bb_send_message", Input: json.RawMessage(`{}`)}); res.Output != "dış:ext_bb_send_message" {
		t.Fatalf("dispatch %+v", res)
	}
	assertPanics(t, func() { r.RegisterDeferred(fakeExternal{name: ToolTodoWrite}) })
	assertPanics(t, func() { r.Register(fakeExternal{name: "ext_aa_search_issues"}) })
}

func assertPanics(t *testing.T, f func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Fatal("no panic")
		}
	}()
	f()
}

// Acceptance 9 and 13: the catalog in ToolSearch's description is sorted by
// name whatever order the set came in, every entry is at most 120 runes, the
// whole description at most 6000; what does not fit is counted per server.
func TestToolSearchCatalogBudget(t *testing.T) {
	var set []Tool
	for i := 0; i < 64; i++ {
		connector := []string{"github", "slack", "linear"}[i%3]
		set = append(set, fakeExternal{
			name:      fmt.Sprintf("ext_%02d_tool_%02d", i%3, i),
			connector: connector, server: fmt.Sprintf("tool_%02d", i),
			about: strings.Repeat("çok uzun bir açıklama ", 20),
		})
	}
	reversed := make([]Tool, len(set))
	for i, tool := range set {
		reversed[len(set)-1-i] = tool
	}
	a := NewToolSearch(set).Schema()
	b := NewToolSearch(reversed).Schema()
	if a.Description != b.Description {
		t.Fatal("the catalog depends on the set's order")
	}
	ab, _ := json.Marshal(a)
	bb, _ := json.Marshal(b)
	if string(ab) != string(bb) {
		t.Fatal("schema bytes differ")
	}
	if n := utf8.RuneCountInString(a.Description); n > ToolCatalogMaxRunes {
		t.Fatalf("description %d runes", n)
	}
	listed, more := 0, 0
	prev := ""
	for _, line := range strings.Split(a.Description, "\n") {
		if strings.HasPrefix(line, "- ext_") {
			listed++
			if n := utf8.RuneCountInString(line); n > ToolCatalogEntryMaxRunes {
				t.Fatalf("entry %d runes: %s", n, line)
			}
			if line < prev {
				t.Fatalf("not sorted: %q after %q", line, prev)
			}
			prev = line
		}
		if strings.HasPrefix(line, "sunucu ") {
			var server string
			var n int
			if _, err := fmt.Sscanf(line, "sunucu %s +%d araç daha, ToolSearch ile ara", &server, &n); err != nil {
				t.Fatalf("overflow line %q: %v", line, err)
			}
			more += n
		}
	}
	if listed == 0 || more == 0 || listed+more != 64 {
		t.Fatalf("listed %d + more %d", listed, more)
	}

	// A small set fits whole, one line each.
	small := NewToolSearch(githubTools()).Schema().Description
	for _, want := range []string{
		"- ext_aa_create_issue (github): Create a new issue in a repository",
		"- ext_bb_send_message (slack): Post a message to a channel",
	} {
		if !strings.Contains(small, want) {
			t.Fatalf("catalog lacks %q:\n%s", want, small)
		}
	}
	if strings.Contains(small, "araç daha") {
		t.Fatal("small catalog has an overflow line")
	}
}

func searchOut(t *testing.T, r *Registry, input string) Result {
	t.Helper()
	return r.Dispatch(context.Background(), Call{ID: "s", Name: ToolToolSearch, Input: json.RawMessage(input)})
}

// Acceptance 4: words match name, server and description, case-insensitive;
// the result carries each tool's full name, description and schema; select:
// picks by name; the count is capped; no match says so.
func TestToolSearchFinds(t *testing.T) {
	r := deferredRegistry(t, githubTools()...)
	res := searchOut(t, r, `{"query":"ISSUE"}`)
	if res.IsError {
		t.Fatalf("search failed: %s", res.Output)
	}
	got := SearchedToolNames(res.Output)
	if len(got) != 2 || got[0] != "ext_aa_create_issue" && got[0] != "ext_aa_search_issues" {
		t.Fatalf("found %v:\n%s", got, res.Output)
	}
	if !strings.Contains(res.Output, `"required":["title"]`) || !strings.Contains(res.Output, "Create a new issue") {
		t.Fatalf("schema or description missing:\n%s", res.Output)
	}
	if !strings.Contains(res.Output, ToolCallTool) {
		t.Fatal("result does not say how to call")
	}
	// By server name.
	if got := SearchedToolNames(searchOut(t, r, `{"query":"slack"}`).Output); len(got) != 2 {
		t.Fatalf("server search %v", got)
	}
	// select:, in the order given, unknown names said.
	sel := searchOut(t, r, `{"query":"select:ext_bb_send_message, ext_aa_search_issues,nope"}`)
	if got := SearchedToolNames(sel.Output); len(got) != 2 || got[0] != "ext_bb_send_message" || got[1] != "ext_aa_search_issues" {
		t.Fatalf("select %v", got)
	}
	if !strings.Contains(sel.Output, `"nope"`) {
		t.Fatalf("unknown selected name not reported:\n%s", sel.Output)
	}
	// max_results.
	if got := SearchedToolNames(searchOut(t, r, `{"query":"a","max_results":1}`).Output); len(got) != 1 {
		t.Fatalf("max_results 1: %v", got)
	}
	// No match: an explicit answer, not an error, pointing at the catalog.
	none := searchOut(t, r, `{"query":"kubernetes"}`)
	if none.IsError || len(SearchedToolNames(none.Output)) != 0 || !strings.Contains(none.Output, "eşleşen araç yok") {
		t.Fatalf("no match: %+v", none)
	}
	if res := searchOut(t, r, `{"query":"  "}`); !res.IsError {
		t.Fatal("empty query accepted")
	}
	if res := searchOut(t, r, `{"query":"x","max_results":0}`); res.IsError {
		t.Fatal("max_results 0 refused (taken as default)")
	}

	// Default 5, at most 10, and the result stays within its byte budget.
	var many, heavy []Tool
	for i := 0; i < 30; i++ {
		many = append(many, fakeExternal{
			name: fmt.Sprintf("ext_cc_report_%02d", i), connector: "metrics", server: fmt.Sprintf("report_%02d", i), about: "report",
		})
		heavy = append(heavy, fakeExternal{
			name: fmt.Sprintf("ext_cc_report_%02d", i), connector: "metrics", server: fmt.Sprintf("report_%02d", i), about: "report",
			params: `{"type":"object","properties":{"x":{"type":"string","description":"` + strings.Repeat("y", 5000) + `"}}}`,
		})
	}
	small := deferredRegistry(t, many...)
	if got := SearchedToolNames(searchOut(t, small, `{"query":"report"}`).Output); len(got) != ToolSearchDefaultResults {
		t.Fatalf("default count %d", len(got))
	}
	if got := SearchedToolNames(searchOut(t, small, `{"query":"report","max_results":50}`).Output); len(got) != ToolSearchMaxResults {
		t.Fatalf("capped count %d", len(got))
	}
	big := deferredRegistry(t, heavy...)
	capped := searchOut(t, big, `{"query":"report","max_results":50}`)
	if len(capped.Output) > ToolSearchResultMaxBytes+512 {
		t.Fatalf("result %d bytes", len(capped.Output))
	}
	if n := len(SearchedToolNames(capped.Output)); n == 0 || n > ToolSearchMaxResults {
		t.Fatalf("capped count %d", n)
	}
	if !strings.Contains(capped.Output, "kırpıldı") {
		t.Fatalf("no cut note:\n%.300s", capped.Output)
	}
	tool, _ := r.Get(ToolToolSearch)
	if !IsReadOnly(tool) || !IsParallelSafe(tool) || TierOf(tool) != TierRead {
		t.Fatal("ToolSearch is not a parallel-safe read")
	}
}

// Acceptance 7: CallTool reaches deferred tools only; a builtin, itself,
// ToolSearch and an unknown name are refused before anything runs.
func TestResolveProxy(t *testing.T) {
	r := deferredRegistry(t, githubTools()...)
	proxy := func(input string) Call { return Call{ID: "c1", Name: ToolCallTool, Input: json.RawMessage(input)} }

	target, proxied, fail := r.ResolveProxy(proxy(`{"name":"ext_aa_create_issue","arguments":{"title":"t"}}`))
	if !proxied || fail != nil || target.Name != "ext_aa_create_issue" || target.ID != "c1" || target.Via != ToolCallTool || string(target.Input) != `{"title":"t"}` {
		t.Fatalf("resolved %+v %v %+v", target, proxied, fail)
	}
	// Arguments a model sent as a JSON string, and none at all.
	if target, _, fail := r.ResolveProxy(proxy(`{"name":"ext_aa_create_issue","arguments":"{\"title\":\"t\"}"}`)); fail != nil || string(target.Input) != `{"title":"t"}` {
		t.Fatalf("string arguments %+v %+v", target, fail)
	}
	if target, _, fail := r.ResolveProxy(proxy(`{"name":"ext_bb_list_channels"}`)); fail != nil || string(target.Input) != `{}` {
		t.Fatalf("no arguments %+v %+v", target, fail)
	}
	// The server's own tool name, when it names one deferred tool.
	if target, _, fail := r.ResolveProxy(proxy(`{"name":"send_message","arguments":{}}`)); fail != nil || target.Name != "ext_bb_send_message" {
		t.Fatalf("server name %+v %+v", target, fail)
	}
	// Not a call of CallTool: unchanged.
	plain := Call{ID: "p", Name: ToolTodoWrite, Input: json.RawMessage(`{}`)}
	if got, proxied, fail := r.ResolveProxy(plain); proxied || fail != nil || got.Name != ToolTodoWrite || got.Via != "" {
		t.Fatalf("plain call %+v", got)
	}
	for _, tc := range []struct{ input, want string }{
		{`{"name":"TodoWrite","arguments":{}}`, "yerleşik"},
		{`{"name":"CallTool","arguments":{"name":"ext_aa_create_issue"}}`, "iç içe"},
		{`{"name":"ToolSearch","arguments":{"query":"x"}}`, "iç içe"},
		{`{"name":"Bash","arguments":{"command":"ls"}}`, ToolToolSearch},
		{`{"name":"nope","arguments":{}}`, ToolToolSearch},
		{`{"name":"","arguments":{}}`, "name"},
		{`{"name":"ext_aa_create_issue","arguments":[1]}`, `"required":["title"]`},
		{`{"name":"ext_aa_create_issue","arguments":"not json"}`, `"required":["title"]`},
		{`not json`, "JSON"},
	} {
		_, proxied, fail := r.ResolveProxy(proxy(tc.input))
		if !proxied || fail == nil || !fail.IsError || !strings.Contains(fail.Output, tc.want) {
			t.Errorf("%s: proxied=%v fail=%+v, want error with %q", tc.input, proxied, fail, tc.want)
		}
	}

	// A registry that does not offer CallTool resolves nothing.
	bare := NewRegistry()
	bare.RegisterDeferred(githubTools()[0])
	if got, proxied, fail := bare.ResolveProxy(proxy(`{"name":"ext_aa_search_issues"}`)); proxied || fail != nil || got.Name != ToolCallTool {
		t.Fatalf("bare registry resolved %+v", got)
	}

	// CallTool run directly (a path that skipped resolution) runs nothing.
	res := r.Dispatch(context.Background(), proxy(`{"name":"ext_aa_create_issue","arguments":{"title":"t"}}`))
	if !res.IsError || strings.Contains(res.Output, "dış:") {
		t.Fatalf("unresolved CallTool ran: %+v", res)
	}
	tool, _ := r.Get(ToolCallTool)
	if IsReadOnly(tool) || IsParallelSafe(tool) || TierOf(tool) != TierExec {
		t.Fatal("CallTool must not declare read or parallel-safe")
	}
}

// ProxyArguments reads what a CallTool call is for, without a registry (the
// pending-approval listing shows the target's own arguments).
func TestProxyArguments(t *testing.T) {
	name, args, ok := ProxyArguments(json.RawMessage(`{"name":"ext_x","arguments":{"a":1}}`))
	if !ok || name != "ext_x" || string(args) != `{"a":1}` {
		t.Fatalf("%s %s %v", name, args, ok)
	}
	if _, _, ok := ProxyArguments(json.RawMessage(`[`)); ok {
		t.Fatal("bad input read")
	}
}
