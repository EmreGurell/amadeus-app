package approval

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

// ErrUnknownApproval is returned when a decision names an approval nobody is
// waiting on - already answered, cancelled, or belonging to a process that has
// since been restarted.
//
// The last case is the interesting one and the reason this is a named error
// rather than a plain 404: after a restart the request is still real, it is
// just no longer in memory. The caller is expected to fall back to the pending
// store on disk instead of telling the user their decision was invalid.
var ErrUnknownApproval = errors.New("approval: bekleyen böyle bir onay yok")

// Broker turns approval into a two-request conversation.
//
// The harness loop blocks inside Ask; the human answers much later through
// Decide, on a completely different HTTP request. Nothing about the wait is
// tied to the connection that started it, which is what makes both the closed
// dashboard and the killed process resumable rather than fatal.
//
// One Broker per process, shared by every session.
type Broker struct {
	mu sync.Mutex
	// notify maps a session to the live stream currently rendering it, so a
	// request can appear in the transcript the moment it is raised. A session
	// with no attached stream still waits - see Ask.
	notify map[string]notifier
	// waiting maps an approval id to the goroutine parked on it.
	waiting   map[string]*waiter
	seq       uint64
	budgets   map[string]budgetAttachment
	chatGates map[string]chatGateAttachment
	// inheritedGates are the running room turns whose full_auto came from the
	// owning conversation. Kept apart from chatGates on purpose: SetChatMode
	// can raise a mode, and nothing reachable by a participant session may.
	inheritedGates map[string]chatGateAttachment
	// planReplies holds what a plan decision carried besides the decision
	// itself, between Decide and the AskPlan that is waiting for it.
	planReplies map[string]PlanReply
	// questionReplies holds a question's answer between Answer and the
	// AskQuestion waiting for it, like planReplies.
	questionReplies map[string]QuestionReply
	// now is the clock a request's opening time (waiter.since) is read from;
	// time.Now outside tests.
	now func() time.Time
}

// ToolAskUserQuestion is the Tool of a question request (H2.9b): the model
// asking the person something. It goes through the broker like an approval -
// same card address, same stream, same withdrawal - but is answered with
// Answer, never with a decision.
const ToolAskUserQuestion = tools.ToolAskUserQuestion

// QuestionReply is the answer to a question request: the answers, already
// checked against the questions (tools.ValidateQuestionAnswers), or Dismissed
// when the person closed the card without answering.
type QuestionReply struct {
	Answers   map[string]any
	Dismissed bool
	// Installed is a plugin request's reply when the person installed the
	// plugin: what the backend says was installed (H8.2-4). Nil on a question.
	Installed *tools.PluginInstalled
}

// ErrQuestionNeedsAnswer refuses a decision addressed to a question: a
// question is answered, not approved (Answer).
var ErrQuestionNeedsAnswer = errors.New("approval: bu bir soru; karar değil cevap bekliyor")

// ErrNotQuestion refuses an answer addressed to an approval.
var ErrNotQuestion = errors.New("approval: bu bir onay isteği; cevap değil karar bekliyor")

// ErrWrongAnswerKind refuses a reply of the other kind: answers to a plugin
// request, an install to a question (H8.2-4).
var ErrWrongAnswerKind = errors.New("approval: bu istek bu türde bir cevap kabul etmiyor")

// IsQuestion reports whether req is a question rather than an approval.
func IsQuestion(req Request) bool { return req.Tool == ToolAskUserQuestion }

// ToolRequestPluginInstall is the Tool of a plugin install request (H8.2-4):
// the model suggesting a plugin. Like a question it is a card the person
// answers (installed or dismissed), never one a decision, an approval mode, a
// rule or a pre-approval can pass.
const ToolRequestPluginInstall = tools.ToolRequestPluginInstall

// IsPluginInstall reports whether req is a plugin install request.
func IsPluginInstall(req Request) bool { return req.Tool == ToolRequestPluginInstall }

// IsAnswerable reports whether req is closed by an answer (Answer) and never
// by a decision (Decide): a question or a plugin install request.
func IsAnswerable(req Request) bool { return IsQuestion(req) || IsPluginInstall(req) }

