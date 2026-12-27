package httpapi

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/chatjournal"
	"amadeus/internal/chatresume"
	"amadeus/internal/router"
	"amadeus/internal/turnregistry"
)

// journalUserMessage is the conversation c1's user message row of turnID.
func journalUserMessage(t *testing.T, h http.Handler, cj *ChatJournal, turnID string) (chatjournal.Row, chatjournal.UserMessageData) {
	t.Helper()
	flushJournal(t, cj)
	code, resp := getItems(t, h, "")
	if code != http.StatusOK {
		t.Fatalf("items: %d", code)
	}
	for _, row := range resp.Rows {
		if row.Kind == chatjournal.KindUserMessage && row.TurnID == turnID {
			var data chatjournal.UserMessageData
			if err := json.Unmarshal(row.Data, &data); err != nil {
				t.Fatal(err)
			}
			return row, data
		}
	}
	t.Fatalf("no user message of %s in %s", turnID, strings.Join(kinds(resp.Rows), ","))
	return chatjournal.Row{}, chatjournal.UserMessageData{}
}

// (2, bridge) A turn asking for the resume ends on a limit with a stated
// reset: the intent is armed; when the time comes the gateway resumes the
// chat's CLI session with the continue message, without waiting for an
// account and without attachments; the turn is listed and journaled; it is
// sent once, even after more time and a restart.
func TestChatResumeBridgeEndToEnd(t *testing.T) {
	bodies := watchResumeBodies(t)
	f := newResumeBridge(t, true, time.Nanosecond, "claude-a")
	reset := f.resetIn(time.Hour)
	f.modes("claude-a", "epoch")
	limitTurn, events := f.post(map[string]any{"prompt": "orijinal istek", "auto_resume": true, "conversation_id": "c1",
		"client_message_id": "m1", "wait_for_account": true}, nil)
	limit := usageLimitOf(t, events)
	if limit.RetrySource != router.RetrySourceProvider || !limit.RetryAt.Equal(reset) {
		t.Fatalf("limit: %+v (flow %s)", limit, eventFlow(events))
	}
	session := fakeSessionID(1)
	in := mustIntent(t, f.sched, limitTurn)
	if in.Status != chatresume.StatusArmed || !in.FireAt.Equal(reset.Add(chatresume.Grace)) || in.Account != "claude-a" ||
		in.Brand != "claude" || in.ClientMessageID != "resume:"+limitTurn || in.ConversationID != "c1" || in.Device != "" {
		t.Fatalf("intent: %+v", in)
	}
	var recipe chatResumeRecipe
	if err := json.Unmarshal(in.Recipe, &recipe); err != nil || recipe.CLISessionID != session || recipe.AccountID != "claude-a" {
		t.Fatalf("recipe %s: %v", in.Recipe, err)
	}
	if strings.Contains(string(in.Recipe), "orijinal") {
		t.Fatalf("the prompt is in the recipe: %s", in.Recipe)
	}
	if f.calls() != 1 {
		t.Fatalf("calls before the reset: %d", f.calls())
	}

	f.clock.until(t, in.FireAt, statusIs(t, f.sched, limitTurn, chatresume.StatusFired))
	fired := mustIntent(t, f.sched, limitTurn)
	if fired.FiredTurnID == "" || fired.Reason != "" {
		t.Fatalf("fired: %+v", fired)
	}
	replayed := readTurn(t, f.server.URL, fired.FiredTurnID)
	if got := turnEventTypes(replayed); !strings.HasSuffix(got, "done") {
		t.Fatalf("resume turn: %s", got)
	}
	if f.calls() != 2 {
		t.Fatalf("calls: %d", f.calls())
	}
	args, prompt := f.file("call2.args"), f.file("call2.prompt")
	if !strings.Contains(args, "--resume\n"+session+"\n") || strings.TrimSpace(f.file("call2.account")) != "claude-a" {
		t.Fatalf("resume argv: %s", args)
	}
	if !strings.Contains(prompt, "Kaldığın yerden devam et") || strings.Contains(prompt, "orijinal") {
		t.Fatalf("resume message: %s", prompt)
	}
	got := bodies.list()
	if len(got) != 1 || got[0].WaitForAccount || len(got[0].Attachments) != 0 || got[0].Prompt != chatResumePrompt ||
		got[0].ApprovalMode != agents.ApprovalModeAsk || got[0].ClientMessageID != "resume:"+limitTurn || len(got[0].SkillIDs) != 0 ||
		got[0].Fork != nil || got[0].Action != "" || got[0].DisplayPrompt != "" || got[0].RoomDeliveredSeq != 0 {
		t.Fatalf("resume bodies: %+v", got)
	}
	info := listedTurn(t, f.h, fired.FiredTurnID)
	if info.ConversationID != "c1" || info.SessionID != in.ChatID || info.CLISessionID != session {
		t.Fatalf("listed: %+v", info)
	}
	row, data := journalUserMessage(t, f.h, f.cj, fired.FiredTurnID)
	if row.ClientMessageID != "resume:"+limitTurn || data.Text != chatResumePrompt || string(data.Input) != chatResumeInputMarker {
		t.Fatalf("journal: %+v %+v", row, data)
	}
	if _, original := journalUserMessage(t, f.h, f.cj, limitTurn); len(original.Input) != 0 {
		t.Fatalf("the client's message got the marker: %+v", original)
	}

	// Once: more time, more passes, then a restart over the same directory.
	f.clock.passes(t, in.FireAt.Add(10*time.Minute), 3)
	f.restart()
	f.clock.passes(t, in.FireAt.Add(20*time.Minute), 3)
	if f.calls() != 2 {
		t.Fatalf("sent again: %d calls", f.calls())
	}
	if again := mustIntent(t, f.sched, limitTurn); again.Status != chatresume.StatusFired || again.FiredTurnID != fired.FiredTurnID {
		t.Fatalf("after the restart: %+v", again)
	}
}

