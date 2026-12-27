package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

// H7.3e-1a: where a sub-agent's deliveries stop - the turn's end, a card left
// open, a log that cannot be written.

// boundDelivery is coder's delivery for turn turnID, its hosts and a recorder of
// that turn.
func (f *deliveryFixture) boundDelivery(t *testing.T, turnID string) (*subagentDelivery, engine.Request, *harnessEventRecorder) {
	t.Helper()
	d, err := f.deps.subagentDelivery(context.Background(), f.session("coder"), turnID)
	if err != nil || d == nil {
		t.Fatalf("delivery %v (%v)", d, err)
	}
	var req engine.Request
	d.bind(&req, false)
	return d, req, newHarnessEventRecorder(f.events, f.session("coder"), turnID, "")
}

func recorderSink(ctx context.Context, recorder *harnessEventRecorder) func(router.StreamEvent) error {
	return func(ev router.StreamEvent) error { return recorder.Record(ctx, ev) }
}

// Calls racing the turn's end: each is in the log or failed, none after the
// turn's terminal event.
func TestDeliveryOutletClosesWithTheTurn(t *testing.T) {
	f := newDeliveryFixture(t)
	ctx := context.Background()
	d, req, recorder := f.boundDelivery(t, "t1")
	notice := func(i int) tools.Notice {
		return tools.Notice{ID: fmt.Sprintf("ntc_%d", i), Message: "haber", At: time.Now()}
	}
	if err := req.Notices.Publish(ctx, notice(0)); !errors.Is(err, errNoticeNoTurn) {
		t.Fatalf("before the turn runs: %v", err)
	}
	var mu sync.Mutex
	closeDeliveries := d.open(func(ev router.StreamEvent) error {
		mu.Lock()
		defer mu.Unlock()
		return recorder.Record(ctx, ev)
	})
	var wg sync.WaitGroup
	var kept sync.Map
	for i := 1; i <= 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if req.Notices.Publish(ctx, notice(i)) == nil {
				kept.Store(notice(i).ID, true)
			}
		}()
	}
	time.Sleep(time.Millisecond)
	closeDeliveries()
	mu.Lock()
	if err := recorder.Complete(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Unlock()
	wg.Wait()
	if err := req.Notices.Publish(ctx, notice(99)); !errors.Is(err, errNoticeNoTurn) {
		t.Fatalf("after the turn: %v", err)
	}
	events := f.log(t, f.session("coder"))
	if last := events[len(events)-1]; last.Type != sessionlog.TurnCompleted {
		t.Fatalf("the log ends with %s", last.Type)
	}
	want := 0
	kept.Range(func(any, any) bool { want++; return true })
	if got := deliveriesOf(t, events); len(got) != want {
		t.Fatalf("%d in the log, %d calls succeeded", len(got), want)
	}
	// The recorder itself refuses one after the end; it does not drop it.
	if err := recorder.Record(ctx, userNoticeEvent(notice(100))); err == nil {
		t.Fatal("a notice of an ended turn was dropped without an error")
	}
}

// An event the log does not take fails the call, and the copy goes back.
func TestUnrecordedDeliveryFailsItsCall(t *testing.T) {
	f := newDeliveryFixture(t)
	d, req, _ := f.boundDelivery(t, "t1")
	defer d.open(func(router.StreamEvent) error { return errors.New("disk dolu") })()
	b, err := f.deps.Engine.BuildBridge(engine.Request{SessionID: f.session("coder"), WorkDir: f.workDir, Artifacts: req.Artifacts})
	if err != nil {
		t.Fatal(err)
	}
	tool, ok := b.Registry.Get(tools.ToolArtifact)
	if !ok {
		t.Fatal("no Artifact")
	}
	if r := tool.Execute(context.Background(), []byte(artifactArgs(t, map[string]any{"html": artifactPage(0)}))); !r.IsError {
		t.Fatalf("result %+v", r)
	}
	if n := storedAttachments(t, f.store); n != 0 {
		t.Fatalf("%d stored", n)
	}
}

// A room that cannot be read fails the run; the turn does not go on without the
// tools it should have.
func TestUnreadableRoomIsNotATurnWithoutTools(t *testing.T) {
	f := newDeliveryFixture(t)
	if err := f.rooms.Close(); err != nil {
		t.Fatal(err)
	}
	if d, err := f.deps.subagentDelivery(context.Background(), f.session("coder"), "t1"); err == nil || d != nil {
		t.Fatalf("delivery %v (%v)", d, err)
	}
}

