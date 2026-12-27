package agents

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// H4.1c: memory.isolated is part of the agent record. It travels through the
// cache YAML (omitempty, so an agent that is not isolated writes the same
// bytes as before and an older gateway reading a newer cache ignores the
// key), and through the dashboard's GET /agents view as memory_isolated.

func TestMemoryIsolatedRoundTripsThroughTheCache(t *testing.T) {
	table := New()
	for _, a := range []Agent{
		{ID: "gizli", Name: "Gizli", Brand: "claude", Memory: Memory{Isolated: true}},
		{ID: "acik", Name: "Açık", Brand: "claude", Memory: Memory{WritePolicy: MemoryWritePolicyDirect}},
		{ID: "bos", Name: "Boş", Brand: "claude"},
	} {
		if err := table.Add(a); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(t.TempDir(), "agents.cache.yaml")
	if err := SaveCache(table, path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "isolated:"); n != 1 {
		t.Fatalf("isolated key written %d times (omitempty for false), cache:\n%s", n, data)
	}
	if !strings.Contains(string(data), "isolated: true") {
		t.Fatalf("cache has no isolated: true:\n%s", data)
	}

	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"gizli": true, "acik": false, "bos": false} {
		a, ok := loaded.Resolve(id)
		if !ok {
			t.Fatalf("%s missing after Load", id)
		}
		if a.Memory.Isolated != want {
			t.Fatalf("%s Memory.Isolated = %v, want %v", id, a.Memory.Isolated, want)
		}
	}
}

// A YAML written before the field existed reads as not isolated.
func TestLegacyYAMLWithoutIsolatedIsNotIsolated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agents.yaml")
	legacy := "agents:\n  - id: hera\n    name: Hera\n    brand: claude\n    memory:\n      write_policy: propose\n"
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	table, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := table.Resolve("hera")
	if a.Memory.Isolated || a.Memory.WritePolicy != MemoryWritePolicyPropose {
		t.Fatalf("Memory = %+v", a.Memory)
	}
}

// The dashboard's GET /agents row carries memory_isolated; an older backend
// that does not send it means false.
func TestDashboardViewCarriesMemoryIsolated(t *testing.T) {
	var rows []dashboardAgentView
	body := `[
		{"id":"gizli","name":"Gizli","brand":"claude","memory_isolated":true,"memory_write_policy":"none"},
		{"id":"eski","name":"Eski","brand":"claude"}
	]`
	if err := json.Unmarshal([]byte(body), &rows); err != nil {
		t.Fatal(err)
	}
	gizli, eski := rows[0].toAgent(), rows[1].toAgent()
	if !gizli.Memory.Isolated || gizli.Memory.WritePolicy != MemoryWritePolicyNone {
		t.Fatalf("gizli Memory = %+v", gizli.Memory)
	}
	if eski.Memory.Isolated {
		t.Fatalf("eski Memory = %+v, want not isolated", eski.Memory)
	}
}

// The policy line of the prompt is a best-effort declaration; isolation is
// enforced by the memory view and adds nothing to it, so flipping it does
// not move any agent's prompt prefix.
func TestIsolationAddsNothingToThePolicyDeclaration(t *testing.T) {
	plain := Agent{ID: "hera", Name: "Hera", Brand: "claude"}
	isolated := plain
	isolated.Memory.Isolated = true
	if a, b := agentRuntimeContext(plain), agentRuntimeContext(isolated); a != b {
		t.Fatalf("system prompt changed with isolation:\n%s\n---\n%s", a, b)
	}
}