// (9) A new chat's first account hits a limit before any content, the turn
// moves to the second, which hits a limit with a stated reset: the recipe
// holds the chat's session and account as the move left them, and the resume
// runs there.
func TestChatResumeBridgeAfterFailover(t *testing.T) {
	f := newResumeBridge(t, true, time.Nanosecond, "claude-a", "claude-b")
	f.resetIn(2 * time.Hour)
	f.modes("claude-a", "limit")
	f.modes("claude-b", "epoch")
	limitTurn, events := f.post(map[string]any{"prompt": "orijinal istek", "auto_resume": true}, nil)
	limit := usageLimitOf(t, events)
	if limit.Account != "claude-b" || countEvents(events, "account_switch") != 1 {
		t.Fatalf("flow %s", eventFlow(events))
	}
	second := fakeSessionID(2)
	in := mustIntent(t, f.sched, limitTurn)
	var recipe chatResumeRecipe
	if err := json.Unmarshal(in.Recipe, &recipe); err != nil || recipe.CLISessionID != second || recipe.AccountID != "claude-b" || in.Account != "claude-b" {
		t.Fatalf("intent %+v recipe %s", in, in.Recipe)
	}
	f.clock.until(t, in.FireAt, statusIs(t, f.sched, limitTurn, chatresume.StatusFired))
	fired := mustIntent(t, f.sched, limitTurn)
	readTurn(t, f.server.URL, fired.FiredTurnID)
	if f.calls() != 3 || strings.TrimSpace(f.file("call3.account")) != "claude-b" || !strings.Contains(f.file("call3.args"), "--resume\n"+second+"\n") {
		t.Fatalf("resume ran: calls %d, %s %s", f.calls(), f.file("call3.account"), f.file("call3.args"))
	}
}

// userMessages are a provider request's user messages' texts.
func resumeUserTexts(req llmRequest) []string {
	var out []string
	for _, m := range req.Messages {
		if m.Role == "user" {
			out = append(out, m.text())
		}
	}
	return out
}

func sessionOf(t *testing.T, events []turnregistry.Event) string {
	t.Helper()
	for _, ev := range events {
		if ev.Type == "session" && ev.CLISessionID != "" {
			return ev.CLISessionID
		}
	}
	t.Fatalf("no session in %s", turnEventTypes(events))
	return ""
}

func lastEvent(events []turnregistry.Event) router.StreamEvent {
	if len(events) == 0 {
		return router.StreamEvent{}
	}
	return events[len(events)-1].StreamEvent
}

