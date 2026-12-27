package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// H5.1f fix 1: a chat's plan mode holds in the gateway's process when its
// durable record cannot be kept, and a running turn is narrowed when the
// person turns plan mode on.

// failingPlanRecords is a session store whose plan-mode writes fail (a
// read-only database): reads go to the real store and find no row.
type failingPlanRecords struct {
	chatPlanRecords
	failSet, failClear bool
}

var errPlanRecordWrite = errors.New("salt okunur veritabanı")

func (s *failingPlanRecords) SetSessionPlanMode(ctx context.Context, sessionID, source, reason string) error {
	if s.failSet {
		return errPlanRecordWrite
	}
	return s.chatPlanRecords.SetSessionPlanMode(ctx, sessionID, source, reason)
}

func (s *failingPlanRecords) ClearSessionPlanMode(ctx context.Context, sessionID string) error {
	if s.failClear {
		return errPlanRecordWrite
	}
	return s.chatPlanRecords.ClearSessionPlanMode(ctx, sessionID)
}

// The model enters plan mode with no store at all, and with one whose write
// fails: the tool says the mark is not durable, the next turn still starts
// locked though the client sends plan_mode false, another chat is not
// touched, and an approved plan clears the mark in the process too.
func TestNativeChatPlanModeHoldsWithoutADurableRecord(t *testing.T) {
	for _, store := range []string{"none", "failing"} {
		t.Run(store, func(t *testing.T) {
			f := newNativeChatFixture(t)
			if store == "failing" {
				withPlanStore(t, f)
				f.deps.planRecords = &failingPlanRecords{chatPlanRecords: f.deps.Engine.Room, failSet: true}
			}
			f.llm.queue(sseTools(llmCall{"c_in", "EnterPlanMode", `{"reason":"önce plan"}`}), sseText("araştırıyorum"))
			session, _, events := f.runTurn(t, map[string]any{"approval_mode": "full_auto"})
			if r := resultsByCall(events)["c_in"]; r.IsError || !strings.Contains(r.Output, "kalıcı kaydedilemedi") {
				t.Fatalf("enter %+v", r.StreamEvent)
			}
			if state := getPlanMode(t, f, session.SessionID); !state.PlanMode || state.Source != "model" || state.Reason != "önce plan" {
				t.Fatalf("state %+v", state)
			}

			f.llm.queue(sseTools(llmCall{"c_w", "Write", `{"path":"a.txt","content":"x"}`}), sseText("tamam"))
			_, _, events = f.runTurn(t, map[string]any{"cli_session_id": session.CLISessionID, "plan_mode": false, "approval_mode": "full_auto"})
			if r := resultsByCall(events)["c_w"]; !r.IsError || !strings.Contains(r.Output, "plan modu açık") {
				t.Fatalf("next turn's write %+v", r.StreamEvent)
			}
			if _, err := os.Stat(filepath.Join(f.workDir, "a.txt")); !os.IsNotExist(err) {
				t.Fatalf("written: %v", err)
			}

			// Another chat is not in plan mode.
			f.llm.queue(sseTools(llmCall{"c_o", "Write", `{"path":"b.txt","content":"y"}`}), sseText("tamam"))
			other, _, events := f.runTurn(t, map[string]any{"approval_mode": "full_auto"})
			if other.SessionID == session.SessionID {
				t.Fatalf("same chat %s", other.SessionID)
			}
			if r := resultsByCall(events)["c_o"]; r.IsError {
				t.Fatalf("other chat's write %+v", r.StreamEvent)
			}
			if state := getPlanMode(t, f, other.SessionID); state.PlanMode {
				t.Fatalf("other chat %+v", state)
			}

			// An approved plan takes the chat out of plan mode, here too.
			f.llm.queue(
				sseTools(llmCall{"c_p", "ExitPlanMode", `{"plan":"1. yaz"}`}),
				sseTools(llmCall{"c_w2", "Write", `{"path":"c.txt","content":"z"}`}),
				sseText("bitti"))
			s := f.start(t, map[string]any{"cli_session_id": session.CLISessionID, "approval_mode": "full_auto"})
			card := s.expect(t, "session", "tool_use", "approval_request")[2]
			if card.Tool != "ExitPlanMode" {
				t.Fatalf("card %+v", card.StreamEvent)
			}
			f.decide(t, card.ApprovalID, "once")
			if r := resultsByCall(s.rest(t))["c_w2"]; r.IsError {
				t.Fatalf("approved write %+v", r.StreamEvent)
			}
			if state := getPlanMode(t, f, session.SessionID); state.PlanMode {
				t.Fatalf("approval left the mark: %+v", state)
			}
			f.llm.queue(sseTools(llmCall{"c_w3", "Write", `{"path":"d.txt","content":"w"}`}), sseText("tamam"))
			_, _, events = f.runTurn(t, map[string]any{"cli_session_id": session.CLISessionID, "approval_mode": "full_auto"})
			if r := resultsByCall(events)["c_w3"]; r.IsError {
				t.Fatalf("turn after approval still locked: %+v", r.StreamEvent)
			}
		})
	}
}

