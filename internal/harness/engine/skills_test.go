package engine

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness"
	"amadeus/internal/harness/tools"
	"amadeus/internal/skills"
)

// TestBuildListsOnlyAssignedPromptSkills (H2.9c): the native system prompt
// carries a catalog of the agent's active prompt skills - names and
// descriptions, ordered by name whatever the assignment order - never their
// bodies. A skill without a description is listed with a summary of its
// body's first meaningful line, not the body.
func TestBuildListsOnlyAssignedPromptSkills(t *testing.T) {
	for _, tc := range []struct {
		name    string
		ids     []string
		noTable bool
		want    []string // catalog entry lines; nil = no catalog
	}{
		{"three prompts by name", []string{"memory-deduplication", "decision-history", "memory-curation"}, false,
			[]string{"- Decision history: Use when a decision is made.", "- Memory curation: Use when memories pile up.", "- Memory deduplication: Merge duplicate memories."}},
		{"no skills", nil, false, nil},
		{"no skill table", []string{"memory-curation"}, true, nil},
		{"stale reference between prompts", []string{"memory-curation", "deleted", "memory-deduplication"}, false,
			[]string{"- Memory curation: Use when memories pile up.", "- Memory deduplication: Merge duplicate memories."}},
		{"only stale reference", []string{"deleted"}, false, nil},
		{"mcp excluded", []string{"memory-curation", "mcp", "decision-history"}, false,
			[]string{"- Decision history: Use when a decision is made.", "- Memory curation: Use when memories pile up."}},
		{"empty prompt excluded", []string{"empty"}, false, nil},
		// A deactivated skill a stale gateway cache still lists for the
		// agent stays out; a record without the field (older syncs) and an
		// explicitly active one are in.
		{"inactive excluded", []string{"inactive", "memory-curation", "active"}, false,
			[]string{"- Active: Use when active.", "- Memory curation: Use when memories pile up."}},
		{"only inactive", []string{"inactive"}, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := nativeAgent("librarian", "ollama")
			agent.Persona, agent.Task = "Be concise.", "Maintain memory."
			agent.SkillIDs = tc.ids
			d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{agent})
			d.SystemPrompt = "  Base instructions.  "
			if !tc.noTable {
				d.Skills = promptSkillTable(t)
			}
			want := "Base instructions.\n\n" + agents.RuntimeContext(agent)
			if tc.want != nil {
				var entries []tools.SkillEntry
				for _, line := range tc.want {
					name, desc, _ := strings.Cut(strings.TrimPrefix(line, "- "), ": ")
					entries = append(entries, tools.SkillEntry{Name: name, Description: desc})
				}
				catalog := tools.SkillCatalog(entries)
				if !strings.Contains(catalog, strings.Join(tc.want, "\n")) {
					t.Fatalf("test catalog does not render the expected lines:\n%s", catalog)
				}
				want += "\n\n" + catalog
			}
			got := builtSystemPrompt(t, d, agent.ID)
			if got != want {
				t.Fatalf("system prompt = %q, want %q", got, want)
			}
			for _, body := range []string{"Curate memories.", "Deduplicate memories.", "Track decisions.", "Do not inject", "Inactive"} {
				if strings.Contains(got, body) {
					t.Fatalf("system prompt carries a skill body %q", body)
				}
			}
		})
	}
}

func promptSkillTable(t *testing.T) *skills.Table {
	t.Helper()
	table := skills.New()
	inactive, active := false, true
	for _, skill := range []skills.Skill{
		{ID: "memory-curation", Name: "Memory curation", Description: "Use when memories pile up.", Type: "prompt", Source: "authored", Content: "Curate memories."},
		{ID: "memory-deduplication", Name: "Memory deduplication", Type: "prompt", Source: "authored", Content: "# Memory deduplication\n\nMerge duplicate memories.\n\nDeduplicate memories."},
		{ID: "decision-history", Name: "Decision history", Description: "Use when a decision is made.", Type: "prompt", Source: "authored", Content: "Track decisions."},
		{ID: "mcp", Name: "MCP", Type: "mcp", Content: "Do not inject MCP content."},
		{ID: "empty", Name: "Empty", Type: "prompt", Content: " \n\t "},
		{ID: "deleted", Name: "Deleted", Type: "prompt", Content: "Do not inject deleted content."},
		{ID: "inactive", Name: "Inactive", Description: "Inactive skill.", Type: "prompt", Content: "Do not inject inactive content.", Active: &inactive},
		{ID: "active", Name: "Active", Description: "Use when active.", Type: "prompt", Content: "Be active.", Active: &active},
	} {
		if err := table.Add(skill); err != nil {
			t.Fatal(err)
		}
	}
	if err := table.Remove("deleted"); err != nil {
		t.Fatal(err)
	}
	return table
}

type skillPromptTransport func(*http.Request) (*http.Response, error)

func (f skillPromptTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Path == "/api/show" {
		// The Ollama adapter's context length lookup (K1), answered here so
		// the captured requests are the chat ones alone; a large model, so
		// the session's num_ctx is the automatic cap (32768).
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Request: req,
			Body: io.NopCloser(strings.NewReader(`{"model_info":{"general.architecture":"qwen3","qwen3.context_length":262144}}`))}, nil
	}
	return f(req)
}

func builtSystemPrompt(t *testing.T, d *Deps, agentID string) string {
	t.Helper()
	var system string
	// Keep these tests sequential: the default transport lets us inspect the
	// real Build -> Loop -> provider request without opening a loopback port.
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	http.DefaultTransport = skillPromptTransport(func(req *http.Request) (*http.Response, error) {
		var body struct {
			Messages []struct{ Role, Content string }
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			return nil, err
		}
		for _, msg := range body.Messages {
			if msg.Role == "system" {
				system = msg.Content
			}
		}
		return &http.Response{
			StatusCode: http.StatusOK, Header: make(http.Header),
			Body: io.NopCloser(strings.NewReader(`{"message":{"role":"assistant","content":"OK"},"done":true,"done_reason":"stop"}`)),
		}, nil
	})
	built, err := d.Build(Request{SessionID: "skills-test", AgentID: agentID, WorkDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if _, err := built.Loop.Run(context.Background(), harness.RunRequest{SessionID: "skills-test", Prompt: "Hello"}, nil); err != nil {
		t.Fatalf("Run: %v", err)
	}
	return system
}