// (2, native) The same on a native main chat: the conversation holds the
// limited turn's user message once, and the resume adds the continue message
// after it.
func TestChatResumeNativeEndToEnd(t *testing.T) {
	bodies := watchResumeBodies(t)
	n := newResumeNative(t)
	limitTurn, events := n.limit(t, map[string]any{"auto_resume": true})
	if last := lastEvent(events); last.Code != router.CodeUsageLimit || last.RetrySource != router.RetrySourceRetryAfter {
		t.Fatalf("limit: %+v", last)
	}
	session := sessionOf(t, events)
	in := mustIntent(t, n.sched, limitTurn)
	var recipe chatResumeRecipe
	if err := json.Unmarshal(in.Recipe, &recipe); err != nil || recipe.CLISessionID != session || recipe.AgentID != "kirke" ||
		recipe.AccountID != "" || recipe.WorkDir != n.workDir || in.Status != chatresume.StatusArmed || in.Account != "oc-1" {
		t.Fatalf("intent %+v recipe %s", in, in.Recipe)
	}
	n.llm.queue(sseText("Devam ettim."))
	n.clock.until(t, in.FireAt, statusIs(t, n.sched, limitTurn, chatresume.StatusFired))
	fired := mustIntent(t, n.sched, limitTurn)
	replayed := readTurn(t, n.server.URL, fired.FiredTurnID)
	if last := replayed[len(replayed)-1]; last.Type != "done" {
		t.Fatalf("resume turn: %s", turnEventTypes(replayed))
	}
	if n.llm.count() != 2 {
		t.Fatalf("provider requests: %d", n.llm.count())
	}
	users := resumeUserTexts(n.llm.request(t, 1))
	if len(users) != 2 || !strings.Contains(users[0], "orijinal istek") || users[1] != chatResumePrompt {
		t.Fatalf("the resume's conversation: %q", users)
	}
	got := bodies.list()
	if len(got) != 1 || got[0].WaitForAccount || got[0].ApprovalMode != agents.ApprovalModeAsk || got[0].CLISessionID != session ||
		len(got[0].Attachments) != 0 || got[0].ClientMessageID != "resume:"+limitTurn {
		t.Fatalf("resume bodies: %+v", got)
	}
	if info := listedTurn(t, n.handler, fired.FiredTurnID); info.SessionID != in.ChatID || info.ConversationID != "c1" {
		t.Fatalf("listed: %+v", info)
	}
	row, data := journalUserMessage(t, n.handler, n.cj, fired.FiredTurnID)
	if row.ClientMessageID != "resume:"+limitTurn || string(data.Input) != chatResumeInputMarker || data.Text != chatResumePrompt {
		t.Fatalf("journal %+v %+v", row, data)
	}
	n.clock.passes(t, in.FireAt.Add(time.Hour/2), 3)
	if n.llm.count() != 2 || mustIntent(t, n.sched, limitTurn).Status != chatresume.StatusFired {
		t.Fatal("sent twice")
	}
}

// (1) The switch off: no routes, no capability, no hooks; a turn asking for
// a resume and ending on a limit changes nothing.
func TestChatResumeSwitchOff(t *testing.T) {
	check := func(t *testing.T, h http.Handler, starter *chatTurnStarter) {
		t.Helper()
		if starter == nil || starter.deps.turnStarted != nil || starter.deps.turnFinished != nil {
			t.Fatal("hooks set with the switch off")
		}
		for _, c := range []struct{ method, path, body string }{
			{http.MethodGet, "/v1/chat/resumes", ""},
			{http.MethodPut, "/v1/chat/resumes/turn-ap-0123456789abcdef", `{"enabled":true,"revision":1}`},
			{http.MethodDelete, "/v1/chat/resumes/turn-ap-0123456789abcdef", ""},
		} {
			if rec := doRequest(t, h, c.method, c.path, c.body, nil); rec.Code != http.StatusNotFound {
				t.Fatalf("%s %s: %d", c.method, c.path, rec.Code)
			}
		}
		rec := doRequest(t, h, http.MethodGet, MetaPath, "", nil)
		if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), chatResumeCapability) {
			t.Fatalf("meta: %d %s", rec.Code, rec.Body.String())
		}
	}
	t.Run("bridge", func(t *testing.T) {
		f := newResumeBridge(t, false, time.Nanosecond, "claude-a")
		check(t, f.h, f.starter)
		f.resetIn(time.Hour)
		f.modes("claude-a", "epoch")
		_, events := f.post(map[string]any{"prompt": "x", "auto_resume": true}, nil)
		usageLimitOf(t, events)
		if _, err := os.Stat(f.schedDir); !os.IsNotExist(err) {
			t.Fatalf("intents' directory: %v", err)
		}
	})
	t.Run("native", func(t *testing.T) {
		var starter *chatTurnStarter
		n := newNativeChatFixture(t, captureChatStarter(&starter))
		check(t, n.handler, starter)
		setAccountsActive(t, n, false, "oc-2")
		n.llm.queue(retryAfterReply("3600"))
		s := n.start(t, map[string]any{"auto_resume": true})
		if last := lastEvent(s.rest(t)); last.Code != router.CodeUsageLimit {
			t.Fatalf("limit: %+v", last)
		}
	})
}

