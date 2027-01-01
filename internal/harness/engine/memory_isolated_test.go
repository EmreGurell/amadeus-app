package engine

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/harness/memory"
	"amadeus/internal/harness/tools"
)

// H4.1c: the agent record's memory policy reaches the session's memory view
// in the engine, from the agent id alone - no caller sets a flag.
//   - memory.isolated: the shared layer (MEMORY and USER) is out of the
//     block, the tool's enums and the store's reach.
//   - memory.write_policy none: the Memory tool reads only; a writing action
//     is refused by the tool without asking anyone.

const (
	sharedSecret = "ORTAK-SIR-42"
	userSecret   = "KULLANICI-SIR-42"
)

// isolationDeps is layeredDeps with the layers filled and two more agents:
// "iso" (memory.isolated) and "salt" (memory.write_policy none).
func isolationDeps(t *testing.T) (*Deps, *memory.Store) {
	t.Helper()
	d, mem := layeredDeps(t)
	for _, a := range []agents.Agent{
		{ID: "iso", Name: "iso", Brand: "ollama", Engine: agents.EngineNative, Memory: agents.Memory{Isolated: true}},
		{ID: "salt", Name: "salt", Brand: "ollama", Engine: agents.EngineNative, Memory: agents.Memory{WritePolicy: agents.MemoryWritePolicyNone}},
		{ID: "oneri", Name: "oneri", Brand: "ollama", Engine: agents.EngineNative, Memory: agents.Memory{WritePolicy: agents.MemoryWritePolicyPropose}},
	} {
		if err := d.Agents.Add(a); err != nil {
			t.Fatal(err)
		}
	}
	if err := mem.Write(memory.FileMemory, sharedSecret); err != nil {
		t.Fatal(err)
	}
	if err := mem.Write(memory.FileUser, userSecret); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"iso", "hera"} {
		sc, _ := memory.AgentScope(id)
		if err := mem.WriteScope(sc, memory.FileMemory, id+"-AJAN-NOTU"); err != nil {
			t.Fatal(err)
		}
	}
	p7, _ := memory.ProjectScope(7)
	if err := mem.WriteScope(p7, memory.FileMemory, "PROJE-YEDI-NOTU"); err != nil {
		t.Fatal(err)
	}
	return d, mem
}

func fileEnum(t *testing.T, reg *tools.Registry) []string {
	t.Helper()
	return schemaEnum(t, reg, "file")
}

func actionEnum(t *testing.T, reg *tools.Registry) []string {
	t.Helper()
	return schemaEnum(t, reg, "action")
}

