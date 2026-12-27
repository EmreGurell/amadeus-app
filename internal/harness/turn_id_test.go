package harness

import (
	"context"
	"reflect"
	"testing"

	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

// N39: every message a Run adds carries the RunRequest's TurnID - prompt,
// assistant, tool result and a mid-turn message - while the messages it was
// handed keep theirs. Without a TurnID nothing is stamped.
func TestRunStampsTheMessagesItAddsWithTheTurnID(t *testing.T) {
	for _, turnID := range []string{"turn-2", ""} {
		reg := tools.NewRegistry()
		hold := newHoldTool("Bash")
		reg.Register(hold)
		p := &scriptedProvider{turns: []ProviderResult{
			{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("c1", "Bash", `{"cmd":"x"}`)}},
			{StopReason: StopEndTurn, Content: "tamam"},
		}}
		box := &inbox{}
		l := newLoop(t, p, reg)
		prior := []Message{
			{Role: RoleUser, Content: "eski", TurnID: "turn-1"},
			{Role: RoleAssistant, Content: "eski cevap"},
		}
		done := make(chan struct{})
		var res RunResult
		var err error
		go func() {
			defer close(done)
			res, err = l.Run(context.Background(), RunRequest{
				SessionID: "s1", Prompt: "yeni", Messages: prior, PendingInput: box.source, TurnID: turnID,
			}, nil)
		}()
		<-hold.started
		box.push("bir de bu")
		close(hold.release)
		<-done
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if len(res.Messages) != 7 {
			t.Fatalf("messages = %+v", res.Messages)
		}
		if res.Messages[0].TurnID != "turn-1" || res.Messages[1].TurnID != "" {
			t.Fatalf("prior messages changed: %+v", res.Messages[:2])
		}
		for _, m := range res.Messages[2:] {
			if m.TurnID != turnID {
				t.Fatalf("turn %q: %s message stamped %q: %+v", turnID, m.Role, m.TurnID, res.Messages)
			}
		}
		if !HasTurn(res.Messages, "turn-1") || HasTurn(res.Messages, "") || HasTurn(res.Messages, "turn-3") {
			t.Fatal("HasTurn")
		}
	}
}

// N39: a marked Run that stops at the turn limit leaves the error it reported
// on its last message, where a retry that finds the turn saved can read it.
// A Run that ends normally, or an unmarked one, leaves no such mark.
func TestTurnLimitStopIsMarkedOnTheTurnsLastMessage(t *testing.T) {
	for _, turnID := range []string{"turn-1", ""} {
		reg := tools.NewRegistry()
		reg.Register(&echoTool{name: "Read"})
		p := &scriptedProvider{turns: []ProviderResult{
			{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("c1", "Read", `{}`)}},
		}}
		l := newLoop(t, p, reg, WithMaxTurns(1))
		var last string
		res, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "döngü", TurnID: turnID},
			func(e router.StreamEvent) {
				if e.Type == "error" {
					last = e.Message
				}
			})
		if err != nil || res.StopReason != "max_turns" || last == "" {
			t.Fatalf("Run = %+v, %v (error event %q)", res, err, last)
		}
		want := last
		if turnID == "" {
			want = ""
		}
		for i, m := range res.Messages {
			var stop string
			if m.TurnEnd != nil {
				stop = m.TurnEnd.Stop
			}
			if (i == len(res.Messages)-1 && stop != want) || (i < len(res.Messages)-1 && m.TurnEnd != nil) {
				t.Fatalf("turn %q: message %d TurnEnd = %+v: %+v", turnID, i, m.TurnEnd, res.Messages)
			}
		}
		end := TurnEndOf(res.Messages, turnID)
		if (turnID == "") != (end == nil) || (end != nil && (end.Stop != want || end.InputTokens != 0 || end.OutputTokens != 0)) {
			t.Fatalf("TurnEndOf = %+v, want stop %q", end, want)
		}
	}
}

// N39: a marked Run that ends normally leaves its done event on its last
// message, exactly: DoneEvent gives back the event the Run emitted. Earlier
// messages and an unmarked Run carry nothing.
func TestNormalEndIsMarkedWithItsDoneEvent(t *testing.T) {
	cost := 0.25
	for _, turnID := range []string{"turn-2", ""} {
		reg := tools.NewRegistry()
		reg.Register(&echoTool{name: "Read"})
		p := &scriptedProvider{turns: []ProviderResult{
			{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("c1", "Read", `{}`)}, InputTokens: 10, OutputTokens: 2, CacheReadInputTokens: 3, CostUSD: &cost},
			{StopReason: StopEndTurn, Content: "tamam", InputTokens: 20, OutputTokens: 4, CacheCreationInputTokens: 5, CostUSD: &cost},
		}}
		var done []router.StreamEvent
		res, err := newLoop(t, p, reg).Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "selam", TurnID: turnID},
			func(e router.StreamEvent) {
				if e.Type == "done" {
					done = append(done, e)
				}
			})
		if err != nil || len(done) != 1 || done[0].CostUSD == nil || done[0].InputTokens != 30 {
			t.Fatalf("Run = %+v, %v, done %+v", res, err, done)
		}
		for i, m := range res.Messages[:len(res.Messages)-1] {
			if m.TurnEnd != nil {
				t.Fatalf("message %d marked: %+v", i, m.TurnEnd)
			}
		}
		end := TurnEndOf(res.Messages, turnID)
		if turnID == "" {
			if end != nil || res.Messages[len(res.Messages)-1].TurnEnd != nil {
				t.Fatalf("unmarked Run marked: %+v", res.Messages)
			}
			continue
		}
		if end == nil || end.Stop != "" {
			t.Fatalf("TurnEndOf = %+v", end)
		}
		if got := end.DoneEvent(); !reflect.DeepEqual(got, done[0]) {
			t.Fatalf("DoneEvent = %+v, want %+v", got, done[0])
		}
		// The cost the gateway charges an uninterrupted turn is the Run's.
		if res.CostUSD == nil || end.CostUSD == nil || *end.CostUSD != *res.CostUSD {
			t.Fatalf("end cost %v, result cost %v", end.CostUSD, res.CostUSD)
		}
	}
}
