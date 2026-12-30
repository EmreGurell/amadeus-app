package harness

import (
	"context"
	"strings"
	"testing"

	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

func runEmpty(t *testing.T, turns []ProviderResult, opts ...Option) (RunResult, *scriptedProvider, map[string]string) {
	t.Helper()
	p := &scriptedProvider{turns: turns}
	l, err := New(p, tools.NewRegistry(), opts...)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	res, err := l.Run(context.Background(), RunRequest{SessionID: "s", Prompt: "selam"}, func(e router.StreamEvent) { seen[e.Type] += e.Message })
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := seen["done"]; !ok {
		t.Fatal("no done event")
	}
	return res, p, seen
}

func TestEmptyAnswerIsAskedOnceMore(t *testing.T) {
	empty := ProviderResult{StopReason: StopEndTurn, Content: " \n", InputTokens: 5}
	res, p, seen := runEmpty(t, []ProviderResult{empty, {StopReason: StopEndTurn, Content: "merhaba", InputTokens: 7}}, WithEmptyAnswerRetry())
	if p.calls != 2 || res.InputTokens != 12 {
		t.Fatalf("calls %d, input tokens %d", p.calls, res.InputTokens)
	}
	sent := p.request(1).Messages
	if last := sent[len(sent)-1]; last.Role != RoleUser || !strings.HasPrefix(last.Content, "selam") || !strings.Contains(last.Content, emptyAnswerNote) {
		t.Fatalf("second request ends with %+v", last)
	}
	if len(res.Messages) != 2 || res.Messages[0].Content != "selam" || res.Messages[1].Content != "merhaba" {
		t.Fatalf("stored conversation %+v", res.Messages)
	}
	if seen["provider_retry"] != emptyRetryTR || seen["notice"] != "" {
		t.Fatalf("events %v", seen)
	}
}

func TestEmptyAnswerTwiceIsSaid(t *testing.T) {
	empty := ProviderResult{StopReason: StopEndTurn}
	_, p, seen := runEmpty(t, []ProviderResult{empty, empty, empty}, WithEmptyAnswerRetry())
	if p.calls != 2 || seen["notice"] != emptyAnswerTR {
		t.Fatalf("calls %d, events %v", p.calls, seen)
	}
}

func TestEmptyAnswerAtTheLengthLimitIsNotAskedAgain(t *testing.T) {
	_, p, seen := runEmpty(t, []ProviderResult{{StopReason: StopMaxTokens}}, WithEmptyAnswerRetry())
	if p.calls != 1 || seen["notice"] != emptyCutTR {
		t.Fatalf("calls %d, events %v", p.calls, seen)
	}
}

func TestEmptyAnswerWithoutTheOptionEndsAsBefore(t *testing.T) {
	_, p, seen := runEmpty(t, []ProviderResult{{StopReason: StopEndTurn}})
	if p.calls != 1 || seen["notice"] != "" || seen["provider_retry"] != "" {
		t.Fatalf("calls %d, events %v", p.calls, seen)
	}
}