// PlanReply is the answer to a plan approval: the decision plus the two things
// only a plan decision carries. Mode is the mode the turn continues in after an
// approval ("default" or "acceptEdits"); Message is the user's note on a
// rejection, for the model to revise the plan by.
type PlanReply struct {
	Decision Decision
	Mode     string
	Message  string
}

// Plan modes a plan approval may continue in.
const (
	PlanModeDefault     = "default"
	PlanModeAcceptEdits = "acceptEdits"
)

// ValidPlanMode reports whether mode may accompany a plan approval; empty means
// the default.
func ValidPlanMode(mode string) bool {
	return mode == "" || mode == PlanModeDefault || mode == PlanModeAcceptEdits
}

type Pausable interface {
	Pause()
	Resume()
}
type budgetAttachment struct {
	id     uint64
	budget Pausable
}

// AttachBudget connects HTTP approval waits to their owning CLI turn.
func (b *Broker) AttachBudget(sessionID string, budget Pausable) func() {
	b.mu.Lock()
	b.seq++
	id := b.seq
	if b.budgets == nil {
		b.budgets = make(map[string]budgetAttachment)
	}
	b.budgets[sessionID] = budgetAttachment{id, budget}
	b.mu.Unlock()
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if cur, ok := b.budgets[sessionID]; ok && cur.id == id {
			delete(b.budgets, sessionID)
		}
	}
}

type notifier struct {
	id uint64
	fn func(Request)
	// withdrawn, when set, hears about a request that was abandoned before
	// anyone answered it (see AttachWithWithdrawals).
	withdrawn func(Request)
	// turn is the chat turn whose stream this is (AttachTurn); empty for
	// every other stream.
	turn string
}

// turnKey carries the chat turn a request is asked for (WithTurn).
type turnKey struct{}

// WithTurn marks ctx as asking on behalf of the chat turn turnID; an empty
// turnID leaves ctx as it is. Together with AttachTurn it is what ties a
// request to the turn that raised it (PendingRequest.TurnID).
func WithTurn(ctx context.Context, turnID string) context.Context {
	if turnID == "" {
		return ctx
	}
	return context.WithValue(ctx, turnKey{}, turnID)
}

// TurnFrom is the chat turn ctx asks for (WithTurn), or "".
func TurnFrom(ctx context.Context) string {
	turnID, _ := ctx.Value(turnKey{}).(string)
	return turnID
}

type waiter struct {
	req Request
	ctx context.Context
	// cancel ends ctx from outside the asking call (WithdrawCall).
	cancel context.CancelCauseFunc
	// since is when the request was opened (wall clock) and seq its place in
	// the order requests were opened in, both taken under Broker.mu as the
	// request is published: Pending lists by seq, so requests keep the order
	// they were raised in even when since does not (equal times, a clock set
	// back).
	since time.Time
	seq   uint64
	// turn is the chat turn the request belongs to, or "" (see Ask).
	turn string
	// The end of a request is decided once, by whoever takes it out of
	// Broker.waiting under Broker.mu: a decision (DecideWith, an automatic
	// mode) fills ch, a withdrawal (WithdrawCall, the asking context ending)
	// tells the stream itself. The loser finds nothing waiting.
	ch chan Decision
}

// PendingRequest is a request currently blocked, with how long it has been
// waiting. The listing that shows these is the only place a person finds out
// an agent is stuck, so "since when" is part of the answer.
type PendingRequest struct {
	Request
	Since time.Time `json:"since"`
	// TurnID is the chat turn that raised the request and whose stream showed
	// its card, or "" when it was not both (see Ask). Not serialized: the
	// listings that show these did not carry it before and still do not.
	TurnID string `json:"-"`
}

// NewBroker builds an empty Broker.
func NewBroker() *Broker {
	return &Broker{
		notify:  make(map[string]notifier),
		waiting: make(map[string]*waiter),
		now:     time.Now,
	}
}

// clock is b.now, or time.Now for a Broker not built by NewBroker.
func (b *Broker) clock() time.Time {
	if b.now == nil {
		return time.Now()
	}
	return b.now()
}

// Attach registers the live stream that should be shown approval requests for
// sessionID, and returns the function that detaches it again.
//
// Detach is generation-checked: a stream that ends after a newer one has
// already attached to the same session leaves the newer one alone. Without
// that, a client reconnecting faster than its old request unwinds would end up
// with a session nobody is listening to.
func (b *Broker) Attach(sessionID string, notify func(Request)) func() {
	return b.AttachWithWithdrawals(sessionID, notify, nil)
}