// leavingCLI calls a tool that opens a card and ends its turn without waiting.
type leavingCLI struct {
	*goalBridgeCLI
	call  goalBridgeCall
	asked func()
}

func (c *leavingCLI) RunStream(_ context.Context, a accounts.Account, _ string, args []string, _ string, _ string, _ *agents.Agent, onEvent func(router.StreamEvent)) (router.Result, error) {
	url, err := harnessMCPURL(args)
	if err != nil {
		return router.Result{}, err
	}
	go func() {
		_, _ = mcpRPC(context.Background(), url, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":`+strconv.Quote(c.call.name)+`,"arguments":`+c.call.input+`}}`)
	}()
	c.asked()
	onEvent(router.StreamEvent{Type: "text", Delta: "tamam"})
	onEvent(router.StreamEvent{Type: "done", CLISessionID: a.Brand + "-session"})
	return router.Result{}, nil
}

// A call still waiting for its card when the turn ends sends nothing, whatever
// is answered then.
func TestDeliveryCallOutlivingItsTurnSendsNothing(t *testing.T) {
	f := newDeliveryFixture(t)
	var cardID string
	f.deps.Router = prefixRouter(t, &leavingCLI{goalBridgeCLI: f.cli, call: goalBridgeCall{tools.ToolSendFileToUser, sendFileArgs(t, "", f.outside)},
		asked: func() { cardID = waitForBrokerPending(t, f.harnessFixture).ID }})
	f.run(t, "brand:codex", "t1")
	_ = f.do(t, http.MethodPost, "/v1/harness/approvals/"+cardID, `{"decision":"once"}`)
	deadline := time.Now().Add(3 * time.Second)
	for len(f.broker.Pending()) > 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	events := f.log(t, f.session("brand:codex"))
	if sent := deliveriesOf(t, events); len(sent) != 0 || storedAttachments(t, f.store) != 0 {
		t.Fatalf("sent %+v, %d stored", sent, storedAttachments(t, f.store))
	}
	if n := countHarnessEvents(events, sessionlog.TurnCompleted); n != 1 {
		t.Fatalf("%d turn.completed", n)
	}
}

// A turn stopped at a delivery's card leaves no card behind, on both engines.
func TestInterruptAtASubagentFileCard(t *testing.T) {
	for _, agent := range []string{"coder", "brand:claude"} {
		t.Run(agent, func(t *testing.T) {
			f := newDeliveryFixture(t)
			call := goalBridgeCall{tools.ToolSendFileToUser, sendFileArgs(t, "", f.outside)}
			f.model.turns = []string{toolTurn(call.name, call.input)}
			f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{call}})
			done := f.attempt(t, f.command(t, agent, f.session(agent), "t1"), 1, 1)
			waitForBrokerPending(t, f.harnessFixture)
			if w := f.do(t, http.MethodPost, "/v1/harness/turns/t1/interrupt", ""); w.Code != http.StatusAccepted {
				t.Fatalf("interrupt %d %s", w.Code, w.Body.String())
			}
			<-done
			for _, p := range requestChatSubagents(t, f.handler, "/v1/chat/subagents?session_id=delivery-root").Subagents {
				if p.AgentID == agent && (p.AwaitingApproval || len(p.Approvals) != 0 || p.State == "working" || p.LastNotice != nil) {
					t.Fatalf("after the stop %+v", p)
				}
			}
			if len(f.broker.Pending()) != 0 || storedAttachments(t, f.store) != 0 {
				t.Fatalf("pending %+v, %d stored", f.broker.Pending(), storedAttachments(t, f.store))
			}
		})
	}
}

// RoomStatus, the chat's model's own look at its sub-agents, says nothing of
// what they sent the person.
func TestRoomStatusDoesNotTellOfDeliveries(t *testing.T) {
	f := newDeliveryFixture(t, toolTurn(tools.ToolNotifyUser, `{"message":"GIZLI-HABER"}`), finalTurn("tamam"),
		toolTurn("RoomStatus", `{}`), finalTurn("tamam"))
	sent := deliveriesOf(t, f.run(t, "coder", "t1"))
	if len(sent) != 1 {
		t.Fatalf("sent %+v", sent)
	}
	out := toolOutputs(t, f.run(t, "reader", "t2"))
	if len(out) != 1 || out[0].IsError || !strings.Contains(out[0].Output, "Coder") {
		t.Fatalf("RoomStatus %+v", out)
	}
	if strings.Contains(out[0].Output, "GIZLI-HABER") || strings.Contains(out[0].Output, sent[0].ID) || strings.Contains(out[0].Output, "last_notice") {
		t.Fatalf("RoomStatus %s", out[0].Output)
	}
}
