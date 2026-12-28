package httpapi

import (
	"encoding/json"
	"strings"
	"testing"

	"amadeus/internal/harness/tools"
	"amadeus/internal/turnregistry"
)

// H7.2b: CronCreate and CronDelete end to end in the gateway's native main
// chat: the person's card, the rule the backend receives, the chat's line.

const cronCreateInput = `{"name":"Sabah özeti","prompt":"Gelen kutusunu özetle.","schedule":{"type":"daily","at":"09:00"}}`

func newCronWriteFixture(t *testing.T) (*nativeChatFixture, *fakeAutomationBackend) {
	t.Helper()
	f := newNativeChatFixture(t)
	withPlanStore(t, f)
	backend := &fakeAutomationBackend{}
	f.deps.Automations = backend
	f.deps.AutomationRunner, f.deps.AutomationTimezone = "desktop", "Europe/Istanbul"
	return f, backend
}

func noticeMessages(events []turnregistry.Event) []string {
	var out []string
	for _, ev := range events {
		if ev.Type == "user_notice" {
			out = append(out, ev.Message)
		}
	}
	return out
}

// The card opens in every approval mode; approved, the backend gets the rule
// the card described with the chat's own ids; "always" leaves nothing, so the
// next call in the same turn asks again.
func TestNativeChatCronCreateCard(t *testing.T) {
	for _, mode := range []string{"ask", "auto_risky", "full_auto"} {
		t.Run(mode, func(t *testing.T) {
			f, backend := newCronWriteFixture(t)
			f.llm.queue(sseTools(llmCall{"c1", "CronCreate", cronCreateInput}, llmCall{"c2", "CronCreate", cronCreateInput}), sseText("bitti"))
			s := f.start(t, map[string]any{"approval_mode": mode})
			sessionID := s.expect(t, "session")[0].SessionID
			cardOf := func() turnregistry.Event {
				t.Helper()
				for {
					if ev := s.next(t); ev.Type == "approval_request" {
						return ev
					}
				}
			}
			first := cardOf()
			if first.Tool != tools.ToolCronCreate || first.OnceOnly == nil || !*first.OnceOnly ||
				!strings.Contains(first.Summary, "Zamanlanmış iş: Sabah özeti") ||
				!strings.Contains(first.Summary, "Her gün 09:00 (Europe/Istanbul)") ||
				!strings.Contains(first.Summary, "Yalnız bu bilgisayar açıkken koşar") ||
				!strings.Contains(first.Summary, "Gelen kutusunu özetle.") {
				t.Fatalf("card %+v", first.StreamEvent)
			}
			f.decide(t, first.ApprovalID, "always")
			second := cardOf()
			if second.ApprovalID == first.ApprovalID {
				t.Fatal("the same card twice")
			}
			f.decide(t, second.ApprovalID, "deny")
			events := s.rest(t)
			if len(backend.created) != 1 {
				t.Fatalf("%d rules created; the second card was denied and \"always\" must leave no permission", len(backend.created))
			}
			if r := resultsByCall(s.events)["c2"]; !r.IsError || !strings.Contains(r.Output, "iş kurulmadı") {
				t.Fatalf("denied result %+v (%d events)", r, len(events))
			}
			n := backend.created[0]
			if n.CreatedVia != "agent" || n.CreatedSessionID != sessionID || n.CreatedAgentID != "kirke" || n.RequestedAgentID != "kirke" ||
				n.Runner != "desktop" || n.Timezone != "Europe/Istanbul" || n.Mode != "single" || !n.Enabled || n.PreApproved == nil || len(n.PreApproved) != 0 {
				t.Fatalf("rule %+v", n)
			}
		})
	}
}

