package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/harness/room"
	"amadeus/internal/turnregistry"
)

// H5.1f: the model enters plan mode itself in the native main chat, and the
// chat stays in plan mode past the turn until a plan is approved or the
// person turns it off.

// withPlanStore gives the fixture's gateway a session store on disk (the
// gateway's rooms.db) and returns its path.
func withPlanStore(t *testing.T, f *nativeChatFixture) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rooms.db")
	store, err := room.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	f.deps.Engine.Room = store
	t.Cleanup(func() { f.deps.Engine.Room.Close() })
	return path
}

// reopenPlanStore is the gateway starting again: the store is closed and
// opened from the same file.
func reopenPlanStore(t *testing.T, f *nativeChatFixture, path string) {
	t.Helper()
	if err := f.deps.Engine.Room.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := room.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	f.deps.Engine.Room = store
}

type planModeState struct {
	SessionID string `json:"session_id"`
	PlanMode  bool   `json:"plan_mode"`
	Source    string `json:"source"`
	Reason    string `json:"reason"`
}

func getPlanMode(t *testing.T, f *nativeChatFixture, sessionID string) planModeState {
	t.Helper()
	rec := f.do(t, http.MethodGet, "/v1/chat/plan-mode?session_id="+sessionID, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET plan-mode: %d %s", rec.Code, rec.Body.String())
	}
	var out planModeState
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func resultsByCall(events []turnregistry.Event) map[string]turnregistry.Event {
	out := map[string]turnregistry.Event{}
	for _, ev := range planEvents(events, "tool_result") {
		out[ev.CallID] = ev
	}
	return out
}

// Acceptance 1 and 7: EnterPlanMode raises no card in any mode; the write
// after it is refused before the gate; a read-only command meets the gate
// (a card in ask, which is denied here). The stream says plan mode was
// entered, with the reason, and the chat's plan state says so too.
func TestNativeChatEnterPlanModeLocksTheTurn(t *testing.T) {
	for _, mode := range []string{"ask", "full_auto"} {
		t.Run(mode, func(t *testing.T) {
			f := newNativeChatFixture(t)
			withPlanStore(t, f)
			f.llm.queue(
				sseTools(llmCall{"c_in", "EnterPlanMode", `{"reason":"çok dosyalı değişiklik"}`}),
				sseTools(llmCall{"c_w", "Write", `{"path":"yeni.txt","content":"x"}`}),
				sseTools(llmCall{"c_ls", "Bash", `{"command":"git status"}`}),
				sseText("planım hazır"))
			s := f.start(t, map[string]any{"approval_mode": mode})
			session := s.expect(t, "session")[0]
			var events []turnregistry.Event
			if mode == "ask" {
				events = s.expect(t, "tool_use", "plan_mode", "tool_result", "tool_use", "tool_result", "tool_use", "approval_request")
				card := events[6]
				if card.Tool != "Bash" || card.Summary != "git status" {
					t.Fatalf("card %+v", card.StreamEvent)
				}
				f.decide(t, card.ApprovalID, "deny")
			}
			events = append(events, s.rest(t)...)
			for _, ask := range planEvents(events, "approval_request") {
				if ask.Tool != "Bash" {
					t.Fatalf("card for %s", ask.Tool)
				}
			}
			entered := planEvents(events, "plan_mode")
			if len(entered) != 1 || entered[0].PlanMode == nil || !*entered[0].PlanMode || entered[0].PlanSource != "model" ||
				entered[0].Message != "çok dosyalı değişiklik" {
				t.Fatalf("plan_mode events %+v", entered)
			}
			results := resultsByCall(events)
			if r := results["c_in"]; r.IsError || !strings.Contains(r.Output, "Plan moduna geçildi") {
				t.Fatalf("enter %+v", r.StreamEvent)
			}
			if r := results["c_w"]; !r.IsError || !strings.Contains(r.Output, "plan modu açık") {
				t.Fatalf("write %+v", r.StreamEvent)
			}
			if mode == "full_auto" {
				// It passed the lock and the gate and ran (the fixture's folder
				// is no repository, so git itself fails).
				if r := results["c_ls"]; strings.Contains(r.Output, "plan modu") || strings.Contains(r.Output, "denied") {
					t.Fatalf("read-only command in full_auto %+v", r.StreamEvent)
				}
			}
			if _, err := os.Stat(filepath.Join(f.workDir, "yeni.txt")); !os.IsNotExist(err) {
				t.Fatalf("written: %v", err)
			}
			state := getPlanMode(t, f, session.SessionID)
			if !state.PlanMode || state.Source != "model" || state.Reason != "çok dosyalı değişiklik" || state.SessionID != session.SessionID {
				t.Fatalf("state %+v", state)
			}
		})
	}
}

// Acceptance 2: a turn that entered plan mode and ended without a plan leaves
// the chat in plan mode: the next turn starts locked though the client sends
// plan_mode false, its user message carries the directive, and so does a
// turn after the gateway starts again (the store read from disk).
func TestNativeChatPlanModeOutlivesTheTurn(t *testing.T) {
	f := newNativeChatFixture(t)
	path := withPlanStore(t, f)
	f.llm.queue(sseTools(llmCall{"c_in", "EnterPlanMode", `{}`}), sseText("araştırıyorum"))
	session, _, _ := f.runTurn(t, map[string]any{"approval_mode": "full_auto"})

	for _, restart := range []bool{false, true} {
		if restart {
			reopenPlanStore(t, f, path)
		}
		f.llm.queue(sseTools(llmCall{"c_w", "Write", `{"path":"a.txt","content":"x"}`}), sseText("tamam"))
		_, _, events := f.runTurn(t, map[string]any{"cli_session_id": session.CLISessionID, "plan_mode": false, "approval_mode": "full_auto"})
		if r := resultsByCall(events)["c_w"]; !r.IsError || !strings.Contains(r.Output, "plan modu açık") {
			t.Fatalf("restart=%v: write %+v", restart, r.StreamEvent)
		}
		if got := lastUserText(f.llm.request(t, f.llm.count()-2)); !strings.HasSuffix(got, nativePlanDirective) {
			t.Fatalf("restart=%v: user message %q", restart, got)
		}
		if _, err := os.Stat(filepath.Join(f.workDir, "a.txt")); !os.IsNotExist(err) {
			t.Fatalf("written: %v", err)
		}
	}
}

// Acceptance 3: a rejected plan keeps the lock and the mark; an approved one
// clears the mark, so the next turn is out of plan mode.
func TestNativeChatPlanApprovalClearsTheMark(t *testing.T) {
	f := newNativeChatFixture(t)
	withPlanStore(t, f)
	f.llm.queue(
		sseTools(llmCall{"c_in", "EnterPlanMode", `{"reason":"önce plan"}`}),
		sseTools(llmCall{"c_p1", "ExitPlanMode", `{"plan":"1. yaz"}`}),
		sseTools(llmCall{"c_w1", "Write", `{"path":"a.txt","content":"x"}`}),
		sseTools(llmCall{"c_p2", "ExitPlanMode", `{"plan":"1. testle\n2. yaz"}`}),
		sseTools(llmCall{"c_w2", "Write", `{"path":"a.txt","content":"x"}`}),
		sseText("bitti"))
	s := f.start(t, map[string]any{"approval_mode": "full_auto"})
	events := s.expect(t, "session", "tool_use", "plan_mode", "tool_result", "tool_use", "approval_request")
	session, card := events[0], events[5]
	if card.Tool != "ExitPlanMode" {
		t.Fatalf("card %+v", card.StreamEvent)
	}
	f.decide(t, card.ApprovalID, "deny")
	events = s.expect(t, "approval.decided", "tool_result", "tool_use", "tool_result", "tool_use", "approval_request")
	if !events[3].IsError || !strings.Contains(events[3].Output, "plan modu açık") {
		t.Fatalf("write after rejection %+v", events[3].StreamEvent)
	}
	if state := getPlanMode(t, f, session.SessionID); !state.PlanMode {
		t.Fatalf("rejection cleared the mark: %+v", state)
	}
	f.decide(t, events[5].ApprovalID, "once")
	events = s.expect(t, "approval.decided", "tool_result", "tool_use", "tool_result", "text", "done")
	if events[3].IsError || events[3].CallID != "c_w2" {
		t.Fatalf("approved write %+v", events[3].StreamEvent)
	}
	s.rest(t)
	if state := getPlanMode(t, f, session.SessionID); state.PlanMode {
		t.Fatalf("approval left the mark: %+v", state)
	}
	f.llm.queue(sseTools(llmCall{"c_w3", "Write", `{"path":"b.txt","content":"y"}`}), sseText("tamam"))
	_, _, rest := f.runTurn(t, map[string]any{"cli_session_id": session.CLISessionID, "approval_mode": "full_auto"})
	if r := resultsByCall(rest)["c_w3"]; r.IsError {
		t.Fatalf("next turn still locked: %+v", r.StreamEvent)
	}
}

// Acceptance 4: the person turns plan mode off (POST /v1/chat/plan-mode): the
// next turn is not locked. Turning it on there keeps the next turn locked.
func TestNativeChatUserTurnsPlanModeOff(t *testing.T) {
	f := newNativeChatFixture(t)
	withPlanStore(t, f)
	f.llm.queue(sseTools(llmCall{"c_in", "EnterPlanMode", `{}`}), sseText("araştırıyorum"))
	session, _, _ := f.runTurn(t, map[string]any{"approval_mode": "full_auto"})
	if rec := f.do(t, http.MethodPost, "/v1/chat/plan-mode", `{"session_id":"`+session.SessionID+`","enabled":false}`); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), `"plan_mode":false`) {
		t.Fatalf("POST plan-mode: %d %s", rec.Code, rec.Body.String())
	}
	f.llm.queue(sseTools(llmCall{"c_w", "Write", `{"path":"a.txt","content":"x"}`}), sseText("tamam"))
	_, _, events := f.runTurn(t, map[string]any{"cli_session_id": session.CLISessionID, "approval_mode": "full_auto"})
	if r := resultsByCall(events)["c_w"]; r.IsError {
		t.Fatalf("write after turning plan mode off %+v", r.StreamEvent)
	}
	if got := lastUserText(f.llm.request(t, f.llm.count()-2)); strings.Contains(got, "Plan modu") {
		t.Fatalf("directive after turning plan mode off: %q", got)
	}

	if rec := f.do(t, http.MethodPost, "/v1/chat/plan-mode", `{"session_id":"`+session.SessionID+`","enabled":true}`); rec.Code != http.StatusOK {
		t.Fatalf("POST plan-mode on: %d %s", rec.Code, rec.Body.String())
	}
	if state := getPlanMode(t, f, session.SessionID); !state.PlanMode || state.Source != "user" {
		t.Fatalf("state %+v", state)
	}
	f.llm.queue(sseTools(llmCall{"c_w2", "Write", `{"path":"b.txt","content":"x"}`}), sseText("tamam"))
	_, _, events = f.runTurn(t, map[string]any{"cli_session_id": session.CLISessionID, "approval_mode": "full_auto"})
	if r := resultsByCall(events)["c_w2"]; !r.IsError || !strings.Contains(r.Output, "plan modu açık") {
		t.Fatalf("write after turning plan mode on %+v", r.StreamEvent)
	}
}

