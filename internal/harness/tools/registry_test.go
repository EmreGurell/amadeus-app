package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"amadeus/internal/harness/room"
)

// fakeTool records what it was called with, so dispatch behavior can be
// asserted without depending on any real tool's semantics.
type fakeTool struct {
	name     string
	gotInput string
	result   Result
}

func (f *fakeTool) Name() string { return f.name }

func (f *fakeTool) Schema() Schema {
	return Schema{
		Name:        f.name,
		Description: "test aracı",
		Parameters:  json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
	}
}

func (f *fakeTool) Execute(_ context.Context, input json.RawMessage) Result {
	f.gotInput = string(input)
	return f.result
}

func TestRegistryRegistersAndResolves(t *testing.T) {
	r := NewRegistry()
	a := &fakeTool{name: "Read", result: Ok("içerik")}
	r.Register(a)

	if r.Len() != 1 {
		t.Fatalf("Len = %d, want 1", r.Len())
	}
	got, ok := r.Get("Read")
	if !ok || got != a {
		t.Fatalf("Get(Read) = %v, %v", got, ok)
	}
	if _, ok := r.Get("yok"); ok {
		t.Fatal("Get(unknown) reported ok")
	}
}

// TestRegistrySchemasKeepRegistrationOrder guards a real cost, not a
// cosmetic one: a reshuffled tool list changes the prompt prefix on every
// request and defeats the providers' prefix caching.
func TestRegistrySchemasKeepRegistrationOrder(t *testing.T) {
	r := NewRegistry()
	want := []string{"Read", "Write", "Edit", "Bash", "Grep", "Glob"}
	for _, n := range want {
		r.Register(&fakeTool{name: n})
	}

	for i := 0; i < 20; i++ {
		schemas := r.Schemas()
		if len(schemas) != len(want) {
			t.Fatalf("Schemas() len = %d, want %d", len(schemas), len(want))
		}
		for j, s := range schemas {
			if s.Name != want[j] {
				t.Fatalf("Schemas()[%d] = %q, want %q (order must be stable)", j, s.Name, want[j])
			}
		}
		if names := r.Names(); len(names) != len(want) || names[0] != want[0] {
			t.Fatalf("Names() = %v, want %v", names, want)
		}
	}
}

func TestRegistryPanicsOnDuplicateAndEmptyName(t *testing.T) {
	t.Run("duplicate", func(t *testing.T) {
		defer func() {
			if recover() == nil {
				t.Fatal("Register(duplicate) did not panic")
			}
		}()
		r := NewRegistry()
		r.Register(&fakeTool{name: "Bash"})
		r.Register(&fakeTool{name: "Bash"})
	})

	t.Run("empty", func(t *testing.T) {
		defer func() {
			if recover() == nil {
				t.Fatal("Register(empty name) did not panic")
			}
		}()
		NewRegistry().Register(&fakeTool{name: ""})
	})
}

func TestDispatchRunsTheNamedTool(t *testing.T) {
	r := NewRegistry()
	target := &fakeTool{name: "Grep", result: Ok("3 eşleşme")}
	other := &fakeTool{name: "Glob", result: Ok("olmamalı")}
	r.Register(target)
	r.Register(other)

	res := r.Dispatch(context.Background(), Call{
		ID:    "call_1",
		Name:  "Grep",
		Input: json.RawMessage(`{"pattern":"router"}`),
	})

	if res.IsError || res.Output != "3 eşleşme" {
		t.Fatalf("Dispatch = %+v, want the tool's own result", res)
	}
	if target.gotInput != `{"pattern":"router"}` {
		t.Fatalf("tool received %q, want the raw input verbatim", target.gotInput)
	}
	if other.gotInput != "" {
		t.Fatal("Dispatch ran a tool it was not asked for")
	}
}