func TestChatResumeSwitchOnOffersTheCapability(t *testing.T) {
	n := newResumeNative(t)
	if n.starter.deps.turnStarted == nil || n.starter.deps.turnFinished == nil || !n.sched.Running() || n.sched.Passive() {
		t.Fatal("not wired")
	}
	rec := doRequest(t, n.handler, http.MethodGet, MetaPath, "", nil)
	if !strings.Contains(rec.Body.String(), `"`+chatResumeCapability+`"`) {
		t.Fatalf("meta: %s", rec.Body.String())
	}
	if rec := doRequest(t, n.handler, http.MethodGet, "/v1/chat/resumes", "", nil); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("list: %d %s", rec.Code, rec.Body.String())
	}
}

// (3) Without auto_resume the intent is kept off and never fires; turned on
// by PUT it fires. An estimated reset time keeps nothing: PUT says why.
func TestChatResumeOffUntilTurnedOn(t *testing.T) {
	n := newResumeNative(t)
	limitTurn, _ := n.limit(t, nil)
	in := mustIntent(t, n.sched, limitTurn)
	if in.Status != chatresume.StatusCancelled || in.Reason != chatresume.ReasonNotRequested || len(in.Recipe) == 0 {
		t.Fatalf("intent: %+v", in)
	}
	n.clock.passes(t, in.FireAt.Add(-time.Minute), 2)
	if n.llm.count() != 1 || mustIntent(t, n.sched, limitTurn).Status != chatresume.StatusCancelled {
		t.Fatal("an intent kept off fired")
	}
	rec := doRequest(t, n.handler, http.MethodPut, "/v1/chat/resumes/"+limitTurn, `{"enabled":true,"revision":`+jsonNumber(in.Revision)+`}`, nil)
	var view chatResumeView
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &view) != nil || view.Status != "armed" {
		t.Fatalf("put: %d %s", rec.Code, rec.Body.String())
	}
	n.llm.queue(sseText("ok"))
	n.clock.until(t, in.FireAt, statusIs(t, n.sched, limitTurn, chatresume.StatusFired))
	readTurn(t, n.server.URL, mustIntent(t, n.sched, limitTurn).FiredTurnID)

	// An estimate (a quota with no time): nothing on disk; PUT explains.
	n.llm.queue(quotaReply())
	s := n.start(t, map[string]any{"prompt": "başka", "auto_resume": true, "conversation_id": "c2"})
	if last := lastEvent(s.rest(t)); last.Code != router.CodeUsageLimit || last.RetrySource != router.RetrySourceEstimate {
		t.Fatalf("estimate limit: %+v", last)
	}
	if _, ok := intentOf(t, n.sched, s.turnID); ok {
		t.Fatal("an estimate made an intent")
	}
	rec = doRequest(t, n.handler, http.MethodPut, "/v1/chat/resumes/"+s.turnID, `{"enabled":true,"revision":1}`, nil)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `"code":"reset_time_untrusted"`) {
		t.Fatalf("put on an estimate: %d %s", rec.Code, rec.Body.String())
	}
	entries, _ := os.ReadDir(n.dir)
	for _, e := range entries {
		data, _ := os.ReadFile(filepath.Join(n.dir, e.Name()))
		if strings.Contains(string(data), "estimate") || strings.Contains(string(data), s.turnID) {
			t.Fatalf("the estimate reached the disk: %s", data)
		}
	}
}

func jsonNumber(n uint64) string {
	data, _ := json.Marshal(n)
	return string(data)
}