// H5.1f fix 2: the person turns plan mode on (the plan switch or the plan
// preset) while a native turn runs: the write the model asks for after it
// meets the closed lock; the one before it stood. Also when the switch comes
// between the turn's setup (which read the mark) and its run.
func TestUserPlanModeClosesTheRunningTurn(t *testing.T) {
	posts := map[string]func(id string) (string, string){
		"plan-mode": func(id string) (string, string) {
			return "/v1/chat/plan-mode", `{"session_id":"` + id + `","enabled":true}`
		},
		"preset": func(id string) (string, string) {
			return "/v1/chat/permission-preset", `{"session_id":"` + id + `","preset":"plan"}`
		},
	}
	for name, post := range posts {
		t.Run(name+"/between-tool-calls", func(t *testing.T) {
			f := newNativeChatFixture(t)
			withPlanStore(t, f)
			reached, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			t.Cleanup(func() { once.Do(func() { close(release) }) })
			f.llm.queue(
				sseTools(llmCall{"c_w1", "Write", `{"path":"a.txt","content":"x"}`}),
				func(w http.ResponseWriter) {
					close(reached)
					<-release
					sseTools(llmCall{"c_w2", "Write", `{"path":"b.txt","content":"y"}`})(w)
				},
				sseText("tamam"))
			s := f.start(t, map[string]any{"approval_mode": "full_auto"})
			session := s.expect(t, "session")[0]
			select {
			case <-reached:
			case <-time.After(10 * time.Second):
				t.Fatal("the turn never asked the model a second time")
			}
			path, body := post(session.SessionID)
			if rec := f.do(t, http.MethodPost, path, body); rec.Code != http.StatusOK {
				t.Fatalf("POST %s: %d %s", path, rec.Code, rec.Body.String())
			}
			once.Do(func() { close(release) })
			results := resultsByCall(s.rest(t))
			if r := results["c_w1"]; r.IsError {
				t.Fatalf("write before the switch %+v", r.StreamEvent)
			}
			if r := results["c_w2"]; !r.IsError || !strings.Contains(r.Output, "plan modu açık") {
				t.Fatalf("write after the switch %+v", r.StreamEvent)
			}
			if _, err := os.Stat(filepath.Join(f.workDir, "b.txt")); !os.IsNotExist(err) {
				t.Fatalf("written: %v", err)
			}
		})
		t.Run(name+"/between-setup-and-run", func(t *testing.T) {
			f := newNativeChatFixture(t)
			withPlanStore(t, f)
			f.llm.queue(sseText("merhaba"))
			session, _, _ := f.runTurn(t, map[string]any{"approval_mode": "full_auto"})
			path, body := post(session.SessionID)
			var code int
			f.sessions.beforeNativeRun = func(string) {
				code = f.do(t, http.MethodPost, path, body).Code
			}
			f.llm.queue(sseTools(llmCall{"c_w", "Write", `{"path":"a.txt","content":"x"}`}), sseText("tamam"))
			_, _, events := f.runTurn(t, map[string]any{"cli_session_id": session.CLISessionID, "approval_mode": "full_auto"})
			f.sessions.beforeNativeRun = nil
			if code != http.StatusOK {
				t.Fatalf("POST %s: %d", path, code)
			}
			if r := resultsByCall(events)["c_w"]; !r.IsError || !strings.Contains(r.Output, "plan modu açık") {
				t.Fatalf("write %+v", r.StreamEvent)
			}
		})
	}
}

