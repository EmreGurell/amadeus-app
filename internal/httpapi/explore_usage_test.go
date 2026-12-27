package httpapi

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
	"amadeus/internal/receipt"
)

// H6.3a fix round 3 (G1), end to end with a fake provider: the real Explore tool,
// the real queue worker and the real stop control. A successful search used to be
// cut off the moment its result came in, so the worker's turn was recorded as
// cancelled with no tokens. Now the turn ends by itself.

const exploreOKResult = `{"summary":"found it","findings":[],"not_found":["nothing else"],"searched":"read a.go"}`

func TestExploreSuccessfulSearchRecordsTheWorkersTurnAsASuccessWithUsage(t *testing.T) {
	// Either local account may be the one the search picks: both answer alike.
	script := func(idx int, req fakeOllamaRequest) string {
		if role, _ := lastMessage(req); role == "tool" {
			return finalTurn("tamam, sonucu verdim")
		}
		return toolTurn("ReturnResult", exploreOKResult)
	}
	parent, child := &scriptedOllama{respond: script}, &scriptedOllama{respond: script}
	f, _ := startResultFixture(t, parent, child)
	f.deps.EnableExplore()
	dir := t.TempDir()
	f.deps.Engine.Receipts = receipt.NewWriter(dir)
	wd, err := tools.NewWorkdir(f.workDir)
	if err != nil {
		t.Fatal(err)
	}
	gate := f.deps.exploreGate()
	t.Cleanup(func() { gate.Shutdown(5 * time.Second) })
	tool := tools.NewExplore(tools.ExploreConfig{
		Store: f.deps.Engine.Room, Dispatcher: exploreDispatcher{events: f.deps.Events, deps: f.deps}, Control: f.deps,
		Accounts: f.deps.Engine.Accounts, Agents: f.deps.Engine.Agents, Gate: gate, Workdir: wd,
		AgentID: "pilot", SessionID: "s-pilot", TurnID: "turn-main", MaxTurns: 10, MaxCostUSD: 5,
		IdleGrace: 20 * time.Second,
	})

	started := time.Now()
	res := tool.Execute(context.Background(), json.RawMessage(`{"query":"where is a.go","depth":"quick"}`))
	var out tools.ExploreOutput
	if err := json.Unmarshal([]byte(res.Output), &out); err != nil || out.Status != tools.ExploreStatusOK {
		t.Fatalf("%v: %s", err, res.Output)
	}
	if took := time.Since(started); took > 15*time.Second {
		t.Fatalf("call took %v", took)
	}
	if gate.Running("s-pilot") != 0 {
		t.Fatal("the place was not freed")
	}
	// The cleanup waits for the worker's own turn to end, then seats it out.
	waited := make(chan struct{})
	go func() { gate.Wait(); close(waited) }()
	select {
	case <-waited:
	case <-time.After(20 * time.Second):
		t.Fatal("background cleanup never finished")
	}

	roomID := mustRoomID(t, f)
	participants, err := f.deps.Engine.Room.Participants(context.Background(), roomID)
	if err != nil {
		t.Fatal(err)
	}
	var session string
	for _, p := range participants {
		if tools.IsExploreWorker(f.deps.Engine.Agents, p.AgentID) {
			session = p.SessionID
			if p.LeftAt == nil {
				t.Fatalf("the worker was not seated out: %+v", p)
			}
		}
	}
	if session == "" {
		t.Fatal("no worker in the room")
	}

	// The turn's log ends in a completion, never in a stop.
	events, err := f.deps.Events.After(context.Background(), session, 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	if countHarnessEvents(events, sessionlog.TurnCompleted) != 1 || countHarnessEvents(events, sessionlog.TurnInterrupted) != 0 {
		t.Fatalf("worker turn events: completed=%d interrupted=%d", countHarnessEvents(events, sessionlog.TurnCompleted), countHarnessEvents(events, sessionlog.TurnInterrupted))
	}

	// The receipt line of the turn is a success with its usage.
	var turnLines int
	for _, line := range rawReceipts(t, dir) {
		var rec receipt.Receipt
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatal(err)
		}
		if rec.SessionID != session || rec.Result == receipt.ResultToolCall {
			continue
		}
		turnLines++
		if rec.Result != receipt.ResultSuccess || rec.ErrorMessage != "" {
			t.Fatalf("worker turn receipt: %s", line)
		}
		if rec.RoomID != roomID || rec.Origin != receipt.OriginSubagent {
			t.Fatalf("worker turn receipt link: %s", line)
		}
	}
	if turnLines != 1 {
		t.Fatalf("worker turn receipt lines: %d", turnLines)
	}

	// What GET /v1/chat/subagents sums (RoomUsage) holds the worker's spend.
	usage, err := f.deps.Engine.Receipts.RoomUsage(roomID, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	got := usage.BySession[session]
	if got.Turns != 1 || got.InputTokens == 0 || got.OutputTokens == 0 || usage.Total.InputTokens == 0 || usage.Total.OutputTokens == 0 {
		t.Fatalf("usage = %+v (total %+v)", got, usage.Total)
	}
	// And the result is still not a wake-up for the chat.
	if pend, _ := f.deps.Engine.Room.UncollectedResults(context.Background()); len(pend) != 0 {
		t.Fatalf("uncollected results: %v", pend)
	}
	_ = room.ResultOK
}

// A worker that never ends its turn is stopped after the grace, with Explore's
// own reason, and the search's answer was not held up for it.
func TestExploreWorkerThatKeepsRunningIsStoppedWithExploresReason(t *testing.T) {
	release := make(chan struct{})
	script := func(idx int, req fakeOllamaRequest) string {
		if role, _ := lastMessage(req); role == "tool" {
			<-release // the model keeps "thinking" after handing the result in
			return finalTurn("geç")
		}
		return toolTurn("ReturnResult", exploreOKResult)
	}
	parent, child := &scriptedOllama{respond: script}, &scriptedOllama{respond: script}
	f, _ := startResultFixture(t, parent, child)
	// Registered after the fixture's own cleanups, so it runs before them: the
	// provider's handler must be free before its server closes.
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	f.deps.EnableExplore()
	wd, err := tools.NewWorkdir(f.workDir)
	if err != nil {
		t.Fatal(err)
	}
	gate := f.deps.exploreGate()
	t.Cleanup(func() { gate.Shutdown(5 * time.Second) })
	tool := tools.NewExplore(tools.ExploreConfig{
		Store: f.deps.Engine.Room, Dispatcher: exploreDispatcher{events: f.deps.Events, deps: f.deps}, Control: f.deps,
		Accounts: f.deps.Engine.Accounts, Agents: f.deps.Engine.Agents, Gate: gate, Workdir: wd,
		AgentID: "pilot", SessionID: "s-pilot", TurnID: "turn-main", MaxTurns: 10, MaxCostUSD: 5,
		IdleGrace: 600 * time.Millisecond,
	})
	res := tool.Execute(context.Background(), json.RawMessage(`{"query":"q","depth":"quick"}`))
	var out tools.ExploreOutput
	if err := json.Unmarshal([]byte(res.Output), &out); err != nil || out.Status != tools.ExploreStatusOK {
		t.Fatalf("%v: %s", err, res.Output)
	}
	waited := make(chan struct{})
	go func() { gate.Wait(); close(waited) }()
	select {
	case <-waited:
	case <-time.After(20 * time.Second):
		t.Fatal("background cleanup never finished")
	}
	roomID := mustRoomID(t, f)
	participants, _ := f.deps.Engine.Room.Participants(context.Background(), roomID)
	var session string
	for _, p := range participants {
		if tools.IsExploreWorker(f.deps.Engine.Agents, p.AgentID) {
			session = p.SessionID
		}
	}
	events, err := f.deps.Events.After(context.Background(), session, 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	var messages []string
	for _, e := range events {
		if e.Type == sessionlog.TurnInterrupted {
			var p struct {
				Message string `json:"message"`
			}
			_ = json.Unmarshal(e.Payload, &p)
			messages = append(messages, p.Message)
		}
	}
	if len(messages) != 1 || messages[0] == "tur kullanıcı tarafından durduruldu" || messages[0] == "" {
		t.Fatalf("interrupt messages = %q", messages)
	}
}
