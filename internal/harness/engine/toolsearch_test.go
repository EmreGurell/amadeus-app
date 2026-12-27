package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
)

// H2.9d: deferring the native main chat's external MCP tools behind
// ToolSearch and CallTool, decided by ExternalTools.Install.

// sizedExternal is an external tool whose schema is about size bytes.
type sizedExternal struct {
	name, connector string
	size            int
}

func (s sizedExternal) Name() string { return s.name }
func (s sizedExternal) Schema() tools.Schema {
	pad := max(s.size-200, 0)
	return tools.Schema{Name: s.name, Description: "Dış bağlayıcı \"" + s.connector + "\" aracı: " + s.name,
		Parameters: json.RawMessage(`{"type":"object","properties":{"q":{"type":"string","description":"` + strings.Repeat("a", pad) + `"}}}`)}
}
func (s sizedExternal) Execute(context.Context, json.RawMessage) tools.Result { return tools.Ok("ok") }
func (s sizedExternal) Connector() string                                     { return s.connector }
func (s sizedExternal) ServerToolName() string                                { return s.name }
func (s sizedExternal) ServerDescription() string                             { return "araç " + s.name }

func externalSet(n, size int) []tools.Tool {
	out := make([]tools.Tool, n)
	for i := range out {
		out[i] = sizedExternal{name: fmt.Sprintf("ext_%02d_tool", i), connector: []string{"github", "slack"}[i%2], size: size}
	}
	return out
}

var allExternal = approval.ExternalClassifierFunc(func(call tools.Call) (approval.Request, bool) {
	if !strings.HasPrefix(call.Name, "ext_") {
		return approval.Request{}, false
	}
	return approval.Request{Tool: call.Name, Input: call.Input, Risk: approval.RiskExternal, Signatures: []string{"mcp_exact:" + call.Name}}, true
})

// toolsOnWire builds a native chat turn, installs set in a slot in mode, runs
// one request and returns the request's "tools" array as sent and the
// registry.
func toolsOnWire(t *testing.T, mode ToolSearchMode, set []tools.Tool) ([]byte, Built) {
	t.Helper()
	var slot *ExternalTools
	if set != nil {
		slot = &ExternalTools{ToolSearch: mode}
	}
	wire, built := toolsOnWireSlot(t, slot, set)
	return wire, built
}