// AttachWithWithdrawals is Attach that is also told when a request it was
// shown is abandoned unanswered: the Ask's context ended first. On a bridge
// that is the CLI dropping the tool call (its own timeout, a lost
// connection) while the turn may well go on, so the card the client still
// shows would otherwise be answerable by nobody - a late answer finds no
// waiter and runs nothing (H2.9b-0). A nil withdrawn behaves as Attach.
//
// Only for callers whose abandoned requests really are gone: a native turn's
// request is kept on disk and stays answerable after its context ends, so its
// caller passes over all but the ones whose time was over (Request.Expired).
func (b *Broker) AttachWithWithdrawals(sessionID string, notify, withdrawn func(Request)) func() {
	return b.AttachTurn(sessionID, "", notify, withdrawn)
}

// AttachTurn is AttachWithWithdrawals for the stream of the chat turn turnID.
// A request raised while it is attached is that turn's (PendingRequest.TurnID)
// only if it is also asked for that turn (WithTurn): a request of the same
// session from anywhere else - another run given the same session id, a
// stream attached later - belongs to no turn. An empty turnID behaves as
// AttachWithWithdrawals.
func (b *Broker) AttachTurn(sessionID, turnID string, notify, withdrawn func(Request)) func() {
	if sessionID == "" || notify == nil {
		return func() {}
	}
	b.mu.Lock()
	b.seq++
	id := b.seq
	b.notify[sessionID] = notifier{id: id, fn: notify, withdrawn: withdrawn, turn: turnID}
	b.mu.Unlock()

	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if cur, ok := b.notify[sessionID]; ok && cur.id == id {
			delete(b.notify, sessionID)
		}
	}
}

// Ask implements Asker: it publishes req to whoever is watching the session
// and blocks until a decision arrives.
//
// There is no timeout, by the same reasoning as the Asker interface itself: a
// night task that is refused at 3am produces nothing by morning, while one
// that is merely paused can still be finished. The exception is a request
// whose gate gave its tool's cards an end (AskExpiry).
func (b *Broker) Ask(ctx context.Context, req Request) (Decision, error) {
	if req.ID == "" {
		// Without an id there is no address to answer, so this would park
		// forever. Refuse loudly instead of hanging.
		return DecisionDeny, fmt.Errorf("approval: onay kimliği olmadan sorulamaz")
	}

	req.client = clientCallFrom(ctx)
	askedFor := TurnFrom(ctx)
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	w := &waiter{ctx: ctx, cancel: cancel, req: req, ch: make(chan Decision, 1)}

	b.mu.Lock()
	if _, dup := b.waiting[req.ID]; dup {
		b.mu.Unlock()
		return DecisionDeny, fmt.Errorf("approval: %s zaten bekliyor", req.ID)
	}
	b.seq++
	w.seq, w.since = b.seq, b.clock()
	b.waiting[req.ID] = w
	if attachment, ok := b.chatGates[req.SessionID]; ok && req.gate == attachment.gate && attachment.gate.markAutomatic(req) {
		delete(b.waiting, req.ID)
		w.ch <- DecisionAuto
	}
	watcher, watched := b.notify[req.SessionID]
	// The request is a chat turn's only when that turn asked it and that
	// turn's stream is the one about to show its card; taken here, in the
	// same critical section that publishes it, so a stream attaching or
	// detaching meanwhile cannot split the two.
	if watched && watcher.turn != "" && watcher.turn == askedFor {
		w.turn = askedFor
	}
	budget := b.budgets[req.SessionID].budget
	if budget != nil {
		budget.Pause()
	}
	b.mu.Unlock()

	if budget != nil {
		defer budget.Resume()
	}
	defer func() {
		b.mu.Lock()
		if b.waiting[req.ID] == w {
			delete(b.waiting, req.ID)
		}
		b.mu.Unlock()
	}()

	// No attached stream is not an error. The dashboard may be closed, or this
	// may be a night task nobody is watching; the request stays pending, is
	// listed by Pending and by the on-disk store, and can be answered from
	// anywhere later.
	if watched {
		watcher.fn(req)
	}

	var expired <-chan time.Time
	if req.expiry != nil {
		var stop func()
		expired, stop = req.expiry.start()
		defer stop()
	}
	// withdraw takes the request out of waiting unless something took it
	// already; only the taker tells the stream.
	withdraw := func(req Request) bool {
		b.mu.Lock()
		took := b.waiting[req.ID] == w
		if took {
			delete(b.waiting, req.ID)
		}
		watcher, watched := b.notify[req.SessionID]
		b.mu.Unlock()
		if took && watched && watcher.withdrawn != nil {
			watcher.withdrawn(req)
		}
		return took
	}
	for {
		select {
		case d := <-w.ch:
			// The decision won, but a caller that is gone gets nothing to run:
			// cancellation wins even when the reply was buffered during
			// publication. Only the asking context can be done here - a withdrawal
			// that loses to a decision does not cancel it.
			if ctx.Err() != nil {
				return DecisionDeny, askError(ctx)
			}
			return d, nil
		case <-ctx.Done():
			if testHookAskCtxDone != nil {
				testHookAskCtxDone()
			}
			// Not taken here: either a decision took the request first (its
			// reply sits unread in w.ch, or is still being recorded) or
			// WithdrawCall did and has told the stream already. The caller is
			// gone either way, so deny.
			withdraw(req)
			return DecisionDeny, askError(ctx)
		case <-expired:
			over := req
			over.expired = true
			if ctx.Err() == nil && withdraw(over) {
				return DecisionDeny, ErrAskExpired
			}
			// A decision, or the context's end, has the request: the person was
			// told it was taken, so it stands and arrives above.
			expired = nil
		}
	}
}

