package harness

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/history"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

// Tests for PendingInput (H2.8a): a user message written while a Run is in
// progress joins the same Run at a safe boundary. "While the Run is in
// progress" is built with barriers, never with timing: a tool blocks until
// the test has queued the message and released it.

// inbox is a fake PendingInputSource: messages pushed into it are returned,
// in order, by the next poll and then forgotten.
type inbox struct {
	mu    sync.Mutex
	queue []PendingInput
	polls int
}

func (b *inbox) push(texts ...string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, t := range texts {
		b.queue = append(b.queue, PendingInput{ID: "id-" + t, Text: t})
	}
}

func (b *inbox) source(context.Context) []PendingInput {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.polls++
	out := b.queue
	b.queue = nil
	return out
}

func (b *inbox) left() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.queue)
}

func (b *inbox) pollCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.polls
}

// holdTool blocks inside Execute until released, announcing its input when
// it starts.
type holdTool struct {
	name    string
	started chan string
	release chan struct{}
}

func newHoldTool(name string) *holdTool {
	return &holdTool{name: name, started: make(chan string, 8), release: make(chan struct{})}
}

func (h *holdTool) Name() string { return h.name }
func (h *holdTool) Schema() tools.Schema {
	return tools.Schema{Name: h.name, Description: "test", Parameters: json.RawMessage(`{"type":"object"}`)}
}
func (h *holdTool) Execute(ctx context.Context, input json.RawMessage) tools.Result {
	h.started <- string(input)
	select {
	case <-h.release:
	case <-ctx.Done():
		return tools.Fail(tools.ClassTimeout, "iptal")
	}
	return tools.Ok("held:" + string(input))
}

type parallelHoldTool struct{ *holdTool }

func (parallelHoldTool) ParallelSafe() bool { return true }

func lastMessage(req ProviderRequest) Message { return req.Messages[len(req.Messages)-1] }

func userMessage(text string) Message { return Message{Role: RoleUser, Content: text, MidTurn: true} }

// Criterion (loop): a message queued while a tool runs is the user message
// right after that tool's result in the very next request; the Run ends with
// one done.
func TestPendingInputJoinsAfterTheToolResults(t *testing.T) {
	reg := tools.NewRegistry()
	hold := newHoldTool("Bash")
	reg.Register(hold)
	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("c1", "Bash", `{"cmd":"uzun"}`)}},
		{StopReason: StopEndTurn, Content: "anladım, duruyorum"},
	}}
	box := &inbox{}
	hist, herr := history.OpenMemory()
	if herr != nil {
		t.Fatal(herr)
	}
	defer hist.Close()
	l := newLoop(t, p, reg, WithHistory(hist))

	var events []router.StreamEvent
	done := make(chan struct{})
	var res RunResult
	var err error
	go func() {
		defer close(done)
		res, err = l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "testleri koş", PendingInput: box.source}, collect(&events))
	}()
	<-hold.started
	box.push("dur, önce lint")
	close(hold.release)
	<-done
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if p.calls != 2 {
		t.Fatalf("provider calls = %d, want 2", p.calls)
	}
	second := p.request(1).Messages
	want := []Message{
		{Role: RoleUser, Content: "testleri koş"},
		{Role: RoleAssistant, ToolCalls: []ToolCall{toolCall("c1", "Bash", `{"cmd":"uzun"}`)}},
		{Role: RoleTool, Content: `held:{"cmd":"uzun"}`, ToolCallID: "c1", ToolName: "Bash"},
		userMessage("dur, önce lint"),
	}
	if !reflect.DeepEqual(second, want) {
		t.Fatalf("second request = %+v\nwant %+v", second, want)
	}
	if err := validConversation(res.Messages, false); err != nil {
		t.Fatal(err)
	}
	if res.Turns != 2 || res.ToolCalls != 1 || countType(events, "done") != 1 {
		t.Fatalf("turns %d tools %d done %d", res.Turns, res.ToolCalls, countType(events, "done"))
	}
	if got := eventTypesOf(events); !reflect.DeepEqual(got, []string{"tool_use", "tool_result", "user_message", "done"}) {
		t.Fatalf("events = %v", got)
	}
	for _, e := range events {
		if e.Type == "user_message" && (e.Delta != "dur, önce lint" || e.InputID != "id-dur, önce lint") {
			t.Fatalf("user_message event = %+v", e)
		}
	}
	// Recorded for recall as the user's message.
	msgs, _ := hist.Session(context.Background(), "s1", 0)
	var users []string
	for _, m := range msgs {
		if m.Role == history.RoleUser {
			users = append(users, m.Content)
		}
	}
	if !reflect.DeepEqual(users, []string{"testleri koş", "dur, önce lint"}) {
		t.Fatalf("history users = %v", users)
	}
}

