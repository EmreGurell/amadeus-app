package httpapi

// A connector whose server is down does not keep a bridge turn from starting:
// the turn runs without it and says so (chat: notice; room: user_notice).

import (
	"context"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
	"amadeus/internal/skills"
)

const downConnectorLine = "Bağlayıcı uyarısı - Penpot: açılamadı"

// withDownConnector gives agent a server nobody listens for, mediated.
func withDownConnector(t *testing.T, deps *HarnessDeps, agent agents.Agent) {
	t.Helper()
	table := skills.New()
	if err := table.Add(skills.Skill{ID: "penpot", Name: "Penpot", Type: "mcp",
		Connection: map[string]any{"transport": "http", "url": "http://127.0.0.1:1/mcp?token=SECRET"}}); err != nil {
		t.Fatal(err)
	}
	deps.Engine.Skills = table
	deps.Engine.MediationCanaryAgentIDs = map[string]bool{"*": true}
	deps.Engine.MediationAuditPath = t.TempDir() + "/audit.jsonl"
	agent.SkillIDs = []string{"penpot"}
	if err := deps.Engine.Agents.Add(agent); err != nil {
		t.Fatal(err)
	}
}

func TestRoomTurnRunsWithoutADownConnector(t *testing.T) {
	f := newDeliveryFixture(t)
	withDownConnector(t, f.deps, agents.Agent{ID: "designer", Name: "Designer", Brand: "claude", Engine: agents.EngineBridge, AccountID: "claude-1"})
	if _, err := f.rooms.Invite(context.Background(), f.roomID, "designer", f.session("designer"), "görev"); err != nil {
		t.Fatal(err)
	}
	f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{{tools.ToolGlob, `{"pattern":"*"}`}}})
	got := deliveriesOf(t, f.run(t, "designer", "turn-down"))
	if len(got) != 1 || !strings.HasPrefix(got[0].Message, downConnectorLine) || strings.Contains(got[0].Message, "SECRET") {
		t.Fatalf("deliveries %+v", got)
	}
}

func TestChatTurnRunsWithoutADownConnector(t *testing.T) {
	table := agents.New()
	f := newGoalBridgeFixtureRouted(t, []router.Option{router.WithAgents(table)})
	f.deps.Engine.Agents = table
	withDownConnector(t, f.deps, agents.Agent{ID: "designer", Name: "Designer", Brand: "claude", Engine: agents.EngineBridge})
	f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{{tools.ToolGlob, `{"pattern":"*"}`}}})
	events := f.turn(t, map[string]any{"brand": "claude", "agent_id": "designer", "approval_mode": "ask", "conversation_id": "c1"})
	n := eventsOfType(events, "notice")
	if len(n) != 1 || !strings.HasPrefix(n[0].Message, downConnectorLine) || strings.Contains(n[0].Message, "SECRET") {
		t.Fatalf("notices %+v of %+v", n, events)
	}
	if len(eventsOfType(events, "error")) != 0 || len(eventsOfType(events, "done")) != 1 {
		t.Fatalf("events %+v", events)
	}
}

// A connector left out is absent, never handed to the CLI to open by itself:
// that would run its tools past the gate and the audit.
func TestDownConnectorIsNotStartedByTheCLI(t *testing.T) {
	for _, brand := range []string{"claude", "codex"} {
		t.Run(brand, func(t *testing.T) {
			deps := &HarnessDeps{Engine: &engine.Deps{Agents: agents.New()}}
			withDownConnector(t, deps, agents.Agent{ID: "designer", Name: "Designer", Brand: brand, ApprovalMode: agents.ApprovalModeFullAuto})
			var lines []string
			args, _, cleanup, err := startHarnessBridge(context.Background(), deps.Engine, engine.Request{SessionID: "s", AgentID: "designer", WorkDir: t.TempDir(),
				ConnectorWarning: func(line string) { lines = append(lines, line) }}, brand)
			if err != nil {
				t.Fatal(err)
			}
			defer cleanup()
			if len(lines) != 1 || !strings.HasPrefix(lines[0], downConnectorLine) {
				t.Fatalf("lines %q", lines)
			}
			if strings.Contains(strings.Join(args, " "), "penpot") || !mediatedSkillIDs(deps.Engine, "designer", brand)["penpot"] {
				t.Fatalf("the CLI is left to open the connector itself: %q", args)
			}
		})
	}
}

// A retried turn does not say it again; an automation's room, which has no
// hook outlet, gets it as one of its notices.
func TestConnectorWarningIsToldOnceAndToAutomations(t *testing.T) {
	const line = downConnectorLine + " (x)"
	var got []tools.Notice
	keep := func(_ context.Context, n tools.Notice) error { got = append(got, n); return nil }

	d := &subagentDelivery{}
	req := engine.Request{HookNotice: keep}
	tellConnectorWarning(context.Background(), req, d, line)
	if len(got) != 1 || got[0].Message != line {
		t.Fatalf("told %+v", got)
	}
	d.earlier = []router.StreamEvent{{Type: "user_notice", NoticeID: got[0].ID, Message: got[0].Message}}
	tellConnectorWarning(context.Background(), req, d, line)
	if len(got) != 1 {
		t.Fatalf("told again on a retry: %+v", got)
	}

	tellConnectorWarning(context.Background(), engine.Request{Notices: &tools.NoticeHost{Publish: keep}}, nil, line)
	if len(got) != 2 {
		t.Fatal("an automation's room was not told")
	}
	tellConnectorWarning(context.Background(), engine.Request{}, nil, line) // nobody to tell
}