// The plan-mode endpoint's refusals, in the approval-mode endpoint's shape.
func TestChatPlanModeEndpointRefusals(t *testing.T) {
	f := newNativeChatFixture(t)
	withPlanStore(t, f)
	for _, tc := range []struct {
		method, path, body string
		status             int
	}{
		{http.MethodPost, "/v1/chat/plan-mode", `{"enabled":true}`, http.StatusBadRequest},
		{http.MethodPost, "/v1/chat/plan-mode", `{"session_id":"chat-x"}`, http.StatusBadRequest},
		{http.MethodPost, "/v1/chat/plan-mode", `{"session_id":"task-1","enabled":true}`, http.StatusBadRequest},
		{http.MethodPost, "/v1/chat/plan-mode", `nope`, http.StatusBadRequest},
		{http.MethodGet, "/v1/chat/plan-mode", ``, http.StatusBadRequest},
		{http.MethodDelete, "/v1/chat/plan-mode", ``, http.StatusMethodNotAllowed},
	} {
		if rec := f.do(t, tc.method, tc.path, tc.body); rec.Code != tc.status || !strings.Contains(rec.Body.String(), `"error"`) {
			t.Fatalf("%s %s %s: %d %s", tc.method, tc.path, tc.body, rec.Code, rec.Body.String())
		}
	}
	// A chat that never had it: off.
	if state := getPlanMode(t, f, "chat-hic"); state.PlanMode {
		t.Fatalf("state %+v", state)
	}
}

