package main

import (
	"path/filepath"
	"testing"
)

// H5.1e fix 1: the gateway registers its whole -harness-dir as the harness
// state root on the engine, so every session it builds (native chats, the
// bridge/MCP endpoint, rooms and sub-agents, tasks) refuses writes into it.
func TestGatewayRegistersTheHarnessDirAsStateRoot(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "harness")
	deps := buildHarnessDeps(dir, "", "", "", "", nil, nil, nil, nil, 0, 0, "")
	if deps == nil || deps.Engine == nil {
		t.Fatal("buildHarnessDeps returned no engine")
	}
	t.Cleanup(func() {
		if deps.Engine.History != nil {
			deps.Engine.History.Close()
		}
		if c, ok := deps.Engine.RequestLog.(interface{ Close() error }); ok {
			c.Close()
		}
		if deps.Events != nil {
			deps.Events.Close()
		}
	})
	if deps.Engine.HarnessStateRoot != dir {
		t.Fatalf("HarnessStateRoot = %q, want %q", deps.Engine.HarnessStateRoot, dir)
	}
}
