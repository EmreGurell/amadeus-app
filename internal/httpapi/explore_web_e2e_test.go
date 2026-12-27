package httpapi

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

// One call, end to end (H3.5a): the real Explore tool, the real dispatcher and
// queue, the real turn on a fake Claude CLI that hands its sources in through the
// bridge. No real model and no network.
func TestExploreWebEndToEndThroughTheQueue(t *testing.T) {
	f := newDeliveryFixture(t)
	t.Setenv("TMPDIR", t.TempDir())
	receiptDir := t.TempDir()
	writer := receipt.NewWriter(receiptDir)
	f.deps.Engine.Receipts = writer
	f.deps.Router = router.New(f.deps.Engine.Accounts, f.cli, writer, router.WithAgents(f.deps.Engine.Agents))
	f.deps.EnableExplore()
	f.deps.EnableExploreWeb()
	wd, err := tools.NewWorkdir(f.workDir)
	if err != nil {
		t.Fatal(err)
	}
	gate := f.deps.exploreGate()
	t.Cleanup(func() { gate.Shutdown(5 * time.Second) })
	tool := tools.NewExplore(tools.ExploreConfig{
		Store: f.rooms, Dispatcher: exploreDispatcher{events: f.deps.Events, deps: f.deps}, Control: f.deps,
		Accounts: f.deps.Engine.Accounts, Agents: f.deps.Engine.Agents, Gate: gate, Workdir: wd, Web: true,
		AgentID: "pilot", SessionID: f.chat, TurnID: "turn-main", MaxTurns: 10, MaxCostUSD: 5, IdleGrace: 20 * time.Second,
	})
	f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{{name: "ReturnResult", input: exploreWebResult}}, input: 120, output: 45})

	done := make(chan tools.Result, 1)
	go func() {
		done <- tool.Execute(context.Background(), json.RawMessage(`{"query":"when did go 1.24 ship","where":"web","depth":"quick"}`))
	}()
	// The queue's worker is not running in this fixture: take the queued turn and run it.
	ctx := context.Background()
	var cmd sessionlog.Command
	var session string
	deadline := time.Now().Add(15 * time.Second)
	for session == "" && time.Now().Before(deadline) {
		ps, _ := f.rooms.Participants(ctx, f.roomID)
		for _, p := range ps {
			if !tools.IsExploreWorker(f.deps.Engine.Agents, p.AgentID) {
				continue
			}
			if q, err := f.deps.Events.QueuedTurnCommands(ctx, p.SessionID); err == nil && len(q) == 1 {
				cmd, session = q[0].Command, p.SessionID
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if session == "" {
		t.Fatal("arama işçisinin turu kuyruğa alınmadı")
	}
	if !isExploreWebCommand(cmd) {
		t.Fatalf("kuyruktaki komut web işaretli değil: %s", cmd.Origin)
	}
	if err := <-f.attempt(t, cmd, 1, 1); err != nil {
		t.Fatal(err)
	}
	var res tools.Result
	select {
	case res = <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("Explore çağrısı dönmedi")
	}
	var out struct {
		Status  string `json:"status"`
		Where   string `json:"where"`
		Model   string `json:"model"`
		Sources []struct {
			URL string `json:"url"`
		} `json:"sources"`
		Dropped int `json:"dropped"`
	}
	if err := json.Unmarshal([]byte(res.Output), &out); err != nil || res.IsError {
		t.Fatalf("%v: %s", err, res.Output)
	}
	if out.Status != "ok" || out.Where != "web" || len(out.Sources) != 1 || out.Sources[0].URL != "https://go.dev/doc/go1.24" || out.Dropped != 0 || out.Model != "claude-haiku-5-5" {
		t.Fatalf("sonuç: %s", res.Output)
	}
	if len(res.Output) > 8<<10 {
		t.Fatalf("çıktı %d bayt", len(res.Output))
	}
	waited := make(chan struct{})
	go func() { gate.Wait(); close(waited) }()
	select {
	case <-waited:
	case <-time.After(20 * time.Second):
		t.Fatal("arka plan temizliği bitmedi")
	}
	// The directory the worker ran in was an empty one outside the project, and is gone.
	dirs := f.cli.runWorkDirs()
	if len(dirs) != 1 || dirs[0] == "" || strings.HasPrefix(dirs[0], f.workDir) {
		t.Fatalf("işçinin dizini: %v", dirs)
	}
	if _, err := os.Stat(dirs[0]); !os.IsNotExist(err) {
		t.Fatalf("geçici dizin silinmedi: %v", err)
	}
	// The worker is a hidden helper: its result does not wake the chat, and its
	// turn's usage is in the receipts like a project search's.
	if pend, _ := f.rooms.UncollectedResults(ctx); len(pend) != 0 {
		t.Fatalf("toplanmamış sonuç: %v", pend)
	}
	usage, err := writer.RoomUsage(f.roomID, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	// The fake CLI reports its tokens on the stream's done event, not in the
	// executor result the receipt line is built from: the receipt shows the turn,
	// the turn's own log shows its usage.
	if got := usage.BySession[session]; got.Turns != 1 {
		t.Fatalf("makbuzdaki tur sayısı: %+v", got)
	}
	events, err := f.deps.Events.After(ctx, session, 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	var tokens int
	for _, e := range events {
		if e.Type == sessionlog.TurnCompleted {
			var p struct {
				In  int `json:"input_tokens"`
				Out int `json:"output_tokens"`
			}
			if err := json.Unmarshal(e.Payload, &p); err != nil {
				t.Fatal(err)
			}
			tokens = p.In + p.Out
		}
	}
	if tokens != 165 || countHarnessEvents(events, sessionlog.TurnInterrupted) != 0 {
		t.Fatalf("işçi turunun kullanımı %d, tamamlanma olayları yanlış", tokens)
	}
}
