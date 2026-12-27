package engine

import (
	"context"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
)

// The browser's card waits for a person in full_auto too, before and after the
// mode is set again while it is open.
func TestBrowserCardWaitsInFullAuto(t *testing.T) {
	broker := approval.NewBroker()
	gate := approval.NewGate(broker)
	if err := gate.SetMode(agents.ApprovalModeFullAuto); err != nil {
		t.Fatal(err)
	}
	defer broker.AttachChatGate("s", gate)()
	confirm := browserCard(Bridge{Gate: gate}, Request{SessionID: "s", UnsandboxCard: true})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	said := make(chan bool, 1)
	go func() {
		ok, _ := confirm(ctx, tools.Call{ID: "c", Name: tools.ToolBrowser}, "Site: a.com")
		said <- ok
	}()
	for end := time.Now().Add(5 * time.Second); len(broker.Pending()) == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("no card")
		}
	}
	if _, err := broker.SetChatMode("s", agents.ApprovalModeFullAuto); err != nil {
		t.Fatal(err)
	}
	select {
	case ok := <-said:
		t.Fatal("answered by nobody:", ok)
	case <-time.After(200 * time.Millisecond):
	}
	cancel()
	if <-said {
		t.Fatal("allowed when the turn ended")
	}
}
