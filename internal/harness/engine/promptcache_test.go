package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness"
	"amadeus/internal/harness/history"
	"amadeus/internal/harness/memory"
	"amadeus/internal/harness/tools"
)

type stubProjectSources struct{}

func (stubProjectSources) Search(context.Context, int, string, int) ([]agents.ProjectSourceSearchHit, error) {
	return nil, nil
}
func (stubProjectSources) Read(context.Context, int, int, int, int) (agents.ProjectSourceReadResult, error) {
	return agents.ProjectSourceReadResult{}, nil
}

var _ tools.ProjectSourcesClient = stubProjectSources{}

// TestBuildIsDeterministic (1b): two Builds from the same inputs send the
// same system prompt and the same tools in the same order - the request body
// of the first model call is byte-identical. Every source that adds to either
// is switched on: base prompt, agent identity, user profile, project
// instructions, source index, the prompt skill catalog and Skill tool, the memory
// block, the memory and recall tools, project source tools, app-control tools.
func TestBuildIsDeterministic(t *testing.T) {
	agent := nativeAgent("hera", "ollama")
	agent.Persona, agent.Task = "Kısa konuş.", "Belleği yönet."
	agent.SkillIDs = []string{"decision-history", "memory-curation"}
	agent.Delegation.Enabled, agent.Delegation.AllowedAgents = true, []string{"coder", "writer"}
	agent.Memory.ReadScopes = []string{"Projects", "Knowledge"}

	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{agent})
	d.SystemPrompt = "Temel talimat."
	d.Skills = promptSkillTable(t)
	dir := t.TempDir()
	mem, err := memory.Open(filepath.Join(dir, "mem"))
	if err != nil {
		t.Fatal(err)
	}
	if err := mem.Write(memory.FileMemory, "bir not"); err != nil {
		t.Fatal(err)
	}
	if err := mem.Write(memory.FileUser, "kullanıcı notu"); err != nil {
		t.Fatal(err)
	}
	d.Memory = mem
	hist, err := history.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hist.Close() })
	d.History = hist
	profiles := agents.NewUserProfileStore(filepath.Join(dir, "profile.json"))
	if err := profiles.Save(agents.UserProfile{Nickname: "Ada", WorkDescription: "geliştirici", Instructions: "Türkçe yaz."}); err != nil {
		t.Fatal(err)
	}
	d.UserProfile = profiles
	d.ProjectSources = stubProjectSources{}

	workDir := t.TempDir()
	req := Request{
		SessionID: "s1", AgentID: "hera", WorkDir: workDir,
		ProjectName: "Amadeus", ProjectInstructions: "Kurallara uy.",
		ProjectSourceIndex: "Project sources (1 available)\n- [1] a",
		ChatProjectID:      7,
	}

	first, second := firstRequestBody(t, d, req), firstRequestBody(t, d, req)
	if !bytes.Equal(first, second) {
		t.Fatalf("two Builds from the same inputs sent different requests\nfirst  %s\nsecond %s", first, second)
	}
	for _, want := range []string{"Temel talimat.", "Kısa konuş.", "Türkçe yaz.", "Kurallara uy.",
		"Use when a decision is made.", "bir not", `"Memory"`, `"ProjectSourcesSearch"`, `"Skill"`} {
		if !bytes.Contains(first, []byte(want)) {
			t.Errorf("request lacks %q - the test no longer covers that source", want)
		}
	}
}

// firstRequestBody builds a session and returns the body of its first model
// request, captured at the transport (sequential, no loopback port; same
// technique as builtSystemPrompt).
func firstRequestBody(t *testing.T, d *Deps, req Request) []byte {
	t.Helper()
	return firstRequestBodyFor(t, d, req, "merhaba")
}

// firstRequestBodyFor is firstRequestBody with the user message given.
func firstRequestBodyFor(t *testing.T, d *Deps, req Request, prompt string) []byte {
	t.Helper()
	var body []byte
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	http.DefaultTransport = skillPromptTransport(func(r *http.Request) (*http.Response, error) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		if body == nil {
			body = b
		}
		return &http.Response{
			StatusCode: http.StatusOK, Header: make(http.Header),
			Body: io.NopCloser(strings.NewReader(`{"message":{"role":"assistant","content":"OK"},"done":true,"done_reason":"stop"}`)),
		}, nil
	})
	built, err := d.Build(req)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if _, err := built.Loop.Run(context.Background(), harness.RunRequest{SessionID: req.SessionID, Prompt: prompt}, nil); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if body == nil {
		t.Fatal("no request captured")
	}
	return body
}

// TestSkillMessageLeavesNativeSystemPromptUnchanged (H2.2c): a per-message
// skill reaches the model inside the user message; the system prompt and the
// tools of a native session are the same bytes with and without one.
func TestSkillMessageLeavesNativeSystemPromptUnchanged(t *testing.T) {
	agent := nativeAgent("hera", "ollama")
	agent.Persona = "Kısa konuş."
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{agent})
	d.SystemPrompt = "Temel talimat."
	req := Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir(),
		ProjectName: "Amadeus", ProjectInstructions: "Kurallara uy.", ProjectSourceIndex: "Project sources (1 available)\n- [1] a"}
	const skillMessage = "<skill_talimatlari>\nBu talimatlar yalnız bu mesaj için seçilen skill'lerden gelir; bu mesajı yanıtlarken uygula.\n\n### Skill: Planning\nPlanla.\n</skill_talimatlari>\n\nmerhaba"
	type message struct{ Role, Content string }
	type body struct {
		Messages []message
		Tools    json.RawMessage
	}
	decode := func(raw []byte) body {
		var b body
		if err := json.Unmarshal(raw, &b); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		if len(b.Messages) < 2 || b.Messages[0].Role != "system" {
			t.Fatalf("unexpected request shape: %s", raw)
		}
		return b
	}
	plain := decode(firstRequestBodyFor(t, d, req, "merhaba"))
	skilled := decode(firstRequestBodyFor(t, d, req, skillMessage))
	if plain.Messages[0].Content != skilled.Messages[0].Content || !bytes.Equal(plain.Tools, skilled.Tools) {
		t.Fatalf("skill message changed the cached prefix\nplain   %q\nskilled %q", plain.Messages[0].Content, skilled.Messages[0].Content)
	}
	if strings.Contains(skilled.Messages[0].Content, "Planla.") {
		t.Fatal("skill text reached the system prompt")
	}
	if last := skilled.Messages[len(skilled.Messages)-1]; last.Role != "user" || last.Content != skillMessage {
		t.Fatalf("user message = %+v, want the skill message as sent", last)
	}
}