// In a parallel batch (H2.6) the message waits for the whole batch: it is
// never asked for between two results of one assistant message.
func TestPendingInputWaitsForTheWholeParallelBatch(t *testing.T) {
	reg := tools.NewRegistry()
	hold := newHoldTool("Read")
	reg.Register(parallelHoldTool{hold})
	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{
			toolCall("a", "Read", `{"p":"a"}`), toolCall("b", "Read", `{"p":"b"}`),
		}},
		{StopReason: StopEndTurn, Content: "tamam"},
	}}
	box := &inbox{}
	l := newLoop(t, p, reg)

	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := l.Run(context.Background(), RunRequest{Prompt: "oku", PendingInput: box.source}, nil); err != nil {
			t.Errorf("Run: %v", err)
		}
	}()
	<-hold.started
	<-hold.started // both calls of the batch are running
	box.push("bir de c'yi oku")
	if box.pollCount() != 0 {
		t.Fatal("source polled inside the batch")
	}
	close(hold.release)
	<-done

	second := p.request(1).Messages
	if len(second) != 5 {
		t.Fatalf("second request = %+v", second)
	}
	if second[2].ToolCallID != "a" || second[3].ToolCallID != "b" || !reflect.DeepEqual(second[4], userMessage("bir de c'yi oku")) {
		t.Fatalf("results then the message, got %+v", second[2:])
	}
}

// Turn end: a message waiting when the model gives its final answer keeps the
// Run going with one more request; without one the Run ends as before.
func TestPendingInputAtTurnEndContinuesTheRun(t *testing.T) {
	box := &inbox{}
	p := &scriptedProvider{
		turns: []ProviderResult{
			{StopReason: StopEndTurn, Content: "ilk cevap", InputTokens: 10, OutputTokens: 3},
			{StopReason: StopEndTurn, Content: "ikinci cevap", InputTokens: 20, OutputTokens: 4},
		},
		emit: func(turn int, onEvent func(ProviderEvent)) {
			onEvent(ProviderEvent{Type: EventText, Delta: "akış"})
			if turn == 0 {
				box.push("bir şey daha") // written while the model answers
			}
		},
	}
	l := newLoop(t, p, tools.NewRegistry())
	var events []router.StreamEvent
	res, err := l.Run(context.Background(), RunRequest{Prompt: "soru", PendingInput: box.source}, collect(&events))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if p.calls != 2 || res.Turns != 2 {
		t.Fatalf("calls %d turns %d, want 2/2", p.calls, res.Turns)
	}
	want := []Message{
		{Role: RoleUser, Content: "soru"},
		{Role: RoleAssistant, Content: "ilk cevap"},
		userMessage("bir şey daha"),
	}
	if !reflect.DeepEqual(p.request(1).Messages, want) {
		t.Fatalf("second request = %+v", p.request(1).Messages)
	}
	if got := eventTypesOf(events); !reflect.DeepEqual(got, []string{"text", "user_message", "text", "done"}) {
		t.Fatalf("events = %v", got)
	}
	if res.InputTokens != 30 || res.OutputTokens != 7 || res.StopReason != StopEndTurn {
		t.Fatalf("result = %+v", res)
	}
	if last := res.Messages[len(res.Messages)-1]; last.Content != "ikinci cevap" {
		t.Fatalf("last message = %+v", last)
	}

	// Nothing waiting: one request, one done.
	p2 := &scriptedProvider{turns: []ProviderResult{{StopReason: StopEndTurn, Content: "tek"}}}
	box2 := &inbox{}
	res, err = newLoop(t, p2, tools.NewRegistry()).Run(context.Background(), RunRequest{Prompt: "soru", PendingInput: box2.source}, nil)
	if err != nil || p2.calls != 1 || res.Turns != 1 || box2.pollCount() != 1 {
		t.Fatalf("err %v calls %d turns %d polls %d", err, p2.calls, res.Turns, box2.pollCount())
	}

	// max_tokens is a turn end like any other.
	box3 := &inbox{}
	box3.push("devam et")
	p3 := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopMaxTokens, Content: "yarım"},
		{StopReason: StopEndTurn, Content: "tam"},
	}}
	if _, err := newLoop(t, p3, tools.NewRegistry()).Run(context.Background(), RunRequest{Prompt: "soru", PendingInput: box3.source}, nil); err != nil || p3.calls != 2 {
		t.Fatalf("max_tokens: err %v calls %d", err, p3.calls)
	}
}

