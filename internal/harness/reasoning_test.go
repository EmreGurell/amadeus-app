package harness

import (
	"context"
	"testing"

	"amadeus/internal/harness/tools"
)

// Reasoning an adapter asks to keep (ProviderResult.Reasoning, H3.1b) stays on
// its assistant message, on every later request and in the saved conversation.
func TestReasoningStaysWithItsMessage(t *testing.T) {
	reg := tools.NewRegistry()
	reg.Register(&echoTool{name: "echo", result: tools.Result{Output: "ok"}})
	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, Reasoning: "önce araç", ToolCalls: []ToolCall{{ID: "c1", Name: "echo", Input: []byte(`{}`)}}},
		{StopReason: StopEndTurn, Content: "bitti", Reasoning: "sonra cevap"},
	}}
	res, err := newLoop(t, p, reg).Run(context.Background(), RunRequest{Prompt: "koş"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.request(1).Messages[1].Reasoning; got != "önce araç" {
		t.Fatalf("second request carries %q", got)
	}
	data, err := MarshalMessages(res.Messages)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := UnmarshalMessages(data)
	if err != nil {
		t.Fatal(err)
	}
	if saved[1].Reasoning != "önce araç" || saved[3].Reasoning != "sonra cevap" {
		t.Fatalf("saved = %+v", saved)
	}
	// It is part of what the context measurement is about: the estimate, and
	// the fingerprint a measurement is trusted by.
	with, without := saved[3], saved[3]
	without.Reasoning = ""
	if estimateMessage(with, mediaCost{}) <= estimateMessage(without, mediaCost{}) {
		t.Error("reasoning is not estimated")
	}
	other := with
	other.Reasoning = "başka cevap"
	for _, m := range []Message{without, other} {
		if newFingerprint().advance([]Message{with}) == newFingerprint().advance([]Message{m}) {
			t.Errorf("same fingerprint with reasoning %q", m.Reasoning)
		}
	}
}

// The late window answer (H3.1b): asked per Run, under the explicit override,
// over the adapter's own table.
func TestContextWindowFunc(t *testing.T) {
	asked, answer := 0, 5_000
	late := WithContextWindowFunc(func() int { asked++; return answer })
	p := windowProvider{&scriptedProvider{}}
	l := newLoop(t, p, tools.NewRegistry(), late)
	if asked != 0 {
		t.Fatal("asked while the Loop was built")
	}
	if got := l.window(); got != 5_000 {
		t.Fatalf("window = %d", got)
	}
	answer = 0
	if got := l.window(); got != 9_000 {
		t.Fatalf("unknown late answer: window = %d, want the adapter's", got)
	}
	asked = 0
	if got := newLoop(t, p, tools.NewRegistry(), late, WithContextWindow(700)).window(); got != 700 || asked != 0 {
		t.Fatalf("override: window = %d after %d questions", got, asked)
	}
}

type windowProvider struct{ *scriptedProvider }

func (windowProvider) ContextWindow(string) int { return 9_000 }
