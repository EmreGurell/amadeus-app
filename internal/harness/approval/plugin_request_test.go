package approval

import (
	"context"
	"errors"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

func pluginRequest(id string) Request {
	return Request{ID: id, SessionID: "sess-1", Tool: ToolRequestPluginInstall, CallID: "toolu_" + id}
}

func askPluginAsync(b *Broker, ctx context.Context, req Request) chan questionResult {
	out := make(chan questionResult, 1)
	go func() {
		reply, err := b.AskPluginInstall(ctx, req)
		out <- questionResult{reply, err}
	}()
	return out
}

// H8.2-4: a plugin install card is answered (installed or dismissed), never
// decided, and the wrong kind of answer leaves it waiting.
func TestPluginInstallCardIsAnsweredNotDecided(t *testing.T) {
	b := NewBroker()
	res := askPluginAsync(b, context.Background(), pluginRequest("ap-p"))
	waitForPending(t, b, 1)
	if !IsPluginInstall(pluginRequest("x")) || IsQuestion(pluginRequest("x")) || !IsAnswerable(pluginRequest("x")) {
		t.Fatal("kind predicates")
	}
	for _, d := range []Decision{DecisionOnce, DecisionSession, DecisionAlways, DecisionDeny} {
		if err := b.Decide("ap-p", d); !errors.Is(err, ErrQuestionNeedsAnswer) {
			t.Fatalf("Decide(%q) = %v", d, err)
		}
	}
	if err := b.Answer("ap-p", QuestionReply{Answers: map[string]any{"q": "a"}}); !errors.Is(err, ErrWrongAnswerKind) {
		t.Fatalf("answers on a plugin card = %v", err)
	}
	if err := b.Answer("ap-p", QuestionReply{Installed: &tools.PluginInstalled{Name: "n"}, Dismissed: true}); !errors.Is(err, ErrWrongAnswerKind) {
		t.Fatalf("installed and dismissed = %v", err)
	}
	waitForPending(t, b, 1)
	want := &tools.PluginInstalled{Name: "Tools", Skills: []string{"pdf"}}
	if err := b.Answer("ap-p", QuestionReply{Installed: want}); err != nil {
		t.Fatal(err)
	}
	got := <-res
	if got.err != nil || got.reply.Installed != want || got.reply.Dismissed {
		t.Fatalf("AskPluginInstall = %+v", got)
	}
	if err := b.Answer("ap-p", QuestionReply{Dismissed: true}); !errors.Is(err, ErrUnknownApproval) {
		t.Fatalf("second Answer = %v", err)
	}
	if len(b.questionReplies) != 0 {
		t.Fatalf("reply left behind: %v", b.questionReplies)
	}
}

func TestPluginInstallCardDismissedAndCrossKinds(t *testing.T) {
	b := NewBroker()
	p := askPluginAsync(b, context.Background(), pluginRequest("ap-p"))
	q := askQuestionAsync(b, context.Background(), questionRequest("ap-q"))
	waitForPending(t, b, 2)
	// An install addressed to a question is refused as well.
	if err := b.Answer("ap-q", QuestionReply{Installed: &tools.PluginInstalled{}}); !errors.Is(err, ErrWrongAnswerKind) {
		t.Fatalf("installed on a question = %v", err)
	}
	waitForPending(t, b, 2)
	if err := b.Answer("ap-p", QuestionReply{Dismissed: true}); err != nil {
		t.Fatal(err)
	}
	if err := b.Answer("ap-q", QuestionReply{Dismissed: true}); err != nil {
		t.Fatal(err)
	}
	if got := <-p; got.err != nil || !got.reply.Dismissed || got.reply.Installed != nil {
		t.Fatalf("plugin = %+v", got)
	}
	if got := <-q; got.err != nil || !got.reply.Dismissed {
		t.Fatalf("question = %+v", got)
	}
}

func TestAskPluginInstallRefusesOtherRequestsAndEndsWithItsContext(t *testing.T) {
	b := NewBroker()
	if _, err := b.AskPluginInstall(context.Background(), questionRequest("ap-q")); err == nil {
		t.Fatal("a question asked as a plugin card")
	}
	if _, err := b.AskQuestion(context.Background(), pluginRequest("ap-p")); err == nil {
		t.Fatal("a plugin card asked as a question")
	}
	ctx, cancel := context.WithCancel(context.Background())
	res := askPluginAsync(b, ctx, pluginRequest("ap-p"))
	waitForPending(t, b, 1)
	cancel()
	if got := <-res; got.err == nil {
		t.Fatalf("a canceled card = %+v", got)
	}
	if err := b.Answer("ap-p", QuestionReply{Dismissed: true}); !errors.Is(err, ErrUnknownApproval) {
		t.Fatalf("late Answer = %v", err)
	}
}

// An approval mode - already full auto, or switched to it while the card
// waits - never answers a plugin install card.
func TestFullAutoDoesNotAnswerAPluginCard(t *testing.T) {
	b := NewBroker()
	g := NewGate(b)
	if err := g.SetMode(agents.ApprovalModeFullAuto); err != nil {
		t.Fatal(err)
	}
	defer b.AttachChatGate("sess-1", g)()
	req := pluginRequest("ap-p")
	req.gate = g // even one claiming the chat's gate
	res := askPluginAsync(b, context.Background(), req)
	waitForPending(t, b, 1)
	if _, err := b.SetChatMode("sess-1", agents.ApprovalModeFullAuto); err != nil {
		t.Fatal(err)
	}
	waitForPending(t, b, 1)
	if err := b.Answer("ap-p", QuestionReply{Dismissed: true}); err != nil {
		t.Fatal(err)
	}
	if got := <-res; got.err != nil || !got.reply.Dismissed {
		t.Fatalf("AskPluginInstall = %+v", got)
	}
}
