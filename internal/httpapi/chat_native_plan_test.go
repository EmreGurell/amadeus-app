package httpapi

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/chatjournal"
	"amadeus/internal/turnregistry"
)

// H3.6g: plan mode in the native main chat.

// rawTools is the tool list of the provider's i-th request, as sent.
func (l *fakeLLM) rawTools(t *testing.T, i int) []json.RawMessage {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	var body struct {
		Tools []json.RawMessage `json:"tools"`
	}
	if err := json.Unmarshal([]byte(l.raws[i]), &body); err != nil {
		t.Fatal(err)
	}
	return body.Tools
}

func toolNamesOf(t *testing.T, raw []json.RawMessage) []string {
	t.Helper()
	var out []string
	for _, r := range raw {
		var tool struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		}
		if err := json.Unmarshal(r, &tool); err != nil {
			t.Fatal(err)
		}
		out = append(out, tool.Function.Name)
	}
	return out
}

func systemText(req llmRequest) string {
	for _, m := range req.Messages {
		if m.Role == "system" {
			return m.text()
		}
	}
	return ""
}

func planEvents(events []turnregistry.Event, typ string) []turnregistry.Event {
	return eventsOfTypeTurn(events, typ)
}

// 1. A plan-mode turn refuses Write, Edit, Bash, Memory and an unknown tool
// without a card in every approval mode; nothing is written or run. Read,
// Grep, Glob and AskUserQuestion's sibling reads run.
func TestNativeChatPlanModeRefusesWrites(t *testing.T) {
	for _, mode := range []string{"ask", "auto_risky", "full_auto"} {
		t.Run(mode, func(t *testing.T) {
			f := newNativeChatFixture(t)
			if err := os.WriteFile(filepath.Join(f.workDir, "var.txt"), []byte("eski içerik"), 0o600); err != nil {
				t.Fatal(err)
			}
			f.llm.queue(sseTools(
				llmCall{"c_w", "Write", `{"path":"yeni.txt","content":"x"}`},
				llmCall{"c_e", "Edit", `{"path":"var.txt","old_string":"eski","new_string":"yeni"}`},
				llmCall{"c_b", "Bash", `{"command":"touch kosmamali.txt"}`},
				llmCall{"c_m", "Memory", `{"action":"read","target":"memory"}`},
				llmCall{"c_u", "Mystery", `{}`},
				llmCall{"c_r", "Read", `{"path":"var.txt"}`},
				llmCall{"c_g", "Grep", `{"pattern":"eski"}`},
				llmCall{"c_gl", "Glob", `{"pattern":"*.txt"}`},
			), sseText("planım hazır"))
			_, _, events := f.runTurn(t, map[string]any{"plan_mode": true, "approval_mode": mode})
			if asks := planEvents(events, "approval_request"); len(asks) != 0 {
				t.Fatalf("plan mode raised a card: %+v", asks[0].StreamEvent)
			}
			results := map[string]turnregistry.Event{}
			for _, ev := range planEvents(events, "tool_result") {
				results[ev.CallID] = ev
			}
			for _, id := range []string{"c_w", "c_e", "c_b", "c_m", "c_u"} {
				if r := results[id]; !r.IsError || !strings.Contains(r.Output, "plan modu açık") {
					t.Fatalf("%s: %+v", id, r.StreamEvent)
				}
			}
			for _, id := range []string{"c_r", "c_g", "c_gl"} {
				if r := results[id]; r.IsError {
					t.Fatalf("%s refused: %+v", id, r.StreamEvent)
				}
			}
			if !strings.Contains(results["c_r"].Output, "eski içerik") {
				t.Fatalf("read %+v", results["c_r"].StreamEvent)
			}
			for _, name := range []string{"yeni.txt", "kosmamali.txt"} {
				if _, err := os.Stat(filepath.Join(f.workDir, name)); !os.IsNotExist(err) {
					t.Fatalf("%s exists: %v", name, err)
				}
			}
			if data, _ := os.ReadFile(filepath.Join(f.workDir, "var.txt")); string(data) != "eski içerik" {
				t.Fatalf("edited: %q", data)
			}
		})
	}
}

