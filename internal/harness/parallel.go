package harness

import (
	"context"
	"fmt"
	"log"
	"runtime/debug"
	"time"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

// maxParallelTools caps how many calls of one batch run at the same time
// (H2.6). Eight covers the batches models actually send (a handful of Reads
// and Greps) while keeping one turn from opening dozens of files or
// connections at once; a longer batch still runs as one batch, the rest wait
// for a free slot in the order they were asked.
const maxParallelTools = 8

// runCalls executes one turn's tool calls (or what is left of one after a
// resume) and returns the conversation with one tool message per executed
// call appended, in the order the model asked for them, plus how many ran.
//
// Calls are scheduled in the model's order. A run of two or more consecutive
// calls that are parallel-safe AND that the gate lets through without asking
// is one batch and runs together (executeBatch); every other call - one that
// writes, runs a command, will ask a human, is refused, or is a lone
// parallel-safe call - runs alone through execute, exactly as before H2.6,
// and is a barrier: nothing after it starts before it has finished, and it
// does not start before everything in front of it has. [Read, Read, Edit,
// Grep, Read] runs as (Read || Read), Edit, (Grep || Read).
//
// Why everything that is not a batch stays sequential, all three reasons
// load-bearing: approval prompts stay one at a time so the user is never
// handed two decisions at once (and savePending/Resume keep a single parked
// call with a well-defined rest); two edits to the same file cannot race;
// and a failure is attributable to one call rather than to a batch.
//
// A canceled ctx is checked before each call or batch starts; the calls
// already running see it and return, and the error is ctx.Err(). Calls that
// never started leave no tool message, the same as the sequential loop.
func (l *Loop) runCalls(ctx context.Context, req RunRequest, messages []Message, calls []ToolCall, onEvent func(router.StreamEvent)) ([]Message, int, error) {
	ran := 0
	for i := 0; i < len(calls); {
		if ctx.Err() != nil {
			return messages, ran, ctx.Err()
		}
		if end := l.batchEnd(calls, i); end-i >= 2 {
			var n int
			messages, n = l.executeBatch(ctx, req, messages, calls[i:end], onEvent)
			ran += n
			i += n
			// A batch stops short for two reasons: cancellation, or a call
			// the gate would no longer let through unasked (executeBatch).
			// The second leaves that call for the next round, which now
			// finds it not batchable and runs it alone through execute -
			// the path that parks an approval properly (savePending).
			if ctx.Err() != nil {
				return messages, ran, ctx.Err()
			}
			continue
		}
		messages = append(messages, l.execute(ctx, req, messages, calls[i], calls[i+1:], onEvent))
		ran++
		i++
	}
	return messages, ran, nil
}

// batchEnd returns the end (exclusive) of the run of batchable calls that
// starts at i; end == i when calls[i] is not batchable.
//
// Decided right before the run starts, not for the whole turn up front: an
// earlier sequential call may have been approved for the session, and that
// grant changes what the gate would ask. Nothing inside a batch can change
// the gate's answer for the next call in it (parallel-safe tools grant
// nothing), so judging the whole run at its start is the same as judging each
// call just before it.
func (l *Loop) batchEnd(calls []ToolCall, i int) int {
	end := i
	for end < len(calls) && l.batchable(calls[end]) {
		end++
	}
	return end
}

// batchable reports whether call may join a parallel batch: its tool is
// parallel-safe and the gate would let it through without a human and
// without refusing it (a blocklisted call never asks, so WouldAsk alone is
// not enough).
//
// Judged on what would run (resolveCall, H2.9d): a CallTool call is as
// batchable as its target; one that names no deferred tool runs alone,
// through execute, which refuses it.
func (l *Loop) batchable(model ToolCall) bool {
	lc := l.resolveCall(model)
	if lc.refused != nil || !l.registry.ParallelSafe(lc.call.Name) {
		return false
	}
	// A call the plan lock refuses runs alone, through execute, which refuses
	// it (WithPlanLock).
	if _, refused := l.planRefusal(lc.call); refused {
		return false
	}
	if l.gate == nil {
		return true
	}
	req, ask := l.gate.WouldAsk(lc.call)
	return !ask && req.Risk != approval.RiskBlocked
}

// batchSlot is one call of a batch. Filled by the loop goroutine (gate) and
// by the call's own goroutine (result, elapsed); the done channel orders the
// two, so the loop goroutine reads a slot only after its goroutine finished.
type batchSlot struct {
	call     loopCall
	decision string
	res      tools.Result
	start    time.Time
	elapsed  time.Duration
}

// executeBatch runs calls (all batchable) at the same time, at most
// maxParallelTools at once, and returns messages with their tool messages
// appended in the order the model asked, plus how many ran.
//
// Only the tools' Execute runs off the loop goroutine. Everything with an
// ordering or a shared-state contract stays on it, in the model's order: the
// gate's Evaluate (same audit lines in the same order as the sequential
// path), the tool_use event (emitted as each call starts), and finishCall -
// masking, the tool_result event, the receipt, the history line, the message.
// onEvent, the receipt writer and the history store are therefore never
// called concurrently, exactly as before.
//
// tool_result events come in the model's order too: a result is reported as
// soon as it and every call before it have finished. The terminal renderer
// prints a result under the most recent card with no call id to go by, so
// completion order would print one file's contents under another's name;
// the journal, the session log and the clients pair by CallID and are
// indifferent.
//
// A tool that panics does not take the process down with it: Registry.
// Dispatch turns a tool's panic into an error result on every path. The
// recover in startBatchCall is the net under that one, for whatever else
// runs on the call's goroutine.
func (l *Loop) executeBatch(ctx context.Context, req RunRequest, messages []Message, calls []ToolCall, onEvent func(router.StreamEvent)) ([]Message, int) {
	slots := make([]batchSlot, len(calls))
	finished := make([]bool, len(calls))
	done := make(chan int, len(calls)) // buffered: a finishing call never waits on the loop

	// limit is where the batch ends. It starts as the whole run and shrinks
	// when a call that was batchable when the run was judged no longer is by
	// the time its turn to start comes: the approval mode can change while
	// earlier calls run (the user switches it live), and a batch longer than
	// maxParallelTools starts its later calls late. Such a call must not be
	// evaluated here - an Evaluate that asks would wait for a human on this
	// path without savePending, and hold back the results before it. The
	// batch ends in front of it and runCalls takes it from there.
	limit := len(calls)
	launched, running, reported := 0, 0, 0
	for {
		for launched < limit && running < maxParallelTools && ctx.Err() == nil {
			if launched > 0 && !l.batchable(calls[launched]) {
				limit = launched
				break
			}
			l.startBatchCall(ctx, req, &slots[launched], calls[launched], launched, done, onEvent)
			launched++
			running++
		}
		for reported < launched && finished[reported] {
			s := &slots[reported]
			messages = append(messages, l.finishCall(ctx, req, s.call, s.res, s.decision, s.elapsed, onEvent))
			reported++
		}
		// Everything started has been reported, and nothing more will start:
		// either the batch is through or the context ended it.
		if reported == launched && (launched == limit || ctx.Err() != nil) {
			return messages, reported
		}
		finished[<-done] = true
		running--
	}
}

// startBatchCall announces call, passes it through the gate on the loop
// goroutine, and starts its Execute on a goroutine of its own. A call the
// gate refuses after all (a filesystem grant that fails) finishes at once
// with the gate's result, like on the sequential path.
func (l *Loop) startBatchCall(ctx context.Context, req RunRequest, s *batchSlot, model ToolCall, idx int, done chan<- int, onEvent func(router.StreamEvent)) {
	// Resolved first, as in execute (loopCall, H2.9d).
	call := l.resolveCall(model)
	onEvent(call.useEvent())
	s.call, s.start, s.decision = call, time.Now(), string(approval.DecisionAuto)
	if call.refused != nil {
		// batchable keeps such a call out of a batch; refused here anyway.
		s.decision, s.res, s.elapsed = DecisionProxyRefused, *call.refused, time.Since(s.start)
		done <- idx
		return
	}
	toolCall := call.call

	callCtx, cleanup := ctx, func() {}
	// The plan lock before the gate, as in execute (WithPlanLock).
	if res, refused := l.planRefusal(toolCall); refused {
		s.decision, s.res, s.elapsed = DecisionPlanLocked, res, time.Since(s.start)
		done <- idx
		return
	}
	if l.gate != nil {
		approvalID := approval.NewID()
		outcome := l.gate.Evaluate(ctx, req.SessionID, approvalID, toolCall)
		s.decision = string(outcome.Decision)
		if !outcome.Allowed {
			s.res, s.elapsed = outcome.Result, time.Since(s.start)
			done <- idx
			return
		}
		callCtx, cleanup = l.gate.CallContext(ctx, approvalID)
		callCtx = tools.WithCallApproval(callCtx, tools.CallApproval{ID: approvalID, Decision: string(outcome.Decision), External: outcome.Request.External})
	}

	go func() {
		defer func() {
			if p := recover(); p != nil {
				log.Printf("harness: %s aracı paniğe düştü (çağrı %s): %v\n%s", call.Name, call.ID, p, debug.Stack())
				s.res = tools.Result{
					Output:  fmt.Sprintf("%s aracı beklenmedik bir hatayla durdu; bu çağrının sonucu yok (%v)", call.Name, p),
					IsError: true,
				}
			}
			cleanup()
			s.elapsed = time.Since(s.start)
			done <- idx
		}()
		s.res = l.dispatch(callCtx, toolCall)
	}()
}
