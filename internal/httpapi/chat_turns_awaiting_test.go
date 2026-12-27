package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/router"
	"amadeus/internal/turnregistry"
)

// listedApprovalTurn is one entry of GET /v1/chat/turns as PUSH-2 reads it,
// with the raw awaiting_approval object to tell a missing key from an empty one.
type listedApprovalTurn struct {
	TurnID           string `json:"turn_id"`
	SessionID        string `json:"session_id"`
	State            string `json:"state"`
	Watchers         *int   `json:"watchers"`
	AwaitingApproval struct {
		Count int        `json:"count"`
		Kinds []string   `json:"kinds"`
		Since *time.Time `json:"since"`
		IDs   []string   `json:"ids"`
	} `json:"awaiting_approval"`
	RawAwaiting json.RawMessage `json:"-"`
}

func decodeApprovalListing(t *testing.T, body []byte) []listedApprovalTurn {
	t.Helper()
	var turns []listedApprovalTurn
	if err := json.Unmarshal(body, &turns); err != nil {
		t.Fatalf("listing %s: %v", body, err)
	}
	var raw []struct {
		AwaitingApproval json.RawMessage `json:"awaiting_approval"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatal(err)
	}
	for i := range turns {
		turns[i].RawAwaiting = raw[i].AwaitingApproval
		if turns[i].Watchers == nil {
			t.Fatalf("watchers missing from %s", body)
		}
	}
	return turns
}

// listedBySession lists the turns straight from the handler and picks the one
// on session.
func listedBySession(t *testing.T, registry *turnregistry.Registry, broker *approval.Broker, session string) (listedApprovalTurn, string) {
	t.Helper()
	w := httptest.NewRecorder()
	handleChatTurns(w, httptest.NewRequest(http.MethodGet, "/v1/chat/turns", nil), registry, broker)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	for _, turn := range decodeApprovalListing(t, w.Body.Bytes()) {
		if turn.SessionID == session {
			return turn, w.Body.String()
		}
	}
	t.Fatalf("session %s not listed: %s", session, w.Body.String())
	return listedApprovalTurn{}, ""
}

// listedByTurnID lists the turns over the handler and picks turnID.
func listedByTurnID(t *testing.T, h http.Handler, turnID string) listedApprovalTurn {
	t.Helper()
	rec := doRequest(t, h, http.MethodGet, "/v1/chat/turns", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("turns: %d %s", rec.Code, rec.Body.String())
	}
	for _, turn := range decodeApprovalListing(t, rec.Body.Bytes()) {
		if turn.TurnID == turnID {
			return turn
		}
	}
	t.Fatalf("turn %s not listed: %s", turnID, rec.Body.String())
	return listedApprovalTurn{}
}

// waitListed polls the listing until ok holds for turnID.
func waitListed(t *testing.T, h http.Handler, turnID, what string, ok func(listedApprovalTurn) bool) listedApprovalTurn {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		turn := listedByTurnID(t, h, turnID)
		if ok(turn) {
			return turn
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: listed %+v (awaiting %s)", what, turn, turn.RawAwaiting)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func waitPendingCount(t *testing.T, broker *approval.Broker, n int) []approval.PendingRequest {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if p := broker.Pending(); len(p) == n {
			return p
		}
		if time.Now().After(deadline) {
			t.Fatalf("pending = %d, want %d", len(broker.Pending()), n)
		}
		time.Sleep(time.Millisecond)
	}
}

// attachedTurn starts a running turn on session, held until release closes,
// and attaches its stream to broker the way a chat turn does
// (approval.AttachTurn); what is asked for it must carry approval.WithTurn.
func attachedTurn(t *testing.T, registry *turnregistry.Registry, broker *approval.Broker, session string, release <-chan struct{}) string {
	t.Helper()
	owned, err := registry.Start(turnregistry.Info{SessionID: session, Brand: "claude"}, func() {},
		func(func(router.StreamEvent)) error { <-release; return nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(broker.AttachTurn(session, owned.ID(), func(approval.Request) {}, nil))
	return owned.ID()
}

// assertNothingAwaited is a listing entry with nothing open, in the shape it
// had before PUSH-1.
func assertNothingAwaited(t *testing.T, turn listedApprovalTurn) {
	t.Helper()
	if string(turn.RawAwaiting) != `{"count":0,"kinds":[]}` {
		t.Fatalf("awaiting_approval = %s", turn.RawAwaiting)
	}
}

func assertAwaiting(t *testing.T, turn listedApprovalTurn, since time.Time, ids ...string) {
	t.Helper()
	got := turn.AwaitingApproval
	if got.Count != len(ids) || got.Since == nil || !got.Since.Equal(since) || strings.Join(got.IDs, ",") != strings.Join(ids, ",") {
		t.Fatalf("awaiting_approval = %s, want since %s ids %v", turn.RawAwaiting, since.UTC().Format(time.RFC3339Nano), ids)
	}
	var raw struct {
		Since string `json:"since"`
	}
	if err := json.Unmarshal(turn.RawAwaiting, &raw); err != nil {
		t.Fatal(err)
	}
	if parsed, err := time.Parse(time.RFC3339, raw.Since); err != nil || !strings.HasSuffix(raw.Since, "Z") || !parsed.Equal(since) {
		t.Fatalf("since %q is not RFC3339 UTC (%v)", raw.Since, err)
	}
}

// since and ids follow the open requests - approvals, a question and a plan
// alike - as they are answered, withdrawn with their call, or let go when
// their turn ends; with none left the entry is as it was before them.
func TestChatTurnsListSinceAndIDsFollowTheOpenRequests(t *testing.T) {
	registry := turnregistry.New()
	t.Cleanup(registry.Shutdown)
	release := make(chan struct{})
	defer close(release)
	broker := approval.NewBroker()
	waitTurn := attachedTurn(t, registry, broker, "s-wait", release)
	attachedTurn(t, registry, broker, "s-idle", release)
	ctx, cancel := context.WithCancel(approval.WithTurn(context.Background(), waitTurn))
	defer cancel()
	turnEnd, endTurn := context.WithCancel(ctx)

	secret := "rm -rf /home/someone/secret-project"
	question := "Hangi gizli-dal adını kullanayım?"
	go broker.Ask(ctx, approval.Request{ID: "ap-1", SessionID: "s-wait", Tool: "Bash", Summary: secret, Input: json.RawMessage(`{"command":"` + secret + `"}`)})
	waitPendingCount(t, broker, 1)
	go broker.AskQuestion(ctx, approval.Request{ID: "ap-2", SessionID: "s-wait", Tool: approval.ToolAskUserQuestion,
		Input: json.RawMessage(`{"questions":[{"question":"` + question + `"}]}`)})
	waitPendingCount(t, broker, 2)
	go broker.AskPlan(turnEnd, approval.Request{ID: "ap-3", SessionID: "s-wait", Tool: approval.ToolExitPlanMode, Summary: secret})
	waitPendingCount(t, broker, 3)
	go broker.Ask(ctx, approval.Request{ID: "ap-4", SessionID: "s-wait", Tool: "Write", CallID: "call-4", Input: json.RawMessage(`{"path":"/home/someone/secret-project/x"}`)})
	pending := waitPendingCount(t, broker, 4)
	since := map[string]time.Time{}
	for _, p := range pending {
		since[p.ID] = p.Since
	}

	turn, body := listedBySession(t, registry, broker, "s-wait")
	assertAwaiting(t, turn, since["ap-1"], "ap-1", "ap-2", "ap-3", "ap-4")
	if kinds := strings.Join(turn.AwaitingApproval.Kinds, ","); kinds != "Bash,Write,plan,question" {
		t.Fatalf("kinds = %s", kinds)
	}
	for _, leak := range []string{"secret-project", "rm -rf", "gizli-dal", "/home/"} {
		if strings.Contains(body, leak) {
			t.Fatalf("listing leaks %q: %s", leak, body)
		}
	}
	idle, _ := listedBySession(t, registry, broker, "s-idle")
	assertNothingAwaited(t, idle)

	// The oldest is answered: since moves to the next one.
	if err := broker.Decide("ap-1", approval.DecisionOnce); err != nil {
		t.Fatal(err)
	}
	waitPendingCount(t, broker, 3)
	turn, _ = listedBySession(t, registry, broker, "s-wait")
	assertAwaiting(t, turn, since["ap-2"], "ap-2", "ap-3", "ap-4")

	if err := broker.Answer("ap-2", approval.QuestionReply{Dismissed: true}); err != nil {
		t.Fatal(err)
	}
	waitPendingCount(t, broker, 2)
	turn, _ = listedBySession(t, registry, broker, "s-wait")
	assertAwaiting(t, turn, since["ap-3"], "ap-3", "ap-4")

	// A bridge call the CLI gave up on (WithdrawCall).
	if !broker.WithdrawCall("s-wait", "call-4") {
		t.Fatal("nothing withdrawn")
	}
	turn, _ = listedBySession(t, registry, broker, "s-wait")
	assertAwaiting(t, turn, since["ap-3"], "ap-3")

	// The asking turn ends or is cancelled.
	endTurn()
	waitPendingCount(t, broker, 0)
	turn, _ = listedBySession(t, registry, broker, "s-wait")
	assertNothingAwaited(t, turn)
}

// More open requests than ids lists: the oldest are listed, count is the real
// number, since is the oldest's.
func TestChatTurnsListCapsIDs(t *testing.T) {
	registry := turnregistry.New()
	t.Cleanup(registry.Shutdown)
	release := make(chan struct{})
	defer close(release)
	broker := approval.NewBroker()
	turnID := attachedTurn(t, registry, broker, "s", release)
	ctx, cancel := context.WithCancel(approval.WithTurn(context.Background(), turnID))
	defer cancel()
	var want []string
	for i := 0; i < 20; i++ {
		id := fmt.Sprintf("ap-%02d", 19-i) // ids sort against the raised order
		go broker.Ask(ctx, approval.Request{ID: id, SessionID: "s", Tool: "Bash"})
		waitPendingCount(t, broker, i+1)
		if i < maxListedApprovalIDs {
			want = append(want, id)
		}
	}
	turn, _ := listedBySession(t, registry, broker, "s")
	oldest := broker.Pending()[0].Since
	if turn.AwaitingApproval.Count != 20 || len(turn.AwaitingApproval.IDs) != 16 {
		t.Fatalf("count %d ids %d", turn.AwaitingApproval.Count, len(turn.AwaitingApproval.IDs))
	}
	if strings.Join(turn.AwaitingApproval.IDs, ",") != strings.Join(want, ",") || !turn.AwaitingApproval.Since.Equal(oldest) {
		t.Fatalf("ids %v since %s, want %v %s", turn.AwaitingApproval.IDs, turn.AwaitingApproval.Since, want, oldest)
	}
}

// watchers is always written, 0 included, and follows the subscriptions.
func TestChatTurnsListWatchers(t *testing.T) {
	registry := turnregistry.New()
	t.Cleanup(registry.Shutdown)
	release := make(chan struct{})
	defer close(release)
	turn, err := registry.Start(turnregistry.Info{SessionID: "s", Brand: "claude"}, func() {},
		func(func(router.StreamEvent)) error { <-release; return nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	watchers := func() (int, string) {
		listed, body := listedBySession(t, registry, nil, "s")
		return *listed.Watchers, body
	}
	turn.InitialSubscription().Close()
	if n, body := watchers(); n != 0 || !strings.Contains(body, `"watchers":0`) {
		t.Fatalf("nobody: %d %s", n, body)
	}
	a, _ := registry.Subscribe(turn.ID())
	if n, _ := watchers(); n != 1 {
		t.Fatalf("one: %d", n)
	}
	b, _ := registry.Subscribe(turn.ID())
	if n, _ := watchers(); n != 2 {
		t.Fatalf("two: %d", n)
	}
	b.Close()
	if n, _ := watchers(); n != 1 {
		t.Fatalf("one left: %d", n)
	}
	a.Close()
	if n, _ := watchers(); n != 0 {
		t.Fatalf("none left: %d", n)
	}
}

// Under -race: requests raised, decided and withdrawn while the listing is read.
func TestChatTurnsListRacesTheBroker(t *testing.T) {
	registry := turnregistry.New()
	t.Cleanup(registry.Shutdown)
	release := make(chan struct{})
	defer close(release)
	broker := approval.NewBroker()
	turnID := attachedTurn(t, registry, broker, "s", release)
	ctx, cancel := context.WithCancel(approval.WithTurn(context.Background(), turnID))
	defer cancel()
	stop := make(chan struct{})
	var readers sync.WaitGroup
	for i := 0; i < 4; i++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				for _, item := range listChatTurns(registry, broker) {
					if len(item.AwaitingApproval.IDs) > maxListedApprovalIDs || (item.AwaitingApproval.Count > 0) != (item.AwaitingApproval.Since != nil) {
						t.Errorf("inconsistent entry %+v", item.AwaitingApproval)
					}
				}
				if _, err := json.Marshal(listChatTurns(registry, broker)); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	var askers sync.WaitGroup
	for i := 0; i < 40; i++ {
		askers.Add(1)
		go func(i int) {
			defer askers.Done()
			id := fmt.Sprintf("ap-r%d", i)
			done := make(chan struct{})
			go func() {
				defer close(done)
				broker.Ask(ctx, approval.Request{ID: id, SessionID: "s", Tool: "Bash", CallID: id})
			}()
			for {
				var err error
				if i%2 == 0 {
					err = broker.Decide(id, approval.DecisionOnce)
				} else if !broker.WithdrawCall("s", id) {
					err = approval.ErrUnknownApproval
				}
				if err == nil {
					break
				}
				time.Sleep(time.Microsecond)
			}
			<-done
		}(i)
	}
	askers.Wait()
	close(stop)
	readers.Wait()
	turn, _ := listedBySession(t, registry, broker, "s")
	assertNothingAwaited(t, turn)
}

// A bridge turn (Claude Code over MCP): the approval the CLI raised is listed
// with its opening time and id while the client watches, and drops out of
// the listing once the CLI gives up on the call (WithdrawCall on Claude's
// tool_result, the request's end on Codex's) though the turn runs on.
func TestChatTurnsListBridgeApproval(t *testing.T) {
	for name, exec := range map[string]func() *abandoningMCPExecutor{
		"claude tool_result": func() *abandoningMCPExecutor { return newAbandoningMCPExecutor(true) },
		"codex closed call": func() *abandoningMCPExecutor {
			return &abandoningMCPExecutor{drop: make(chan struct{}), finish: make(chan struct{}), codexIDs: true}
		},
	} {
		t.Run(name, func(t *testing.T) {
			exec := exec()
			defer exec.release()
			h := testChatStreamHandler(t, testRouter(t, exec))
			server := httptest.NewServer(h)
			defer server.Close()
			before := time.Now()
			decoder, disconnect, turnID := startApprovalChatWithTurnID(t, server.URL, t.TempDir(), "")
			defer disconnect()
			defer doRequest(t, h, http.MethodPost, "/v1/chat/turns/"+turnID+"/cancel", "", nil)
			asked := pendingChatApproval(t, decoder)
			after := time.Now()

			turn := listedByTurnID(t, h, turnID)
			got := turn.AwaitingApproval
			if got.Count != 1 || strings.Join(got.IDs, ",") != asked.ApprovalID || got.Since == nil ||
				got.Since.Before(before.Truncate(0)) || got.Since.After(after) {
				t.Fatalf("bridge approval listed as %s (asked %s between %s and %s)", turn.RawAwaiting, asked.ApprovalID, before, after)
			}
			if *turn.Watchers != 1 {
				t.Fatalf("watchers with the starting client = %d", *turn.Watchers)
			}
			// A second client attaches to the event stream and leaves.
			ctx, leave := context.WithCancel(context.Background())
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/v1/chat/turns/"+turnID+"/events?after=0", nil)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			if !bufio.NewScanner(res.Body).Scan() {
				t.Fatal("no event replayed")
			}
			if n := *listedByTurnID(t, h, turnID).Watchers; n != 2 {
				t.Fatalf("watchers with a second client = %d", n)
			}
			leave()
			res.Body.Close()
			waitListed(t, h, turnID, "second client left", func(l listedApprovalTurn) bool { return *l.Watchers == 1 })

			close(exec.drop)
			for {
				event := nextChatEvent(t, decoder)
				if event.Type == "done" || event.Type == "error" {
					t.Fatalf("turn ended first: %+v", event)
				}
				if event.Type == string(sessionlog.ApprovalDecided) {
					break
				}
			}
			turn = listedByTurnID(t, h, turnID)
			if turn.State != "running" {
				t.Fatalf("turn state %s", turn.State)
			}
			assertNothingAwaited(t, turn)
			exec.release()
			for {
				if event := nextChatEvent(t, decoder); event.Type == "done" {
					break
				}
			}
		})
	}
}

// A native turn: the same fields from the same broker; the turn's end lets
// its request go.
func TestChatTurnsListNativeApproval(t *testing.T) {
	f := newNativeChatFixture(t)
	f.llm.queue(sseTools(llmCall{"call_w", "Write", `{"path":"gizli.txt","content":"x"}`}), sseText("tamam"))
	before := time.Now()
	s := f.start(t, nil)
	events := s.expect(t, "session", "tool_use", "approval_request")
	after := time.Now()
	turn := listedByTurnID(t, f.handler, s.turnID)
	got := turn.AwaitingApproval
	if got.Count != 1 || strings.Join(got.IDs, ",") != events[2].ApprovalID || got.Since == nil ||
		got.Since.Before(before.Truncate(0)) || got.Since.After(after) || *turn.Watchers != 1 {
		t.Fatalf("native approval listed as %s, watchers %d", turn.RawAwaiting, *turn.Watchers)
	}
	f.cancelTurn(t, s.turnID)
	s.rest(t)
	for _, p := range f.deps.Broker.Pending() {
		if p.ID == events[2].ApprovalID {
			t.Fatalf("cancelled turn's request still open")
		}
	}
	turn = waitListed(t, f.handler, s.turnID, "turn ended", func(l listedApprovalTurn) bool { return l.State != "running" })
	assertNothingAwaited(t, turn)
}
