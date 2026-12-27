package harness

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"amadeus/internal/harness/tools"
)

// chatConversation is a plain chat without tools: n exchanges of a user
// message and an answer.
func chatConversation(n, userBytes, answerBytes int) []Message {
	var msgs []Message
	for i := 0; i < n; i++ {
		msgs = append(msgs,
			Message{Role: RoleUser, Content: fmt.Sprintf("soru %d: %s", i, strings.Repeat("s", userBytes))},
			Message{Role: RoleAssistant, Content: fmt.Sprintf("yanıt %d: %s", i, strings.Repeat("y", answerBytes))},
		)
	}
	return msgs
}

// H3.6c: with a large known window a manual compaction of a medium chat
// really shortens it. The window's tail share alone holds the whole chat, so
// before the change the cut fell on its first message and the summary
// replaced nothing worth having ("özet konuşmadan kısa değil").
func TestManualCompactShortensAMediumChatInALargeWindow(t *testing.T) {
	p := &ctxProvider{window: 200_000}
	l := newLoop(t, p, tools.NewRegistry())
	stored := chatConversation(10, 600, 1500)
	res, err := l.Compact(context.Background(), CompactRequest{SessionID: "s1", Messages: stored}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Compacted || res.Stage != "summary" {
		t.Fatalf("not compacted: %+v", res.Note)
	}
	if !res.Messages[0].Summary || !strings.HasPrefix(res.Messages[0].Content, compactSummaryHeader) {
		t.Fatalf("first message is not the summary: %+v", res.Messages[0])
	}
	if len(res.Messages) >= len(stored)/2 {
		t.Fatalf("kept %d of %d messages", len(res.Messages), len(stored))
	}
	mc := l.newContextState("s1", stored).media
	if after, before := estimateRequestMessages(res.Messages, mc), estimateRequestMessages(stored, mc); after*2 > before {
		t.Fatalf("estimate %d → %d: not really shorter", before, after)
	}
	// The newest exchange stays verbatim.
	last := res.Messages[len(res.Messages)-1]
	if last.Content != stored[len(stored)-1].Content {
		t.Fatalf("tail lost its last message: %q", last.Content)
	}
	if err := validConversation(res.Messages, false); err != nil {
		t.Fatal(err)
	}
}

// The tail budget of automatic compaction is the window's share alone, as
// before H3.6c; only a manual one is bounded by the conversation too.
func TestCompactTailBudgetOnlyManualFollowsTheConversation(t *testing.T) {
	l := newLoop(t, &ctxProvider{}, tools.NewRegistry())
	stored := chatConversation(10, 600, 1500)
	var mc mediaCost
	size := estimateRequestMessages(stored, mc)
	for _, window := range []int{0, 32_000, 200_000} {
		for _, reactive := range []bool{false, true} {
			p := l.plan(window, size+500, reactive)
			if got := compactTailBudget(p, stored, false, mc); got != p.tail {
				t.Fatalf("window %d reactive %v: auto tail %d, plan %d", window, reactive, got, p.tail)
			}
			if got, want := compactTailBudget(p, stored, true, mc), min(p.tail, size*compactManualTailPercent/100); got != want {
				t.Fatalf("window %d reactive %v: manual tail %d, want %d", window, reactive, got, want)
			}
		}
	}
	// The window's share is the same as it was: 20 % of the usable window.
	if p := l.plan(200_000, 1, false); p.tail != (200_000-compactDefaultOutputReserve)*compactTailPercent/100 {
		t.Fatalf("plan tail = %d", p.tail)
	}
}
