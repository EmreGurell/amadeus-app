package httpapi

import (
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/chatresume"
	"amadeus/internal/harness/room"
)

// resumeCase is a chat with an armed intent, on either fixture.
type resumeCase struct {
	h      http.Handler
	url    string
	sched  *chatresume.Scheduler
	clock  *resumeClock
	rooms  *room.Store
	limit  chatresume.Intent
	okNext func() // the next provider answer: a whole turn
}

// armedResume makes, on kind's fixture, a chat whose turn (on mode) ended on
// a limit with auto_resume; with unattended the owner allows it.
func armedResume(t *testing.T, kind string, mode agents.ApprovalMode, unattended bool) *resumeCase {
	t.Helper()
	var c *resumeCase
	var limitTurn string
	switch kind {
	case "bridge":
		f := newResumeBridge(t, true, time.Nanosecond, "claude-a")
		f.resetIn(time.Hour)
		f.modes("claude-a", "epoch")
		limitTurn, _ = f.post(map[string]any{"prompt": "x", "auto_resume": true, "approval_mode": string(mode)}, nil)
		c = &resumeCase{h: f.h, url: f.server.URL, sched: f.sched, clock: f.clock, rooms: f.rooms, okNext: func() {}}
	case "native":
		n := newResumeNative(t)
		limitTurn, _ = n.limit(t, map[string]any{"auto_resume": true, "approval_mode": string(mode)})
		c = &resumeCase{h: n.handler, url: n.server.URL, sched: n.sched, clock: n.clock, rooms: n.rooms,
			okNext: func() { n.llm.queue(sseText("ok")) }}
	default:
		t.Fatalf("kind %s", kind)
	}
	c.limit = mustIntent(t, c.sched, limitTurn)
	if got := c.recorded(t); got != mode {
		t.Fatalf("the limited turn's mode on record: %q", got)
	}
	if unattended {
		rec := doRequest(t, c.h, http.MethodPut, "/v1/chat/resumes/"+limitTurn,
			`{"enabled":true,"unattended":true,"revision":`+jsonNumber(c.limit.Revision)+`}`, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("permission: %d %s", rec.Code, rec.Body.String())
		}
		c.limit = mustIntent(t, c.sched, limitTurn)
	}
	return c
}

func (c *resumeCase) recorded(t *testing.T) agents.ApprovalMode {
	t.Helper()
	mode, err := c.rooms.SessionApprovalMode(t.Context(), c.limit.ChatID)
	if err != nil {
		t.Fatal(err)
	}
	return agents.ApprovalMode(mode)
}

// setMode is the person's POST /v1/chat/approval-mode: its status and body.
func (c *resumeCase) setMode(t *testing.T, mode agents.ApprovalMode) (int, string) {
	t.Helper()
	rec := doRequest(t, c.h, http.MethodPost, "/v1/chat/approval-mode", `{"session_id":"`+c.limit.ChatID+`","mode":"`+string(mode)+`"}`, nil)
	return rec.Code, rec.Body.String()
}

// fire lets the intent's time come and returns it as it ends, with its turn
// read to its end when one started.
func (c *resumeCase) fire(t *testing.T, want chatresume.Status) chatresume.Intent {
	t.Helper()
	c.clock.until(t, c.limit.FireAt, statusIs(t, c.sched, c.limit.LimitTurnID, want))
	got := mustIntent(t, c.sched, c.limit.LimitTurnID)
	if got.FiredTurnID != "" {
		readTurn(t, c.url, got.FiredTurnID)
	}
	return got
}

// watchGateModes records the modes gateway turns' gates are attached with.
func watchGateModes(t *testing.T) func() []agents.ApprovalMode {
	t.Helper()
	var mu sync.Mutex
	var modes []agents.ApprovalMode
	chatGatewayGateAttached = func(_ string, mode agents.ApprovalMode) {
		mu.Lock()
		defer mu.Unlock()
		modes = append(modes, mode)
	}
	t.Cleanup(func() { chatGatewayGateAttached = nil })
	return func() []agents.ApprovalMode {
		mu.Lock()
		defer mu.Unlock()
		return append([]agents.ApprovalMode(nil), modes...)
	}
}