// TestDispatchUnknownToolIsRecoverable: models invent tool names. That has to
// be a turn the loop survives, with a message naming the real tools - not a Go
// error that kills the session.
func TestDispatchUnknownToolIsRecoverable(t *testing.T) {
	r := NewRegistry()
	r.Register(&fakeTool{name: "Bash"})
	r.Register(&fakeTool{name: "Read"})

	res := r.Dispatch(context.Background(), Call{Name: "run_shell"})

	if !res.IsError {
		t.Fatal("Dispatch(unknown) = success, want an error Result")
	}
	if !strings.HasPrefix(res.Output, ClassInvalidInput+":") {
		t.Fatalf("Output = %q, want it to start with %q", res.Output, ClassInvalidInput)
	}
	for _, name := range []string{"Bash", "Read"} {
		if !strings.Contains(res.Output, name) {
			t.Fatalf("Output = %q, want it to list the available tool %q", res.Output, name)
		}
	}
}

// TestDispatchNormalizesEmptyInput keeps every tool's unmarshal path free of
// an empty-input special case: a provider sending nothing and one sending {}
// are the same thing.
func TestDispatchNormalizesEmptyInput(t *testing.T) {
	r := NewRegistry()
	tool := &fakeTool{name: "Glob", result: Ok("ok")}
	r.Register(tool)

	r.Dispatch(context.Background(), Call{Name: "Glob"})

	if tool.gotInput != "{}" {
		t.Fatalf("tool received %q for empty input, want %q", tool.gotInput, "{}")
	}
}

func TestNewCoreRegistryHoldsTheSixCoreTools(t *testing.T) {
	w, _ := newTestWorkdir(t)

	r := NewCoreRegistry(w)

	// Six core tools plus ReadMediaFile, which sits right after Read (H2.9a).
	want := []string{"Read", "ReadMediaFile", "Grep", "Glob", "Edit", "Write", "Bash"}
	if got := r.Names(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("Names() = %v, want %v", got, want)
	}
	for _, name := range want {
		if _, ok := r.Get(name); !ok {
			t.Fatalf("core registry is missing %q", name)
		}
	}
}

func TestNewFullRegistryAddsMemoryAndWebTools(t *testing.T) {
	w, _ := newTestWorkdir(t)
	memTool, store := newMemoryTool(t)
	_ = memTool

	r := NewFullRegistry(w, sharedMemory(store), &fakeRecaller{}, nil)

	want := []string{"Read", "ReadMediaFile", "Grep", "Glob", "Edit", "Write", "Bash", "WebFetch", "TodoWrite", "Recall", "Memory"}
	got := r.Names()
	if len(got) != len(want) {
		t.Fatalf("Names() = %v, want %d tools", got, len(want))
	}
	for i, name := range want {
		if got[i] != name {
			t.Fatalf("Names()[%d] = %q, want %q", i, got[i], name)
		}
		if _, ok := r.Get(name); !ok {
			t.Fatalf("full registry is missing %q", name)
		}
	}
}

// TestNewFullRegistryOmitsUnconfiguredMemory: a model handed a tool that fails
// on every call wastes turns discovering it is broken. Better not to offer it.
func TestNewFullRegistryOmitsUnconfiguredMemory(t *testing.T) {
	w, _ := newTestWorkdir(t)

	r := NewFullRegistry(w, nil, nil, nil)

	if _, ok := r.Get("Recall"); ok {
		t.Fatal("recall offered with no recaller configured")
	}
	if _, ok := r.Get("Memory"); ok {
		t.Fatal("memory offered with no store configured")
	}
	if _, ok := r.Get("WebFetch"); !ok {
		t.Fatal("WebFetch needs no configuration and should always be present")
	}
	if _, ok := r.Get("TodoWrite"); !ok {
		t.Fatal("TodoWrite should always be present")
	}
	if r.Len() != 9 {
		t.Fatalf("Len = %d, want 9 (six core + ReadMediaFile + WebFetch + TodoWrite)", r.Len())
	}
}