func TestNativeChatCronCreateApprovedTellsTheChatAndAnswers(t *testing.T) {
	f, backend := newCronWriteFixture(t)
	f.llm.queue(sseTools(llmCall{"c1", "CronCreate", cronCreateInput}), sseText("kuruldu"))
	s := f.start(t, map[string]any{"approval_mode": "ask"})
	s.expect(t, "session")
	card := s.expect(t, "tool_use", "approval_request")[1]
	f.decide(t, card.ApprovalID, "once")
	events := s.rest(t)
	notes := noticeMessages(events)
	if len(notes) != 1 || !strings.HasPrefix(notes[0], "Zamanlandı: Sabah özeti, Her gün 09:00") {
		t.Fatalf("notices %v", notes)
	}
	r := resultsByCall(events)["c1"]
	var out struct {
		ID        int     `json:"id"`
		RunsOn    string  `json:"runs_on"`
		ExpiresAt *string `json:"expires_at"`
		Schedule  string  `json:"schedule"`
	}
	if err := json.Unmarshal([]byte(r.Output), &out); err != nil || out.ID != 41 || out.RunsOn != "desktop" || out.ExpiresAt == nil || out.Schedule != "daily 09:00" {
		t.Fatalf("result %q (%v)", r.Output, err)
	}
	if len(backend.created) != 1 {
		t.Fatalf("%d rules", len(backend.created))
	}
}

// Denied: nothing is sent and the chat is told nothing.
func TestNativeChatCronCreateDeniedSendsNothing(t *testing.T) {
	f, backend := newCronWriteFixture(t)
	f.llm.queue(sseTools(llmCall{"c1", "CronCreate", cronCreateInput}), sseText("tamam"))
	s := f.start(t, map[string]any{"approval_mode": "full_auto"})
	s.expect(t, "session")
	card := s.expect(t, "tool_use", "approval_request")[1]
	f.decide(t, card.ApprovalID, "deny")
	events := s.rest(t)
	if r := resultsByCall(events)["c1"]; !r.IsError || !strings.Contains(r.Output, "kullanıcı zamanlanmış işi onaylamadı; iş kurulmadı") {
		t.Fatalf("%+v", r)
	}
	if len(backend.created) != 0 || len(noticeMessages(events)) != 0 {
		t.Fatalf("created %d, notices %v", len(backend.created), noticeMessages(events))
	}
}

// Plan mode: refused before the card, in every mode; the list is still read.
func TestNativeChatCronWritesUnderPlanMode(t *testing.T) {
	f, backend := newCronWriteFixture(t)
	f.llm.queue(sseText("bir"))
	session, _, _ := f.runTurn(t, map[string]any{})
	f.llm.queue(sseTools(llmCall{"c1", "CronCreate", cronCreateInput}, llmCall{"c2", "CronDelete", `{"id":3}`}, llmCall{"c3", "CronList", `{}`}), sseText("iki"))
	_, _, events := f.runTurn(t, map[string]any{"cli_session_id": session.CLISessionID, "plan_mode": true, "approval_mode": "full_auto"})
	results := resultsByCall(events)
	for _, id := range []string{"c1", "c2"} {
		if r := results[id]; !r.IsError || !strings.Contains(r.Output, "plan modu açık") {
			t.Fatalf("%s: %+v", id, r)
		}
	}
	if r := results["c3"]; r.IsError {
		t.Fatalf("CronList %+v", r)
	}
	if len(eventsOfTypeTurn(events, "approval_request")) != 0 || len(backend.created) != 0 || len(backend.deleted) != 0 {
		t.Fatal("a card or a write under the plan lock")
	}
}

// CronDelete: this chat's own rule goes, no card, a line in the chat; the
// user's and another chat's stay.
func TestNativeChatCronDelete(t *testing.T) {
	f, backend := newCronWriteFixture(t)
	f.llm.queue(sseText("bir"))
	session, _, _ := f.runTurn(t, map[string]any{})
	here := session.SessionID
	backend.rules = []tools.AutomationRule{agentRule(1, "Benim", here), agentRule(2, "Başkasının", "baska-sohbet"), agentRule(3, "Kullanıcı", "")}
	f.llm.queue(sseTools(llmCall{"d1", "CronDelete", `{"id":1}`}, llmCall{"d2", "CronDelete", `{"id":2}`}, llmCall{"d3", "CronDelete", `{"id":3}`}), sseText("tamam"))
	_, _, events := f.runTurn(t, map[string]any{"cli_session_id": session.CLISessionID, "approval_mode": "ask"})
	results := resultsByCall(events)
	if r := results["d1"]; r.IsError {
		t.Fatalf("own rule: %+v", r)
	}
	for _, id := range []string{"d2", "d3"} {
		if r := results[id]; !r.IsError || !strings.Contains(r.Output, "yalnız bu sohbette kurulan iş silinebilir") {
			t.Fatalf("%s: %+v", id, r)
		}
	}
	if len(backend.deleted) != 1 || backend.deleted[0] != 1 {
		t.Fatalf("deleted %v", backend.deleted)
	}
	if len(eventsOfTypeTurn(events, "approval_request")) != 0 {
		t.Fatal("CronDelete opened a card")
	}
	if notes := noticeMessages(events); len(notes) != 1 || notes[0] != "Zamanlanmış iş silindi: Benim" {
		t.Fatalf("notices %v", notes)
	}
}

