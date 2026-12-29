package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
)

func liveModeRequest(t *testing.T, f *harnessFixture, session, mode string, applied bool) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"session_id": session, "mode": mode})
	w := f.do(t, http.MethodPost, "/v1/chat/approval-mode", string(body))
	var response struct {
		Applied bool `json:"applied"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &response) != nil || response.Applied != applied {
		t.Fatalf("mode response: %d %s", w.Code, w.Body.String())
	}
}

func waitLiveApproval(t *testing.T, broker *approval.Broker, id string) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		for _, req := range broker.Pending() {
			if req.ID == id {
				return
			}
		}
		select {
		case <-deadline:
			t.Fatal("approval did not wait")
		case <-ticker.C:
		}
	}
}

func liveCall(name, input string) tools.Call {
	return tools.Call{Name: name, Input: json.RawMessage(input)}
}

func awaitLiveOutcome(t *testing.T, done <-chan approval.Outcome, allowed bool, decision approval.Decision) {
	t.Helper()
	select {
	case out := <-done:
		if out.Allowed != allowed || out.Decision != decision {
			t.Fatalf("unexpected outcome: %+v", out)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("approval did not resolve")
	}
}

func TestLiveChatModeResolvesWaitingWriteAndChangesSubsequentCalls(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	audit := filepath.Join(t.TempDir(), "audit.jsonl")
	gate := approval.NewGate(f.broker, approval.WithAudit(audit))
	detach := f.broker.AttachChatGate("chat", gate)
	defer detach()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	wd, err := tools.NewWorkdir(f.workDir)
	if err != nil {
		t.Fatal(err)
	}
	call := liveCall("Write", `{"path":"live.txt","content":"ran"}`)
	done := make(chan approval.Outcome, 1)
	go func() {
		out := gate.Evaluate(ctx, "chat", "write", call)
		if out.Allowed {
			result := tools.NewCoreRegistry(wd).Dispatch(ctx, call)
			if result.IsError {
				out.Allowed = false
			}
		}
		done <- out
	}()
	waitLiveApproval(t, f.broker, "write")
	liveModeRequest(t, f, "chat", "ask", true)
	if len(f.broker.Pending()) != 1 {
		t.Fatal("ask resolved a pending call")
	}
	liveModeRequest(t, f, "chat", "full_auto", true)
	awaitLiveOutcome(t, done, true, approval.DecisionAuto)
	if data, err := os.ReadFile(filepath.Join(f.workDir, "live.txt")); err != nil || string(data) != "ran" {
		t.Fatal("tool did not run")
	}
	data, err := os.ReadFile(audit)
	if err != nil {
		t.Fatal(err)
	}
	var record approval.Record
	if json.Unmarshal(data, &record) != nil || record.Decision != approval.DecisionAuto || record.Reason != "mode:full_auto" {
		t.Fatalf("incorrect audit: %s", data)
	}
	if out := gate.Evaluate(ctx, "chat", "next", liveCall("Bash", `{"command":"go build"}`)); !out.Allowed || out.Decision != approval.DecisionAuto {
		t.Fatal("new call asked")
	}
	if out := gate.Evaluate(ctx, "chat", "blocked", liveCall("Bash", `{"command":"rm -rf /"}`)); out.Allowed || out.Decision != approval.DecisionBlocked {
		t.Fatal("blocklist bypassed")
	}
	liveModeRequest(t, f, "chat", "ask", true)
	go func() { done <- gate.Evaluate(ctx, "chat", "ask-again", call) }()
	waitLiveApproval(t, f.broker, "ask-again")
	if err := f.broker.Decide("ask-again", approval.DecisionDeny); err != nil {
		t.Fatal(err)
	}
	awaitLiveOutcome(t, done, false, approval.DecisionDeny)
	detach()
	liveModeRequest(t, f, "chat", "full_auto", false)
}

func TestLiveChatAutoRiskyKeepsRiskyAndOtherSessionsWaiting(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	gate := approval.NewGate(f.broker)
	defer f.broker.AttachChatGate("chat", gate)()
	child := approval.NewGate(f.broker)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ordinary, risky, other := make(chan approval.Outcome, 1), make(chan approval.Outcome, 1), make(chan approval.Outcome, 1)
	go func() { ordinary <- gate.Evaluate(ctx, "chat", "ordinary", liveCall("Bash", `{"command":"go build"}`)) }()
	go func() { risky <- gate.Evaluate(ctx, "chat", "risky", liveCall("Bash", `{"command":"rm note.md"}`)) }()
	go func() {
		other <- child.Evaluate(ctx, "room-child", "child", liveCall("Write", `{"path":"child"}`))
	}()
	for _, id := range []string{"ordinary", "risky", "child"} {
		waitLiveApproval(t, f.broker, id)
	}
	liveModeRequest(t, f, "chat", "auto_risky", true)
	awaitLiveOutcome(t, ordinary, true, approval.DecisionAuto)
	if len(f.broker.Pending()) != 2 {
		t.Fatal("risky or child call resolved")
	}
	liveModeRequest(t, f, "room-child", "full_auto", false)
	liveModeRequest(t, f, "chat", "full_auto", true)
	awaitLiveOutcome(t, risky, true, approval.DecisionAuto)
	if len(f.broker.Pending()) != 1 {
		t.Fatal("child inherited mode")
	}
	if _, asks := child.WouldAsk(liveCall("Write", `{"path":"next"}`)); !asks {
		t.Fatal("child gate changed")
	}
	if err := f.broker.Decide("child", approval.DecisionDeny); err != nil {
		t.Fatal(err)
	}
	awaitLiveOutcome(t, other, false, approval.DecisionDeny)
}

func TestLiveChatModeEndpointValidationAndIdle(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	liveModeRequest(t, f, "idle", "full_auto", false)
	for _, body := range []string{`{`, `{}`, `{"session_id":"s","mode":"bad"}`, `{"session_id":"s","mode":""}`, `{"session_id":"s","mode":42}`, `{"mode":"ask"}`} {
		w := f.do(t, http.MethodPost, "/v1/chat/approval-mode", body)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("invalid body accepted: %s", body)
		}
	}
	w := f.do(t, http.MethodDelete, "/v1/chat/approval-mode", "")
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatal("DELETE accepted")
	}
	// Public callers still cannot fabricate an automatic human decision.
	if err := f.broker.Decide("missing", approval.DecisionAuto); err == nil {
		t.Fatal("wire auto accepted")
	}
}

func TestLiveChatModeOldDetachDoesNotRemoveNewTurn(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	old, next := approval.NewGate(f.broker), approval.NewGate(f.broker)
	detachOld := f.broker.AttachChatGate("chat", old)
	detachNext := f.broker.AttachChatGate("chat", next)
	defer detachNext()
	detachOld()
	liveModeRequest(t, f, "chat", string(agents.ApprovalModeFullAuto), true)
	call := liveCall("Bash", `{"command":"go build"}`)
	if _, asks := next.WouldAsk(call); asks {
		t.Fatal("new registration was removed")
	}
	if _, asks := old.WouldAsk(call); !asks {
		t.Fatal("old gate changed")
	}
}

func TestChatStreamLiveModeResolvesCardThroughExistingEvent(t *testing.T) {
	exec := &fakeHarnessMCPExecutor{}
	h := testChatStreamHandler(t, testRouter(t, exec))
	server := httptest.NewServer(h)
	defer server.Close()
	workdir := t.TempDir()
	decoder, cancel := startApprovalChat(t, server.URL, workdir, "")
	defer cancel()
	event := pendingChatApproval(t, decoder)
	if event.SessionID == "" {
		t.Fatal("gateway identity not carried")
	}
	body, _ := json.Marshal(map[string]string{"session_id": event.SessionID, "mode": "full_auto"})
	w := doRequest(t, h, http.MethodPost, "/v1/chat/approval-mode", string(body), nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"applied":true`) {
		t.Fatal("live update failed")
	}
	decision := nextChatEvent(t, decoder)
	if decision.Type != "approval.decided" || decision.ApprovalID != event.ApprovalID || decision.Decision != "auto" {
		t.Fatalf("missing automatic decision: %+v", decision)
	}
	if result := nextChatEvent(t, decoder); result.Type != "tool_result" || result.IsError {
		t.Fatal("tool did not run")
	}
	for _, want := range []string{"text", "done"} {
		if nextChatEvent(t, decoder).Type != want {
			t.Fatal("turn did not finish")
		}
	}
	if data, err := os.ReadFile(filepath.Join(workdir, "cli-approved.txt")); err != nil || string(data) != "approved" {
		t.Fatal("write missing")
	}
}