// TestNewFullRegistryAddsRoomToolsOnlyWhenConfigured mirrors
// TestNewFullRegistryOmitsUnconfiguredMemory for Amadeus#21's room tools -
// same "missing dependency degrades one capability" contract.
func TestNewFullRegistryAddsRoomToolsOnlyWhenConfigured(t *testing.T) {
	w, _ := newTestWorkdir(t)

	without := NewFullRegistry(w, nil, nil, nil)
	for _, name := range []string{"InviteAgent", "SendMessage", "LeaveRoom", "CloseRoom"} {
		if _, ok := without.Get(name); ok {
			t.Fatalf("%q offered with no RoomConfig", name)
		}
	}

	store, err := room.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	with := NewFullRegistry(w, nil, nil, &RoomConfig{Store: store, AgentID: "pilot", SessionID: "sess-1"})
	for _, name := range []string{"InviteAgent", "SendMessage", "LeaveRoom", "CloseRoom"} {
		if _, ok := with.Get(name); !ok {
			t.Fatalf("%q missing with a RoomConfig configured", name)
		}
	}
}

// TestNewReadOnlyRegistryOmitsMutatingTools covers FilesystemAccessReadOnly's
// real enforcement (OA-03 Faz C): the tool list itself must not contain
// Write/Edit/bash, not just a policy flag saying so.
func TestNewReadOnlyRegistryOmitsMutatingTools(t *testing.T) {
	w, _ := newTestWorkdir(t)
	memTool, store := newMemoryTool(t)
	_ = memTool

	r := NewReadOnlyRegistry(w, sharedMemory(store), &fakeRecaller{}, nil)

	want := []string{"Read", "ReadMediaFile", "Grep", "Glob", "WebFetch", "TodoWrite", "Recall", "Memory"}
	if got := r.Names(); len(got) != len(want) {
		t.Fatalf("Names() = %v, want %d tools", got, len(want))
	}
	for _, name := range want {
		if _, ok := r.Get(name); !ok {
			t.Fatalf("read-only registry is missing %q", name)
		}
	}
	for _, name := range []string{"Write", "Edit", "Bash"} {
		if _, ok := r.Get(name); ok {
			t.Fatalf("read-only registry offers %q, must not", name)
		}
	}
}

// TestNewReadOnlyRegistryRefusesBash is the negative half of the test above:
// dispatching a call for a tool a read-only agent should never reach must
// fail as an unknown tool, not silently run something. Same shape as
// TestDispatchUnknownToolIsRecoverable.
func TestNewReadOnlyRegistryRefusesBash(t *testing.T) {
	w, _ := newTestWorkdir(t)

	r := NewReadOnlyRegistry(w, nil, nil, nil)

	res := r.Dispatch(context.Background(), Call{Name: "Bash", Input: json.RawMessage(`{"command":"echo hi"}`)})
	if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") {
		t.Fatalf("Dispatch(bash) = %+v, want an unknown-tool error", res)
	}
}

// TestNewNoFilesystemRegistryHasNoFileOrExecTools covers
// FilesystemAccessNone's real enforcement (OA-03 Faz C): an orchestration-
// only agent gets memory/room tools if configured, and nothing that touches
// the filesystem, runs a command, or reaches the network.
func TestNewNoFilesystemRegistryHasNoFileOrExecTools(t *testing.T) {
	w, _ := newTestWorkdir(t)
	memTool, store := newMemoryTool(t)
	_ = memTool

	r := NewNoFilesystemRegistry(w, sharedMemory(store), &fakeRecaller{}, nil)

	want := []string{"TodoWrite", "Recall", "Memory"}
	if got := r.Names(); len(got) != len(want) {
		t.Fatalf("Names() = %v, want %d tools", got, len(want))
	}
	for _, name := range []string{"Read", "Grep", "Glob", "Write", "Edit", "Bash", "WebFetch"} {
		if _, ok := r.Get(name); ok {
			t.Fatalf("no-filesystem registry offers %q, must not", name)
		}
	}
}

// TestNewNoFilesystemRegistryRefusesReadFile is the negative half: a call
// for Read must fail as unknown, not be silently allowed through.
func TestNewNoFilesystemRegistryRefusesReadFile(t *testing.T) {
	w, _ := newTestWorkdir(t)

	r := NewNoFilesystemRegistry(w, nil, nil, nil)

	res := r.Dispatch(context.Background(), Call{Name: "Read", Input: json.RawMessage(`{"path":"go.mod"}`)})
	if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") {
		t.Fatalf("Dispatch(Read) = %+v, want an unknown-tool error", res)
	}
}