// The call as the stream shows it carries the prompt masked.
func TestNativeChatCronCreateShowsAMaskedPrompt(t *testing.T) {
	f, _ := newCronWriteFixture(t)
	secret := "sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789"
	input := `{"name":"n","prompt":"kullan ` + secret + ` ile","schedule":{"type":"daily","at":"09:00"}}`
	f.llm.queue(sseTools(llmCall{"c1", "CronCreate", input}), sseText("tamam"))
	s := f.start(t, map[string]any{"approval_mode": "ask"})
	s.expect(t, "session")
	card := s.expect(t, "tool_use", "approval_request")[1]
	f.decide(t, card.ApprovalID, "deny")
	events := s.rest(t)
	for _, ev := range s.events {
		if strings.Contains(string(ev.Input), "abcdefghijklmnopqrstuvwxyz") {
			t.Fatalf("a %s event shows the key: %s", ev.Type, ev.Input)
		}
	}
	_ = events
}

// The bridge (Claude and Codex): the tools answer through the MCP server. A
// brand chat has no agent a scheduled prompt could run as, so CronCreate says
// so and opens no card; under Claude's plan mode the writing ones are refused
// before anything is asked or sent.
func TestChatStream_BridgeCronWrites(t *testing.T) {
	for _, brand := range []string{"claude", "codex"} {
		t.Run(brand, func(t *testing.T) {
			f := newGoalBridgeFixture(t)
			backend := &fakeAutomationBackend{}
			f.deps.Automations = backend
			f.deps.AutomationRunner, f.deps.AutomationTimezone = "desktop", "Europe/Istanbul"
			f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{{tools.ToolCronCreate, cronCreateInput}}})
			events := f.turn(t, map[string]any{"brand": brand, "approval_mode": "full_auto", "conversation_id": "c1"})
			if r := resultOf(t, events, 1); !r.IsError || !strings.Contains(r.Output, "ajana bağlı değil") {
				t.Fatalf("result %+v", r)
			}
			if len(eventsOf(events, "approval_request")) != 0 || len(backend.created) != 0 {
				t.Fatal("a card or a rule for a chat with no agent")
			}
		})
	}
	t.Run("claude plan mode", func(t *testing.T) {
		f := newGoalBridgeFixture(t)
		backend := &fakeAutomationBackend{}
		f.deps.Automations = backend
		sessionID := f.chat(t, "claude", nil)
		f.seed(t, sessionID, 8)
		f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{{tools.ToolCronCreate, cronCreateInput}, {tools.ToolCronDelete, `{"id":3}`}, {tools.ToolCronList, `{}`}}})
		events := f.turn(t, map[string]any{"brand": "claude", "cli_session_id": "claude-session", "approval_mode": "full_auto", "plan_mode": true})
		for n := 1; n <= 2; n++ {
			if r := resultOf(t, events, n); !r.IsError || !strings.Contains(r.Output, "plan modunda") {
				t.Fatalf("call %d %+v", n, r)
			}
		}
		if r := resultOf(t, events, 3); r.IsError {
			t.Fatalf("CronList %+v", r)
		}
		if len(eventsOf(events, "approval_request")) != 0 || len(backend.created) != 0 || len(backend.deleted) != 0 {
			t.Fatal("a card or a write under plan mode")
		}
	})
}