func TestLiveChatModeResolvesProviderAliasBeforeFirstStreamEvent(t *testing.T) {
	sessions, err := NewChatStreamSessions(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rec, err := sessions.acquire(chatStreamRequest{Brand: "claude", SessionID: "heartbeat", CLISessionID: "provider"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	handleChatApprovalMode(w, httptest.NewRequest(http.MethodGet, "/v1/chat/approval-mode?cli_session_id=provider", nil), nil, sessions)
	var body struct {
		SessionID string `json:"session_id"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &body) != nil || body.SessionID != rec.ID || body.SessionID == "heartbeat" || body.SessionID == "provider" {
		t.Fatal("wrong gate identity")
	}
	sessions.release(rec)
	w = httptest.NewRecorder()
	handleChatApprovalMode(w, httptest.NewRequest(http.MethodGet, "/v1/chat/approval-mode?cli_session_id=unknown", nil), nil, sessions)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"session_id":""`) {
		t.Fatal("unknown alias must be a no-op")
	}
}

// H7.1b acceptance 9: on a chat whose mode asks nothing a goal turn runs on
// it without the unattended permission the usage-limit resume needs - the
// goal's approval stands for it (claimGoalTurnMode) - and never wider than
// the chat's recorded choice.
func TestGoalTurnRunsOnTheChatsMode(t *testing.T) {
	var modes []agents.ApprovalMode
	var mu sync.Mutex
	chatGatewayGateAttached = func(_ string, mode agents.ApprovalMode) {
		mu.Lock()
		modes = append(modes, mode)
		mu.Unlock()
	}
	t.Cleanup(func() { chatGatewayGateAttached = nil })
	f, p := newGoalLoopFixture(t, false)
	s := goalChat(t, f, 1, nil, map[string]any{"approval_mode": "full_auto"})
	f.llm.queue(sseTools(llmCall{"c_w", "Write", `{"path":"a.txt","content":"x"}`}), sseText("yazdım"))
	kickGoal(t, f, s.SessionID)
	d := p.expect(t, goalStarted)
	events := f.follow(t, d.TurnID).rest(t)
	if len(eventsOfTypeTurn(events, "approval_request")) != 0 || len(eventsOfTypeTurn(events, "done")) != 1 {
		t.Fatalf("goal turn on a full_auto chat: %s", turnEventTypes(events))
	}
	p.expect(t, goalSkipInactive)
	mu.Lock()
	if len(modes) != 1 || modes[0] != agents.ApprovalModeFullAuto {
		t.Fatalf("gate modes %v", modes)
	}
	mu.Unlock()
	// The claim itself: the chat's recorded choice as it is now (the last
	// turn's mode only stands in for a chat without one), without the
	// unattended permission, and never wider than the chat.
	ctx := context.Background()
	kept, mode, err := claimGoalTurnMode(ctx, f.deps, s.SessionID, agents.ApprovalModeAsk)
	if err != nil || mode != agents.ApprovalModeFullAuto {
		t.Fatalf("claim on a full_auto chat: %v %v", mode, err)
	}
	kept.release()
	kept, mode, err = claimGoalTurnMode(ctx, f.deps, "chat-yok", agents.ApprovalModeAutoRisky)
	if err != nil || mode != agents.ApprovalModeAutoRisky {
		t.Fatalf("claim on a chat with no recorded mode: %v %v", mode, err)
	}
	kept.release()
	if err := f.deps.Engine.Room.SetSessionApprovalMode(ctx, s.SessionID, string(agents.ApprovalModeAutoRisky)); err != nil {
		t.Fatal(err)
	}
	kept, mode, err = claimGoalTurnMode(ctx, f.deps, s.SessionID, agents.ApprovalModeFullAuto)
	if err != nil || mode != agents.ApprovalModeAutoRisky {
		t.Fatalf("claim on an auto_risky chat: %v %v", mode, err)
	}
	kept.release()
}

// H7.1b fix 1, finding 6: a goal turn's mode is never guessed. On a chat whose
// last turn ran full_auto, a recorded choice that cannot be read (and is not
// a mode when read again) starts no goal turn: the reserved turn goes back
// and the goal is blocked with the reason. The last turn's mode stands in only
// for a chat with no choice recorded at all, and only when it is a mode.
func TestGoalTurnModeIsNeverGuessed(t *testing.T) {
	f, p := newGoalLoopFixture(t, false)
	s := goalChat(t, f, 20, nil, map[string]any{"approval_mode": "full_auto"})
	var mu sync.Mutex
	reads := 0
	recordedChatModeFault = func(string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		reads++
		if reads == 1 {
			return "", context.DeadlineExceeded
		}
		return "yolo", nil
	}
	t.Cleanup(func() { recordedChatModeFault = nil })
	blocked := func(why string) {
		t.Helper()
		p.expect(t, goalFailed)
		g := getGoal(t, f, s.SessionID).Goal
		if g.Status != "blocked" || g.ClosedReason != "error" || g.TurnsUsed != 0 || !strings.Contains(g.LastNote, "onay modu") {
			t.Fatalf("%s: goal %+v", why, g)
		}
		if n := f.llm.count(); n != 1 {
			t.Fatalf("%s: %d provider requests", why, n)
		}
	}
	kickGoal(t, f, s.SessionID)
	blocked("a read that fails, then a value that is no mode")

	// The store's own record, not a mode.
	recordedChatModeFault = nil
	ctx := context.Background()
	if err := f.deps.Engine.Room.SetSessionApprovalMode(ctx, s.SessionID, "yolo"); err != nil {
		t.Fatal(err)
	}
	kickGoal(t, f, s.SessionID)
	blocked("a recorded value that is no mode")

	// The claim itself.
	if _, _, err := claimGoalTurnMode(ctx, f.deps, s.SessionID, agents.ApprovalModeFullAuto); err == nil {
		t.Fatal("claim on a chat whose record is no mode")
	}
	for _, c := range []struct{ last, want agents.ApprovalMode }{
		{agents.ApprovalModeFullAuto, agents.ApprovalModeFullAuto},
		{"yolo", agents.ApprovalModeAsk},
		{"", agents.ApprovalModeAsk},
	} {
		kept, mode, err := claimGoalTurnMode(ctx, f.deps, "chat-yok", c.last)
		if err != nil || mode != c.want {
			t.Fatalf("no record, last %q: %v %v", c.last, mode, err)
		}
		kept.release()
	}
	// A record that turns into no mode after the claim refuses the gate too.
	if err := f.deps.Engine.Room.SetSessionApprovalMode(ctx, s.SessionID, string(agents.ApprovalModeFullAuto)); err != nil {
		t.Fatal(err)
	}
	kept, _, err := claimGoalTurnMode(ctx, f.deps, s.SessionID, agents.ApprovalModeAsk)
	if err != nil {
		t.Fatal(err)
	}
	defer kept.release()
	if err := f.deps.Engine.Room.SetSessionApprovalMode(ctx, s.SessionID, "yolo"); err != nil {
		t.Fatal(err)
	}
	if _, err := kept.attach(ctx, f.deps, s.SessionID, approval.NewGate(nil)); err == nil {
		t.Fatal("a goal turn's gate attached on a record that is no mode")
	}
}

// H7.1d-2 item 2: a Claude bridge goal turn runs on the chat's recorded mode
// (its gate attached through the kept mode), never writes the record, and is
// narrowed by a choice made since; its CLI gets the person's turn's flags
// (the bridge's own config file aside), with and without a goal.
func TestGoalBridgeTurnRunsOnTheChatsMode(t *testing.T) {
	var mu sync.Mutex
	var modes []agents.ApprovalMode
	chatGatewayGateAttached = func(_ string, mode agents.ApprovalMode) {
		mu.Lock()
		modes = append(modes, mode)
		mu.Unlock()
	}
	t.Cleanup(func() { chatGatewayGateAttached = nil })
	f, p := newGoalBridgeLoop(t, false)
	ctx := context.Background()
	sessionID := f.chat(t, "claude", map[string]any{"approval_mode": "full_auto"})
	f.seed(t, sessionID, 1)
	f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{{"Write", `{"path":"a.txt","content":"x"}`}}})
	f.kick(t, sessionID)
	d := p.expect(t, goalStarted)
	events := f.follow(t, d.TurnID).rest(t)
	if len(eventsOfTypeTurn(events, "approval_request")) != 0 || len(eventsOfTypeTurn(events, "done")) != 1 {
		t.Fatalf("goal turn on a full_auto chat: %s", turnEventTypes(events))
	}
	p.expect(t, goalSkipInactive)
	if mode, _ := f.deps.Engine.Room.SessionApprovalMode(ctx, sessionID); mode != "full_auto" {
		t.Fatalf("recorded mode %q", mode)
	}
	// The person narrows the chat: the next goal turn asks.
	if err := f.deps.Engine.Room.SetSessionApprovalMode(ctx, sessionID, string(agents.ApprovalModeAsk)); err != nil {
		t.Fatal(err)
	}
	f.post(t, "/v1/chat/goal/budget", `{"session_id":"`+sessionID+`","max_turns":2}`)
	f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{{"Write", `{"path":"b.txt","content":"y"}`}}})
	d = p.expect(t, goalStarted)
	st := f.follow(t, d.TurnID)
	card := st.expect(t, "session", "notice", "tool_use", "approval_request")[3]
	f.decide(t, card.ApprovalID, "once")
	st.rest(t)
	p.expect(t, goalSkipInactive)
	if mode, _ := f.deps.Engine.Room.SessionApprovalMode(ctx, sessionID); mode != "ask" {
		t.Fatalf("recorded mode after the goal turn %q", mode)
	}
	mu.Lock()
	if len(modes) != 2 || modes[0] != agents.ApprovalModeFullAuto || modes[1] != agents.ApprovalModeAsk {
		t.Fatalf("gate modes %v", modes)
	}
	mu.Unlock()
	args := f.cli.runArgs()
	if len(args) != 3 {
		t.Fatalf("%d runs", len(args))
	}
	for i := 1; i < 3; i++ {
		if a, b := withoutBridgeConfig(args[0]), withoutBridgeConfig(args[i]); strings.Join(a, "\x00") != strings.Join(b, "\x00") {
			t.Fatalf("run %d's flags differ from the person's:\n%q\n%q", i, a, b)
		}
	}
	if !containsArgs(args[1], "--permission-mode", "default") || !containsArgs(args[1], "--tools", "") {
		t.Fatalf("goal turn argv %q", args[1])
	}
}