func schemaEnum(t *testing.T, reg *tools.Registry, prop string) []string {
	t.Helper()
	var s struct {
		Properties map[string]struct {
			Enum []string `json:"enum"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(memoryTool(t, reg).Schema().Parameters, &s); err != nil {
		t.Fatal(err)
	}
	return s.Properties[prop].Enum
}

func runMemory(reg *tools.Registry, input string) tools.Result {
	tool, _ := reg.Get(tools.ToolMemory)
	return tool.Execute(context.Background(), json.RawMessage(input))
}

// Kabul 1: an agent whose record says isolated - the request carries no flag.
func TestIsolatedAgentRecordHidesTheSharedLayer(t *testing.T) {
	d, _ := isolationDeps(t)
	reqs := captureOllama(t)

	req := Request{SessionID: "iso-1", AgentID: "iso", ChatProjectID: 7, WorkDir: t.TempDir()}
	if req.MemoryIsolated {
		t.Fatal("test must not set the flag itself")
	}
	buildAndRun(t, d, req, "merhaba", nil)
	system := (*reqs)[len(*reqs)-1].system()
	for _, not := range []string{sharedSecret, userSecret, "hera-AJAN-NOTU"} {
		if strings.Contains(system, not) {
			t.Fatalf("isolated agent's system prompt has %q:\n%s", not, system)
		}
	}
	for _, want := range []string{"iso-AJAN-NOTU", "PROJE-YEDI-NOTU"} {
		if !strings.Contains(system, want) {
			t.Fatalf("isolated agent's system prompt lacks %q:\n%s", want, system)
		}
	}

	built, err := d.Build(req)
	if err != nil {
		t.Fatal(err)
	}
	bridge, err := d.BuildBridge(req)
	if err != nil {
		t.Fatal(err)
	}
	for name, reg := range map[string]*tools.Registry{"Build": built.Registry, "BuildBridge": bridge.Registry} {
		if got := scopeEnum(t, reg); !reflect.DeepEqual(got, []string{"project", "agent"}) {
			t.Fatalf("%s scope enum = %v, want [project agent]", name, got)
		}
		if got := fileEnum(t, reg); !reflect.DeepEqual(got, []string{"MEMORY", "ARCHIVE"}) {
			t.Fatalf("%s file enum = %v, want [MEMORY ARCHIVE]", name, got)
		}
		if desc := memoryTool(t, reg).Schema().Description; strings.Contains(desc, "shared") {
			t.Fatalf("%s description names shared:\n%s", name, desc)
		}
	}
}

// Kabul 2: an agent that is not isolated is what it was.
func TestAgentNotIsolatedKeepsTheSharedLayer(t *testing.T) {
	d, _ := isolationDeps(t)
	reqs := captureOllama(t)

	req := Request{SessionID: "hera-1", AgentID: "hera", ChatProjectID: 7, WorkDir: t.TempDir()}
	buildAndRun(t, d, req, "merhaba", nil)
	system := (*reqs)[len(*reqs)-1].system()
	for _, want := range []string{sharedSecret, userSecret, "hera-AJAN-NOTU", "PROJE-YEDI-NOTU"} {
		if !strings.Contains(system, want) {
			t.Fatalf("system prompt lacks %q:\n%s", want, system)
		}
	}
	bridge, err := d.BuildBridge(req)
	if err != nil {
		t.Fatal(err)
	}
	if got := scopeEnum(t, bridge.Registry); !reflect.DeepEqual(got, []string{"shared", "project", "agent"}) {
		t.Fatalf("scope enum = %v", got)
	}
	if got := actionEnum(t, bridge.Registry); !reflect.DeepEqual(got, []string{"read", "search", "add", "replace", "remove", "write"}) {
		t.Fatalf("action enum = %v", got)
	}
}

// Kabul 4: isolation turned on for an agent with a running session. The next
// turn re-pins the block (the view's identity changed); the shared text is
// neither in the system prompt nor in any message of that request.
func TestTurningIsolationOnRepinsTheRunningSession(t *testing.T) {
	d, _ := isolationDeps(t)
	reqs := captureOllama(t)
	wd := t.TempDir()
	req := Request{SessionID: "hera-run", AgentID: "hera", WorkDir: wd}

	msgs := buildAndRun(t, d, req, "bir", nil)
	first := (*reqs)[len(*reqs)-1]
	if !strings.Contains(first.system(), sharedSecret) {
		t.Fatalf("first turn system lacks the shared text:\n%s", first.system())
	}

	hera, _ := d.Agents.Resolve("hera")
	hera.Memory.Isolated = true
	if err := d.Agents.Update("hera", hera); err != nil {
		t.Fatal(err)
	}
	msgs = buildAndRun(t, d, req, "iki", msgs)
	second := (*reqs)[len(*reqs)-1]
	for i, m := range second {
		if strings.Contains(m.Content, sharedSecret) || strings.Contains(m.Content, userSecret) {
			t.Fatalf("after isolation, request message %d (%s) has the shared text:\n%s", i, m.Role, m.Content)
		}
	}
	if !strings.Contains(second.system(), "hera-AJAN-NOTU") {
		t.Fatalf("re-pinned block lost the agent layer:\n%s", second.system())
	}
	if msgs[0].Memory == nil || !msgs[0].Memory.Pinned || msgs[0].Memory.View != (memory.View{AgentID: "hera", Isolated: true}).ID() {
		t.Fatalf("pin after isolation = %+v", msgs[0].Memory)
	}

	// The third turn keeps the new block byte for byte.
	buildAndRun(t, d, req, "üç", msgs)
	third := (*reqs)[len(*reqs)-1]
	if third.system() != second.system() {
		t.Fatalf("third turn's system prompt moved:\n%s\n---\n%s", second.system(), third.system())
	}
}

// Bridge: a CLI session opened before isolation keeps the old schema with
// "shared" in it; a call naming shared is refused by the tool bound to the
// new view, reading and writing alike, and nothing reaches the shared files.
func TestBridgeCallNamingSharedIsRefusedForAnIsolatedAgent(t *testing.T) {
	d, mem := isolationDeps(t)
	bridge, err := d.BuildBridge(Request{SessionID: "iso-cli", AgentID: "iso", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{
		`{"action":"read","scope":"shared"}`,
		`{"action":"read","scope":"shared","file":"USER"}`,
		`{"action":"add","scope":"shared","content":"sızıntı"}`,
		`{"action":"write","scope":"shared","file":"USER","content":"sızıntı"}`,
	} {
		res := runMemory(bridge.Registry, input)
		if !res.IsError {
			t.Fatalf("%s accepted: %s", input, res.Output)
		}
		if strings.Contains(res.Output, sharedSecret) || strings.Contains(res.Output, userSecret) {
			t.Fatalf("%s leaked the shared text: %s", input, res.Output)
		}
	}
	// A read naming no layer shows only the agent's own.
	res := runMemory(bridge.Registry, `{"action":"read"}`)
	if res.IsError || strings.Contains(res.Output, sharedSecret) || strings.Contains(res.Output, userSecret) || !strings.Contains(res.Output, "iso-AJAN-NOTU") {
		t.Fatalf("read without scope: %v %s", res.IsError, res.Output)
	}
	if got, _ := mem.Read(memory.FileMemory); got != sharedSecret {
		t.Fatalf("shared MEMORY = %q", got)
	}
	if got, _ := mem.Read(memory.FileUser); got != userSecret {
		t.Fatalf("shared USER = %q", got)
	}
}

// The raw MCP endpoint's view is the shared layer alone; an agent it claims
// to be that is isolated gets no layer at all, so no Memory tool.
func TestSharedOnlyViewOfAnIsolatedAgentHasNoMemoryTool(t *testing.T) {
	d, _ := isolationDeps(t)
	bridge, err := d.BuildBridge(Request{SessionID: "mcp", AgentID: "iso", WorkDir: t.TempDir(), MemorySharedOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := bridge.Registry.Get(tools.ToolMemory); ok {
		t.Fatal("isolated agent got a shared-only Memory tool")
	}
	bridge, err = d.BuildBridge(Request{SessionID: "mcp", AgentID: "hera", WorkDir: t.TempDir(), MemorySharedOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := scopeEnum(t, bridge.Registry); !reflect.DeepEqual(got, []string{"shared"}) {
		t.Fatalf("hera over /v1/mcp scope enum = %v", got)
	}
}

// An agent id with no record (deleted, cold cache) keeps today's view: the
// engine cannot know it was isolated. Recorded in the H4.1c report.
func TestAgentWithoutARecordKeepsTodaysView(t *testing.T) {
	d, _ := isolationDeps(t)
	bridge, err := d.BuildBridge(Request{SessionID: "ghost", AgentID: "silinmis", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if got := scopeEnum(t, bridge.Registry); !reflect.DeepEqual(got, []string{"shared", "agent"}) {
		t.Fatalf("scope enum = %v", got)
	}
}

// The request flag can only add isolation; the record can never take back a
// flag the caller set.
func TestRequestFlagAndRecordOnlyAddIsolation(t *testing.T) {
	d, _ := isolationDeps(t)
	bridge, err := d.BuildBridge(Request{SessionID: "h", AgentID: "hera", WorkDir: t.TempDir(), MemoryIsolated: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := scopeEnum(t, bridge.Registry); !reflect.DeepEqual(got, []string{"agent"}) {
		t.Fatalf("scope enum = %v", got)
	}
}

// Kabul 7: write_policy none. The schema offers read alone, every writing
// action is refused by the tool with a plain error, the gate does not ask,
// and nothing is written. Native and bridge alike.
func TestWritePolicyNoneMakesMemoryReadOnly(t *testing.T) {
	d, mem := isolationDeps(t)
	req := Request{SessionID: "salt-1", AgentID: "salt", ChatProjectID: 7, WorkDir: t.TempDir()}
	built, err := d.Build(req)
	if err != nil {
		t.Fatal(err)
	}
	bridge, err := d.BuildBridge(req)
	if err != nil {
		t.Fatal(err)
	}
	type session struct {
		reg  *tools.Registry
		gate interface {
			Check(context.Context, string, tools.Call) (bool, tools.Result)
		}
	}
	for name, s := range map[string]session{
		"Build":       {built.Registry, built.Gate},
		"BuildBridge": {bridge.Registry, bridge.Gate},
	} {
		if got := actionEnum(t, s.reg); !reflect.DeepEqual(got, []string{"read", "search"}) {
			t.Fatalf("%s action enum = %v, want [read search]", name, got)
		}
		if got := scopeEnum(t, s.reg); !reflect.DeepEqual(got, []string{"shared", "project", "agent"}) {
			t.Fatalf("%s scope enum = %v (reading keeps every layer)", name, got)
		}
		var props struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		_ = json.Unmarshal(memoryTool(t, s.reg).Schema().Parameters, &props)
		for _, gone := range []string{"content", "old_text", "new_text"} {
			if _, ok := props.Properties[gone]; ok {
				t.Fatalf("%s read-only schema still has %s", name, gone)
			}
		}

		for _, input := range []string{
			`{"action":"add","scope":"agent","content":"yeni"}`,
			`{"action":"write","scope":"shared","content":""}`,
			`{"action":"replace","scope":"project","old_text":"PROJE","new_text":"X"}`,
			`{"action":"remove","scope":"agent","old_text":"salt"}`,
			`{"action":"add","content":"scope yok"}`,
		} {
			call := tools.Call{ID: "m", Name: tools.ToolMemory, Input: json.RawMessage(input)}
			// The gate must not ask: a broker with nobody answering would
			// block until the deadline, and the call would come back denied.
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			allowed, denied := s.gate.Check(ctx, req.SessionID, call)
			cancel()
			if !allowed {
				t.Fatalf("%s gate did not let %s through to the tool's refusal: %s", name, input, denied.Output)
			}
			res := runMemory(s.reg, input)
			if !res.IsError || !strings.Contains(res.Output, "none") {
				t.Fatalf("%s %s: error=%v %s", name, input, res.IsError, res.Output)
			}
		}
		if res := runMemory(s.reg, `{"action":"read","scope":"project"}`); res.IsError || !strings.Contains(res.Output, "PROJE-YEDI-NOTU") {
			t.Fatalf("%s read: %v %s", name, res.IsError, res.Output)
		}
	}
	if got, _ := mem.Read(memory.FileMemory); got != sharedSecret {
		t.Fatalf("shared MEMORY = %q", got)
	}
	p7, _ := memory.ProjectScope(7)
	if got, _ := mem.ReadScope(p7, memory.FileMemory); got != "PROJE-YEDI-NOTU" {
		t.Fatalf("project MEMORY = %q", got)
	}
	salt, _ := memory.AgentScope("salt")
	if got, _ := mem.ReadScope(salt, memory.FileMemory); got != "" {
		t.Fatalf("salt's agent layer = %q", got)
	}
}

// write_policy propose (and direct, and unset) writes as before: propose
// gets its meaning in H4.2.
func TestWritePolicyProposeStillWrites(t *testing.T) {
	d, mem := isolationDeps(t)
	bridge, err := d.BuildBridge(Request{SessionID: "o", AgentID: "oneri", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if got := actionEnum(t, bridge.Registry); !reflect.DeepEqual(got, []string{"read", "search", "add", "replace", "remove", "write"}) {
		t.Fatalf("action enum = %v", got)
	}
	if res := runMemory(bridge.Registry, `{"action":"add","scope":"agent","content":"öneri notu"}`); res.IsError {
		t.Fatalf("add: %s", res.Output)
	}
	sc, _ := memory.AgentScope("oneri")
	if got, _ := mem.ReadScope(sc, memory.FileMemory); !strings.Contains(got, "öneri notu") {
		t.Fatalf("oneri layer = %q", got)
	}
}

// Turning write_policy to none does not re-pin a running session: what the
// block shows does not depend on it.
func TestWritePolicyDoesNotMoveTheView(t *testing.T) {
	if (memory.View{AgentID: "a", ReadOnly: true}).ID() != (memory.View{AgentID: "a"}).ID() {
		t.Fatal("ReadOnly changed the view identity")
	}
}
