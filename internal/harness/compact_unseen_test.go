package harness

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"amadeus/internal/router"
)

// Tests for the two rules about tool results the model has not been shown yet
// (found in the H2.7a review): pruning never replaces them with a placeholder,
// and when they are what does not fit they are cut down in the middle.
//
// The bug they pin: compaction runs right before the request that would show
// the newest results. Pruning counted from the newest result backwards, so a
// result larger than the keep budget was replaced by "call the tool again"
// before the model ever saw it - and the model called again, every turn.

func lastToolMessage(msgs []Message) (Message, bool) {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == RoleTool {
			return msgs[i], true
		}
	}
	return Message{}, false
}

func TestPruneLeavesUnseenResultsAlone(t *testing.T) {
	big := strings.Repeat("x", 9000)
	msgs := []Message{
		{Role: RoleUser, Content: "oku"},
		{Role: RoleAssistant, ToolCalls: []ToolCall{toolCall("c1", "Read", `{}`)}},
		{Role: RoleTool, ToolCallID: "c1", ToolName: "Read", Content: big},
		{Role: RoleAssistant, ToolCalls: []ToolCall{toolCall("c2", "Read", `{}`), toolCall("c3", "Read", `{}`)}},
		{Role: RoleTool, ToolCallID: "c2", ToolName: "Read", Content: big},
		{Role: RoleTool, ToolCallID: "c3", ToolName: "Read", Content: big},
	}
	for _, tc := range []struct {
		name string
		msgs []Message
	}{
		{"ends with the results", msgs},
		// A run that failed after its tools ran, then a new prompt: the
		// results are still unseen.
		{"a user message after them", append(append([]Message(nil), msgs...), Message{Role: RoleUser, Content: "devam"})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// keep 0 is the harshest pruning there is.
			out, changed := pruneToolResults(tc.msgs, 0, 0, mediaCost{})
			if !changed {
				t.Fatal("the seen result should have been pruned")
			}
			if !strings.HasPrefix(out[2].Content, prunedToolResultPrefix) {
				t.Errorf("seen result not pruned: %.60q", out[2].Content)
			}
			for _, i := range []int{4, 5} {
				if out[i].Content != big {
					t.Errorf("unseen result %d was changed: %.60q", i, out[i].Content)
				}
			}
		})
	}

	// Once the model has answered, the same results are ordinary old results.
	seen := append(append([]Message(nil), msgs...), Message{Role: RoleAssistant, Content: "tamam"})
	out, _ := pruneToolResults(seen, 0, 0, mediaCost{})
	for _, i := range []int{2, 4, 5} {
		if !strings.HasPrefix(out[i].Content, prunedToolResultPrefix) {
			t.Errorf("result %d not pruned after the model saw it", i)
		}
	}
}

func TestTrimUnseenResults(t *testing.T) {
	// Multi-byte text: a cut in the middle of a rune would be invalid UTF-8.
	big := "BAŞ" + strings.Repeat("ığüşöç", 5000) + "SON"
	short := strings.Repeat("k", 300)
	msgs := []Message{
		{Role: RoleUser, Content: "oku"},
		{Role: RoleAssistant, ToolCalls: []ToolCall{toolCall("c1", "Read", `{}`)}},
		{Role: RoleTool, ToolCallID: "c1", ToolName: "Read", Content: big},
		{Role: RoleAssistant, ToolCalls: []ToolCall{toolCall("c2", "Read", `{}`), toolCall("c3", "Read", `{}`), toolCall("c4", "Read", `{}`)}},
		{Role: RoleTool, ToolCallID: "c2", ToolName: "Read", Content: big},
		{Role: RoleTool, ToolCallID: "c3", ToolName: "Read", Content: short},
		{Role: RoleTool, ToolCallID: "c4", ToolName: "Read", Content: big},
	}
	const prefix, goal = 500, 30_000
	out, changed := trimUnseenResults(msgs, prefix, goal, compactTrimMinBytes, mediaCost{})
	if !changed {
		t.Fatal("nothing trimmed")
	}
	if msgs[4].Content != big {
		t.Fatal("the input was modified")
	}
	if out[2].Content != big || out[5].Content != short {
		t.Error("a seen or a short result was changed")
	}
	for _, i := range []int{4, 6} {
		c := out[i].Content
		if !utf8.ValidString(c) {
			t.Errorf("result %d is not valid UTF-8", i)
		}
		if !strings.HasPrefix(c, "BAŞ") || !strings.HasSuffix(c, "SON") || !strings.Contains(c, trimmedToolResultMark) {
			t.Errorf("result %d lost its start, end or note: %.40q … %.40q", i, c, c[len(c)-40:])
		}
		if !strings.Contains(c, fmt.Sprintf("özgün %d bayt", len(big))) {
			t.Errorf("result %d does not name its original size", i)
		}
	}
	if len(out[4].Content) != len(out[6].Content) {
		t.Errorf("unequal shares: %d and %d", len(out[4].Content), len(out[6].Content))
	}
	// The goal is met up to the two notes (a few hundred bytes).
	if got := prefix + estimateMessages(out, mediaCost{}); got > goal+200 {
		t.Errorf("after trimming: %d tokens, goal %d", got, goal)
	}
	// Trimming what is already trimmed to the same goal changes nothing.
	if _, again := trimUnseenResults(out, prefix, goal, compactTrimMinBytes, mediaCost{}); again {
		t.Error("second trim changed the conversation again")
	}

	// A goal nothing can meet still leaves the floor, never an empty result.
	floor, _ := trimUnseenResults(msgs, prefix, 0, compactTrimMinBytes, mediaCost{})
	for _, i := range []int{4, 6} {
		if n := len(floor[i].Content); n < compactTrimMinBytes || n > compactTrimMinBytes+compactTrimSlackBytes {
			t.Errorf("result %d cut to %d bytes, floor is %d", i, n, compactTrimMinBytes)
		}
	}
	// Every long result has been seen (the conversation ends with the
	// assistant): nothing to do.
	if _, changed := trimUnseenResults(msgs[:4], prefix, 0, compactTrimMinBytes, mediaCost{}); changed {
		t.Error("trimmed a result the model has already seen")
	}
}