// withoutBridgeConfig is a run's argv with its bridge's config file (a new
// one every turn) named the same.
func withoutBridgeConfig(args []string) []string {
	out := append([]string(nil), args...)
	for i := 0; i+1 < len(out); i++ {
		if out[i] == "--mcp-config" {
			out[i+1] = "<config>"
		}
	}
	return out
}

// H7.1d-2 item 2: a Claude bridge goal turn's mode is never guessed: a
// recorded choice that is no mode starts no turn and no CLI; the reserved turn
// goes back and the goal is blocked with the reason.
func TestGoalBridgeTurnModeIsNeverGuessed(t *testing.T) {
	f, p := newGoalBridgeLoop(t, false)
	sessionID := f.chat(t, "claude", map[string]any{"approval_mode": "full_auto"})
	f.seed(t, sessionID, 20)
	recordedChatModeFault = func(string) (string, error) { return "yolo", nil }
	t.Cleanup(func() { recordedChatModeFault = nil })
	runs := f.cli.count()
	f.kick(t, sessionID)
	p.expect(t, goalFailed)
	g := f.goal(t, sessionID).Goal
	if g.Status != "blocked" || g.ClosedReason != "error" || g.TurnsUsed != 0 || !strings.Contains(g.LastNote, "onay modu") || f.cli.count() != runs {
		t.Fatalf("goal %+v, %d runs", g, f.cli.count()-runs)
	}
}