// (4) A message sent in between cancels the intent; the gateway's own resume
// turn does not cancel its own (the end-to-end tests end fired).
func TestChatResumeNewTurnCancels(t *testing.T) {
	n := newResumeNative(t)
	limitTurn, events := n.limit(t, map[string]any{"auto_resume": true})
	session := sessionOf(t, events)
	in := mustIntent(t, n.sched, limitTurn)
	n.llm.queue(sseText("araya"))
	readTurnEvents := n.start(t, map[string]any{"prompt": "araya mesaj", "cli_session_id": session, "conversation_id": "c1", "client_message_id": "m2"})
	readTurnEvents.rest(t)
	got := mustIntent(t, n.sched, limitTurn)
	if got.Status != chatresume.StatusCancelled || got.Reason != chatresume.ReasonNewTurn {
		t.Fatalf("after a new turn: %+v", got)
	}
	n.clock.passes(t, in.FireAt.Add(time.Second), 2)
	if n.llm.count() != 2 {
		t.Fatalf("provider requests: %d", n.llm.count())
	}
	rec := doRequest(t, n.handler, http.MethodPut, "/v1/chat/resumes/"+limitTurn, `{"enabled":true,"revision":`+jsonNumber(got.Revision)+`}`, nil)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"code":"resume_obsolete"`) {
		t.Fatalf("turning an obsolete one on: %d %s", rec.Code, rec.Body.String())
	}
}

// (5) K3: a chat whose approval mode asks nothing is blocked when its time
// comes, unless the owner allowed it; a device cannot allow it; the request's
// auto_resume does not allow it; an empty mode is the agent's default.
func TestChatResumeUnattendedPermission(t *testing.T) {
	t.Run("full_auto", func(t *testing.T) {
		bodies := watchResumeBodies(t)
		n := newResumeNative(t)
		limitTurn, _ := n.limit(t, map[string]any{"auto_resume": true, "approval_mode": "full_auto"})
		in := mustIntent(t, n.sched, limitTurn)
		n.clock.until(t, in.FireAt, statusIs(t, n.sched, limitTurn, chatresume.StatusBlocked))
		blocked := mustIntent(t, n.sched, limitTurn)
		if blocked.Reason != resumeReasonUnattended || n.llm.count() != 1 || len(bodies.list()) != 0 {
			t.Fatalf("blocked: %+v, %d requests", blocked, n.llm.count())
		}
		list := doRequest(t, n.handler, http.MethodGet, "/v1/chat/resumes", "", nil)
		var views []chatResumeView
		if err := json.Unmarshal(list.Body.Bytes(), &views); err != nil || len(views) != 1 || views[0].AsksApproval || views[0].Status != "blocked" {
			t.Fatalf("list: %s", list.Body.String())
		}
		device := map[string]string{deviceIDHeader: "device-1"}
		rev := jsonNumber(blocked.Revision)
		if rec := doRequest(t, n.handler, http.MethodPut, "/v1/chat/resumes/"+limitTurn, `{"enabled":true,"unattended":true,"revision":`+rev+`}`, device); rec.Code != http.StatusForbidden {
			t.Fatalf("device permission: %d %s", rec.Code, rec.Body.String())
		}
		if rec := doRequest(t, n.handler, http.MethodPut, "/v1/chat/resumes/"+limitTurn, `{"enabled":true,"revision":`+rev+`}`, device); rec.Code != http.StatusConflict ||
			!strings.Contains(rec.Body.String(), resumeReasonUnattended) {
			t.Fatalf("device enable of a blocked one: %d %s", rec.Code, rec.Body.String())
		}
		if got := mustIntent(t, n.sched, limitTurn); got.Revision != blocked.Revision || got.Unattended {
			t.Fatalf("changed by a refused request: %+v", got)
		}
		n.llm.queue(sseText("ok"))
		rec := doRequest(t, n.handler, http.MethodPut, "/v1/chat/resumes/"+limitTurn, `{"enabled":true,"unattended":true,"revision":`+rev+`}`, nil)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"unattended":true`) {
			t.Fatalf("owner permission: %d %s", rec.Code, rec.Body.String())
		}
		n.clock.until(t, in.FireAt, statusIs(t, n.sched, limitTurn, chatresume.StatusFired))
		readTurn(t, n.server.URL, mustIntent(t, n.sched, limitTurn).FiredTurnID)
		if got := bodies.list(); len(got) != 1 || got[0].ApprovalMode != agents.ApprovalModeFullAuto {
			t.Fatalf("bodies: %+v", got)
		}
	})
	t.Run("agent default", func(t *testing.T) {
		n := newResumeNative(t)
		if err := n.deps.Engine.Agents.Add(agents.Agent{ID: "auto", Name: "Auto", Brand: "openai-compat", Engine: agents.EngineNative,
			AccountID: "oc-1", Model: "vendor/m", ApprovalMode: agents.ApprovalModeAutoRisky}); err != nil {
			t.Fatal(err)
		}
		limitTurn, _ := n.limit(t, map[string]any{"agent_id": "auto", "auto_resume": true})
		in := mustIntent(t, n.sched, limitTurn)
		n.clock.until(t, in.FireAt, statusIs(t, n.sched, limitTurn, chatresume.StatusBlocked))
		if n.llm.count() != 1 {
			t.Fatal("sent unattended")
		}
	})
}