// Test hooks for forcing the interleavings around a request's end; nil
// outside tests.
var (
	// testHookWithdrawSettled runs in WithdrawCall after the withdrawal took
	// the requests and before the stream is told and their contexts are
	// cancelled.
	testHookWithdrawSettled func()
	// testHookDecisionClaimed runs in DecideRecorded after the decision took
	// the request and before it is recorded and delivered.
	testHookDecisionClaimed func()
	// testHookAskCtxDone runs in Ask when its context is done, before it
	// takes the lock to withdraw the request.
	testHookAskCtxDone func()
	// testHookAnswerClaimed runs in Answer after the answer took the question
	// and before it is delivered.
	testHookAnswerClaimed func()
)

// ErrCallAbandoned ends an Ask whose tool call the client has already given up
// on (WithdrawCall).
var ErrCallAbandoned = errors.New("approval: araç çağrısı yanıt beklenmeden bırakıldı")

// ErrDecisionNotRecorded ends an Ask whose decision won but could not be made
// durable (DecideRecorded): it is not delivered, so nothing runs on it.
var ErrDecisionNotRecorded = errors.New("approval: karar kaydedilemedi, uygulanmadı")

func askError(ctx context.Context) error {
	cause := context.Cause(ctx)
	if errors.Is(cause, ErrCallAbandoned) || errors.Is(cause, ErrDecisionNotRecorded) {
		return cause
	}
	return ctx.Err()
}

// WithdrawCall ends the wait of every request sessionID raised for the tool
// call callID, as if its context had ended; reports whether there was one.
//
// For a bridge, whose client may stop waiting without telling the server:
// Claude Code (2.1.325, measured 2026-11-23) reports its own MCP tool timeout
// to the model as that call's tool_result but keeps the HTTP request open and
// sends no notifications/cancelled, so the request's context never ends while
// the CLI runs on. A tool_result for a call that is still waiting on a human
// is that signal; without this the card stays answerable and an approval
// would run the tool behind the model's back.
func (b *Broker) WithdrawCall(sessionID, callID string) bool {
	if sessionID == "" || callID == "" {
		return false
	}
	return b.withdraw(sessionID, func(r Request) bool { return r.toolCallID == callID || r.CallID == callID })
}

