package mcpbridge

import (
	"context"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/skills"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func vaultSkill(id string) skills.Skill {
	s := mcpSkill(id, simplePolicy())
	s.Tags = []string{"vault-scoped"}
	s.Connection["env"] = map[string]any{"EXISTING": "kept"}
	return s
}

// recordingDial keeps the connection every binding was dialed with.
func recordingDial(seen map[string]map[string]any, mu *sync.Mutex) dialFunc {
	return func(ctx context.Context, skillID string, connection map[string]any) (session, error) {
		mu.Lock()
		seen[skillID] = connection
		mu.Unlock()
		return &fakeSession{tools: []*mcp.Tool{{Name: "read_thing", InputSchema: map[string]any{"type": "object"}}}}, nil
	}
}

func dialedEnv(t *testing.T, connection map[string]any) map[string]any {
	t.Helper()
	env, _ := connection["env"].(map[string]any)
	return env
}

// İ1: the mediated path must scope a vault-scoped server exactly like the
// direct path (skills.WithVaultAllowedDirs with the agent's read scopes).
func TestPrepareScopesVaultServerToAgentReadScopes(t *testing.T) {
	table := skillTable(t, vaultSkill("vault"))
	agent := agents.Agent{ID: "writer", SkillIDs: []string{"vault"}, Memory: agents.Memory{ReadScopes: []string{"Daily", "Projects"}}}
	seen := map[string]map[string]any{}
	var mu sync.Mutex

	m, err := prepare(context.Background(), PrepareRequest{Agent: agent, Skills: table, Workdir: "/w"}, recordingDial(seen, &mu))
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	defer m.Close()

	env := dialedEnv(t, seen["vault"])
	if env["OBSIDIAN_ALLOWED_DIRS"] != "Daily,Projects" {
		t.Fatalf("dialed env OBSIDIAN_ALLOWED_DIRS = %v, want %q (env %v)", env["OBSIDIAN_ALLOWED_DIRS"], "Daily,Projects", env)
	}
	if env["EXISTING"] != "kept" {
		t.Fatalf("dialed env lost the skill's own values: %v", env)
	}
	// The shared table entry is never mutated by one agent's scope.
	stored, _ := table.Resolve("vault")
	if _, leaked := stored.Connection["env"].(map[string]any)["OBSIDIAN_ALLOWED_DIRS"]; leaked {
		t.Fatalf("table skill env mutated: %v", stored.Connection["env"])
	}
}

// An agent with no read scopes gets the same (empty) list the direct path
// writes - the mediated path never falls back to "no variable at all".
func TestPrepareScopesVaultServerWithEmptyScopesLikeDirectPath(t *testing.T) {
	table := skillTable(t, vaultSkill("vault"))
	agent := agents.Agent{ID: "writer", SkillIDs: []string{"vault"}}
	seen := map[string]map[string]any{}
	var mu sync.Mutex

	m, err := prepare(context.Background(), PrepareRequest{Agent: agent, Skills: table}, recordingDial(seen, &mu))
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	defer m.Close()
	direct := skills.WithVaultAllowedDirs(vaultSkill("vault"), nil)
	want := direct.Connection["env"].(map[string]any)["OBSIDIAN_ALLOWED_DIRS"]
	got, ok := dialedEnv(t, seen["vault"])["OBSIDIAN_ALLOWED_DIRS"]
	if !ok || got != want {
		t.Fatalf("OBSIDIAN_ALLOWED_DIRS = %v (present %v), want %q like the direct path", got, ok, want)
	}
}

// A skill without the vault-scoped tag is dialed with its connection as is.
func TestPrepareLeavesUnscopedServerConnectionUnchanged(t *testing.T) {
	plain := mcpSkill("plain", simplePolicy())
	plain.Connection["env"] = map[string]any{"EXISTING": "kept"}
	table := skillTable(t, plain)
	agent := agents.Agent{ID: "writer", SkillIDs: []string{"plain"}, Memory: agents.Memory{ReadScopes: []string{"Daily"}}}
	seen := map[string]map[string]any{}
	var mu sync.Mutex

	m, err := prepare(context.Background(), PrepareRequest{Agent: agent, Skills: table}, recordingDial(seen, &mu))
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	defer m.Close()
	env := dialedEnv(t, seen["plain"])
	if _, scoped := env["OBSIDIAN_ALLOWED_DIRS"]; scoped || env["EXISTING"] != "kept" || len(env) != 1 {
		t.Fatalf("unscoped skill env = %v, want unchanged", env)
	}
}

// A vault-scoped server whose env cannot carry the scope (not a map) is not
// started: the turn fails closed instead of running the server unscoped.
func TestPrepareRefusesVaultServerWhoseScopeCannotBeApplied(t *testing.T) {
	broken := vaultSkill("vault")
	broken.Connection["env"] = "not-a-map"
	table := skillTable(t, broken)
	agent := agents.Agent{ID: "writer", SkillIDs: []string{"vault"}, Memory: agents.Memory{ReadScopes: []string{"Daily"}}}
	dialed := false
	_, err := prepare(context.Background(), PrepareRequest{Agent: agent, Skills: table}, func(context.Context, string, map[string]any) (session, error) {
		dialed = true
		return &fakeSession{}, nil
	})
	if err == nil || dialed {
		t.Fatalf("prepare = %v, dialed %v; want an error before any dial", err, dialed)
	}
}

// İ5: a dial failure reaches the log and, as a fixed reason, the chat; neither
// may carry the server address. Real mcpclient dial against a closed loopback
// port - nothing leaves this machine.
func TestPrepareDialErrorCarriesNoAddress(t *testing.T) {
	remote := mcpSkill("remote", simplePolicy())
	remote.Connection = map[string]any{"transport": "http", "url": "http://user:pw@127.0.0.1:1/mcp?token=SECRET"}
	table := skillTable(t, remote)
	agent := agents.Agent{ID: "writer", SkillIDs: []string{"remote"}}
	var m *Mediation
	var err error
	text := logged(t, func() { m, err = Prepare(context.Background(), PrepareRequest{Agent: agent, Skills: table}) })
	if err != nil {
		t.Fatalf("Prepare: %v, want the turn to go on", err)
	}
	defer m.Close()
	line := WarningText(m.Warnings())
	for _, leak := range []string{"127.0.0.1", "SECRET", "user:pw", "http://", "/mcp"} {
		if strings.Contains(text+line, leak) {
			t.Fatalf("log %q or warning %q leaks %q", text, line, leak)
		}
	}
	if !strings.Contains(text, "remote") || !strings.Contains(line, reasonUnreachable) {
		t.Fatalf("log %q warning %q, want the skill named", text, line)
	}
}