// (6) K4: the resume runs on the narrower of the recipe's mode and the
// chat's current one.
func TestChatResumeNarrowerApprovalMode(t *testing.T) {
	for _, c := range []struct{ recipe, current string }{{"full_auto", "ask"}, {"ask", "full_auto"}} {
		t.Run(c.recipe+"→"+c.current, func(t *testing.T) {
			bodies := watchResumeBodies(t)
			n := newResumeNative(t)
			limitTurn, _ := n.limit(t, map[string]any{"auto_resume": true, "approval_mode": c.recipe})
			in := mustIntent(t, n.sched, limitTurn)
			ctx := t.Context()
			if mode, err := n.rooms.SessionApprovalMode(ctx, in.ChatID); err != nil || mode != c.recipe {
				t.Fatalf("the limited turn's mode on record: %q %v", mode, err)
			}
			if err := n.rooms.SetSessionApprovalMode(ctx, in.ChatID, c.current); err != nil {
				t.Fatal(err)
			}
			n.llm.queue(sseText("ok"))
			n.clock.until(t, in.FireAt, statusIs(t, n.sched, limitTurn, chatresume.StatusFired))
			readTurn(t, n.server.URL, mustIntent(t, n.sched, limitTurn).FiredTurnID)
			if got := bodies.list(); len(got) != 1 || got[0].ApprovalMode != agents.ApprovalModeAsk {
				t.Fatalf("bodies: %+v", got)
			}
		})
	}
}

// (7) K5: the resume's own turn ending on a limit again makes no new intent;
// the card reads why.
func TestChatResumeNoChain(t *testing.T) {
	n := newResumeNative(t)
	limitTurn, _ := n.limit(t, map[string]any{"auto_resume": true})
	in := mustIntent(t, n.sched, limitTurn)
	n.llm.queue(retryAfterReply("3600"))
	n.clock.until(t, in.FireAt, statusIs(t, n.sched, limitTurn, chatresume.StatusFired))
	fired := mustIntent(t, n.sched, limitTurn)
	replayed := readTurn(t, n.server.URL, fired.FiredTurnID)
	if last := replayed[len(replayed)-1]; last.Code != router.CodeUsageLimit {
		t.Fatalf("resume turn: %s", turnEventTypes(replayed))
	}
	list, _ := n.sched.List()
	if len(list) != 1 {
		t.Fatalf("intents: %+v", list)
	}
	if got := list[0]; got.Status != chatresume.StatusFired || got.Reason != chatresume.ReasonResumeLimited || got.FiredTurnID != fired.FiredTurnID {
		t.Fatalf("after the second limit: %+v", got)
	}
	rec := doRequest(t, n.handler, http.MethodGet, "/v1/chat/resumes", "", nil)
	if !strings.Contains(rec.Body.String(), `"reason":"`+chatresume.ReasonResumeLimited+`"`) {
		t.Fatalf("list: %s", rec.Body.String())
	}
}

