package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"amadeus/internal/harness"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/pending"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
	"amadeus/internal/skills"
)

// Native turns of an agent with a prompt skill (H2.9c) on the gateway's real
// paths: an approval resumed through a fresh Engine.Build, and a queued turn
// re-run after its conversation was saved (N39).

const (
	testSkillBody    = "Cevabın sonuna KIRMIZI yaz."
	testSkillCatalog = "- kirmizi-imza: Cevap imzası gerektiğinde kullan."
)

// giveHeraASkill assigns one prompt skill to the fixture's native agent.
func giveHeraASkill(t *testing.T, f *harnessFixture) {
	t.Helper()
	table := skills.New()
	if err := table.Add(skills.Skill{ID: "skill-red", Name: "kirmizi-imza", Description: "Cevap imzası gerektiğinde kullan.",
		Type: "prompt", Source: "authored", Content: testSkillBody}); err != nil {
		t.Fatal(err)
	}
	f.deps.Engine.Skills = table
	hera, ok := f.deps.Engine.Agents.Resolve("hera")
	if !ok {
		t.Fatal("hera missing")
	}
	hera.SkillIDs = []string{"skill-red"}
	if err := f.deps.Engine.Agents.Update("hera", hera); err != nil {
		t.Fatal(err)
	}
}

func systemOf(req fakeOllamaRequest) string {
	for _, m := range req.Messages {
		if m.Role == "system" {
			return m.Content
		}
	}
	return ""
}

func skillResults(msgs []harness.Message) []harness.Message {
	var out []harness.Message
	for _, m := range msgs {
		if m.Role == harness.RoleTool && m.ToolName == tools.ToolSkill {
			out = append(out, m)
		}
	}
	return out
}

// A turn paused on a Write approval with a Skill call queued behind it is
// resumed by resumeSession, which builds the engine anew: that Build's
// registry has the Skill tool, the queued call runs without a card and hands
// the body over, and the resumed request's system prompt carries the catalog,
// not the body.
func TestResumedTurnRunsAQueuedSkillCallAfterAFreshBuild(t *testing.T) {
	fake := &fakeOllama{turns: []string{finalTurn("devam ettim")}}
	f := newHarnessFixture(t, fake.start(t))
	giveHeraASkill(t, f)

	write := tools.Call{ID: "c1", Name: "Write", Input: json.RawMessage(`{"path":"a.txt","content":"x"}`)}
	skill := tools.Call{ID: "c2", Name: tools.ToolSkill, Input: json.RawMessage(`{"skill":"kirmizi-imza"}`)}
	messages, err := harness.MarshalMessages([]harness.Message{
		{Role: harness.RoleUser, Content: "yaz ve imzala"},
		{Role: harness.RoleAssistant, ToolCalls: []harness.ToolCall{
			{ID: write.ID, Name: write.Name, Input: write.Input},
			{ID: skill.ID, Name: skill.Name, Input: skill.Input},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := approval.Classify(write)
	req.ID, req.SessionID = "ap-skill", "s-skill"
	if _, err := f.events.Dispatch(context.Background(), sessionlog.Command{
		ID: "cmd-skill", SessionID: "s-skill", Type: "turn.start", ActorKind: sessionlog.ActorClient,
	}, []sessionlog.Event{
		{SessionID: "s-skill", Type: sessionlog.SessionCreated},
		{SessionID: "s-skill", TurnID: "turn-skill", Type: sessionlog.TurnStarted},
		{SessionID: "s-skill", TurnID: "turn-skill", Type: sessionlog.UserMessage},
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.pending.Save(pending.Session{
		SessionID: "s-skill", ApprovalID: "ap-skill", AgentID: "hera", AccountID: "ollama-1",
		Brand: "ollama", Model: "qwen3:8b", WorkDir: f.workDir,
		Messages: messages, PendingCall: write, Request: req, RemainingCalls: []tools.Call{skill},
	}); err != nil {
		t.Fatal(err)
	}

	if w := f.do(t, http.MethodPost, "/v1/harness/approvals/ap-skill", `{"decision":"once"}`); w.Code != http.StatusAccepted {
		t.Fatalf("decision = %d: %s", w.Code, w.Body.String())
	}
	var saved []harness.Message
	deadline := time.Now().Add(5 * time.Second)
	for {
		saved, err = f.conversations.Load("s-skill")
		if err == nil && len(saved) > 0 && saved[len(saved)-1].Content == "devam ettim" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("resumed turn did not finish: %+v, %v", saved, err)
		}
		time.Sleep(time.Millisecond)
	}
	results := skillResults(saved)
	if len(results) != 1 || results[0].IsError || results[0].Content != tools.SkillHeader("kirmizi-imza")+"\n"+testSkillBody {
		t.Fatalf("queued Skill results = %+v", results)
	}
	if fake.count() != 1 {
		t.Fatalf("model requests = %d, want 1", fake.count())
	}
	system := systemOf(fake.request(0))
	if !strings.Contains(system, testSkillCatalog) || strings.Contains(system, testSkillBody) {
		t.Fatalf("resumed system prompt =\n%s", system)
	}
	if list, _ := f.pending.List(); len(list) != 0 {
		t.Fatalf("the Skill call parked for approval: %+v", list)
	}
}

// N39 with a skill load in the turn: the queued native turn loads the skill,
// answers, is saved, and dies before turn.completed. The worker's second
// attempt finds the turn in the saved conversation and asks the model
// nothing: the body is in the conversation once, not loaded again.
func TestRerunAfterSaveWithASkillLoadDoesNotLoadItAgain(t *testing.T) {
	fake := newHeldOllama(script(toolTurn(tools.ToolSkill, `{"skill":"kirmizi-imza"}`), finalTurn("cevap KIRMIZI"), finalTurn("tekrar")))
	f := newHarnessFixture(t, fake.start(t))
	giveHeraASkill(t, f)
	dieOnceAfterSave(t, "turn-skill")
	stop := startWorker(t, f)
	defer stop()

	postTurn(t, f, turnBody(f, "s-rerun-skill", "cmd-skill", "turn-skill", "imzalı cevap ver"))
	waitForCompletedTurnsOrDump(t, f, "s-rerun-skill", 1)

	if fake.count() != 2 {
		t.Fatalf("model requests = %d, want 2", fake.count())
	}
	if system := systemOf(fake.request(0)); !strings.Contains(system, testSkillCatalog) || strings.Contains(system, testSkillBody) {
		t.Fatalf("system prompt =\n%s", system)
	}
	saved := savedConversation(t, f, "s-rerun-skill")
	results := skillResults(saved)
	if len(results) != 1 || results[0].Content != tools.SkillHeader("kirmizi-imza")+"\n"+testSkillBody {
		t.Fatalf("Skill results in the saved conversation = %+v", results)
	}
	if countContent(saved, harness.RoleUser, "imzalı cevap ver") != 1 || countContent(saved, harness.RoleAssistant, "cevap KIRMIZI") != 1 {
		t.Fatalf("saved conversation = %+v", saved)
	}
	types := eventTypes(t, f, "s-rerun-skill")
	if countOf(types, "turn.completed") != 1 || countOf(types, "turn.failed") != 0 {
		t.Fatalf("events = %v", types)
	}
	waitInboxStatus(t, f, "cmd-skill", "completed")
}
