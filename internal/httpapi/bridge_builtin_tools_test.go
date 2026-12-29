package httpapi

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/engine"
	"amadeus/internal/router"
	"amadeus/internal/skills"
)

// H2.9b-0: a queued bridge turn turns the CLI's own tools off with the same
// allow-list as the desktop chat, and keeps the deny-list behind it.
func TestHarnessBridgeArgsDisableBuiltinsByAllowList(t *testing.T) {
	deps := &engine.Deps{Agents: testAgentsTable(t), Skills: skills.New()}
	args, _, cleanup, err := startHarnessBridge(context.Background(), deps, engine.Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir()}, "claude")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	tools := slices.Index(args, "--tools")
	deny := slices.Index(args, "--disallowedTools")
	allow := slices.Index(args, "--allowedTools")
	if tools < 0 || args[tools+1] != "" || slices.Index(args[tools+1:], "--tools") >= 0 {
		t.Fatalf("args = %q, want exactly one --tools \"\"", args)
	}
	if !(tools < deny && deny < allow) {
		t.Fatalf("args = %q, want --tools before --disallowedTools before --allowedTools", args)
	}
	// H2.9f: Claude Code's own task list (TaskCreate…TaskUpdate) is denied too;
	// the bridge serves no Task tool of Amadeus's either.
	for _, name := range []string{"Read", "Task", "Workflow", "EnterPlanMode", "SendToProject", "SendToProjectContext", "AskUserQuestion",
		"TaskCreate", "TaskGet", "TaskList", "TaskUpdate"} {
		if !slices.Contains(args[deny:allow], name) {
			t.Errorf("deny-list misses %s: %q", name, args[deny:allow])
		}
	}
}

// Both queued engines that go through startHarnessBridge reach the CLI with
// the allow-list: EngineCLI turns are bridged too (Amadeus MCP tools, same
// deny-list), and that they lose the CLI's built-ins is intended - nothing in
// them relies on one. Checked per engine on the argv the CLI is started with.
func TestQueuedCLIAndBridgeTurnsStartTheCLIWithToolsOff(t *testing.T) {
	for _, mode := range []agents.EngineMode{agents.EngineCLI, agents.EngineBridge} {
		t.Run(string(mode), func(t *testing.T) {
			argv := make(chan []string, 1)
			f, _ := newFakeInputFixture(t, mode, func(c *fakeInputCall) (router.Result, error) {
				argv <- append([]string(nil), c.args...)
				c.finish("ok")
				return router.Result{}, nil
			})
			stop := startWorker(t, f)
			defer stop()
			postTurn(t, f, claudeBody(f, "s-tools", "cmd-tools", "turn-tools", "merhaba"))
			waitForCompletedTurnsOrDump(t, f, "s-tools", 1)
			args := <-argv
			i := slices.Index(args, "--tools")
			if i < 0 || i+1 >= len(args) || args[i+1] != "" {
				t.Fatalf("%s turn argv = %q, want --tools \"\"", mode, args)
			}
			if slices.Index(args[i+1:], "--tools") >= 0 {
				t.Fatalf("%s turn argv has more than one --tools: %q", mode, args)
			}
			if !slices.Contains(args, "--disallowedTools") {
				t.Fatalf("%s turn argv lost the deny-list: %q", mode, args)
			}
			// H8.1a0: the CLI's own hooks are off, so a repository's
			// .claude/settings.json cannot run a command outside the gate.
			s := slices.Index(args, "--settings")
			if s < 0 || s+1 >= len(args) || args[s+1] != `{"disableAllHooks":true}` && args[s+1] != `{"disableAllHooks":true,"enabledPlugins":{}}` {
				t.Fatalf("%s turn argv = %q, want --settings with disableAllHooks", mode, args)
			}
			if slices.Index(args[s+1:], "--settings") >= 0 {
				t.Fatalf("%s turn argv has more than one --settings: %q", mode, args)
			}
		})
	}
}

// The desktop chat argv is unchanged by the shared builder. The expectation
// is the argv as it was before H2.9b-0, written out here rather than derived
// from the argv under test: one --tools (empty, or ExitPlanMode in plan mode),
// no deny-list, the registry's MCP names, then the fixed tail. Only the
// config path (a temp file) is taken from the argv.
func TestChatBridgeArgvIsUnchanged(t *testing.T) {
	allowed := []string{"--allowedTools",
		"mcp__amadeus__Read", "mcp__amadeus__ReadMediaFile", "mcp__amadeus__Grep", "mcp__amadeus__Glob",
		"mcp__amadeus__Edit", "mcp__amadeus__Write", "mcp__amadeus__Bash", "mcp__amadeus__WebFetch",
		// H2.9b: the main chat (Claude) is the one bridge that can ask the
		// person a question; every other flag is as before.
		"mcp__amadeus__TodoWrite", "mcp__amadeus__AskUserQuestion", "mcp__amadeus__AppSessionCurrent"}
	tail := []string{"--setting-sources", "", "--settings", `{"disableAllHooks":true,"enabledPlugins":{}}`,
		"--disable-slash-commands", "--no-chrome"}
	for _, plan := range []bool{false, true} {
		f := newHarnessFixture(t, "http://127.0.0.1:1")
		args, _, closeBridge, err := prepareChatBridge(context.Background(), f.deps, engine.Request{
			SessionID: "chat-argv", WorkDir: f.workDir,
		}, "claude", false, plan, "", newPlanTextTracker(), func(router.StreamEvent) {})
		if err != nil {
			t.Fatal(err)
		}
		closeBridge()
		if len(args) < 2 || args[0] != "--mcp-config" {
			t.Fatalf("plan=%v: argv %q does not start with --mcp-config", plan, args)
		}
		want := append([]string{"--mcp-config", args[1], "--strict-mcp-config"}, allowed...)
		if plan {
			want = append(want, "--tools", "ExitPlanMode", "--permission-mode", "plan",
				"--permission-prompt-tool", "mcp__amadeus__plan_approval")
		} else {
			want = append(want, "--tools", "", "--permission-mode", "default")
		}
		want = append(want, tail...)
		if !reflect.DeepEqual(args, want) {
			t.Fatalf("plan=%v: chat argv\n got %q\nwant %q", plan, args, want)
		}
	}
}