// (8) Checked again right before it is sent; what fails is written as a short
// code, never an error's text or a path.
func TestChatResumeChecksBeforeSending(t *testing.T) {
	for _, c := range []struct {
		name   string
		reason string
		break_ func(t *testing.T, n *resumeNative, chatID, session string)
	}{
		{"chat busy", resumeReasonChatBusy, func(t *testing.T, n *resumeNative, chatID, _ string) {
			// Another path holds the chat's session: the turn's setup answers 409.
			if !n.deps.startSession(chatID) {
				t.Fatal("session taken")
			}
			t.Cleanup(func() { n.deps.finishSession(chatID) })
		}},
		{"record gone", resumeReasonChatNotFound, func(t *testing.T, n *resumeNative, _, session string) {
			key := chatAlias(session, "openai-compat")
			n.sessions.mu.Lock()
			delete(n.sessions.records, key)
			n.sessions.mu.Unlock()
			if err := os.Remove(filepath.Join(n.sessions.dir, key+".json")); err != nil {
				t.Fatal(err)
			}
		}},
		{"history unsaved", resumeReasonHistoryUnsaved, func(t *testing.T, n *resumeNative, _, session string) {
			n.sessions.mu.Lock()
			rec := n.sessions.records[chatAlias(session, "openai-compat")]
			n.sessions.mu.Unlock()
			if err := n.sessions.markNativeTurn(rec, nil); err != nil {
				t.Fatal(err)
			}
		}},
		{"no account left", resumeReasonAccountChanged, func(t *testing.T, n *resumeNative, _, _ string) {
			setAccountsActive(t, n.nativeChatFixture, false, "oc-1")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			n := newResumeNative(t)
			limitTurn, events := n.limit(t, map[string]any{"auto_resume": true})
			in := mustIntent(t, n.sched, limitTurn)
			c.break_(t, n, in.ChatID, sessionOf(t, events))
			n.clock.until(t, in.FireAt, statusIs(t, n.sched, limitTurn, chatresume.StatusFailed))
			got := mustIntent(t, n.sched, limitTurn)
			if got.Reason != c.reason || n.llm.count() != 1 {
				t.Fatalf("failed: %+v, %d requests", got, n.llm.count())
			}
			entries, _ := os.ReadDir(n.dir)
			for _, e := range entries {
				data, _ := os.ReadFile(filepath.Join(n.dir, e.Name()))
				for _, leak := range []string{n.sessions.dir, "Bu sohbet", "127.0.0.1", "chat:"} {
					if strings.Contains(string(data), leak) {
						t.Fatalf("%q in the intent: %s", leak, data)
					}
				}
			}
		})
	}
}

