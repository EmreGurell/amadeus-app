package httpapi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/sessionworker"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
	"amadeus/internal/skills"
)

func catalogSkills(t *testing.T) *skills.Table {
	t.Helper()
	table := skills.New()
	if err := table.Add(skills.Skill{ID: "review", Name: "review", Description: "Kod incelerken.", Type: "prompt", Source: "authored", Content: "Testleri oku."}); err != nil {
		t.Fatal(err)
	}
	return table
}

func assertCatalog(t *testing.T, identity string) {
	t.Helper()
	if strings.Count(identity, "<skill_katalogu>") != 1 || !strings.Contains(identity, "- review: Kod incelerken.") || strings.Contains(identity, "Testleri oku.") {
		t.Fatalf("identity lacks the catalog: %q", identity)
	}
}

// H8.2-1b: a bridged main chat turn, Claude or Codex, carries the skill
// catalog in the identity text the CLI gets.
func TestBridgeChatIdentityCarriesSkillCatalog(t *testing.T) {
	for _, brand := range []string{"claude", "codex"} {
		t.Run(brand, func(t *testing.T) {
			c := newMemoryChat(t)
			c.deps.Engine.Skills = catalogSkills(t)
			agent := agents.Agent{ID: "skilled", Name: "Skilled", Brand: brand, Engine: agents.EngineBridge, SkillIDs: []string{"review"}}
			if err := c.agents.Add(agent); err != nil {
				t.Fatal(err)
			}
			// A candidate with agent skills needs an account config dir.
			c.router = router.New(c.pool, c.exec, receipt.NewWriter(t.TempDir()), router.WithAgents(c.agents), codexHomesFor(t, "claude-1", "codex-1"))
			c.restart(t)
			c.post(t, `{"brand":"`+brand+`","agent_id":"skilled","prompt":"selam"}`)
			assertCatalog(t, c.exec.call(t, 0).identity)
		})
	}
}

type identityCLIExecutor struct {
	fakeHarnessCLIExecutor
	identities []string
}

func (f *identityCLIExecutor) RunStream(ctx context.Context, a accounts.Account, prompt string, args []string, workDir, resumeID string, agent *agents.Agent, onEvent func(router.StreamEvent)) (router.Result, error) {
	if agent != nil {
		f.identities = append(f.identities, agents.RuntimeContext(*agent))
	}
	return f.fakeHarnessCLIExecutor.RunStream(ctx, a, prompt, args, workDir, resumeID, agent, onEvent)
}

// The queued path (room, sub-agent, queue) carries it too.
func TestQueuedBridgeTurnIdentityCarriesSkillCatalog(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	t.Cleanup(func() { _ = f.events.Close() })
	f.deps.Engine.Skills = catalogSkills(t)
	if err := f.deps.Engine.Accounts.Add(accounts.Account{ID: "claude-cli", Brand: "claude", Command: "claude", Active: true}); err != nil {
		t.Fatal(err)
	}
	if err := f.deps.Engine.Agents.Add(agents.Agent{ID: "worker", Name: "Worker", Brand: "claude", AccountID: "claude-cli",
		Engine: agents.EngineBridge, SkillIDs: []string{"review"}}); err != nil {
		t.Fatal(err)
	}
	cli := &identityCLIExecutor{}
	f.deps.Router = router.New(f.deps.Engine.Accounts, cli, receipt.NewWriter(t.TempDir()), router.WithAgents(f.deps.Engine.Agents))
	body, err := json.Marshal(harnessStreamRequest{AgentID: "worker", AccountID: "claude-cli", SessionID: "s-q",
		CommandID: "cmd-1", TurnID: "turn-1", Prompt: "selam", WorkDir: f.workDir})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.deps.executeQueuedTurn(context.Background(), sessionlog.Command{ID: "cmd-1", SessionID: "s-q", Type: "turn.start", Payload: body},
		sessionworker.Attempt{Number: 1, Max: 1}); err != nil {
		t.Fatal(err)
	}
	if len(cli.identities) != 1 {
		t.Fatalf("identities = %q", cli.identities)
	}
	assertCatalog(t, cli.identities[0])
}
