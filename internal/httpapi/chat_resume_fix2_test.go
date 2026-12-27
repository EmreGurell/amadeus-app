package httpapi

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/chatresume"
)

// chatModeEntries is the number of chats with a mode lock entry (held,
// waited for, or kept by a gateway turn's mode).
func chatModeEntries() int {
	chatModes.mu.Lock()
	defer chatModes.mu.Unlock()
	return len(chatModes.chats)
}

// chatModeKept is the number of gateway turn modes kept for chatID.
func chatModeKept(chatID string) int {
	c := chatModes.lock(chatID, 0)
	n := len(c.turns)
	chatModes.unlock(chatID, c, 1)
	return n
}

// waitChatModesEmpty waits for every kept mode to be released (a turn's
// runner releases its own as its run returns, just after its last event).
func waitChatModesEmpty(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for chatModeEntries() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("mode lock entries left: %d", chatModeEntries())
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// Fix 2 (a): a panic after the mode is claimed and before the turn's runner
// takes it: the intent fails, the kept mode and the chat's lock entry are
// gone, and the person's mode change works as before.
func TestChatResumeModePanicBeforeHandOff(t *testing.T) {
	for _, kind := range []string{"bridge", "native"} {
		t.Run(kind, func(t *testing.T) {
			bodies := watchResumeBodies(t)
			c := armedResume(t, kind, agents.ApprovalModeFullAuto, true)
			chatResumeModeClaimed = func(string) { panic("injected before the hand-off") }
			t.Cleanup(func() { chatResumeModeClaimed = nil })
			got := c.fire(t, chatresume.StatusFailed)
			if got.Reason != chatresume.ReasonPanic || got.FiredTurnID != "" {
				t.Fatalf("failed: %+v", got)
			}
			if sent := bodies.list(); len(sent) != 0 {
				t.Fatalf("a body was sent: %d", len(sent))
			}
			if n := chatModeEntries(); n != 0 {
				t.Fatalf("mode lock entries left: %d", n)
			}
			if n := chatModeKept(c.limit.ChatID); n != 0 {
				t.Fatalf("kept modes left: %d", n)
			}
			if code, body := c.setMode(t, agents.ApprovalModeAsk); code != http.StatusOK {
				t.Fatalf("mode change: %d %s", code, body)
			}
			if mode := c.recorded(t); mode != agents.ApprovalModeAsk {
				t.Fatalf("the chat's choice: %q", mode)
			}
			if n := chatModeEntries(); n != 0 {
				t.Fatalf("mode lock entries after the change: %d", n)
			}
		})
	}
}

// Fix 2 (b): the turn cannot start (the registry is closed): the kept mode
// is released by the claimer.
func TestChatResumeModeReleasedWhenStartFails(t *testing.T) {
	bodies := watchResumeBodies(t)
	f := newResumeBridge(t, true, time.Nanosecond, "claude-a")
	f.resetIn(time.Hour)
	f.modes("claude-a", "epoch")
	limitTurn, _ := f.post(map[string]any{"prompt": "x", "auto_resume": true}, nil)
	in := mustIntent(t, f.sched, limitTurn)
	f.registry.Shutdown()
	f.clock.until(t, in.FireAt, statusIs(t, f.sched, limitTurn, chatresume.StatusFailed))
	got := mustIntent(t, f.sched, limitTurn)
	if got.FiredTurnID != "" || got.Reason == chatresume.ReasonPanic {
		t.Fatalf("failed: %+v", got)
	}
	sent := bodies.list()
	if len(sent) != 1 || sent[0].resumeMode == nil {
		t.Fatalf("the start was not tried: %d", len(sent))
	}
	if sent[0].resumeMode.handedOff.Load() {
		t.Fatal("handed off without a runner")
	}
	if n := chatModeEntries(); n != 0 {
		t.Fatalf("mode lock entries left: %d", n)
	}
}

// Fix 2 (c): a turn that ran to its end released its kept mode (its runner
// did, after the hand-off), and nothing is left in the lock map.
func TestChatResumeModeReleasedWhenTurnEnds(t *testing.T) {
	for _, kind := range []string{"bridge", "native"} {
		t.Run(kind, func(t *testing.T) {
			bodies := watchResumeBodies(t)
			c := armedResume(t, kind, agents.ApprovalModeAsk, false)
			c.okNext()
			got := c.fire(t, chatresume.StatusFired)
			if got.FiredTurnID == "" {
				t.Fatalf("fired: %+v", got)
			}
			sent := bodies.list()
			if len(sent) != 1 || sent[0].resumeMode == nil || !sent[0].resumeMode.handedOff.Load() {
				t.Fatalf("not handed off: %d", len(sent))
			}
			waitChatModesEmpty(t)
		})
	}
}

// Fix 2: a panic after the hand-off (the fire panics once the turn runs):
// the claimer does not release the runner's mode under it; the runner
// releases it when the turn ends.
func TestChatResumeModePanicAfterHandOff(t *testing.T) {
	n := newResumeNative(t)
	limitTurn, _ := n.limit(t, map[string]any{"auto_resume": true})
	in := mustIntent(t, n.sched, limitTurn)
	n.llm.queue(sseText("ok"))
	started := make(chan string, 1)
	chatResumeTurnStarted = func(turnID string) {
		if kept := chatModeKept(in.ChatID); kept != 1 {
			t.Errorf("kept modes while the turn runs: %d", kept)
		}
		started <- turnID
		panic("injected after the hand-off")
	}
	t.Cleanup(func() { chatResumeTurnStarted = nil })
	n.clock.until(t, in.FireAt, statusIs(t, n.sched, limitTurn, chatresume.StatusFailed))
	if got := mustIntent(t, n.sched, limitTurn); got.Reason != chatresume.ReasonPanic {
		t.Fatalf("failed: %+v", got)
	}
	readTurn(t, n.server.URL, <-started)
	waitChatModesEmpty(t)
}

// Fix 2 (d): releasing twice, or the claimer's cleanup after the runner's
// release, is harmless: no reference is dropped twice, and another turn's
// kept mode of the same chat stays.
func TestGatewayTurnModeReleaseIdempotent(t *testing.T) {
	const chat = "chat-fix2-idempotent"
	m1, _, err := claimGatewayTurnMode(t.Context(), nil, chat, agents.ApprovalModeAsk, false)
	if err != nil {
		t.Fatal(err)
	}
	m2, _, err := claimGatewayTurnMode(t.Context(), nil, chat, agents.ApprovalModeAsk, false)
	if err != nil {
		t.Fatal(err)
	}
	m1.release()
	m1.release()
	m1.releaseUnlessHandedOff()
	if n := chatModeKept(chat); n != 1 {
		t.Fatalf("kept after m1's releases: %d", n)
	}
	// m2 handed off: the claimer's cleanup leaves it to the runner.
	m2.handOff()
	m2.releaseUnlessHandedOff()
	if n := chatModeKept(chat); n != 1 {
		t.Fatalf("kept after a handed-off cleanup: %d", n)
	}
	m2.release()
	m2.releaseUnlessHandedOff()
	m2.release()
	if n := chatModeEntries(); n != 0 {
		t.Fatalf("mode lock entries left: %d", n)
	}
	var none *gatewayTurnMode
	none.handOff()
	none.releaseUnlessHandedOff()
	none.release()
}

// H7.1d-2 item 7 (acceptance 5): a Claude bridge goal turn that ends on a
// usage limit leaves the goal usage_limited. The server's automatic resume of
// that limit (kept off, as a goal turn asks for none, then turned on by the
// person) sends its one continue turn when it is due, and nothing more: no
// goal turn with it, and the goal stays usage_limited until the person
// resumes it, which carries it on.
func TestGoalBridgeUsageLimitAndTheAutomaticResume(t *testing.T) {
	clock := newResumeClock(time.Now())
	sched := openResumeScheduler(t, t.TempDir(), clock)
	t.Cleanup(func() { _ = sched.Close() })
	f, p := newGoalBridgeLoop(t, false, WithChatAutoResume(sched))
	sessionID := f.chat(t, "claude", map[string]any{"approval_mode": "ask"})
	f.seed(t, sessionID, 4)
	reset := clock.Now().Add(10 * time.Minute).Truncate(time.Second)
	f.cli.queue(goalBridgeTurn{end: "epoch", epoch: reset.Unix()})
	f.kick(t, sessionID)
	limitTurn := p.expect(t, goalStarted).TurnID
	f.follow(t, limitTurn).rest(t)
	p.expect(t, goalSkipInactive)
	if g := f.goal(t, sessionID).Goal; g.Status != "usage_limited" || g.TurnsUsed != 1 {
		t.Fatalf("goal %+v", g)
	}
	in := mustIntent(t, sched, limitTurn)
	if in.Status == chatresume.StatusArmed {
		t.Fatalf("a goal turn's limit armed a resume by itself: %+v", in)
	}
	rec := doRequest(t, f.h, http.MethodPut, "/v1/chat/resumes/"+limitTurn, `{"enabled":true,"revision":`+strconv.FormatUint(in.Revision, 10)+`}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("turning the resume on: %d %s", rec.Code, rec.Body.String())
	}
	started := make(chan string, 1)
	chatResumeTurnStarted = func(id string) { started <- id }
	t.Cleanup(func() { chatResumeTurnStarted = nil })
	runs := f.cli.count()
	f.cli.queue(goalBridgeTurn{})
	in = mustIntent(t, sched, limitTurn)
	clock.until(t, in.FireAt, statusIs(t, sched, limitTurn, chatresume.StatusFired))
	var resumeTurn string
	select {
	case resumeTurn = <-started:
	case <-time.After(15 * time.Second):
		t.Fatal("the resume turn did not start")
	}
	f.follow(t, resumeTurn).rest(t)
	p.expect(t, goalSkipInactive) // the resume turn's end: the goal is not active
	p.quiet(t)
	if g := f.goal(t, sessionID).Goal; g.Status != "usage_limited" || g.TurnsUsed != 1 || f.cli.count() != runs+1 {
		t.Fatalf("goal %+v after the resume turn, %d runs", g, f.cli.count()-runs)
	}
	if prompt := f.cli.prompted()[runs]; !containsText(prompt, chatResumePrompt) || containsText(prompt, "[Amadeus goal]") {
		t.Fatalf("the resume turn's message %q", prompt)
	}
	f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{{"UpdateGoal", `{"status":"complete","evidence":["tamam"]}`}}})
	f.kick(t, sessionID)
	f.follow(t, p.expect(t, goalStarted).TurnID).rest(t)
	p.expect(t, goalSkipInactive)
	if g := f.goal(t, sessionID).Goal; g.Status != "complete" || g.TurnsUsed != 2 || f.cli.count() != runs+2 {
		t.Fatalf("goal %+v after the person's resume", g)
	}
}