// Several messages at one boundary arrive in order, each its own user
// message, from one poll.
func TestPendingInputKeepsOrderAndSeparateMessages(t *testing.T) {
	reg := tools.NewRegistry()
	hold := newHoldTool("Bash")
	reg.Register(hold)
	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("c1", "Bash", `{}`)}},
		{StopReason: StopEndTurn, Content: "tamam"},
	}}
	box := &inbox{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = newLoop(t, p, reg).Run(context.Background(), RunRequest{Prompt: "koş", PendingInput: box.source}, nil)
	}()
	<-hold.started
	box.push("bir", "iki", "", "üç")
	close(hold.release)
	<-done
	got := p.request(1).Messages[3:]
	want := []Message{userMessage("bir"), userMessage("iki"), userMessage("üç")}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("messages = %+v", got)
	}
}

// No source, or a source with nothing in it: every request is exactly what it
// was before H2.8a.
func TestPendingInputAbsentOrEmptyChangesNoRequest(t *testing.T) {
	run := func(source PendingInputSource) []byte {
		reg := tools.NewRegistry()
		reg.Register(&echoTool{name: "Read"})
		reg.Register(&echoTool{name: "Grep"})
		p := &scriptedProvider{turns: []ProviderResult{
			{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("a", "Read", `{"x":"1"}`), toolCall("b", "Grep", `{"x":"2"}`)}},
			{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("c", "Read", `{"x":"3"}`)}},
			{StopReason: StopEndTurn, Content: "bitti"},
		}}
		var events []router.StreamEvent
		_, err := newLoop(t, p, reg, WithSystemPrompt("SYS")).Run(context.Background(),
			RunRequest{Prompt: "başla", Messages: []Message{{Role: RoleUser, Content: "eski"}, {Role: RoleAssistant, Content: "eski cevap"}}, PendingInput: source},
			collect(&events))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(struct {
			Reqs   []ProviderRequest
			Events []router.StreamEvent
		}{p.gotReqs, events})
		return b
	}
	base := run(nil)
	empty := &inbox{}
	if got := run(empty.source); string(got) != string(base) {
		t.Fatalf("an empty source changed the requests\n got %s\nwant %s", got, base)
	}
	if empty.pollCount() != 3 { // two tool boundaries and the turn end
		t.Fatalf("polls = %d, want 3", empty.pollCount())
	}
	if got := run(func(context.Context) []PendingInput { return nil }); string(got) != string(base) {
		t.Fatal("a source returning nil changed the requests")
	}
}

