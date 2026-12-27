package httpapi

import (
	"context"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/engine"
	"amadeus/internal/skills"
)

// K3: a bridged Codex turn reaches the file system and a shell only through
// the Amadeus MCP tools. Codex's own shell (exec_command/write_stdin, and with
// it code mode's), its image reader and its web search are switched off on the
// argv every bridged path is started with: the desktop chat, the queued turn,
// its resume and the branch all take codexBridgeArgs. The values are written
// out rather than read from codexBridgeIsolationArgs, which the other bridge
// tests compare against.
var codexBuiltinToolsOff = map[string]string{
	"features.shell_tool": "false",
	"features.view_image": "false",
	"web_search":          `"disabled"`,
}

func assertCodexBuiltinsOff(t *testing.T, label string, args []string) {
	t.Helper()
	for key, want := range codexBuiltinToolsOff {
		if got := codexConfigValue(args, key); got != want {
			t.Fatalf("%s: %s = %q, want %s (argv %q)", label, key, got, want, args)
		}
	}
}

func TestCodexBridgeArgsTurnCodexBuiltinToolsOff(t *testing.T) {
	deps, req := codexBridgeSkillFixture(t)
	for _, tc := range []struct {
		name string
		deps *engine.Deps
		req  engine.Request
	}{
		{"agent with assigned MCP skills", deps, req},
		{"no agent", &engine.Deps{Agents: agents.New(), Skills: skills.New()}, engine.Request{SessionID: "s1", WorkDir: t.TempDir()}},
	} {
		args, cleanup, err := codexBridgeArgs("http://127.0.0.1:12345", tc.deps, tc.req)
		if err != nil {
			t.Fatalf("%s: codexBridgeArgs: %v", tc.name, err)
		}
		cleanup()
		assertCodexBuiltinsOff(t, tc.name, args)
	}
}

// The queued turn (EngineCLI and EngineBridge alike) starts the CLI with
// startHarnessBridge's argv.
func TestQueuedCodexBridgeTurnTurnsCodexBuiltinToolsOff(t *testing.T) {
	deps := &engine.Deps{Agents: agents.New(), Skills: skills.New()}
	args, _, cleanup, err := startHarnessBridge(context.Background(), deps, engine.Request{SessionID: "s1", WorkDir: t.TempDir()}, "codex")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	assertCodexBuiltinsOff(t, "queued turn", args)
}