// TestNewNoFilesystemRegistryAddsRoomToolsWhenConfigured mirrors
// TestNewFullRegistryAddsRoomToolsOnlyWhenConfigured: an orchestration-only
// agent still needs room tools to actually orchestrate.
func TestNewNoFilesystemRegistryAddsRoomToolsWhenConfigured(t *testing.T) {
	w, _ := newTestWorkdir(t)
	store, err := room.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })

	r := NewNoFilesystemRegistry(w, nil, nil, &RoomConfig{Store: store, AgentID: "pilot", SessionID: "sess-1"})
	for _, name := range []string{"InviteAgent", "SendMessage", "LeaveRoom", "CloseRoom"} {
		if _, ok := r.Get(name); !ok {
			t.Fatalf("%q missing with a RoomConfig configured", name)
		}
	}
}

// TestAllSchemasAreWellFormed catches a schema that a provider would reject
// at request time - by then the failure looks like a provider bug, not a typo
// in a JSON literal here.
func TestAllSchemasAreWellFormed(t *testing.T) {
	w, _ := newTestWorkdir(t)

	memTool, store := newMemoryTool(t)
	_ = memTool

	for _, s := range NewFullRegistry(w, sharedMemory(store), &fakeRecaller{}, nil).Schemas() {
		if s.Name == "" || s.Description == "" {
			t.Fatalf("schema %+v is missing a name or description", s)
		}
		var parsed struct {
			Type                 string         `json:"type"`
			Properties           map[string]any `json:"properties"`
			Required             []string       `json:"required"`
			AdditionalProperties *bool          `json:"additionalProperties"`
		}
		if err := json.Unmarshal(s.Parameters, &parsed); err != nil {
			t.Fatalf("%s: parameters are not valid JSON: %v", s.Name, err)
		}
		if parsed.Type != "object" {
			t.Fatalf("%s: type = %q, want object", s.Name, parsed.Type)
		}
		if len(parsed.Properties) == 0 {
			t.Fatalf("%s: no properties declared", s.Name)
		}
		// decode() enforces this at runtime; the flag has to agree, or the
		// schema is promising something the code does not do.
		if parsed.AdditionalProperties == nil || *parsed.AdditionalProperties {
			t.Fatalf("%s: additionalProperties must be false", s.Name)
		}
		for _, req := range parsed.Required {
			if _, ok := parsed.Properties[req]; !ok {
				t.Fatalf("%s: required field %q is not among its properties", s.Name, req)
			}
		}
	}
}

func TestFailPrefixesTheClass(t *testing.T) {
	res := Fail(ClassNotFound, "internal/router/%s", "yok.go")

	if !res.IsError {
		t.Fatal("Fail() produced IsError=false")
	}
	if want := "not_found: internal/router/yok.go"; res.Output != want {
		t.Fatalf("Output = %q, want %q", res.Output, want)
	}
	if res.Code != "" {
		t.Fatalf("Code = %q, want empty - plain Fail() never sets an OA-12 provenance code", res.Code)
	}
}

// TestFailWithCodeSetsBothClassAndCode is OA-12's own unit test: the
// output/class contract every existing test already depends on must stay
// byte-for-byte identical, with Code as a pure addition alongside it, not a
// replacement.
func TestFailWithCodeSetsBothClassAndCode(t *testing.T) {
	res := FailWithCode(CodeApprovalDenied, ClassDenied, "kullanıcı reddetti")

	if !res.IsError {
		t.Fatal("FailWithCode() produced IsError=false")
	}
	if want := "denied: kullanıcı reddetti"; res.Output != want {
		t.Fatalf("Output = %q, want %q", res.Output, want)
	}
	if res.Code != CodeApprovalDenied {
		t.Fatalf("Code = %q, want %q", res.Code, CodeApprovalDenied)
	}
}