// The source is not asked while the loop waits for an approval; a Resume
// handed the source again asks it at the resumed turn's tool boundary and the
// Run it continues into keeps asking.
func TestPendingInputAcrossApprovalAndResume(t *testing.T) {
	box := &inbox{}
	reg := tools.NewRegistry()
	reg.Register(&echoTool{name: "Write"})
	gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		box.push("onay beklerken yazdım")
		if box.pollCount() != 0 {
			t.Error("source polled while the loop waited for a human")
		}
		return approval.DecisionOnce, nil
	}))
	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("w", "Write", `{"path":"a.txt","content":"x"}`)}},
		{StopReason: StopEndTurn, Content: "yazdım"},
	}}
	if _, err := newLoop(t, p, reg, WithGate(gate)).Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "yaz", PendingInput: box.source}, nil); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(lastMessage(p.request(1)), userMessage("onay beklerken yazdım")) {
		t.Fatalf("after the approved call: %+v", p.request(1).Messages)
	}

	// Resume after a restart: the decision arrives at a new process.
	box2 := &inbox{}
	box2.push("devam ederken bunu da yap")
	p2 := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopEndTurn, Content: "tamam"},
	}, emit: func(turn int, _ func(ProviderEvent)) {
		if turn == 0 {
			box2.push("son bir not")
		}
	}}
	reg2 := tools.NewRegistry()
	reg2.Register(&echoTool{name: "Write"})
	call := toolCall("w", "Write", `{"path":"a.txt","content":"x"}`)
	var events []router.StreamEvent
	res, err := newLoop(t, p2, reg2).Resume(context.Background(), ResumeRequest{
		RunRequest: RunRequest{SessionID: "s1", PendingInput: box2.source, Messages: []Message{
			{Role: RoleUser, Content: "yaz"}, {Role: RoleAssistant, ToolCalls: []ToolCall{call}},
		}},
		Call: call, Decision: approval.DecisionOnce,
	}, collect(&events))
	if err != nil {
		t.Fatal(err)
	}
	first := p2.request(0).Messages
	if len(first) != 4 || first[2].Role != RoleTool || !reflect.DeepEqual(first[3], userMessage("devam ederken bunu da yap")) {
		t.Fatalf("resumed request = %+v", first)
	}
	if p2.calls != 2 || !reflect.DeepEqual(lastMessage(p2.request(1)), userMessage("son bir not")) || countType(events, "done") != 1 {
		t.Fatalf("calls %d, events %v", p2.calls, eventTypesOf(events))
	}
	if err := validConversation(res.Messages, false); err != nil {
		t.Fatal(err)
	}
}

// The turn limit is counted as before; a message that arrives when no
// request is left stays with the source.
func TestPendingInputRespectsMaxTurns(t *testing.T) {
	box := &inbox{}
	reg := tools.NewRegistry()
	reg.Register(&echoTool{name: "Read"})
	p := &scriptedProvider{emit: func(turn int, _ func(ProviderEvent)) {
		box.push("mesaj")
	}}
	for i := 0; i < 5; i++ {
		p.turns = append(p.turns, ProviderResult{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("c"+string(rune('0'+i)), "Read", `{}`)}})
	}
	res, err := newLoop(t, p, reg, WithMaxTurns(2)).Run(context.Background(), RunRequest{Prompt: "döngü", PendingInput: box.source}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.StopReason != "max_turns" || res.Turns != 2 || p.calls != 2 {
		t.Fatalf("stop %q turns %d calls %d", res.StopReason, res.Turns, p.calls)
	}
	// The first message joined the Run; the one written during the last
	// request was never asked for.
	if box.left() != 1 || box.pollCount() != 1 {
		t.Fatalf("left %d polls %d", box.left(), box.pollCount())
	}

	// A final answer on the last allowed request is not stretched either.
	box2 := &inbox{}
	box2.push("bekleyen")
	p2 := &scriptedProvider{turns: []ProviderResult{{StopReason: StopEndTurn, Content: "son"}}}
	res, err = newLoop(t, p2, tools.NewRegistry(), WithMaxTurns(1)).Run(context.Background(), RunRequest{Prompt: "x", PendingInput: box2.source}, nil)
	if err != nil || res.StopReason != StopEndTurn || box2.left() != 1 {
		t.Fatalf("err %v stop %q left %d", err, res.StopReason, box2.left())
	}
}