// The review's scenario: one Read returns more than the whole window. The
// model must be shown that result - cut down, with its start and end - on the
// very next request, and the run must go on; the tool is not called again.
func TestCompactShowsTheModelAnOversizedNewResult(t *testing.T) {
	reg, bt := bigRegistry(90_000, false) // ~30 000 estimated tokens
	p := &ctxProvider{window: 20_000, limit: 20_000, turn: func(n int, _ ProviderRequest) (ProviderResult, error) {
		if n == 0 {
			return ProviderResult{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("c1", "Read", `{}`)}}, nil
		}
		return ProviderResult{StopReason: StopEndTurn, Content: "okudum"}, nil
	}}
	l := newLoop(t, p, reg, WithMaxTokens(1000))
	var events []router.StreamEvent
	res, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "dosyayı oku"}, collect(&events))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if bt.count() != 1 {
		t.Fatalf("Read ran %d times, want 1", bt.count())
	}
	reqs, kinds := p.snapshot()
	var normal []ProviderRequest
	for i, k := range kinds {
		switch k {
		case "normal":
			normal = append(normal, reqs[i])
		case "overflow:normal":
			t.Fatalf("a request overflowed: %v", kinds)
		}
	}
	if len(normal) != 2 {
		t.Fatalf("normal requests: %d (%v), want 2", len(normal), kinds)
	}
	shown, ok := lastToolMessage(normal[1].Messages)
	if !ok {
		t.Fatal("second request carries no tool result")
	}
	if strings.HasPrefix(shown.Content, prunedToolResultPrefix) {
		t.Fatalf("the model was shown a placeholder instead of the result: %.80q", shown.Content)
	}
	if !strings.HasPrefix(shown.Content, "çç") || !strings.HasSuffix(shown.Content, "çç") ||
		!strings.Contains(shown.Content, trimmedToolResultMark) || !utf8.ValidString(shown.Content) {
		t.Fatalf("result not trimmed as expected: %.60q", shown.Content)
	}
	if shown.ToolCallID != "c1" {
		t.Fatalf("tool result lost its call id: %q", shown.ToolCallID)
	}
	if countType(events, "compact") != 1 {
		t.Fatalf("events: %v", eventTypesOf(events))
	}
	if err := validConversation(res.Messages, false); err != nil {
		t.Fatal(err)
	}
}