// Acceptance 5, gateway side: a direct /v1/harness turn (the path queued and
// room turns, sub-agents and the task runner build on: no plan switch) has no
// EnterPlanMode - a call of it is an unknown tool's error - and no plan mode
// is set for the session.
func TestHarnessTurnCannotEnterPlanMode(t *testing.T) {
	f := newNativeChatFixture(t)
	withPlanStore(t, f)
	f.llm.queue(sseTools(llmCall{"c_in", "EnterPlanMode", `{"reason":"x"}`}), sseText("tamam"))
	// The agent's mode is ask: the unknown tool raises the ordinary card, as
	// any unknown tool does there. It is denied here; nothing else asks.
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- f.do(t, http.MethodPost, "/v1/harness/stream",
			`{"prompt":"selam","session_id":"chat-headless","agent_id":"kirke","workdir":"`+f.workDir+`"}`)
	}()
	var rec *httptest.ResponseRecorder
	deadline := time.After(20 * time.Second)
	for rec == nil {
		select {
		case rec = <-done:
		case <-deadline:
			t.Fatal("the headless turn did not end")
		case <-time.After(10 * time.Millisecond):
			for _, p := range f.broker.Pending() {
				if p.Request.Tool != "EnterPlanMode" {
					t.Fatalf("unexpected card %s", p.Request.Tool)
				}
				if err := f.broker.Decide(p.ID, "deny"); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("harness stream: %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, `"type":"plan_mode"`) || strings.Contains(body, "Plan moduna geçildi") {
		t.Fatalf("headless turn entered plan mode: %s", body)
	}
	if !strings.Contains(body, `"call_id":"c_in"`) || !strings.Contains(body, `"is_error":true`) {
		t.Fatalf("EnterPlanMode was not refused: %s", body)
	}
	tools := toolNamesOf(t, f.llm.rawTools(t, 0))
	for _, name := range tools {
		if name == "EnterPlanMode" || name == "ExitPlanMode" {
			t.Fatalf("headless tool list has %s: %v", name, tools)
		}
	}
	p, err := f.deps.Engine.Room.SessionPlanMode(context.Background(), "chat-headless")
	if err != nil || p.On {
		t.Fatalf("plan mark %+v %v", p, err)
	}
}