// withdraw ends the wait of every request of sessionID that match picks.
func (b *Broker) withdraw(sessionID string, match func(Request) bool) bool {
	// Taken out of waiting under the same lock a decision claims under, so
	// the withdrawal and a decision cannot both win: from here on a decision
	// gets ErrUnknownApproval, and the Ask, woken by the cancel, denies.
	var taken []*waiter
	b.mu.Lock()
	for id, w := range b.waiting {
		if w.req.SessionID == sessionID && match(w.req) && w.cancel != nil {
			delete(b.waiting, id)
			taken = append(taken, w)
		}
	}
	watcher, watched := b.notify[sessionID]
	b.mu.Unlock()
	if len(taken) == 0 {
		return false
	}
	if testHookWithdrawSettled != nil {
		testHookWithdrawSettled()
	}
	// The stream is told here, before returning, not by the woken Ask: the
	// caller (the tool_result handler) publishes the result after this, so
	// the card closes before the result, in that order, every time.
	for _, w := range taken {
		if watched && watcher.withdrawn != nil {
			watcher.withdrawn(w.req)
		}
		w.cancel(ErrCallAbandoned)
	}
	return true
}

// AskPlan is Ask for a plan approval; the reply carries the mode and note that
// came with the decision.
func (b *Broker) AskPlan(ctx context.Context, req Request) (PlanReply, error) {
	d, err := b.Ask(ctx, req)
	b.mu.Lock()
	reply := b.planReplies[req.ID]
	delete(b.planReplies, req.ID)
	b.mu.Unlock()
	reply.Decision = d
	return reply, err
}

// ErrAnswerNotDelivered ends an AskQuestion whose question an answer won
// (Answer returned nil) after which the asking context ended before the
// answer could be handed over. The answer is final - the person was told it
// was taken - so AskQuestion returns it with this error: the caller closes
// the card as answered and does not act on the reply. Wraps the context's
// error.
var ErrAnswerNotDelivered = errors.New("approval: soru cevaplandı, fakat soran taraf cevabı beklemeden bitti")

// AskQuestion is Ask for a question (req.Tool must be ToolAskUserQuestion):
// it publishes req and blocks, without a timeout, until Answer delivers the
// person's reply. It ends exactly as an approval does otherwise - with the
// asking context, or withdrawn by WithdrawCall - and then returns an error.
// A question never has a gate, so no automatic mode can answer it.
//
// Who ended the question is decided once, under b.mu, by whoever took it out
// of waiting: an Answer stores its reply in the same critical section, so a
// stored reply means the answer won, whatever the asking context did after.
// Such a reply is returned with ErrAnswerNotDelivered when ctx ended before
// it was delivered; a withdrawal (WithdrawCall, the context's end) stores
// none and has told the stream itself.
func (b *Broker) AskQuestion(ctx context.Context, req Request) (QuestionReply, error) {
	if !IsQuestion(req) {
		return QuestionReply{}, fmt.Errorf("approval: %s bir soru değil", req.Tool)
	}
	return b.askAnswerable(ctx, req)
}

// AskPluginInstall is AskQuestion for a plugin install request (req.Tool must
// be ToolRequestPluginInstall): the same single-winner, withdrawal and
// answer-after-the-turn rules, answered with Answer (Dismissed or Installed).
func (b *Broker) AskPluginInstall(ctx context.Context, req Request) (QuestionReply, error) {
	if !IsPluginInstall(req) {
		return QuestionReply{}, fmt.Errorf("approval: %s bir eklenti isteği değil", req.Tool)
	}
	return b.askAnswerable(ctx, req)
}

func (b *Broker) askAnswerable(ctx context.Context, req Request) (QuestionReply, error) {
	req.gate = nil
	_, err := b.Ask(ctx, req)
	b.mu.Lock()
	reply, answered := b.questionReplies[req.ID]
	delete(b.questionReplies, req.ID)
	b.mu.Unlock()
	if err != nil {
		if answered {
			return reply, fmt.Errorf("%w: %w", ErrAnswerNotDelivered, err)
		}
		return QuestionReply{}, err
	}
	return reply, nil
}