// A Run that ends in an error or a cancellation does not swallow what it
// never asked for.
func TestPendingInputStaysWithTheSourceOnErrorAndCancel(t *testing.T) {
	box := &inbox{}
	reg := tools.NewRegistry()
	reg.Register(&echoTool{name: "Read"})
	p := &failSecond{box: box}
	l := newLoop(t, p, reg, WithRetryPolicy(RetryPolicy{MaxRetries: 0}))
	if _, err := l.Run(context.Background(), RunRequest{Prompt: "x", PendingInput: box.source}, nil); err == nil {
		t.Fatal("Run did not fail")
	}
	if box.left() != 1 {
		t.Fatalf("message lost on error: left %d", box.left())
	}

	box2 := &inbox{}
	reg2 := tools.NewRegistry()
	hold := newHoldTool("Bash")
	reg2.Register(hold)
	p2 := ctxAware{&scriptedProvider{turns: []ProviderResult{{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("c1", "Bash", `{}`)}}}}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() {
		_, err := newLoop(t, p2, reg2).Run(ctx, RunRequest{Prompt: "x", PendingInput: box2.source}, nil)
		done <- err
	}()
	<-hold.started
	box2.push("iptalden önce")
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if box2.left() != 1 || box2.pollCount() != 0 {
		t.Fatalf("left %d polls %d", box2.left(), box2.pollCount())
	}
}

// ctxAware refuses a request once the context is done, as a real adapter
// does.
type ctxAware struct{ Provider }

func (c ctxAware) Complete(ctx context.Context, req ProviderRequest, onEvent func(ProviderEvent)) (ProviderResult, error) {
	if err := ctx.Err(); err != nil {
		return ProviderResult{}, err
	}
	return c.Provider.Complete(ctx, req, onEvent)
}

// failSecond answers the first request with a tool call and fails the second
// permanently, after a message was written during it.
type failSecond struct {
	box   *inbox
	calls int
}

func (f *failSecond) Complete(context.Context, ProviderRequest, func(ProviderEvent)) (ProviderResult, error) {
	f.calls++
	if f.calls == 1 {
		return ProviderResult{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("c1", "Read", `{}`)}}, nil
	}
	f.box.push("hatadan önce")
	return ProviderResult{}, Permanent("test", errors.New("sağlayıcı hatası"))
}

// With compaction (H2.7a): the message and the tool results beside it are the
// part the model has not seen; pruning leaves them alone and the compacted
// conversation is still one a provider accepts.
func TestPendingInputSurvivesCompaction(t *testing.T) {
	reg, _ := bigRegistry(9000, false)
	box := &inbox{}
	p := &ctxProvider{window: 8000, limit: 8000, turn: func(n int, _ ProviderRequest) (ProviderResult, error) {
		if n == 0 {
			return ProviderResult{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("new", "Read", `{"path":"yeni"}`)}}, nil
		}
		return ProviderResult{StopReason: StopEndTurn, Content: "tamam"}, nil
	}}
	l := newLoop(t, p, reg, WithMaxTokens(1000), WithSystemPrompt("SYS"))
	stored := storedConversation(9, 1500, 100)
	var events []router.StreamEvent
	res, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "devam", Messages: stored,
		PendingInput: func(ctx context.Context) []PendingInput {
			if box.pollCount() == 0 {
				box.push("şunu da hesaba kat")
			}
			return box.source(ctx)
		}}, collect(&events))
	if err != nil {
		t.Fatalf("Run: %v (%v)", err, eventTypesOf(events))
	}
	reqs, kinds := p.snapshot()
	if countType(events, "compact") == 0 {
		t.Fatalf("no compaction (kinds %v)", kinds)
	}
	last := reqs[len(reqs)-1]
	n := len(last.Messages)
	if !reflect.DeepEqual(last.Messages[n-1], userMessage("şunu da hesaba kat")) {
		t.Fatalf("last message = %+v", last.Messages[n-1])
	}
	if m := last.Messages[n-2]; m.Role != RoleTool || m.ToolCallID != "new" || len(m.Content) != 9000 || strings.HasPrefix(m.Content, prunedToolResultPrefix) {
		t.Fatalf("unseen result changed: %+v", m.ToolCallID)
	}
	if err := validConversation(last.Messages, false); err != nil {
		t.Fatal(err)
	}
	if err := validConversation(res.Messages, false); err != nil {
		t.Fatal(err)
	}
	// The user_message event comes before the compaction it triggered.
	order := eventTypesOf(events)
	if indexOf(order, "user_message") > indexOf(order, "compacting") {
		t.Fatalf("events = %v", order)
	}
}

