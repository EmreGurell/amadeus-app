package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// H5.1f acceptance 8: the permission presets. One list in a fixed order; a
// chat's preset is its recorded approval mode paired with its plan mode, and
// writing one goes through the same two paths (the approval mode's and the
// plan mark's), never a third state.

type presetState struct {
	SessionID    string `json:"session_id"`
	Preset       string `json:"preset"`
	ApprovalMode string `json:"approval_mode"`
	PlanMode     bool   `json:"plan_mode"`
	PlanSource   string `json:"plan_source"`
	Applied      bool   `json:"applied"`
}

func getPreset(t *testing.T, f *nativeChatFixture, sessionID string) presetState {
	t.Helper()
	rec := f.do(t, http.MethodGet, "/v1/chat/permission-preset?session_id="+sessionID, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET preset: %d %s", rec.Code, rec.Body.String())
	}
	var out presetState
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func postPreset(t *testing.T, f *nativeChatFixture, sessionID, preset string) presetState {
	t.Helper()
	rec := f.do(t, http.MethodPost, "/v1/chat/permission-preset", `{"session_id":"`+sessionID+`","preset":"`+preset+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST preset %s: %d %s", preset, rec.Code, rec.Body.String())
	}
	var out presetState
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestPermissionPresetsList(t *testing.T) {
	f := newNativeChatFixture(t)
	rec := f.do(t, http.MethodGet, "/v1/chat/permission-presets", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Presets []struct {
			ID           string `json:"id"`
			Label        string `json:"label_tr"`
			Description  string `json:"description_tr"`
			ApprovalMode string `json:"approval_mode"`
			Plan         bool   `json:"plan"`
		} `json:"presets"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range out.Presets {
		got = append(got, p.ID+"|"+p.Label+"|"+p.ApprovalMode+"|"+map[bool]string{true: "plan", false: "-"}[p.Plan])
		if p.Description == "" {
			t.Fatalf("%s has no description", p.ID)
		}
	}
	want := []string{"plan|Plan||plan", "ask|Her seferinde sor|ask|-", "auto_risky|Benim için onayla|auto_risky|-", "full_auto|Tam otomatik|full_auto|-"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("presets %v", got)
	}
	if rec := f.do(t, http.MethodPost, "/v1/chat/permission-presets", `{}`); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST list: %d", rec.Code)
	}
}

// Every preset written reads back as written, through the preset and through
// the mode and plan state it is made of; plan keeps the mode it found.
func TestPermissionPresetWriteAndRead(t *testing.T) {
	f := newNativeChatFixture(t)
	withPlanStore(t, f)
	ctx := context.Background()
	const chat = "chat-preset1"
	if state := getPreset(t, f, chat); state.Preset != "" || state.ApprovalMode != "" || state.PlanMode {
		t.Fatalf("a new chat %+v", state)
	}
	for _, step := range []struct{ preset, mode string }{
		{"full_auto", "full_auto"},
		{"plan", "full_auto"},
		{"ask", "ask"},
		{"plan", "ask"},
		{"auto_risky", "auto_risky"},
		{"full_auto", "full_auto"},
	} {
		wrote := postPreset(t, f, chat, step.preset)
		read := getPreset(t, f, chat)
		for _, s := range []presetState{wrote, read} {
			if s.SessionID != chat || s.Preset != step.preset || s.ApprovalMode != step.mode || s.PlanMode != (step.preset == "plan") {
				t.Fatalf("after %s: %+v", step.preset, s)
			}
		}
		mode, err := f.deps.Engine.Room.SessionApprovalMode(ctx, chat)
		if err != nil || mode != step.mode {
			t.Fatalf("after %s: recorded mode %q %v", step.preset, mode, err)
		}
		if p, _ := f.deps.Engine.Room.SessionPlanMode(ctx, chat); p.On != (step.preset == "plan") || (p.On && p.Source != "user") {
			t.Fatalf("after %s: plan mark %+v", step.preset, p)
		}
		if state := getPlanMode(t, f, chat); state.PlanMode != (step.preset == "plan") {
			t.Fatalf("after %s: plan-mode endpoint %+v", step.preset, state)
		}
	}
	// The old endpoint's write shows in the preset.
	if rec := f.do(t, http.MethodPost, "/v1/chat/approval-mode", `{"session_id":"`+chat+`","mode":"auto_risky"}`); rec.Code != http.StatusOK {
		t.Fatalf("approval-mode: %d %s", rec.Code, rec.Body.String())
	}
	if state := getPreset(t, f, chat); state.Preset != "auto_risky" || state.ApprovalMode != "auto_risky" {
		t.Fatalf("after approval-mode %+v", state)
	}
	// The plan-mode endpoint's write shows in the preset; the mode stays.
	if rec := f.do(t, http.MethodPost, "/v1/chat/plan-mode", `{"session_id":"`+chat+`","enabled":true}`); rec.Code != http.StatusOK {
		t.Fatalf("plan-mode: %d %s", rec.Code, rec.Body.String())
	}
	if state := getPreset(t, f, chat); state.Preset != "plan" || state.ApprovalMode != "auto_risky" || state.PlanSource != "user" {
		t.Fatalf("after plan-mode %+v", state)
	}
}

func TestPermissionPresetRefusals(t *testing.T) {
	f := newNativeChatFixture(t)
	withPlanStore(t, f)
	for _, tc := range []struct {
		method, body string
		status       int
	}{
		{http.MethodPost, `{"session_id":"chat-a","preset":"bypass"}`, http.StatusBadRequest},
		{http.MethodPost, `{"session_id":"chat-a","preset":""}`, http.StatusBadRequest},
		{http.MethodPost, `{"session_id":"chat-a","preset":"Plan"}`, http.StatusBadRequest},
		{http.MethodPost, `{"preset":"ask"}`, http.StatusBadRequest},
		{http.MethodPost, `{"session_id":"task-1","preset":"plan"}`, http.StatusBadRequest},
		{http.MethodPost, `{"session_id":"chat-a","preset":"ask","x":`, http.StatusBadRequest},
		{http.MethodPut, `{}`, http.StatusMethodNotAllowed},
	} {
		if rec := f.do(t, tc.method, "/v1/chat/permission-preset", tc.body); rec.Code != tc.status || !strings.Contains(rec.Body.String(), `"error"`) {
			t.Fatalf("%s %s: %d %s", tc.method, tc.body, rec.Code, rec.Body.String())
		}
	}
	if rec := f.do(t, http.MethodGet, "/v1/chat/permission-preset", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("GET without a session: %d %s", rec.Code, rec.Body.String())
	}
	if state := getPreset(t, f, "chat-a"); state.Preset != "" || state.PlanMode {
		t.Fatalf("a refused write was kept: %+v", state)
	}
}

// A preset other than plan while a plan card waits takes the chat out of
// plan mode for the turns to come, and does nothing to the running turn: its
// card stays open (no plan is carried out), and its lock holds until a plan is
// approved - a rejection keeps it.
func TestPermissionPresetDuringAPlanCard(t *testing.T) {
	f := newNativeChatFixture(t)
	withPlanStore(t, f)
	f.llm.queue(
		sseTools(llmCall{"c_in", "EnterPlanMode", `{}`}),
		sseTools(llmCall{"c_p", "ExitPlanMode", `{"plan":"1. yaz"}`}),
		sseTools(llmCall{"c_w", "Write", `{"path":"a.txt","content":"x"}`}),
		sseText("bitti"))
	s := f.start(t, map[string]any{"approval_mode": "ask"})
	events := s.expect(t, "session", "tool_use", "plan_mode", "tool_result", "tool_use", "approval_request")
	session, card := events[0], events[5]
	state := postPreset(t, f, session.SessionID, "full_auto")
	if state.PlanMode || state.Preset != "full_auto" || !state.Applied {
		t.Fatalf("preset %+v", state)
	}
	listing := f.do(t, http.MethodGet, "/v1/chat/turns", "")
	if !strings.Contains(listing.Body.String(), `"awaiting_approval":{"count":1,"kinds":["plan"]`) {
		t.Fatalf("the plan card no longer waits: %s", listing.Body.String())
	}
	f.decide(t, card.ApprovalID, "deny")
	rest := s.rest(t)
	if r := resultsByCall(rest)["c_w"]; !r.IsError || !strings.Contains(r.Output, "plan modu açık") {
		t.Fatalf("the running turn's lock opened: %+v", r.StreamEvent)
	}
	if state := getPreset(t, f, session.SessionID); state.Preset != "full_auto" || state.PlanMode {
		t.Fatalf("after the turn %+v", state)
	}
}