type planWriteAnswer struct {
	presetState
	Partial bool   `json:"partial"`
	Error   string `json:"error"`
}

func decodePlanWriteAnswer(t *testing.T, body []byte) planWriteAnswer {
	t.Helper()
	var out planWriteAnswer
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return out
}

// H5.1f fix 1, the person's side: turning plan mode on without a durable
// record keeps it on in the process, and the answer says so - the real state,
// partial, the error - with the status it had (503 without a store, 500 when
// the write fails).
func TestPlanModeOnReportsAnUnsavedMark(t *testing.T) {
	for _, store := range []string{"none", "failing"} {
		t.Run(store, func(t *testing.T) {
			f := newNativeChatFixture(t)
			want := http.StatusServiceUnavailable
			if store == "failing" {
				withPlanStore(t, f)
				f.deps.planRecords = &failingPlanRecords{chatPlanRecords: f.deps.Engine.Room, failSet: true}
				want = http.StatusInternalServerError
			}
			for _, tc := range []struct{ id, path, body string }{
				{"chat-u1", "/v1/chat/plan-mode", `{"session_id":"chat-u1","enabled":true}`},
				{"chat-u2", "/v1/chat/permission-preset", `{"session_id":"chat-u2","preset":"plan"}`},
			} {
				rec := f.do(t, http.MethodPost, tc.path, tc.body)
				out := decodePlanWriteAnswer(t, rec.Body.Bytes())
				if rec.Code != want || !out.PlanMode || !out.Partial || out.Error == "" || out.SessionID != tc.id {
					t.Fatalf("%s: %d %s", tc.path, rec.Code, rec.Body.String())
				}
				if state := getPlanMode(t, f, tc.id); !state.PlanMode || state.Source != "user" {
					t.Fatalf("%s: state %+v", tc.path, state)
				}
			}
			if got := getPreset(t, f, "chat-u2"); got.Preset != "plan" {
				t.Fatalf("preset %+v", got)
			}
		})
	}
}

// H5.1f fix 3: a preset out of plan mode whose approval mode was written but
// whose plan mark could not be cleared says so: the real state (the new mode,
// still in plan mode, preset plan), partial and the error.
func TestPermissionPresetReportsAPartialWrite(t *testing.T) {
	f := newNativeChatFixture(t)
	withPlanStore(t, f)
	const id = "chat-partial"
	if rec := f.do(t, http.MethodPost, "/v1/chat/permission-preset", `{"session_id":"`+id+`","preset":"plan"}`); rec.Code != http.StatusOK {
		t.Fatalf("preset plan: %d %s", rec.Code, rec.Body.String())
	}
	f.deps.planRecords = &failingPlanRecords{chatPlanRecords: f.deps.Engine.Room, failClear: true}
	rec := f.do(t, http.MethodPost, "/v1/chat/permission-preset", `{"session_id":"`+id+`","preset":"ask"}`)
	out := decodePlanWriteAnswer(t, rec.Body.Bytes())
	if rec.Code != http.StatusInternalServerError || !out.Partial || out.Error == "" || out.SessionID != id ||
		out.ApprovalMode != "ask" || !out.PlanMode || out.Preset != "plan" {
		t.Fatalf("partial preset: %d %s", rec.Code, rec.Body.String())
	}
	if got := getPreset(t, f, id); got.Preset != "plan" || got.ApprovalMode != "ask" || !got.PlanMode {
		t.Fatalf("read back %+v", got)
	}
}