// 2. ExitPlanMode raises the plan card (the bridge's contract: tool
// ExitPlanMode, input.plan, the call's id); full_auto does not answer it; on
// approval the same turn writes: with the mode's own card in ask, without
// one after acceptEdits or in full_auto.
func TestNativeChatPlanApprovalContinuesTheTurn(t *testing.T) {
	for _, tc := range []struct {
		name, mode, decision string
		writeCard            bool
	}{
		{"ask/default", "ask", `{"decision":"once"}`, true},
		{"ask/acceptEdits", "ask", `{"decision":"once","mode":"acceptEdits"}`, false},
		{"full_auto", "full_auto", `{"decision":"once"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNativeChatFixture(t)
			f.llm.queue(
				sseTools(llmCall{"c_plan", "ExitPlanMode", `{"plan":"1. plan.txt dosyasını yaz"}`}),
				sseTools(llmCall{"c_w", "Write", `{"path":"plan.txt","content":"uygulandı"}`}),
				sseText("bitti"))
			s := f.start(t, map[string]any{"plan_mode": true, "approval_mode": tc.mode})
			events := s.expect(t, "session", "tool_use", "approval_request")
			session, card := events[0], events[2]
			var input struct {
				Plan string `json:"plan"`
			}
			_ = json.Unmarshal(card.Input, &input)
			if card.Tool != "ExitPlanMode" || card.CallID != "c_plan" || input.Plan != "1. plan.txt dosyasını yaz" ||
				card.SessionID != session.SessionID || card.ApprovalID == "" {
				t.Fatalf("plan card %+v", card.StreamEvent)
			}
			if _, err := os.Stat(filepath.Join(f.workDir, "plan.txt")); !os.IsNotExist(err) {
				t.Fatal("written before the plan was approved")
			}
			if rec := f.do(t, http.MethodPost, "/v1/harness/approvals/"+card.ApprovalID, tc.decision); rec.Code != http.StatusOK {
				t.Fatalf("plan decision: %d %s", rec.Code, rec.Body.String())
			}
			events = s.expect(t, "approval.decided", "tool_result", "tool_use")
			if !strings.Contains(events[1].Output, "onayladı") || events[1].IsError {
				t.Fatalf("plan result %+v", events[1].StreamEvent)
			}
			if tc.writeCard {
				ask := s.expect(t, "approval_request")[0]
				if ask.Tool != "Write" {
					t.Fatalf("write card %+v", ask.StreamEvent)
				}
				f.decide(t, ask.ApprovalID, "once")
				s.expect(t, "approval.decided")
			}
			events = s.expect(t, "tool_result", "text", "done")
			if events[0].IsError || events[0].CallID != "c_w" {
				t.Fatalf("write result %+v", events[0].StreamEvent)
			}
			s.rest(t)
			if data, err := os.ReadFile(filepath.Join(f.workDir, "plan.txt")); err != nil || string(data) != "uygulandı" {
				t.Fatalf("approved write: %q %v", data, err)
			}
		})
	}
}

// 3. A rejection with a note: the model reads the note in its call's result,
// the lock stays shut (a write is refused), and a second plan is approved.
func TestNativeChatPlanRejectionKeepsTheLock(t *testing.T) {
	f := newNativeChatFixture(t)
	f.llm.queue(
		sseTools(llmCall{"c_p1", "ExitPlanMode", `{"plan":"1. yaz"}`}),
		sseTools(llmCall{"c_w1", "Write", `{"path":"a.txt","content":"x"}`}),
		sseTools(llmCall{"c_p2", "ExitPlanMode", `{"plan":"1. test yaz\n2. yaz"}`}),
		sseTools(llmCall{"c_w2", "Write", `{"path":"a.txt","content":"x"}`}),
		sseText("bitti"))
	s := f.start(t, map[string]any{"plan_mode": true, "approval_mode": "full_auto"})
	card := s.expect(t, "session", "tool_use", "approval_request")[2]
	if rec := f.do(t, http.MethodPost, "/v1/harness/approvals/"+card.ApprovalID, `{"decision":"deny","message":"önce testleri yaz"}`); rec.Code != http.StatusOK {
		t.Fatalf("deny: %d %s", rec.Code, rec.Body.String())
	}
	events := s.expect(t, "approval.decided", "tool_result", "tool_use", "tool_result", "tool_use", "approval_request")
	if !events[1].IsError || !strings.Contains(events[1].Output, "önce testleri yaz") {
		t.Fatalf("rejection result %+v", events[1].StreamEvent)
	}
	if !events[3].IsError || !strings.Contains(events[3].Output, "plan modu açık") {
		t.Fatalf("write after rejection %+v", events[3].StreamEvent)
	}
	f.decide(t, events[5].ApprovalID, "once")
	s.expect(t, "approval.decided", "tool_result", "tool_use", "tool_result", "text", "done")
	s.rest(t)
	if _, err := os.Stat(filepath.Join(f.workDir, "a.txt")); err != nil {
		t.Fatalf("approved write: %v", err)
	}
	req := f.llm.request(t, 1)
	last := req.Messages[len(req.Messages)-1]
	if last.Role != "tool" || last.ToolCallID != "c_p1" || !strings.Contains(last.text(), "önce testleri yaz") {
		t.Fatalf("model read %+v", last)
	}
}

// H7.1e item 4 (live finding B9): two rejections in a turn, then the model's
// third ExitPlanMode is refused with no card - it is told to wait for the
// person's feedback and end the turn, the last note with it. The next turn
// asks again.
func TestNativeChatPlanStopsAskingAfterTwoRejections(t *testing.T) {
	f := newNativeChatFixture(t)
	f.llm.queue(
		sseTools(llmCall{"c_p1", "ExitPlanMode", `{"plan":"1. yaz"}`}),
		sseTools(llmCall{"c_p2", "ExitPlanMode", `{"plan":"2. yaz"}`}),
		sseTools(llmCall{"c_p3", "ExitPlanMode", `{"plan":"3. yaz"}`}),
		sseText("bekliyorum"))
	s := f.start(t, map[string]any{"plan_mode": true, "approval_mode": "full_auto"})
	opened := s.expect(t, "session", "tool_use", "approval_request")
	session, card := opened[0], opened[2]
	f.decide(t, card.ApprovalID, "deny")
	card = s.expect(t, "approval.decided", "tool_result", "tool_use", "approval_request")[3]
	if rec := f.do(t, http.MethodPost, "/v1/harness/approvals/"+card.ApprovalID, `{"decision":"deny","message":"adımları birleştir"}`); rec.Code != http.StatusOK {
		t.Fatalf("deny: %d %s", rec.Code, rec.Body.String())
	}
	third := s.expect(t, "approval.decided", "tool_result", "tool_use", "tool_result", "text", "done")[3]
	if !third.IsError || !strings.Contains(third.Output, "Plan bu turda iki kez reddedildi") || !strings.Contains(third.Output, "adımları birleştir") {
		t.Fatalf("third call %+v", third.StreamEvent)
	}
	s.rest(t)
	// A new turn of the chat: its plan is put to the person again.
	f.llm.queue(sseTools(llmCall{"c_p4", "ExitPlanMode", `{"plan":"4. yaz"}`}), sseText("tamam"))
	s = f.start(t, map[string]any{"cli_session_id": session.CLISessionID, "plan_mode": true, "approval_mode": "full_auto"})
	card = s.expect(t, "session", "tool_use", "approval_request")[2]
	f.decide(t, card.ApprovalID, "deny")
	s.rest(t)
}

// 4. An empty plan is the tool's error: no card.
func TestNativeChatPlanEmpty(t *testing.T) {
	f := newNativeChatFixture(t)
	f.llm.queue(sseTools(llmCall{"c_p", "ExitPlanMode", `{"plan":"  "}`}), sseText("tamam"))
	_, _, events := f.runTurn(t, map[string]any{"plan_mode": true})
	if len(planEvents(events, "approval_request")) != 0 {
		t.Fatalf("empty plan raised a card: %s", turnEventTypes(events))
	}
	if r := planEvents(events, "tool_result"); len(r) != 1 || !r[0].IsError || !strings.Contains(r[0].Output, "plan metnini ver") {
		t.Fatalf("result %+v", r)
	}
}

// 6. Plan mode on and off send the same system prompt and the same tool
// definitions byte for byte, ExitPlanMode last in both (H5.1d, N4); Bash is
// in the list in plan mode too. The directive is in the model's user message
// only, and the journal keeps the visible text.
func TestNativeChatPlanModeRequestShape(t *testing.T) {
	off := newNativeChatFixture(t)
	off.llm.queue(sseText("merhaba"))
	off.runTurn(t, map[string]any{"prompt": "dosyaları incele"})

	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	on := newNativeChatFixture(t, WithChatJournal(cj))
	on.llm.queue(sseText("merhaba"))
	on.runTurn(t, map[string]any{"prompt": "dosyaları incele", "plan_mode": true, "conversation_id": "c1"})

	offReq, onReq := off.llm.request(t, 0), on.llm.request(t, 0)
	offTools, onTools := off.llm.rawTools(t, 0), on.llm.rawTools(t, 0)
	normalizeTools := func(raw []json.RawMessage, dir string) string {
		var b strings.Builder
		for _, r := range raw {
			b.WriteString(strings.ReplaceAll(string(r), dir, "<wd>"))
			b.WriteByte('\n')
		}
		return b.String()
	}
	if a, b := normalizeTools(offTools, off.workDir), normalizeTools(onTools, on.workDir); a != b {
		t.Fatalf("plan mode changed the tool definitions:\noff %s\non  %s", a, b)
	}
	names := toolNamesOf(t, onTools)
	// H5.1f: EnterPlanMode right before it, on and off alike.
	if names[len(names)-1] != "ExitPlanMode" || names[len(names)-2] != "EnterPlanMode" || !strings.Contains(","+strings.Join(names, ",")+",", ",Bash,") {
		t.Fatalf("plan tools %v", names)
	}
	// The two fixtures differ only in their temporary folders.
	normalize := func(s, dir string) string { return strings.ReplaceAll(s, dir, "<wd>") }
	if normalize(systemText(offReq), off.workDir) != normalize(systemText(onReq), on.workDir) {
		t.Fatal("plan mode changed the system prompt")
	}
	if lastUserText(offReq) != "dosyaları incele" {
		t.Fatalf("plain user message %q", lastUserText(offReq))
	}
	if got := lastUserText(onReq); got != "dosyaları incele"+nativePlanDirective || !strings.Contains(got, "yalnız bu tur için") {
		t.Fatalf("plan user message %q", got)
	}
	if strings.Contains(systemText(onReq), "Plan modu") {
		t.Fatal("directive in the system prompt")
	}
	rows := userMessageRows(t, on, cj)
	if len(rows) != 1 || rows[0].Text != "dosyaları incele" {
		t.Fatalf("journal rows %+v", rows)
	}
}

// 7. Stopped while the plan card is open: the card is withdrawn, nothing is
// written, a late decision finds nothing. The next plan-mode turn starts
// locked again; the next turn out of plan mode has no lock at all.
func TestNativeChatPlanStopWithdrawsTheCard(t *testing.T) {
	f := newNativeChatFixture(t)
	f.llm.queue(sseTools(llmCall{"c_p", "ExitPlanMode", `{"plan":"yaz"}`}))
	s := f.start(t, map[string]any{"plan_mode": true})
	events := s.expect(t, "session", "tool_use", "approval_request")
	session, card := events[0], events[2]
	f.cancelTurn(t, s.turnID)
	rest := s.rest(t)
	withdrawn := false
	for _, ev := range rest {
		if ev.Type == "approval.decided" && ev.ApprovalID == card.ApprovalID && ev.Decision == approvalCanceledDecision {
			withdrawn = true
		}
		if ev.Type == "done" {
			t.Fatalf("stopped turn ended with done: %s", turnEventTypes(rest))
		}
	}
	if !withdrawn {
		t.Fatalf("card not withdrawn: %s", turnEventTypes(rest))
	}
	if rec := f.do(t, http.MethodPost, "/v1/harness/approvals/"+card.ApprovalID, `{"decision":"once"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("late decision: %d %s", rec.Code, rec.Body.String())
	}

	// Plan mode again: locked from the start.
	f.llm.queue(sseTools(llmCall{"c_w", "Write", `{"path":"a.txt","content":"x"}`}), sseText("tamam"))
	_, _, events = f.runTurn(t, map[string]any{"cli_session_id": session.CLISessionID, "plan_mode": true})
	if r := planEvents(events, "tool_result"); len(r) != 1 || !strings.Contains(r[0].Output, "plan modu açık") {
		t.Fatalf("second plan turn %+v", r)
	}
	// Out of plan mode: the write asks as on any turn.
	f.llm.queue(sseTools(llmCall{"c_w2", "Write", `{"path":"a.txt","content":"x"}`}), sseText("tamam"))
	s = f.start(t, map[string]any{"cli_session_id": session.CLISessionID, "approval_mode": "ask"})
	ask := s.expect(t, "session", "tool_use", "approval_request")[2]
	if ask.Tool != "Write" {
		t.Fatalf("card %+v", ask.StreamEvent)
	}
	f.decide(t, ask.ApprovalID, "once")
	s.rest(t)
	if _, err := os.Stat(filepath.Join(f.workDir, "a.txt")); err != nil {
		t.Fatalf("write out of plan mode: %v", err)
	}
	if strings.Contains(lastUserText(f.llm.request(t, f.llm.count()-2)), "Plan modu") {
		t.Fatal("a turn out of plan mode carries the directive")
	}
}

// 9. A compaction ignores plan_mode: not refused, its request carries no
// directive, and its tool list is the chat's own (H5.1d: the same one every
// turn sends, plan mode or not).
func TestNativeChatCompactIgnoresPlanMode(t *testing.T) {
	f := newNativeChatFixture(t)
	f.llm.models = largeWindowModels
	session := chatWithTurns(t, f, 6)
	f.llm.queue(sseText("ÖZET: altı soru."))
	s := f.start(t, f.compactBody(session.CLISessionID, map[string]any{"plan_mode": true}))
	s.expect(t, "session", "compacting", "compact", "done")
	s.rest(t)
	last := f.llm.count() - 1
	if tools := f.llm.rawTools(t, last); len(tools) > 0 {
		turn := f.llm.rawTools(t, 0)
		if len(tools) != len(turn) || string(tools[len(tools)-1]) != string(turn[len(turn)-1]) {
			t.Fatalf("compaction tools %v, turn tools %v", toolNamesOf(t, tools), toolNamesOf(t, turn))
		}
	}
	if strings.Contains(lastUserText(f.llm.request(t, last)), "Plan modu") {
		t.Fatal("compaction carries the directive")
	}
}

// A message given to the turn while the plan card waits does not answer the
// card: the card stays open until decided, and the message joins the turn at
// the tool boundary after it, as with any approval.
func TestNativeChatPlanMidTurnMessage(t *testing.T) {
	f := newNativeChatFixture(t)
	f.llm.queue(sseTools(llmCall{"c_p", "ExitPlanMode", `{"plan":"yaz"}`}), sseText("tamam"))
	s := f.start(t, map[string]any{"plan_mode": true})
	card := s.expect(t, "session", "tool_use", "approval_request")[2]
	if rec := f.do(t, http.MethodPost, "/v1/chat/turns/"+s.turnID+"/input", `{"client_message_id":"m1","prompt":"onaylıyorum"}`); rec.Code != http.StatusAccepted {
		t.Fatalf("mid-turn message: %d %s", rec.Code, rec.Body.String())
	}
	listing := f.do(t, http.MethodGet, "/v1/chat/turns", "")
	if !strings.Contains(listing.Body.String(), `"awaiting_approval":{"count":1`) {
		t.Fatalf("card no longer waits: %s", listing.Body.String())
	}
	f.decide(t, card.ApprovalID, "deny")
	rest := s.rest(t)
	if um := planEvents(rest, "user_message"); len(um) != 1 || um[0].InputID != "m1" {
		t.Fatalf("mid-turn message events %s", turnEventTypes(rest))
	}
	if r := planEvents(rest, "tool_result"); len(r) != 1 || !r[0].IsError {
		t.Fatalf("plan result %+v", r)
	}
}

// H5.1d: out of plan mode ExitPlanMode stays in the list (the same bytes as
// in plan mode, so the switch does not change the tool definitions), and a
// call of it raises no card in any mode and is refused with a pointer back to
// the task.
func TestNativeChatExitPlanModeOffPlanRefuses(t *testing.T) {
	for _, mode := range []string{"ask", "full_auto"} {
		t.Run(mode, func(t *testing.T) {
			f := newNativeChatFixture(t)
			f.llm.queue(sseTools(llmCall{"c_x", "ExitPlanMode", `{"plan":"1. yaz"}`}), sseText("tamam"))
			_, _, events := f.runTurn(t, map[string]any{"approval_mode": mode})
			if asks := planEvents(events, "approval_request"); len(asks) != 0 {
				t.Fatalf("card out of plan mode: %+v", asks[0].StreamEvent)
			}
			r := planEvents(events, "tool_result")
			if len(r) != 1 || !r[0].IsError || !strings.Contains(r[0].Output, "plan modu bu turda kapalı") {
				t.Fatalf("result %+v", r)
			}
			names := toolNamesOf(t, f.llm.rawTools(t, 0))
			if names[len(names)-1] != "ExitPlanMode" {
				t.Fatalf("ExitPlanMode not offered out of plan mode: %v", names)
			}
		})
	}
}

// H5.1d acceptance 3 on the real chat: a read-only Bash command in plan mode
// passes the lock and raises the ordinary Bash card in ask (denied here, so
// nothing runs); a writing one is refused without a card, naming why.
func TestNativeChatPlanModeReadOnlyBashAsks(t *testing.T) {
	f := newNativeChatFixture(t)
	f.llm.queue(
		sseTools(llmCall{"c_ls", "Bash", `{"command":"git status"}`}),
		sseTools(llmCall{"c_w", "Bash", `{"command":"ls > liste.txt"}`}),
		sseText("planım hazır"))
	s := f.start(t, map[string]any{"plan_mode": true, "approval_mode": "ask"})
	card := s.expect(t, "session", "tool_use", "approval_request")[2]
	if card.Tool != "Bash" || card.Summary != "git status" {
		t.Fatalf("card %+v", card.StreamEvent)
	}
	f.decide(t, card.ApprovalID, "deny")
	rest := s.rest(t)
	if asks := planEvents(rest, "approval_request"); len(asks) != 0 {
		t.Fatalf("the writing command raised a card: %+v", asks[0].StreamEvent)
	}
	results := map[string]turnregistry.Event{}
	for _, ev := range planEvents(rest, "tool_result") {
		results[ev.CallID] = ev
	}
	if r := results["c_ls"]; !r.IsError || strings.Contains(r.Output, "plan modu") {
		t.Fatalf("denied read-only command %+v", r.StreamEvent)
	}
	if r := results["c_w"]; !r.IsError || !strings.Contains(r.Output, "plan modu açık") || !strings.Contains(r.Output, "yönlendirme") {
		t.Fatalf("writing command %+v", r.StreamEvent)
	}
	if _, err := os.Stat(filepath.Join(f.workDir, "liste.txt")); !os.IsNotExist(err) {
		t.Fatalf("liste.txt exists: %v", err)
	}
}