// toolsOnWireSlot is toolsOnWire with the slot given (nil: none), so a test
// can set the chat's recorded decision and read what Install decided.
func toolsOnWireSlot(t *testing.T, slot *ExternalTools, set []tools.Tool) ([]byte, Built) {
	t.Helper()
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	var body []byte
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	http.DefaultTransport = skillPromptTransport(func(r *http.Request) (*http.Response, error) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		if body == nil {
			body = b
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header),
			Body: io.NopCloser(strings.NewReader(`{"message":{"role":"assistant","content":"OK"},"done":true,"done_reason":"stop"}`))}, nil
	})
	built, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir(), Questioner: testQuestioner, ExternalTools: slot})
	if err != nil {
		t.Fatal(err)
	}
	if slot != nil {
		classifier := approval.ExternalClassifier(allExternal)
		if len(set) == 0 {
			classifier = nil
		}
		if _, err := slot.Install(classifier, set); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := built.Loop.Run(context.Background(), harness.RunRequest{SessionID: "s1", Prompt: "merhaba"}, nil); err != nil {
		t.Fatal(err)
	}
	var req struct {
		Tools json.RawMessage `json:"tools"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatal(err)
	}
	return req.Tools, built
}

func wireNames(t *testing.T, raw []byte) []string {
	t.Helper()
	var list []struct {
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(list))
	for i, f := range list {
		out[i] = f.Function.Name
	}
	return out
}

func hasName(names []string, want string) bool {
	for _, n := range names {
		if n == want {
			return true
		}
	}
	return false
}

// Acceptance 1: no external tool, whatever the mode: the request's tools are
// byte for byte the ones without a slot, and neither ToolSearch nor CallTool.
func TestToolSearchWithoutExternalToolsChangesNothing(t *testing.T) {
	without, _ := toolsOnWire(t, ToolSearchAuto, nil)
	for _, mode := range []ToolSearchMode{ToolSearchAuto, ToolSearchOn, ToolSearchOff} {
		with, built := toolsOnWire(t, mode, []tools.Tool{})
		if !bytes.Equal(without, with) {
			t.Fatalf("%s: an empty slot changed the tools", mode)
		}
		if _, ok := built.Registry.Get(tools.ToolToolSearch); ok {
			t.Fatalf("%s: ToolSearch registered without external tools", mode)
		}
	}
}

// Acceptance 2 and the threshold: auto defers at 10 tools or 12 000
// characters of schemas, on always, off never.
func TestToolSearchThreshold(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode ToolSearchMode
		set  []tools.Tool
		want bool
	}{
		{"auto, 3 small", ToolSearchAuto, externalSet(3, 300), false},
		{"empty mode is auto", "", externalSet(3, 300), false},
		{"on, 3 small", ToolSearchOn, externalSet(3, 300), true},
		{"off, 3 small", ToolSearchOff, externalSet(3, 300), false},
		{"auto, 9 small", ToolSearchAuto, externalSet(9, 300), false},
		{"auto, 10 small", ToolSearchAuto, externalSet(10, 300), true},
		{"auto, 3 large", ToolSearchAuto, externalSet(3, 4100), true},
		{"auto, 3 just under", ToolSearchAuto, externalSet(3, 3900), false},
		{"off, 20 large", ToolSearchOff, externalSet(20, 1500), false},
	} {
		wire, built := toolsOnWire(t, tc.mode, tc.set)
		names := wireNames(t, wire)
		deferred := hasName(names, tools.ToolToolSearch)
		if deferred != tc.want || deferred != hasName(names, tools.ToolCallTool) || deferred == hasName(names, tc.set[0].Name()) {
			t.Errorf("%s: deferred=%v, tools %v", tc.name, deferred, names)
			continue
		}
		if deferred {
			// The deferred tools still dispatch and classify by name.
			if _, ok := built.Registry.Get(tc.set[0].Name()); !ok || !built.Registry.IsDeferred(tc.set[0].Name()) {
				t.Errorf("%s: deferred tool not in the registry", tc.name)
			}
			if req, ask := built.Gate.WouldAsk(tools.Call{Name: tc.set[0].Name(), Input: json.RawMessage(`{}`)}); !ask || !req.External {
				t.Errorf("%s: gate classified the deferred tool as %+v", tc.name, req)
			}
			if names[len(names)-2] != tools.ToolToolSearch || names[len(names)-1] != tools.ToolCallTool {
				t.Errorf("%s: tail %v", tc.name, names[len(names)-2:])
			}
		}
	}
}

// Acceptance 3: twenty tools of about 1.5 KB. The request's tools carry no
// external schema, only ToolSearch and CallTool; the sizes are logged for the
// report.
func TestToolSearchShrinksTheRequest(t *testing.T) {
	set := externalSet(20, 1500)
	direct, _ := toolsOnWire(t, ToolSearchOff, set)
	deferred, _ := toolsOnWire(t, ToolSearchAuto, set)
	base, _ := toolsOnWire(t, ToolSearchAuto, nil)
	for _, tool := range set {
		if bytes.Contains(deferred, []byte(`"description":"`+strings.Repeat("a", 100))) || hasName(wireNames(t, deferred), tool.Name()) {
			t.Fatalf("%s's schema on the wire", tool.Name())
		}
	}
	external := len(direct) - len(base)
	added := len(deferred) - len(base)
	t.Logf("tools JSON: yerleşikler %d, doğrudan %d (dış +%d), ertelemeli %d (ToolSearch+CallTool +%d); dış kısımda düşüş %%%d",
		len(base), len(direct), external, len(deferred), added, 100-100*added/external)
	if added*3 > external {
		t.Fatalf("deferring saved too little: +%d instead of +%d", added, external)
	}
}

// Acceptance 9: two turns of the same chat send the same tools, byte for
// byte, whatever order the servers listed the tools in.
func TestToolSearchListIsStableAcrossTurns(t *testing.T) {
	set := externalSet(20, 1500)
	reversed := make([]tools.Tool, len(set))
	for i, tool := range set {
		reversed[len(set)-1-i] = tool
	}
	first, _ := toolsOnWire(t, ToolSearchAuto, set)
	second, _ := toolsOnWire(t, ToolSearchAuto, set)
	shuffled, _ := toolsOnWire(t, ToolSearchAuto, reversed)
	if !bytes.Equal(first, second) || !bytes.Equal(first, shuffled) {
		t.Fatal("the deferred tool list changed between turns")
	}
}

func ptr(b bool) *bool { return &b }

