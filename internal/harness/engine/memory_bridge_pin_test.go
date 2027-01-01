package engine

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"amadeus/internal/harness/memory"
	"amadeus/internal/harness/tools"
)

// MemoryView is the view BuildBridge binds the Memory tool to, the agent's
// record applied (H4.1e): the bridge's pinned block is made of the same
// layers the tool writes.
func TestMemoryViewAppliesTheAgentRecord(t *testing.T) {
	d, _ := layeredDeps(t)
	hera, _ := d.Agents.Resolve("hera")
	hera.Memory.Isolated = true
	if err := d.Agents.Update("hera", hera); err != nil {
		t.Fatal(err)
	}
	got := d.MemoryView(Request{AgentID: "hera", ChatProjectID: 7})
	want := memory.View{AgentID: "hera", ProjectID: 7, Isolated: true}
	if got != want {
		t.Fatalf("view = %+v, want %+v", got, want)
	}
	if got := d.MemoryView(Request{AgentID: "brand:claude"}); got.ID() != (memory.View{}).ID() {
		t.Fatalf("brand chat view = %q", got.ID())
	}
}

// fix1 F1: a request whose memory policy was resolved at the turn's start
// (ResolveMemoryPolicy, the bridge chat's pin) is built with that policy, not
// the agent record read again: the Memory tool and the gate see the view the
// pinned block was made for. The record's change shows on the next resolve.
func TestBuildBridgeKeepsAResolvedMemoryPolicy(t *testing.T) {
	d, _ := isolationDeps(t)
	req := d.ResolveMemoryPolicy(Request{SessionID: "salt-cli", AgentID: "salt", ChatProjectID: 7, WorkDir: t.TempDir()})
	if !req.MemoryPolicy.Resolved() || !req.MemoryReadOnly || req.MemoryIsolated {
		t.Fatalf("resolved = %+v", req)
	}
	salt, _ := d.Agents.Resolve("salt")
	salt.Memory.Isolated = true
	salt.Memory.WritePolicy = ""
	if err := d.Agents.Update("salt", salt); err != nil {
		t.Fatal(err)
	}
	bridge, err := d.BuildBridge(req)
	if err != nil {
		t.Fatal(err)
	}
	if got := scopeEnum(t, bridge.Registry); !reflect.DeepEqual(got, []string{"shared", "project", "agent"}) {
		t.Fatalf("scope enum = %v, want the resolved view's", got)
	}
	if got := actionEnum(t, bridge.Registry); !reflect.DeepEqual(got, []string{"read", "search"}) {
		t.Fatalf("action enum = %v, want the resolved read-only policy", got)
	}
	// The gate is bound to the same view: a read-only one asks nothing about a
	// write (a broker nobody answers would deny it at the deadline).
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	call := tools.Call{ID: "m", Name: tools.ToolMemory, Input: json.RawMessage(`{"action":"add","scope":"shared","content":"x"}`)}
	if allowed, denied := bridge.Gate.Check(ctx, req.SessionID, call); !allowed {
		t.Fatalf("gate asked about a write under the resolved read-only view: %s", denied.Output)
	}
	if got := d.MemoryView(Request{AgentID: "salt", ChatProjectID: 7}); !got.Isolated || got.ReadOnly {
		t.Fatalf("the next resolve does not see the record: %+v", got)
	}
	// A request not yet resolved reads the record now.
	if got := d.ResolveMemoryPolicy(Request{AgentID: "salt"}); !got.MemoryIsolated || got.MemoryReadOnly {
		t.Fatalf("a fresh resolve = %+v", got)
	}
}

// fix2 F3: a resolved policy is only what ResolveMemoryPolicy made, for the
// agent it was made for. A request that carries the policy's fields alone
// (all a caller can write: the zero MemoryPolicy) still has the record read,
// and a policy resolved for one agent is not applied to another's request.
func TestMemoryPolicyCannotBeClaimed(t *testing.T) {
	d, _ := isolationDeps(t)
	if got := d.MemoryView(Request{AgentID: "salt", ChatProjectID: 7}); !got.ReadOnly {
		t.Fatalf("an unresolved request skipped the record: %+v", got)
	}
	var zero MemoryPolicy
	if zero.Resolved() {
		t.Fatal("the zero policy is resolved")
	}
	iso := d.ResolveMemoryPolicy(Request{AgentID: "iso"})
	moved := iso
	moved.AgentID, moved.MemoryIsolated = "salt", false
	if got := d.MemoryView(moved); !got.ReadOnly || got.Isolated {
		t.Fatalf("another agent's resolved policy was applied: %+v", got)
	}
	// The fields a caller set still only add.
	added := d.ResolveMemoryPolicy(Request{AgentID: "iso"})
	added.MemoryReadOnly = true
	if got := d.MemoryView(added); !got.ReadOnly || !got.Isolated {
		t.Fatalf("a caller's flag was dropped: %+v", got)
	}
}

// A bridge session's Memory write is handed to Request.MemoryWritten with the
// digests taken under the store's lock; a failed write is not.
func TestBridgeMemoryWriteIsReported(t *testing.T) {
	d, mem := layeredDeps(t)
	var got []memory.Change
	bridge, err := d.BuildBridge(Request{SessionID: "cli-1", AgentID: "zeus", WorkDir: t.TempDir(),
		MemoryWritten: func(ch memory.Change) { got = append(got, ch) }})
	if err != nil {
		t.Fatal(err)
	}
	tool, ok := bridge.Registry.Get("Memory")
	if !ok {
		t.Fatal("no Memory tool")
	}
	if res := tool.Execute(context.Background(), json.RawMessage(`{"action":"add","scope":"shared","file":"MEMORY","content":"karar"}`)); res.IsError {
		t.Fatalf("write: %s", res.Output)
	}
	if res := tool.Execute(context.Background(), json.RawMessage(`{"action":"remove","scope":"shared","file":"MEMORY","old_text":"yok"}`)); !res.IsError {
		t.Fatal("remove of a missing text succeeded")
	}
	if res := tool.Execute(context.Background(), json.RawMessage(`{"action":"read","scope":"shared","file":"MEMORY"}`)); res.IsError {
		t.Fatalf("read: %s", res.Output)
	}
	onDisk, _ := mem.Read(memory.FileMemory)
	if len(got) != 1 || got[0].Key() != "shared/MEMORY" || got[0].Before != memory.Digest("") || got[0].After != memory.Digest(onDisk) {
		t.Fatalf("reported writes = %+v", got)
	}
}
