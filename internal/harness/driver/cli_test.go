package driver

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

type fakeRouteStreamer struct {
	req    router.StreamRequest
	events []router.StreamEvent
	err    error
}

func (f *fakeRouteStreamer) RouteStream(_ context.Context, req router.StreamRequest, onEvent func(router.StreamEvent)) error {
	f.req = req
	for _, ev := range f.events {
		onEvent(ev)
	}
	return f.err
}

func TestClaudeCodeDriverRoutesTurnAndCapturesProviderSession(t *testing.T) {
	streamer := &fakeRouteStreamer{events: []router.StreamEvent{
		{Type: "text", Delta: "merhaba"},
		{Type: "done", CLISessionID: "claude-session-2"},
	}}
	d, err := NewClaudeCode(streamer, "--bridge-arg")
	if err != nil {
		t.Fatal(err)
	}
	var got []router.StreamEvent
	result, err := d.Run(context.Background(), Turn{
		SessionID: "session-1", AgentID: "amadeus", WorkDir: "/tmp/worktree",
		Prompt: "devam", Model: "opus", ProviderSessionID: "claude-session-1",
	}, func(ev router.StreamEvent) { got = append(got, ev) })
	if err != nil {
		t.Fatal(err)
	}
	if d.Kind() != KindClaudeCode || result.ProviderSessionID != "claude-session-2" {
		t.Fatalf("kind/result = %q/%q", d.Kind(), result.ProviderSessionID)
	}
	if streamer.req.Brand != "claude" || streamer.req.CLISessionID != "claude-session-1" || streamer.req.Model != "opus" {
		t.Fatalf("request = %#v", streamer.req)
	}
	if !reflect.DeepEqual(streamer.req.Args, []string{"--bridge-arg", "--disable-slash-commands", "--settings", `{"disableAllHooks":true}`}) {
		t.Fatalf("args = %#v", streamer.req.Args)
	}
	if len(got) != 2 {
		t.Fatalf("events = %#v", got)
	}
}

func TestCodexDriverRequiresTerminalDoneEvent(t *testing.T) {
	streamer := &fakeRouteStreamer{events: []router.StreamEvent{{Type: "text", Delta: "partial"}}}
	d, err := NewCodex(streamer)
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.Run(context.Background(), Turn{WorkDir: "/tmp/worktree"}, func(router.StreamEvent) {})
	if err == nil {
		t.Fatal("expected missing done error")
	}
}

func TestCodexDriverKeepsBridgeArgsSeparateFromAgentArgs(t *testing.T) {
	streamer := &fakeRouteStreamer{events: []router.StreamEvent{{Type: "done"}}}
	bridgeArgs := []string{"--ignore-user-config", "-c", `mcp_servers.amadeus.url="http://127.0.0.1:4242"`}
	d, err := NewCodex(streamer, bridgeArgs...)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Run(context.Background(), Turn{AgentID: "codex-worker", WorkDir: "/tmp/worktree"}, func(router.StreamEvent) {}); err != nil {
		t.Fatal(err)
	}
	if !streamer.req.ApprovalBridge || len(streamer.req.Args) != 0 || !reflect.DeepEqual(streamer.req.BridgeArgs, bridgeArgs) {
		t.Fatalf("Codex bridge request = %#v, want separated server bridge args", streamer.req)
	}
}

func TestCLIDriverReturnsRouterError(t *testing.T) {
	want := errors.New("route failed")
	streamer := &fakeRouteStreamer{err: want}
	d, err := NewCodex(streamer)
	if err != nil {
		t.Fatal(err)
	}
	_, got := d.Run(context.Background(), Turn{WorkDir: "/tmp/worktree"}, func(router.StreamEvent) {})
	if !errors.Is(got, want) {
		t.Fatalf("error = %v, want %v", got, want)
	}
}

func TestCLIDriversForwardMediatedSkillExclusions(t *testing.T) {
	for _, brand := range []string{"claude", "codex"} {
		kind := KindClaudeCode
		if brand == "codex" {
			kind = KindCodex
		}
		streamer := &fakeRouteStreamer{events: []router.StreamEvent{{Type: "done"}}}
		cli, err := newCLI(kind, brand, streamer, nil)
		if err != nil {
			t.Fatal(err)
		}
		skip := map[string]bool{"external-skill": true}
		if _, err := cli.Run(context.Background(), Turn{WorkDir: "/tmp/worktree", SkipMCPSkillIDs: skip}, func(router.StreamEvent) {}); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(streamer.req.SkipMCPSkillIDs, skip) {
			t.Fatal("CLI driver exposed a direct MCP server alongside mediation")
		}
	}
}

// H2.8b: the Claude Code driver hands the turn's input to the router; the
// Codex driver never does, so a Codex turn takes no mid-turn input.
func TestCLIDriversPassInputOnlyForClaude(t *testing.T) {
	input := router.NewTurnInput(nil)
	done := []router.StreamEvent{{Type: "done"}}
	claude := &fakeRouteStreamer{events: done}
	d, _ := NewClaudeCode(claude)
	if _, err := d.Run(context.Background(), Turn{WorkDir: "/tmp/w", Prompt: "p", Input: input}, func(router.StreamEvent) {}); err != nil {
		t.Fatal(err)
	}
	if claude.req.Input != input {
		t.Fatal("Claude Code driver dropped the input")
	}
	codex := &fakeRouteStreamer{events: done}
	c, _ := NewCodex(codex)
	if _, err := c.Run(context.Background(), Turn{WorkDir: "/tmp/w", Prompt: "p", Input: input}, func(router.StreamEvent) {}); err != nil {
		t.Fatal(err)
	}
	if codex.req.Input != nil {
		t.Fatal("Codex driver passed input on")
	}
}

// The receipt link of a sub-agent turn reaches the router for both CLI brands.
func TestCLIDriversPassTheReceiptLinkOn(t *testing.T) {
	link := receipt.Link{RoomID: "room1", ParentSessionID: "chat1", Origin: receipt.OriginSubagent}
	done := []router.StreamEvent{{Type: "done"}}
	for _, mk := range []func(routeStreamer, ...string) (*CLI, error){NewClaudeCode, NewCodex} {
		streamer := &fakeRouteStreamer{events: done}
		d, err := mk(streamer)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.Run(context.Background(), Turn{SessionID: "room1.a", WorkDir: "/tmp/w", ReceiptLink: link}, func(router.StreamEvent) {}); err != nil {
			t.Fatal(err)
		}
		if streamer.req.ReceiptLink != link {
			t.Fatalf("%s: link = %+v", d.Kind(), streamer.req.ReceiptLink)
		}
	}
}
