package approval

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

func questionRequest(id string) Request {
	return Request{ID: id, SessionID: "sess-1", Tool: ToolAskUserQuestion, CallID: "toolu_" + id,
		Input: json.RawMessage(`{"questions":[]}`)}
}

type questionResult struct {
	reply QuestionReply
	err   error
}

func askQuestionAsync(b *Broker, ctx context.Context, req Request) chan questionResult {
	out := make(chan questionResult, 1)
	go func() {
		reply, err := b.AskQuestion(ctx, req)
		out <- questionResult{reply, err}
	}()
	return out
}

func TestAskQuestionWaitsForAnswer(t *testing.T) {
	b := NewBroker()
	shown := make(chan Request, 1)
	defer b.Attach("sess-1", func(r Request) { shown <- r })()
	res := askQuestionAsync(b, context.Background(), questionRequest("ap-q"))
	if r := <-shown; r.ID != "ap-q" || !IsQuestion(r) {
		t.Fatalf("shown %+v", r)
	}
	waitForPending(t, b, 1)
	if err := b.Answer("ap-q", QuestionReply{Answers: map[string]any{"Soru?": "A"}}); err != nil {
		t.Fatal(err)
	}
	got := <-res
	if got.err != nil || got.reply.Answers["Soru?"] != "A" || got.reply.Dismissed {
		t.Fatalf("AskQuestion = %+v", got)
	}
	// One answer only.
	if err := b.Answer("ap-q", QuestionReply{Dismissed: true}); !errors.Is(err, ErrUnknownApproval) {
		t.Fatalf("second Answer = %v", err)
	}
	if len(b.questionReplies) != 0 {
		t.Fatalf("reply left behind: %v", b.questionReplies)
	}
}

func TestAskQuestionDismissed(t *testing.T) {
	b := NewBroker()
	res := askQuestionAsync(b, context.Background(), questionRequest("ap-q"))
	waitForPending(t, b, 1)
	if err := b.Answer("ap-q", QuestionReply{Dismissed: true}); err != nil {
		t.Fatal(err)
	}
	if got := <-res; got.err != nil || !got.reply.Dismissed {
		t.Fatalf("AskQuestion = %+v", got)
	}
}

// A question is answered, an approval decided; neither endpoint takes the
// other, and the refused request keeps waiting.
func TestQuestionAndApprovalAnswersDoNotCross(t *testing.T) {
	b := NewBroker()
	q := askQuestionAsync(b, context.Background(), questionRequest("ap-q"))
	a := make(chan Decision, 1)
	go func() {
		d, _ := b.Ask(context.Background(), Request{ID: "ap-a", SessionID: "sess-1", Tool: "Bash"})
		a <- d
	}()
	waitForPending(t, b, 2)
	if err := b.Decide("ap-q", DecisionOnce); !errors.Is(err, ErrQuestionNeedsAnswer) {
		t.Fatalf("Decide on a question = %v", err)
	}
	if err := b.Answer("ap-a", QuestionReply{Dismissed: true}); !errors.Is(err, ErrNotQuestion) {
		t.Fatalf("Answer on an approval = %v", err)
	}
	waitForPending(t, b, 2)
	if err := b.Answer("ap-q", QuestionReply{Dismissed: true}); err != nil {
		t.Fatal(err)
	}
	if err := b.Decide("ap-a", DecisionDeny); err != nil {
		t.Fatal(err)
	}
	if got := <-q; got.err != nil || !got.reply.Dismissed {
		t.Fatalf("question = %+v", got)
	}
	if d := <-a; d != DecisionDeny {
		t.Fatalf("approval = %q", d)
	}
}

// The CLI dropping the call withdraws the question exactly as it withdraws an
// approval (H2.9b-0): the stream is told, the asker errors, a late answer
// finds nobody.
func TestWithdrawCallWithdrawsAQuestion(t *testing.T) {
	b := NewBroker()
	withdrawn := make(chan Request, 1)
	defer b.AttachWithWithdrawals("sess-1", func(Request) {}, func(r Request) { withdrawn <- r })()
	res := askQuestionAsync(b, context.Background(), questionRequest("ap-q"))
	waitForPending(t, b, 1)
	if !b.WithdrawCall("sess-1", "toolu_ap-q") {
		t.Fatal("WithdrawCall found no question")
	}
	if r := <-withdrawn; r.ID != "ap-q" {
		t.Fatalf("withdrawn %q", r.ID)
	}
	if got := <-res; !errors.Is(got.err, ErrCallAbandoned) {
		t.Fatalf("AskQuestion err = %v", got.err)
	}
	if err := b.Answer("ap-q", QuestionReply{Dismissed: true}); !errors.Is(err, ErrUnknownApproval) {
		t.Fatalf("late Answer = %v", err)
	}
}

func TestAskQuestionCancelledByItsContext(t *testing.T) {
	b := NewBroker()
	withdrawn := make(chan Request, 1)
	defer b.AttachWithWithdrawals("sess-1", func(Request) {}, func(r Request) { withdrawn <- r })()
	ctx, cancel := context.WithCancel(context.Background())
	res := askQuestionAsync(b, ctx, questionRequest("ap-q"))
	waitForPending(t, b, 1)
	cancel()
	if got := <-res; !errors.Is(got.err, context.Canceled) {
		t.Fatalf("AskQuestion err = %v", got.err)
	}
	select {
	case <-withdrawn:
	case <-time.After(2 * time.Second):
		t.Fatal("stream not told")
	}
}