// H2.9d fix 1, item 1: a chat's defer decision is made once and kept. The
// first turn with external tools decides by the auto rule and says so
// (Decision's fresh); later turns, whatever the tool set has become, get the
// recorded shape. The gateway's -tool-search on|off overrides it and records
// nothing.
func TestToolSearchDecisionIsKeptAcrossTurns(t *testing.T) {
	// Nine tools: direct, recorded. Twelve tools the next turn: still direct.
	first := &ExternalTools{}
	wire1, _ := toolsOnWireSlot(t, first, externalSet(9, 300))
	if deferred, fresh := first.Decision(); deferred || !fresh {
		t.Fatalf("first turn: deferred=%v fresh=%v", deferred, fresh)
	}
	second := &ExternalTools{Prior: ptr(false)}
	wire2, _ := toolsOnWireSlot(t, second, externalSet(12, 300))
	if deferred, fresh := second.Decision(); deferred || fresh {
		t.Fatalf("second turn: deferred=%v fresh=%v", deferred, fresh)
	}
	names1, names2 := wireNames(t, wire1), wireNames(t, wire2)
	if hasName(names2, tools.ToolToolSearch) || hasName(names2, tools.ToolCallTool) {
		t.Fatalf("12 tools after a direct decision went behind ToolSearch: %v", names2)
	}
	for _, name := range names1 {
		if !hasName(names2, name) {
			t.Fatalf("%s left the list between turns", name)
		}
	}
	// The other way: ten tools decided deferred, then three (below the
	// threshold): deferred still, the catalog just shorter.
	wire3, built3 := toolsOnWireSlot(t, &ExternalTools{Prior: ptr(true)}, externalSet(3, 300))
	names3 := wireNames(t, wire3)
	if !hasName(names3, tools.ToolToolSearch) || !hasName(names3, tools.ToolCallTool) || hasName(names3, externalSet(3, 300)[0].Name()) {
		t.Fatalf("3 tools after a deferred decision: %v", names3)
	}
	if !built3.Registry.IsDeferred(externalSet(3, 300)[0].Name()) {
		t.Fatal("the tool is not deferred")
	}

	// A fresh decision by the auto rule: twelve tools defer, and say fresh.
	fresh := &ExternalTools{}
	toolsOnWireSlot(t, fresh, externalSet(12, 300))
	if deferred, isFresh := fresh.Decision(); !deferred || !isFresh {
		t.Fatalf("12 tools: deferred=%v fresh=%v", deferred, isFresh)
	}
	// No tool, nothing to decide: nothing to record.
	empty := &ExternalTools{}
	toolsOnWireSlot(t, empty, []tools.Tool{})
	if deferred, isFresh := empty.Decision(); deferred || isFresh {
		t.Fatalf("no tools: deferred=%v fresh=%v", deferred, isFresh)
	}
}

// The flag forces the shape whatever was recorded, and a forced shape is not
// recorded.
func TestToolSearchFlagOverridesTheRecordedDecision(t *testing.T) {
	forcedOn := &ExternalTools{ToolSearch: ToolSearchOn, Prior: ptr(false)}
	wire, _ := toolsOnWireSlot(t, forcedOn, externalSet(3, 300))
	if !hasName(wireNames(t, wire), tools.ToolToolSearch) {
		t.Fatal("-tool-search on did not override a direct decision")
	}
	if deferred, fresh := forcedOn.Decision(); !deferred || fresh {
		t.Fatalf("on: deferred=%v fresh=%v", deferred, fresh)
	}
	forcedOff := &ExternalTools{ToolSearch: ToolSearchOff, Prior: ptr(true)}
	wire, _ = toolsOnWireSlot(t, forcedOff, externalSet(20, 1500))
	if hasName(wireNames(t, wire), tools.ToolToolSearch) {
		t.Fatal("-tool-search off did not override a deferred decision")
	}
	if deferred, fresh := forcedOff.Decision(); deferred || fresh {
		t.Fatalf("off: deferred=%v fresh=%v", deferred, fresh)
	}
	// Forced with nothing recorded: forced, not recorded.
	onFresh := &ExternalTools{ToolSearch: ToolSearchOn}
	toolsOnWireSlot(t, onFresh, externalSet(3, 300))
	if deferred, fresh := onFresh.Decision(); !deferred || fresh {
		t.Fatalf("on, nothing recorded: deferred=%v fresh=%v", deferred, fresh)
	}
}

// Deferred by the record and no external tool left (the server is gone): the
// two proxy tools stay on the list, with an empty catalog said openly, so the
// list does not change shape and the cached prefix is not broken.
func TestToolSearchStaysOnTheListWithoutExternalTools(t *testing.T) {
	for name, set := range map[string][]tools.Tool{"no tools": {}, "tools all skipped": {sizedExternal{name: tools.ToolToolSearch, connector: "x", size: 300}}} {
		slot := &ExternalTools{Prior: ptr(true)}
		wire, built := toolsOnWireSlot(t, slot, set)
		names := wireNames(t, wire)
		if names[len(names)-2] != tools.ToolToolSearch || names[len(names)-1] != tools.ToolCallTool {
			t.Fatalf("%s: tail %v", name, names[len(names)-2:])
		}
		search, ok := built.Registry.Get(tools.ToolToolSearch)
		if !ok || !strings.Contains(search.Schema().Description, "şu an ertelenmiş araç yok") {
			t.Fatalf("%s: description %q", name, search.Schema().Description)
		}
		if deferred, fresh := slot.Decision(); !deferred || fresh {
			t.Fatalf("%s: deferred=%v fresh=%v", name, deferred, fresh)
		}
	}
	// A recorded "direct" and no tool: nothing on the list, as before.
	wire, _ := toolsOnWireSlot(t, &ExternalTools{Prior: ptr(false)}, []tools.Tool{})
	if hasName(wireNames(t, wire), tools.ToolToolSearch) {
		t.Fatal("a direct decision put ToolSearch on the list")
	}
}

func TestParseToolSearchMode(t *testing.T) {
	for in, want := range map[string]ToolSearchMode{"": ToolSearchAuto, "auto": ToolSearchAuto, "on": ToolSearchOn, "off": ToolSearchOff} {
		if got, err := ParseToolSearchMode(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	if _, err := ParseToolSearchMode("yes"); err == nil {
		t.Error("unknown mode accepted")
	}
}