// The verbatim tail after a summary never starts at a mid-turn message that
// rides behind tool results; an ordinary user message there still may (the
// pre-H2.8a rule, unchanged).
func TestTailNeverSeparatesAMidTurnMessageFromItsResults(t *testing.T) {
	msgs := []Message{
		{Role: RoleUser, Content: strings.Repeat("u", 3000)},
		{Role: RoleAssistant, ToolCalls: []ToolCall{toolCall("c1", "Read", `{}`)}},
		{Role: RoleTool, ToolCallID: "c1", ToolName: "Read", Content: strings.Repeat("r", 3000)},
		userMessage("dur"),
	}
	if got := tailStart(msgs, 10, mediaCost{}); got != 1 {
		t.Fatalf("tailStart = %d, want 1 (the assistant that asked for the results)", got)
	}
	plain := append([]Message(nil), msgs...)
	plain[3] = Message{Role: RoleUser, Content: "dur"}
	if got := tailStart(plain, 10, mediaCost{}); got != 3 {
		t.Fatalf("tailStart without MidTurn = %d, want 3 (unchanged)", got)
	}
}

// Several steers taken at one boundary (found in the H2.8a review): the
// summary's verbatim tail must not start at any of them. It starts at the
// assistant message that asked for the tools, so the results the model has
// not seen stay verbatim with every message that joined behind them.
func TestTailStartSkipsAChainOfMidTurnMessages(t *testing.T) {
	msgs := []Message{
		{Role: RoleUser, Content: "başla"},
		{Role: RoleAssistant, Content: "bakıyorum"},
		{Role: RoleUser, Content: "devam"},
		{Role: RoleAssistant, ToolCalls: []ToolCall{toolCall("c1", "Read", `{}`)}},
		{Role: RoleTool, ToolCallID: "c1", ToolName: "Read", Content: strings.Repeat("x", 3000)},
		{Role: RoleUser, Content: "dur", MidTurn: true},
		{Role: RoleUser, Content: "önce lint", MidTurn: true},
		{Role: RoleUser, Content: "sonra test", MidTurn: true},
	}
	for _, budget := range []int{1, 5, 50, 100_000} {
		cut := tailStart(msgs, budget, mediaCost{})
		if cut > 3 {
			t.Errorf("budget %d: tail starts at %d (%s), after the assistant message that asked for the tools", budget, cut, msgs[cut].Content)
		}
	}
	// A mid-turn message that joined at a turn end (behind the assistant's
	// answer, no tool results) is an ordinary place to cut.
	end := []Message{
		{Role: RoleUser, Content: "başla"},
		{Role: RoleAssistant, Content: "ilk cevap"},
		{Role: RoleUser, Content: "bir şey daha", MidTurn: true},
		{Role: RoleUser, Content: "ve bu", MidTurn: true},
	}
	if cut := tailStart(end, 1, mediaCost{}); cut != 3 {
		t.Errorf("turn-end chain: tail starts at %d, want 3", cut)
	}
}
