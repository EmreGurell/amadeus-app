package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"amadeus/internal/harness/approval"
	"amadeus/internal/router"
	"amadeus/internal/turnregistry"
)

// listingOf lists the turns straight from listChatTurns as JSON readers see
// them, by turn id.
func listingOf(t *testing.T, registry *turnregistry.Registry, broker *approval.Broker) (map[string]listedApprovalTurn, string) {
	t.Helper()
	w := httptest.NewRecorder()
	handleChatTurns(w, httptest.NewRequest(http.MethodGet, "/v1/chat/turns", nil), registry, broker)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	out := map[string]listedApprovalTurn{}
	for _, turn := range decodeApprovalListing(t, w.Body.Bytes()) {
		out[turn.TurnID] = turn
	}
	return out, w.Body.String()
}

// Two sources on one session id (PUSH-1 fix 1): a chat turn, and requests of
// the same session that are not the turn's - another run given the session
// id (no turn, or another turn's id) and a request raised while no stream is
// attached at all. The chat turn's entry carries only its own requests, in
// count, kinds, since and ids alike, and no other id is in any entry.
func TestChatTurnsListOnlyTheTurnsOwnRequests(t *testing.T) {
	registry := turnregistry.New()
	t.Cleanup(registry.Shutdown)
	release := make(chan struct{})
	defer close(release)
	broker := approval.NewBroker()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Raised before any stream is attached: nobody showed its card.
	go broker.Ask(ctx, approval.Request{ID: "ap-unwatched", SessionID: "s", Tool: "Read"})
	waitPendingCount(t, broker, 1)

	chat := attachedTurn(t, registry, broker, "s", release)
	mine := approval.WithTurn(ctx, chat)
	go broker.Ask(mine, approval.Request{ID: "ap-mine-1", SessionID: "s", Tool: "Bash"})
	waitPendingCount(t, broker, 2)
	// Another run on the same session id: no turn of its own, or one that is
	// not the attached stream's.
	go broker.Ask(ctx, approval.Request{ID: "ap-other-run", SessionID: "s", Tool: "Write"})
	waitPendingCount(t, broker, 3)
	go broker.Ask(approval.WithTurn(ctx, "turn-ap-someoneelse"), approval.Request{ID: "ap-other-turn", SessionID: "s", Tool: "Edit"})
	waitPendingCount(t, broker, 4)
	go broker.AskQuestion(mine, approval.Request{ID: "ap-mine-2", SessionID: "s", Tool: approval.ToolAskUserQuestion})
	pending := waitPendingCount(t, broker, 5)
	since := map[string]approval.PendingRequest{}
	for _, p := range pending {
		since[p.ID] = p
	}

	// The other run attaches its own stream to the session (as
	// /v1/harness/stream does) and asks on: neither its request nor one the
	// chat turn raises while the other stream shows the cards is the turn's.
	detachOther := broker.Attach("s", func(approval.Request) {})
	go broker.Ask(ctx, approval.Request{ID: "ap-other-run-2", SessionID: "s", Tool: "Write"})
	waitPendingCount(t, broker, 6)
	go broker.Ask(mine, approval.Request{ID: "ap-mine-hidden", SessionID: "s", Tool: "Bash"})
	waitPendingCount(t, broker, 7)
	detachOther()

	// A turn on another session asking with the chat turn's context (a
	// sub-agent under it, say) is not the chat turn's either.
	attachedTurn(t, registry, broker, "s-sub", release)
	go broker.Ask(mine, approval.Request{ID: "ap-sub", SessionID: "s-sub", Tool: "Bash"})
	waitPendingCount(t, broker, 8)

	listed, body := listingOf(t, registry, broker)
	turn := listed[chat]
	assertAwaiting(t, turn, since["ap-mine-1"].Since, "ap-mine-1", "ap-mine-2")
	if kinds := strings.Join(turn.AwaitingApproval.Kinds, ","); kinds != "Bash,question" {
		t.Fatalf("kinds = %s", kinds)
	}
	for _, foreign := range []string{"ap-unwatched", "ap-other-run", "ap-other-turn", "ap-other-run-2", "ap-mine-hidden", "ap-sub"} {
		if strings.Contains(body, foreign) {
			t.Fatalf("%s listed: %s", foreign, body)
		}
	}
	for id, entry := range listed {
		if id != chat {
			assertNothingAwaited(t, entry)
		}
	}

	// The chat turn's requests close: the entry is empty though the session
	// still has six open.
	if err := broker.Decide("ap-mine-1", approval.DecisionOnce); err != nil {
		t.Fatal(err)
	}
	if err := broker.Answer("ap-mine-2", approval.QuestionReply{Dismissed: true}); err != nil {
		t.Fatal(err)
	}
	waitPendingCount(t, broker, 6)
	listed, _ = listingOf(t, registry, broker)
	assertNothingAwaited(t, listed[chat])
}