// Withdrawal and answer race: exactly one wins, every time.
func TestQuestionAnswerAndWithdrawalHaveOneWinner(t *testing.T) {
	for i := 0; i < 200; i++ {
		b := NewBroker()
		var told atomic.Int32
		detach := b.AttachWithWithdrawals("sess-1", func(Request) {}, func(Request) { told.Add(1) })
		res := askQuestionAsync(b, context.Background(), questionRequest("ap-q"))
		waitForPending(t, b, 1)
		var wg sync.WaitGroup
		var answered, withdrew bool
		wg.Go(func() { answered = b.Answer("ap-q", QuestionReply{Dismissed: true}) == nil })
		wg.Go(func() { withdrew = b.WithdrawCall("sess-1", "toolu_ap-q") })
		wg.Wait()
		got := <-res
		detach()
		if answered == withdrew {
			t.Fatalf("round %d: answered=%v withdrew=%v", i, answered, withdrew)
		}
		if answered && (got.err != nil || told.Load() != 0) {
			t.Fatalf("round %d: answer won but asker got %v, stream told %d", i, got.err, told.Load())
		}
		if withdrew && (got.err == nil || told.Load() != 1) {
			t.Fatalf("round %d: withdrawal won but asker got %+v, stream told %d", i, got, told.Load())
		}
	}
}

// An answer that took the question stays the winner when the asking context
// ends before it is delivered: AskQuestion returns the reply with
// ErrAnswerNotDelivered (wrapping the context's error), and no withdrawal is
// told.
func TestQuestionAnsweredThenCancelledKeepsTheAnswer(t *testing.T) {
	b := NewBroker()
	var told atomic.Int32
	defer b.AttachWithWithdrawals("sess-1", func(Request) {}, func(Request) { told.Add(1) })()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	testHookAnswerClaimed = cancel
	defer func() { testHookAnswerClaimed = nil }()
	res := askQuestionAsync(b, ctx, questionRequest("ap-q"))
	waitForPending(t, b, 1)
	if err := b.Answer("ap-q", QuestionReply{Answers: map[string]any{"q": "a"}}); err != nil {
		t.Fatalf("Answer = %v", err)
	}
	got := <-res
	if !errors.Is(got.err, ErrAnswerNotDelivered) || !errors.Is(got.err, context.Canceled) || got.reply.Answers["q"] != "a" {
		t.Fatalf("AskQuestion = %+v, %v", got.reply, got.err)
	}
	if told.Load() != 0 || len(b.questionReplies) != 0 || len(b.Pending()) != 0 {
		t.Fatalf("told %d, replies %v, pending %v", told.Load(), b.questionReplies, b.Pending())
	}
}

// The asking context ends first and an answer arrives before Ask has taken
// the question back: the answer is refused and only the withdrawal is told.
func TestQuestionCancelledThenAnsweredIsWithdrawn(t *testing.T) {
	b := NewBroker()
	var told atomic.Int32
	defer b.AttachWithWithdrawals("sess-1", func(Request) {}, func(Request) { told.Add(1) })()
	ctx, cancel := context.WithCancel(context.Background())
	var answerErr error
	testHookAskCtxDone = func() { answerErr = b.Answer("ap-q", QuestionReply{Dismissed: true}) }
	defer func() { testHookAskCtxDone = nil }()
	res := askQuestionAsync(b, ctx, questionRequest("ap-q"))
	waitForPending(t, b, 1)
	cancel()
	got := <-res
	if !errors.Is(answerErr, ErrUnknownApproval) {
		t.Fatalf("Answer = %v", answerErr)
	}
	if !errors.Is(got.err, context.Canceled) || errors.Is(got.err, ErrAnswerNotDelivered) || told.Load() != 1 {
		t.Fatalf("AskQuestion %v, told %d", got.err, told.Load())
	}
}

// No automatic mode answers for the person: a question in a full_auto chat
// still waits.
func TestFullAutoDoesNotAnswerAQuestion(t *testing.T) {
	b := NewBroker()
	g := NewGate(b)
	if err := g.SetMode(agents.ApprovalModeFullAuto); err != nil {
		t.Fatal(err)
	}
	defer b.AttachChatGate("sess-1", g)()
	req := questionRequest("ap-q")
	req.gate = g // even one claiming the chat's gate
	res := askQuestionAsync(b, context.Background(), req)
	waitForPending(t, b, 1)
	if _, err := b.SetChatMode("sess-1", agents.ApprovalModeFullAuto); err != nil {
		t.Fatal(err)
	}
	waitForPending(t, b, 1)
	if err := b.Answer("ap-q", QuestionReply{Dismissed: true}); err != nil {
		t.Fatal(err)
	}
	if got := <-res; got.err != nil || !got.reply.Dismissed {
		t.Fatalf("AskQuestion = %+v", got)
	}
}

func TestAskQuestionRefusesAnApproval(t *testing.T) {
	if _, err := NewBroker().AskQuestion(context.Background(), Request{ID: "ap-1", Tool: "Bash"}); err == nil {
		t.Fatal("AskQuestion took an approval request")
	}
}

// The tool asks no approval of its own (readOnly), in every mode.
func TestAskUserQuestionNeedsNoApproval(t *testing.T) {
	req := Classify(tools.Call{Name: tools.ToolAskUserQuestion, Input: json.RawMessage(`{}`)})
	if req.NeedsApproval() {
		t.Fatalf("AskUserQuestion classified as %+v", req)
	}
	g := NewGate(AskerFunc(func(context.Context, Request) (Decision, error) {
		t.Fatal("the gate asked about a question")
		return DecisionDeny, nil
	}))
	if ok, _ := g.Check(context.Background(), "s", tools.Call{ID: "c", Name: tools.ToolAskUserQuestion, Input: json.RawMessage(`{}`)}); !ok {
		t.Fatal("gate refused AskUserQuestion")
	}
}