// Answer delivers a person's reply to the question parked on approvalID. The
// same single-winner rule as a decision: the reply that takes the question
// out of waiting is the only one, a second gets ErrUnknownApproval, and a
// question its asker already let go of (context done, or withdrawn) is left
// to the withdrawal. An approval addressed here is refused (ErrNotQuestion)
// and stays waiting.
func (b *Broker) Answer(approvalID string, reply QuestionReply) error {
	b.mu.Lock()
	w, ok := b.waiting[approvalID]
	if !ok || w.ctx.Err() != nil {
		b.mu.Unlock()
		return ErrUnknownApproval
	}
	if !IsAnswerable(w.req) {
		b.mu.Unlock()
		return ErrNotQuestion
	}
	// Answers belong to a question, an install to a plugin request; a
	// dismissal to either. The wrong kind leaves the request waiting.
	if (IsQuestion(w.req) && reply.Installed != nil) || (IsPluginInstall(w.req) && reply.Answers != nil) ||
		(reply.Installed != nil && reply.Dismissed) {
		b.mu.Unlock()
		return ErrWrongAnswerKind
	}
	delete(b.waiting, approvalID)
	if b.questionReplies == nil {
		b.questionReplies = make(map[string]QuestionReply)
	}
	b.questionReplies[approvalID] = reply
	b.mu.Unlock()
	if testHookAnswerClaimed != nil {
		testHookAnswerClaimed()
	}
	// Taken under the lock above, so this is the only sender (see DecideRecorded).
	w.ch <- DecisionOnce
	return nil
}

// Decide delivers a human's answer to the call parked on approvalID.
//
// The waiter is removed under the lock before the value is sent, so a second
// decision for the same id gets ErrUnknownApproval rather than racing the
// first one - a double-clicked approve button must not become two answers.
func (b *Broker) Decide(approvalID string, d Decision) error {
	return b.DecideWith(approvalID, d, PlanReply{})
}

// DecideWith is Decide for a plan approval: reply's Mode and Message reach the
// AskPlan waiting on approvalID. reply.Decision is ignored; d is the decision.
func (b *Broker) DecideWith(approvalID string, d Decision, reply PlanReply) error {
	return b.DecideRecorded(approvalID, d, reply, nil)
}

// DecideRecorded is DecideWith that makes the decision durable before it takes
// effect: record runs only once this decision has won the request (a
// withdrawal can no longer take it) and before it is delivered, so the asking
// call acts on nothing that is not on record, and a decision that lost leaves
// no record behind (H2.9b-0).
//
// record runs outside the broker's lock, so it may write to disk. If it fails
// the decision is dropped, not delivered: the Ask ends with
// ErrDecisionNotRecorded and the gate refuses, so the tool does not run on a
// decision the log does not show (the turn's end closes the open card). The
// error is returned wrapped. A nil record behaves as DecideWith.
func (b *Broker) DecideRecorded(approvalID string, d Decision, reply PlanReply, record func(Request) error) error {
	if !ValidDecision(d) {
		return fmt.Errorf("approval: geçersiz karar %q (once, session, always veya deny)", d)
	}

	b.mu.Lock()
	w, ok := b.waiting[approvalID]
	// A request whose asking context is already done is being withdrawn: its
	// Ask is on the way to take it out and tell the stream. Leave it to that
	// rather than claim an answer nobody will act on.
	if !ok || w.ctx.Err() != nil {
		b.mu.Unlock()
		return ErrUnknownApproval
	}
	if IsAnswerable(w.req) {
		// An "once" on a question would reach the model as an empty answer.
		b.mu.Unlock()
		return ErrQuestionNeedsAnswer
	}
	delete(b.waiting, approvalID)
	plan := reply.Mode != "" || reply.Message != ""
	if plan {
		if b.planReplies == nil {
			b.planReplies = make(map[string]PlanReply)
		}
		b.planReplies[approvalID] = reply
	}
	b.mu.Unlock()

	if record != nil {
		if testHookDecisionClaimed != nil {
			testHookDecisionClaimed()
		}
		if err := record(w.req); err != nil {
			if plan {
				b.mu.Lock()
				delete(b.planReplies, approvalID)
				b.mu.Unlock()
			}
			w.cancel(ErrDecisionNotRecorded)
			return fmt.Errorf("%w: %w", ErrDecisionNotRecorded, err)
		}
	}
	// Buffered with room for exactly this send, and whoever takes the waiter
	// out of b.waiting is its only sender, so this cannot block.
	w.ch <- d
	return nil
}