// A turn ends with a request still open (a native request outlives its turn
// on disk; here its context simply has not ended) and a new turn starts on the
// same session: the old request is not the new turn's.
func TestChatTurnsListKeepsAnOldTurnsRequestOffTheNextTurn(t *testing.T) {
	registry := turnregistry.New()
	t.Cleanup(registry.Shutdown)
	broker := approval.NewBroker()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	firstDone := make(chan struct{})
	first, err := registry.Start(turnregistry.Info{SessionID: "s", Brand: "claude"}, func() {},
		func(func(router.StreamEvent)) error { <-firstDone; return nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	detachFirst := broker.AttachTurn("s", first.ID(), func(approval.Request) {}, nil)
	go broker.Ask(approval.WithTurn(ctx, first.ID()), approval.Request{ID: "ap-old", SessionID: "s", Tool: "Bash"})
	waitPendingCount(t, broker, 1)
	close(firstDone)
	detachFirst()
	waitListedState(t, registry, first.ID(), "completed")

	release := make(chan struct{})
	defer close(release)
	second := attachedTurn(t, registry, broker, "s", release)
	go broker.Ask(approval.WithTurn(ctx, second), approval.Request{ID: "ap-new", SessionID: "s", Tool: "Write"})
	pending := waitPendingCount(t, broker, 2)

	listed, body := listingOf(t, registry, broker)
	var newSince approval.PendingRequest
	for _, p := range pending {
		if p.ID == "ap-new" {
			newSince = p
		}
	}
	assertAwaiting(t, listed[second], newSince.Since, "ap-new")
	if strings.Contains(body, "ap-old") {
		t.Fatalf("the old turn's request is listed: %s", body)
	}
	assertNothingAwaited(t, listed[first.ID()])
}

// waitListedState waits until the registry reports turnID in state.
func waitListedState(t *testing.T, registry *turnregistry.Registry, turnID, state string) {
	t.Helper()
	for i := 0; i < 3000; i++ {
		for _, info := range registry.List() {
			if info.TurnID == turnID && info.State == state {
				return
			}
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("turn %s never reached %s: %+v", turnID, state, registry.List())
}

// A bridge chat turn holds its session id for every path, as a native one
// does (TestNativeChatConflicts): /v1/harness/stream given the chat's session
// id while the turn runs is refused instead of running beside it.
func TestBridgeChatTurnHoldsItsSessionAgainstHarnessStream(t *testing.T) {
	exec := newAbandoningMCPExecutor(true)
	defer exec.release()
	h := testChatStreamHandler(t, testRouter(t, exec))
	server := httptest.NewServer(h)
	defer server.Close()
	decoder, disconnect, turnID := startApprovalChatWithTurnID(t, server.URL, t.TempDir(), "")
	defer disconnect()
	defer doRequest(t, h, http.MethodPost, "/v1/chat/turns/"+turnID+"/cancel", "", nil)
	asked := pendingChatApproval(t, decoder)
	session := listedByTurnID(t, h, turnID).SessionID
	if !strings.HasPrefix(session, "chat-") {
		t.Fatalf("bridge chat session %q", session)
	}

	harnessTurn := doRequest(t, h, http.MethodPost, "/v1/harness/stream",
		fmt.Sprintf(`{"prompt":"x","session_id":%q,"agent_id":"hera","workdir":%q}`, session, t.TempDir()), nil)
	if harnessTurn.Code != http.StatusConflict {
		t.Fatalf("harness turn on the bridge chat's session: %d %s", harnessTurn.Code, harnessTurn.Body.String())
	}
	turn := listedByTurnID(t, h, turnID)
	if turn.AwaitingApproval.Count != 1 || strings.Join(turn.AwaitingApproval.IDs, ",") != asked.ApprovalID {
		t.Fatalf("chat turn listed as %s, asked %s", turn.RawAwaiting, asked.ApprovalID)
	}
}