// Many results in a small window: the first pass (2 000 bytes each) does not
// fit, the harsher one does. The run goes on with every result shown in part,
// and the session's next run works too - it is not left holding a
// conversation no request can carry.
func TestCompactManyUnseenResultsInASmallWindow(t *testing.T) {
	reg, bt := bigRegistry(30_000, true)
	const calls = 14
	p := &ctxProvider{window: 8000, limit: 8000, turn: func(n int, _ ProviderRequest) (ProviderResult, error) {
		if n == 0 {
			var tc []ToolCall
			for j := 0; j < calls; j++ {
				tc = append(tc, toolCall(fmt.Sprintf("c%d", j), "Read", `{}`))
			}
			return ProviderResult{StopReason: StopToolUse, ToolCalls: tc}, nil
		}
		return ProviderResult{StopReason: StopEndTurn, Content: "bitti"}, nil
	}}
	l := newLoop(t, p, reg, WithMaxTokens(1000))
	res, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "hepsini oku"}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if bt.count() != calls {
		t.Fatalf("Read ran %d times, want %d", bt.count(), calls)
	}
	shown := 0
	for _, m := range res.Messages {
		if m.Role != RoleTool {
			continue
		}
		if strings.HasPrefix(m.Content, prunedToolResultPrefix) || !strings.HasPrefix(m.Content, "çç") || !strings.Contains(m.Content, trimmedToolResultMark) {
			t.Fatalf("result %s not shown in part: %.60q", m.ToolCallID, m.Content)
		}
		shown++
	}
	if shown != calls {
		t.Fatalf("%d results in the conversation, want %d", shown, calls)
	}
	_, kinds := p.snapshot()
	for _, k := range kinds {
		if k == "overflow:normal" {
			t.Fatalf("a request overflowed: %v", kinds)
		}
	}
	if err := validConversation(res.Messages, false); err != nil {
		t.Fatal(err)
	}
	res2, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "devam", Messages: res.Messages}, nil)
	if err != nil || res2.StopReason != StopEndTurn {
		t.Fatalf("second run: err %v, stop %q", err, res2.StopReason)
	}
}

// A long command output names its spill file between its head and tail -
// exactly the part a trim removes. The line must survive: the file is how the
// model gets the rest without running the command again.
func TestTrimKeepsTheSpillFileLine(t *testing.T) {
	marker := "[... 900 satır (40 000 karakter) atlandı; tam çıktı: /tmp/spill/bash-1.log — Read ile offset/limit vererek oku]"
	s := strings.Repeat("baş satırı\n", 700) + marker + "\n" + strings.Repeat("son satırı\n", 700)
	out, ok := trimMiddle(s, 4000)
	if !ok || len(out) >= len(s) {
		t.Fatalf("not trimmed: %d -> %d", len(s), len(out))
	}
	if !strings.Contains(out, marker) || !strings.Contains(out, trimmedToolResultMark) {
		t.Fatalf("spill line or note missing:\n%s", out[2000:])
	}
	if strings.Contains(out, "yeniden çağır") {
		t.Fatal("the note tells the model to call the tool again")
	}
	for _, limit := range []int{-5, 0, len(s), len(s) + 10} {
		if got, ok := trimMiddle(s, limit); ok || got != s {
			t.Errorf("limit %d: trimmed", limit)
		}
	}
}

// When even the harsher floor of every unseen result does not fit, the run
// stops with context_full after the one request that asked for the tools: no
// placeholder loop, no further model request, and the reason says what did
// not fit.
func TestCompactStopsWhenUnseenResultsCannotFit(t *testing.T) {
	reg, bt := bigRegistry(30_000, true)
	const calls = 80 // 80 x the 256 byte floor and its note is more than this window's threshold
	p := &ctxProvider{window: 8000, limit: 8000, turn: func(n int, _ ProviderRequest) (ProviderResult, error) {
		if n == 0 {
			var tc []ToolCall
			for j := 0; j < calls; j++ {
				tc = append(tc, toolCall(fmt.Sprintf("c%d", j), "Read", `{}`))
			}
			return ProviderResult{StopReason: StopToolUse, ToolCalls: tc}, nil
		}
		return ProviderResult{StopReason: StopEndTurn, Content: "bitti"}, nil
	}}
	l := newLoop(t, p, reg, WithMaxTokens(1000))
	var events []router.StreamEvent
	res, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "hepsini oku"}, collect(&events))
	if !errors.Is(err, ErrContextFull) || res.StopReason != StopContextFull {
		t.Fatalf("err = %v, stop = %q", err, res.StopReason)
	}
	if !strings.Contains(err.Error(), "henüz görmediği araç sonuçları") {
		t.Fatalf("reason does not name the unseen results: %v", err)
	}
	if bt.count() != calls {
		t.Fatalf("Read ran %d times, want %d", bt.count(), calls)
	}
	_, kinds := p.snapshot()
	normal := 0
	for _, k := range kinds {
		if k == "normal" {
			normal++
		}
	}
	if normal != 1 {
		t.Fatalf("normal requests: %d (%v), want 1", normal, kinds)
	}
	if containsPlaceholder(res.Messages) {
		t.Fatal("an unseen result was replaced by a placeholder")
	}
	if err := validConversation(res.Messages, false); err != nil {
		t.Fatal(err)
	}
	if countType(events, "error") != 1 {
		t.Fatalf("events: %v", eventTypesOf(events))
	}
}