// Pending lists the requests currently blocked in this process, oldest first
// so the listing reads as a queue: in the order they were raised. Since is the
// wall clock at that moment; with a clock that only moves forward the order
// is the order of Since, and a clock set back changes Since, not the order.
//
// In-memory only: it reports what THIS process is waiting on, not what a
// previous one left behind. The two sets differ by engine and the difference
// matters. A native run also writes its pause to the pending store, so it
// survives a restart; a bridge call exists only here, because the thing
// waiting on it is an HTTP request a CLI is holding open - a restart kills
// that request, so there would be nothing for a persisted record to resume.
func (b *Broker) Pending() []PendingRequest {
	b.mu.Lock()
	waiting := make([]*waiter, 0, len(b.waiting))
	for _, w := range b.waiting {
		waiting = append(waiting, w)
	}
	b.mu.Unlock()

	// By seq alone: it is taken with since in the same critical section, so
	// it is the opening order whatever the wall clock did meanwhile - a clock
	// set back does not put a later request before an earlier one.
	sort.Slice(waiting, func(i, j int) bool { return waiting[i].seq < waiting[j].seq })
	out := make([]PendingRequest, 0, len(waiting))
	for _, w := range waiting {
		out = append(out, PendingRequest{Request: w.req, Since: w.since, TurnID: w.turn})
	}
	return out
}

type chatGateAttachment struct {
	id   uint64
	gate *Gate
}

// AttachChatGate is deliberately called only by the direct chat bridge.
// Generation checking follows AttachBudget so a late cleanup leaves a new turn alone.
func (b *Broker) AttachChatGate(sessionID string, gate *Gate) func() {
	if sessionID == "" || gate == nil {
		return func() {}
	}
	b.mu.Lock()
	b.seq++
	id := b.seq
	if b.chatGates == nil {
		b.chatGates = make(map[string]chatGateAttachment)
	}
	b.chatGates[sessionID] = chatGateAttachment{id, gate}
	b.mu.Unlock()
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if cur, ok := b.chatGates[sessionID]; ok && cur.id == id {
			delete(b.chatGates, sessionID)
		}
	}
}

// SetChatMode shares the Ask insertion lock: a call crossing the mode change
// is either resolved here or sees the new policy when it enters the queue.
func (b *Broker) SetChatMode(sessionID string, mode agents.ApprovalMode) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	attachment, ok := b.chatGates[sessionID]
	if !ok {
		return false, nil
	}
	if err := attachment.gate.SetMode(mode); err != nil {
		return false, err
	}
	for id, w := range b.waiting {
		if w.req.SessionID == sessionID && w.req.gate == attachment.gate && attachment.gate.markAutomatic(w.req) {
			delete(b.waiting, id)
			// Internal only: Decide still rejects auto as an external human answer.
			w.ch <- DecisionAuto
		}
	}
	return true, nil
}

// AttachInheritedGate registers a room participant's running gate whose
// full_auto is inherited, so a withdrawal by the owning conversation can reach
// it (RevokeInherited). Generation-checked like AttachChatGate.
func (b *Broker) AttachInheritedGate(sessionID string, gate *Gate) func() {
	if sessionID == "" || gate == nil {
		return func() {}
	}
	b.mu.Lock()
	b.seq++
	id := b.seq
	if b.inheritedGates == nil {
		b.inheritedGates = make(map[string]chatGateAttachment)
	}
	b.inheritedGates[sessionID] = chatGateAttachment{id, gate}
	b.mu.Unlock()
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if cur, ok := b.inheritedGates[sessionID]; ok && cur.id == id {
			delete(b.inheritedGates, sessionID)
		}
	}
}

// RevokeInherited drops the inherited full_auto of the named sessions' running
// gates and returns how many it dropped. The broker lock only guards the
// inheritedGates map; it does not order the change against tool calls. An
// inherited gate decides automatic approval itself (Gate.automaticMode), from
// its atomic mode, outside this lock: a call evaluated before the store runs
// under full_auto, every call after it under the base policy. Approvals
// already waiting stay waiting: they were not automatic under full_auto, so
// the base policy cannot resolve them either.
func (b *Broker) RevokeInherited(sessionIDs ...string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	revoked := 0
	for _, sessionID := range sessionIDs {
		if attachment, ok := b.inheritedGates[sessionID]; ok && attachment.gate.RevokeInherited() {
			revoked++
		}
	}
	return revoked
}