// Fix 1: the owner turns the chat to ask after the resume read its mode and
// before its gate is attached: the gate is attached on ask, and the turn does
// not write its older choice back.
func TestChatResumeModeChangeBeforeTheGate(t *testing.T) {
	for _, kind := range []string{"bridge", "native"} {
		t.Run(kind, func(t *testing.T) {
			bodies := watchResumeBodies(t)
			gates := watchGateModes(t)
			c := armedResume(t, kind, agents.ApprovalModeFullAuto, true)
			changed := make(chan string, 1)
			chatResumeModeClaimed = func(chatID string) {
				code, body := c.setMode(t, agents.ApprovalModeAsk)
				if code != http.StatusOK || !strings.Contains(body, `"applied":false`) {
					t.Errorf("mode change: %d %s", code, body)
				}
				changed <- chatID
			}
			t.Cleanup(func() { chatResumeModeClaimed = nil })
			c.okNext()
			got := c.fire(t, chatresume.StatusFired)
			if chatID := <-changed; chatID != c.limit.ChatID || got.FiredTurnID == "" {
				t.Fatalf("fired: %+v", got)
			}
			if sent := bodies.list(); len(sent) != 1 || sent[0].ApprovalMode != agents.ApprovalModeFullAuto {
				t.Fatalf("the race was not set up: %+v", sent)
			}
			if modes := gates(); len(modes) != 1 || modes[0] != agents.ApprovalModeAsk {
				t.Fatalf("gate modes: %v", modes)
			}
			if mode := c.recorded(t); mode != agents.ApprovalModeAsk {
				t.Fatalf("the chat's choice after the resume: %q", mode)
			}
		})
	}
}

// Fix 1: a change after the gateway turn's gate is attached reaches the live
// gate (applied), and the turn does not write anything back.
func TestChatResumeModeChangeAfterTheGate(t *testing.T) {
	for _, kind := range []string{"bridge", "native"} {
		t.Run(kind, func(t *testing.T) {
			c := armedResume(t, kind, agents.ApprovalModeFullAuto, true)
			applied := make(chan string, 1)
			chatGatewayGateAttached = func(_ string, mode agents.ApprovalMode) {
				if mode != agents.ApprovalModeFullAuto {
					t.Errorf("attached on %s", mode)
				}
				_, body := c.setMode(t, agents.ApprovalModeAsk)
				applied <- body
			}
			t.Cleanup(func() { chatGatewayGateAttached = nil })
			c.okNext()
			c.fire(t, chatresume.StatusFired)
			if body := <-applied; !strings.Contains(body, `"applied":true`) {
				t.Fatalf("the live gate was not reached: %s", body)
			}
			if mode := c.recorded(t); mode != agents.ApprovalModeAsk {
				t.Fatalf("the chat's choice after the resume: %q", mode)
			}
		})
	}
}

// Fix 1: the resume runs on the narrower mode and never writes it as the
// chat's choice: the owner's wider choice made after the limit stays.
func TestChatResumeNeverWritesTheChatsMode(t *testing.T) {
	for _, kind := range []string{"bridge", "native"} {
		t.Run(kind, func(t *testing.T) {
			gates := watchGateModes(t)
			c := armedResume(t, kind, agents.ApprovalModeAsk, false)
			if code, body := c.setMode(t, agents.ApprovalModeFullAuto); code != http.StatusOK {
				t.Fatalf("mode change: %d %s", code, body)
			}
			c.okNext()
			c.fire(t, chatresume.StatusFired)
			if modes := gates(); len(modes) != 1 || modes[0] != agents.ApprovalModeAsk {
				t.Fatalf("gate modes: %v", modes)
			}
			if mode := c.recorded(t); mode != agents.ApprovalModeFullAuto {
				t.Fatalf("the resume wrote the chat's choice: %q", mode)
			}
		})
	}
}