// (10) The routes: no recipe in the listing, revision, idempotent DELETE,
// unknown and malformed ids, a device's reach.
func TestChatResumeRoutes(t *testing.T) {
	n := newResumeNative(t)
	limitTurn, _ := n.limit(t, map[string]any{"auto_resume": true})
	in := mustIntent(t, n.sched, limitTurn)
	device := map[string]string{deviceIDHeader: "device-1"}
	for _, headers := range []map[string]string{nil, device} {
		rec := doRequest(t, n.handler, http.MethodGet, "/v1/chat/resumes", "", headers)
		body := rec.Body.String()
		if rec.Code != http.StatusOK || strings.Contains(body, "recipe") || strings.Contains(body, "orijinal") ||
			strings.Contains(body, n.workDir) || strings.Contains(body, "cli_session_id") || !strings.Contains(body, `"asks_approval":true`) ||
			!strings.Contains(body, `"limit_turn_id":"`+limitTurn+`"`) || !strings.Contains(body, `"client_message_id":"resume:`+limitTurn+`"`) {
			t.Fatalf("list: %d %s", rec.Code, body)
		}
	}
	path := "/v1/chat/resumes/" + limitTurn
	if rec := doRequest(t, n.handler, http.MethodPut, path, `{"enabled":false,"revision":`+jsonNumber(in.Revision+5)+`}`, nil); rec.Code != http.StatusConflict ||
		!strings.Contains(rec.Body.String(), `"code":"revision_mismatch"`) || !strings.Contains(rec.Body.String(), `"revision":`+jsonNumber(in.Revision)) {
		t.Fatalf("stale revision: %d %s", rec.Code, rec.Body.String())
	}
	for _, body := range []string{`{}`, `{"enabled":true}`, `{"revision":1}`, `{"enabled":true,"revision":1,"fire_at":"2030-01-01T00:00:00Z"}`, `nope`} {
		if rec := doRequest(t, n.handler, http.MethodPut, path, body, nil); rec.Code != http.StatusBadRequest {
			t.Fatalf("body %s: %d %s", body, rec.Code, rec.Body.String())
		}
	}
	for _, bad := range []string{"turn-ap-0123456789abcdef", "..%2F..%2Fx", "turn-ap-..%2F0123456789abcdef", "%2e%2e", "x"} {
		rec := doRequest(t, n.handler, http.MethodDelete, "/v1/chat/resumes/"+bad, "", nil)
		if rec.Code != http.StatusNotFound && rec.Code != http.StatusBadRequest {
			t.Fatalf("delete %s: %d %s", bad, rec.Code, rec.Body.String())
		}
	}
	if got := mustIntent(t, n.sched, limitTurn); got.Revision != in.Revision || got.Status != chatresume.StatusArmed {
		t.Fatalf("changed by refused requests: %+v", got)
	}
	// A device may turn it off, as it may stop a turn; twice is the same.
	first := doRequest(t, n.handler, http.MethodDelete, path, "", device)
	second := doRequest(t, n.handler, http.MethodDelete, path, "", nil)
	if first.Code != http.StatusOK || second.Code != http.StatusOK || first.Body.String() != second.Body.String() ||
		!strings.Contains(first.Body.String(), `"status":"cancelled"`) {
		t.Fatalf("delete: %d %s / %d %s", first.Code, first.Body.String(), second.Code, second.Body.String())
	}
	off := mustIntent(t, n.sched, limitTurn)
	if rec := doRequest(t, n.handler, http.MethodPut, path, `{"enabled":false,"revision":`+jsonNumber(off.Revision)+`}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("off again: %d %s", rec.Code, rec.Body.String())
	}
	// A person's cancel is undone by turning it on again.
	if rec := doRequest(t, n.handler, http.MethodPut, path, `{"enabled":true,"revision":`+jsonNumber(off.Revision)+`}`, device); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), `"status":"armed"`) {
		t.Fatalf("on again: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, n.handler, http.MethodPut, path, `{"enabled":true,"revision":1}`, map[string]string{deviceIDHeader: "../x"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad device id: %d", rec.Code)
	}
	if rec := doRequest(t, n.handler, http.MethodPost, "/v1/chat/resumes", "", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("post: %d", rec.Code)
	}
}

// (11) A restart: an armed intent left on disk fires from the new handler
// and scheduler; one left firing is failed, never sent.
func TestChatResumeRestart(t *testing.T) {
	t.Run("armed", func(t *testing.T) {
		f := newResumeBridge(t, true, time.Nanosecond, "claude-a")
		f.resetIn(time.Hour)
		f.modes("claude-a", "epoch")
		limitTurn, _ := f.post(map[string]any{"prompt": "x", "auto_resume": true}, nil)
		in := mustIntent(t, f.sched, limitTurn)
		f.restart()
		f.clock.until(t, in.FireAt, statusIs(t, f.sched, limitTurn, chatresume.StatusFired))
		readTurn(t, f.server.URL, mustIntent(t, f.sched, limitTurn).FiredTurnID)
		if f.calls() != 2 || !strings.Contains(f.file("call2.args"), "--resume\n"+fakeSessionID(1)+"\n") {
			t.Fatalf("calls %d", f.calls())
		}
	})
	t.Run("firing", func(t *testing.T) {
		f := newResumeBridge(t, true, time.Nanosecond, "claude-a")
		f.resetIn(time.Hour)
		f.modes("claude-a", "epoch")
		limitTurn, _ := f.post(map[string]any{"prompt": "x", "auto_resume": true}, nil)
		in := mustIntent(t, f.sched, limitTurn)
		_ = f.sched.Close()
		entries, err := os.ReadDir(f.schedDir)
		if err != nil || len(entries) != 1 {
			t.Fatalf("intents: %v %v", entries, err)
		}
		path := filepath.Join(f.schedDir, entries[0].Name())
		var stored chatresume.Intent
		if err := json.Unmarshal(readTestFile(t, path), &stored); err != nil {
			t.Fatal(err)
		}
		stored.Status = chatresume.StatusFiring
		data, _ := json.Marshal(stored)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		f.build(true)
		got := mustIntent(t, f.sched, limitTurn)
		if got.Status != chatresume.StatusFailed || got.Reason != chatresume.ReasonInterrupted {
			t.Fatalf("after the restart: %+v", got)
		}
		f.clock.passes(t, in.FireAt.Add(time.Minute), 2)
		if f.calls() != 1 {
			t.Fatalf("sent: %d calls", f.calls())
		}
	})
}

func readTestFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
