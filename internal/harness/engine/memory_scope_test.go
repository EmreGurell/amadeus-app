package engine

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"amadeus/internal/harness/memory"
	"amadeus/internal/harness/tools"
)

// H4.1b: the Memory tool bound to the session's view, in Build and in
// BuildBridge alike.

func memoryTool(t *testing.T, reg *tools.Registry) tools.Tool {
	t.Helper()
	tool, ok := reg.Get(tools.ToolMemory)
	if !ok {
		t.Fatal("registry has no Memory tool")
	}
	return tool
}

func scopeEnum(t *testing.T, reg *tools.Registry) []string {
	t.Helper()
	var s struct {
		Properties map[string]struct {
			Enum []string `json:"enum"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(memoryTool(t, reg).Schema().Parameters, &s); err != nil {
		t.Fatal(err)
	}
	return s.Properties["scope"].Enum
}

func execMemory(t *testing.T, reg *tools.Registry, input string) tools.Result {
	t.Helper()
	res := memoryTool(t, reg).Execute(context.Background(), json.RawMessage(input))
	if res.IsError {
		t.Fatalf("Memory %s: %s", input, res.Output)
	}
	return res
}

// Kabul 1: shared reaches the other agent's new session; agent only the
// writer's own; project only the same project.
func TestMemoryScopesReachTheRightSessions(t *testing.T) {
	d, _ := layeredDeps(t)
	reqs := captureOllama(t)
	newSystem := func(req Request) string {
		req.WorkDir = t.TempDir()
		buildAndRun(t, d, req, "merhaba", nil)
		return (*reqs)[len(*reqs)-1].system()
	}

	built, err := d.Build(Request{SessionID: "a-1", AgentID: "hera", ChatProjectID: 7, WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	execMemory(t, built.Registry, `{"action":"add","scope":"shared","content":"ortak: Postgres"}`)
	execMemory(t, built.Registry, `{"action":"add","scope":"agent","content":"hera: kendi notu"}`)
	execMemory(t, built.Registry, `{"action":"add","scope":"project","content":"proje yedi: kural"}`)

	zeus := newSystem(Request{SessionID: "b-1", AgentID: "zeus", ChatProjectID: 8})
	if !strings.Contains(zeus, "ortak: Postgres") || strings.Contains(zeus, "hera: kendi notu") || strings.Contains(zeus, "proje yedi") {
		t.Fatalf("zeus (project 8) system:\n%s", zeus)
	}
	hera := newSystem(Request{SessionID: "a-2", AgentID: "hera"})
	if !strings.Contains(hera, "hera: kendi notu") || strings.Contains(hera, "proje yedi") {
		t.Fatalf("hera's new session system:\n%s", hera)
	}
	zeus7 := newSystem(Request{SessionID: "b-2", AgentID: "zeus", ChatProjectID: 7})
	if !strings.Contains(zeus7, "proje yedi: kural") || strings.Contains(zeus7, "hera: kendi notu") {
		t.Fatalf("zeus (project 7) system:\n%s", zeus7)
	}
}

// Kabul 2: the enum per session kind, the same in Build and BuildBridge.
func TestMemoryEnumPerSession(t *testing.T) {
	d, _ := layeredDeps(t)
	cases := []struct {
		req  Request
		want []string
	}{
		{Request{SessionID: "1", AgentID: "hera", ChatProjectID: 3}, []string{"shared", "project", "agent"}},
		{Request{SessionID: "2", AgentID: "hera"}, []string{"shared", "agent"}},
		{Request{SessionID: "3", AgentID: "brand:claude", ChatProjectID: 3}, []string{"shared", "project"}},
		{Request{SessionID: "4"}, []string{"shared"}},
		{Request{SessionID: "5", AgentID: "hera", MemoryIsolated: true}, []string{"agent"}},
		// Sessionless (raw /v1/mcp, mcp-serve): the shared layer alone, even
		// with an agent id the client sent itself.
		{Request{SessionID: "6", AgentID: "hera", ChatProjectID: 3, MemorySharedOnly: true}, []string{"shared"}},
	}
	for _, tc := range cases {
		tc.req.WorkDir = t.TempDir()
		bridge, err := d.BuildBridge(tc.req)
		if err != nil {
			t.Fatal(err)
		}
		if got := scopeEnum(t, bridge.Registry); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("bridge %+v enum = %v, want %v", tc.req, got, tc.want)
		}
	}
	for _, tc := range cases[:2] {
		tc.req.WorkDir = t.TempDir()
		built, err := d.Build(tc.req)
		if err != nil {
			t.Fatal(err)
		}
		if got := scopeEnum(t, built.Registry); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("build %+v enum = %v, want %v", tc.req, got, tc.want)
		}
	}
}

// Plan mode keeps no Memory tool, bridge or native.
func TestPlanModeHasNoScopedMemory(t *testing.T) {
	d, _ := layeredDeps(t)
	bridge, err := d.BuildBridge(Request{SessionID: "p", AgentID: "hera", ChatProjectID: 3, WorkDir: t.TempDir(), PlanMode: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := bridge.Registry.Get(tools.ToolMemory); ok {
		t.Fatal("plan mode bridge has Memory")
	}
}

// Bridge: an old CLI session's call without a scope goes to the agent's
// layer, and the bridge gate signs it as that layer.
func TestBridgeWriteWithoutScopeGoesToTheAgentLayer(t *testing.T) {
	d, mem := layeredDeps(t)
	bridge, err := d.BuildBridge(Request{SessionID: "cli", AgentID: "zeus", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	const in = `{"action":"write","file":"MEMORY","content":"eski biçim"}`
	req, _ := bridge.Gate.WouldAsk(tools.Call{Name: tools.ToolMemory, Input: json.RawMessage(in)})
	if len(req.Signatures) != 1 || req.Signatures[0] != "Memory:write:agent:MEMORY" {
		t.Fatalf("bridge gate signature = %v", req.Signatures)
	}
	execMemory(t, bridge.Registry, in)
	zeus, _ := memory.AgentScope("zeus")
	if got, _ := mem.ReadScope(zeus, memory.FileMemory); got != "eski biçim" {
		t.Fatalf("zeus layer = %q", got)
	}
	if got, _ := mem.Read(memory.FileMemory); got != "" {
		t.Fatalf("shared layer = %q", got)
	}
}

// Bridge writes to the agent and project layers reach the same agent's
// running native session as updates on its next turn.
func TestBridgeAgentAndProjectWritesReachANativeSession(t *testing.T) {
	d, _ := layeredDeps(t)
	reqs := captureOllama(t)
	native := Request{SessionID: "native-1", AgentID: "hera", ChatProjectID: 5, WorkDir: t.TempDir()}
	msgs := buildAndRun(t, d, native, "bir", nil)

	bridge, err := d.BuildBridge(Request{SessionID: "cli-1", AgentID: "hera", ChatProjectID: 5, WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	execMemory(t, bridge.Registry, `{"action":"add","scope":"agent","content":"köprüden ajan notu"}`)
	execMemory(t, bridge.Registry, `{"action":"add","scope":"project","content":"köprüden proje notu"}`)

	buildAndRun(t, d, native, "iki", msgs)
	first, second := (*reqs)[0], (*reqs)[1]
	if first.system() != second.system() {
		t.Fatal("native system prompt moved")
	}
	note := second.last()
	for _, want := range []string{`katman="ajan"`, "köprüden ajan notu", `katman="proje"`, "köprüden proje notu"} {
		if !strings.Contains(note, want) {
			t.Fatalf("native turn lacks %q: %q", want, note)
		}
	}
}