// Fix 1: a chat whose choice cannot be read is not sent to.
func TestChatResumeModeUnreadable(t *testing.T) {
	c := armedResume(t, "native", agents.ApprovalModeAsk, false)
	if err := c.rooms.Close(); err != nil {
		t.Fatal(err)
	}
	got := c.fire(t, chatresume.StatusFailed)
	if got.Reason != resumeReasonModeUnknown || got.FiredTurnID != "" {
		t.Fatalf("failed: %+v", got)
	}
}

// Fix 2: a new turn makes a cancelled intent (kept off, or cancelled by the
// person) obsolete for good: PUT answers 409, also after a restart.
func TestChatResumeNewTurnMakesCancelledObsolete(t *testing.T) {
	for _, c := range []struct {
		name   string
		body   map[string]any
		cancel bool
	}{
		{"kept off", map[string]any{"prompt": "x"}, false},
		{"cancelled by the person", map[string]any{"prompt": "x", "auto_resume": true}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newResumeBridge(t, true, time.Nanosecond, "claude-a")
			f.resetIn(time.Hour)
			f.modes("claude-a", "epoch")
			limitTurn, _ := f.post(c.body, nil)
			path := "/v1/chat/resumes/" + limitTurn
			if c.cancel {
				if rec := doRequest(t, f.h, http.MethodDelete, path, "", nil); rec.Code != http.StatusOK {
					t.Fatalf("delete: %d %s", rec.Code, rec.Body.String())
				}
			}
			off := mustIntent(t, f.sched, limitTurn)
			if off.Status != chatresume.StatusCancelled {
				t.Fatalf("not off: %+v", off)
			}
			f.post(map[string]any{"prompt": "araya", "cli_session_id": fakeSessionID(1)}, nil)
			obsolete := mustIntent(t, f.sched, limitTurn)
			if obsolete.Reason != chatresume.ReasonNewTurn || obsolete.Revision != off.Revision+1 {
				t.Fatalf("after a new turn: %+v", obsolete)
			}
			put := func() {
				t.Helper()
				rec := doRequest(t, f.h, http.MethodPut, path, `{"enabled":true,"revision":`+jsonNumber(obsolete.Revision)+`}`, nil)
				if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"code":"resume_obsolete"`) {
					t.Fatalf("turning it on: %d %s", rec.Code, rec.Body.String())
				}
			}
			put()
			f.restart()
			put()
			f.clock.passes(t, obsolete.FireAt.Add(time.Second), 2)
			if f.calls() != 2 {
				t.Fatalf("calls: %d", f.calls())
			}
		})
	}
}

// Fix 3: an intent that cannot be written is logged by class: neither the
// directory's path nor the chat's id reaches the log.
func TestChatResumeLogsCarryNoPath(t *testing.T) {
	n := newResumeNative(t)
	out := captureLog(t)
	if err := os.Chmod(n.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(n.dir, 0o700) })
	limitTurn, events := n.limit(t, map[string]any{"auto_resume": true})
	if _, ok := intentOf(t, n.sched, limitTurn); ok {
		t.Fatal("written into a read-only directory")
	}
	logged := out.String()
	if !strings.Contains(logged, "chat resume: a limited turn's intent was not kept (fs_permission)") {
		t.Fatalf("log: %s", logged)
	}
	for _, leak := range []string{n.dir, sessionOf(t, events), limitTurn} {
		if strings.Contains(logged, leak) {
			t.Fatalf("%q in the log: %s", leak, logged)
		}
	}
	rec := doRequest(t, n.handler, http.MethodPut, "/v1/chat/resumes/"+limitTurn, `{"enabled":true,"revision":1}`, nil)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `"code":"`+resumeNoteNotKept+`"`) {
		t.Fatalf("put: %d %s", rec.Code, rec.Body.String())
	}
}

// Fix 4: a device's body naming unattended in any way is refused (403); a key
// named twice is refused for everyone (400); so is anything after the one
// object, and a body over the limit as a whole.
func TestChatResumeUpdateBody(t *testing.T) {
	n := newResumeNative(t)
	limitTurn, _ := n.limit(t, map[string]any{"auto_resume": true})
	in := mustIntent(t, n.sched, limitTurn)
	path := "/v1/chat/resumes/" + limitTurn
	rev := jsonNumber(in.Revision)
	device := map[string]string{deviceIDHeader: "device-1"}
	for _, c := range []struct {
		body    string
		headers map[string]string
		status  int
	}{
		{`{"enabled":true,"unattended":null,"revision":` + rev + `}`, device, http.StatusForbidden},
		{`{"enabled":true,"unattended":false,"revision":` + rev + `}`, device, http.StatusForbidden},
		{`{"enabled":true,"UNATTENDED":true,"revision":` + rev + `}`, device, http.StatusForbidden},
		{`{"enabled":true,"Unattended":null,"revision":` + rev + `}`, device, http.StatusForbidden},
		{`{"enabled":true,"unattended":true,"unattended":null,"revision":` + rev + `}`, device, http.StatusForbidden},
		{`{"enabled":true,"enabled":true,"revision":` + rev + `}`, device, http.StatusBadRequest},
		{`{"enabled":true,"enabled":false,"revision":` + rev + `}`, nil, http.StatusBadRequest},
		{`{"enabled":true,"revision":` + rev + `,"Revision":` + rev + `}`, nil, http.StatusBadRequest},
		{`{"enabled":true,"unattended":true,"UNATTENDED":false,"revision":` + rev + `}`, nil, http.StatusBadRequest},
		{`{"enabled":true,"revision":` + rev + `}{"enabled":false}`, nil, http.StatusBadRequest},
		{`{"enabled":true,"revision":` + rev + `} x`, nil, http.StatusBadRequest},
		{`{"enabled":true,"revision":` + rev + `}` + strings.Repeat(" ", chatResumeUpdateMaxBytes), nil, http.StatusBadRequest},
		{`[{"enabled":true,"revision":` + rev + `}]`, nil, http.StatusBadRequest},
	} {
		rec := doRequest(t, n.handler, http.MethodPut, path, c.body, c.headers)
		if rec.Code != c.status {
			t.Fatalf("%.80s (device %v): %d %s", c.body, c.headers != nil, rec.Code, rec.Body.String())
		}
	}
	if got := mustIntent(t, n.sched, limitTurn); got.Revision != in.Revision || got.Unattended || got.Status != chatresume.StatusArmed {
		t.Fatalf("changed by refused requests: %+v", got)
	}
	// White space after the object is not data; the owner may name it.
	rec := doRequest(t, n.handler, http.MethodPut, path, `{"enabled":true,"unattended":false,"revision":`+rev+"}\n\t ", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner: %d %s", rec.Code, rec.Body.String())
	}
}

// Fix 5: the resume's turn ends on a limit before its fire returns: the
// intent is fired with the note, and no new intent follows.
func TestChatResumeLimitBeforeFireReturns(t *testing.T) {
	n := newResumeNative(t)
	limitTurn, _ := n.limit(t, map[string]any{"auto_resume": true})
	in := mustIntent(t, n.sched, limitTurn)
	n.llm.queue(retryAfterReply("3600"))
	ended := make(chan string, 1)
	chatResumeTurnStarted = func(turnID string) {
		readTurn(t, n.server.URL, turnID) // turnFinished has run when its stream ends
		if got := mustIntent(t, n.sched, limitTurn); got.Status != chatresume.StatusFiring {
			t.Errorf("not firing while the fire runs: %+v", got)
		}
		ended <- turnID
	}
	t.Cleanup(func() { chatResumeTurnStarted = nil })
	n.clock.until(t, in.FireAt, statusIs(t, n.sched, limitTurn, chatresume.StatusFired))
	turnID := <-ended
	got := mustIntent(t, n.sched, limitTurn)
	if got.FiredTurnID != turnID || got.Reason != chatresume.ReasonResumeLimited {
		t.Fatalf("fired: %+v", got)
	}
	if list, _ := n.sched.List(); len(list) != 1 {
		t.Fatalf("intents: %+v", list)
	}
}
