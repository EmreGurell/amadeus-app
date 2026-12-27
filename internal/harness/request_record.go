package harness

import (
	"context"
	"fmt"
	"log"
	"time"

	"amadeus/internal/router"
)

// RequestRecorder keeps every request the loop sends to a provider, in the
// exact form the provider received it, together with what came back (H2.1a).
//
// The loop only ever produces records; reading them back (reconstruction,
// listings) belongs to the implementation - internal/harness/requestlog is the
// SQLite one. The interface lives here, on the consumer side, so this package
// never imports its storage.
//
// Records are what was SENT: tool outputs are already masked by redact.Text
// before they become messages, and nothing is masked a second time on the way
// into the log, because a re-masked record would no longer be the request the
// model saw. The user's prompt and the system prompt are stored as they are.
type RequestRecorder interface {
	// RecordRequest stores one request before it is first sent and returns
	// the id its response will be attached to.
	RecordRequest(ctx context.Context, rec RequestRecord) (string, error)
	// RecordResponse attaches the outcome of the request id names - the
	// successful result, or the final error after any retries.
	RecordResponse(ctx context.Context, id string, rec ResponseRecord) error
}

// RequestRecord is one provider request as it was handed to Provider.Complete.
type RequestRecord struct {
	SessionID string
	AgentID   string
	AccountID string
	// Adapter is the serving adapter's name (ProviderInfo.Name, e.g.
	// "anthropic-messages"); UnknownProvider for a Provider that does not
	// describe itself. It says which code turned Request into bytes on the
	// wire, which the request alone does not.
	Adapter string
	// TurnSeq is the loop turn (1-based) within the Run that sent it. A
	// Resume continues as a new Run, so it restarts at 1; the store's own
	// per-session sequence is the global order.
	TurnSeq int
	// Request is the complete request: System, Messages, Images, Tools,
	// Model and MaxTokens, unmodified.
	Request   ProviderRequest
	CreatedAt time.Time
}

// ResponseRecord is how a recorded request ended.
type ResponseRecord struct {
	// OK reports success; Result is meaningful only then. A failed attempt's
	// partial result is never recorded, matching what the loop itself keeps.
	OK     bool
	Result ProviderResult
	// Error and ErrorClass describe the final failure (after retries) when
	// OK is false. ErrorClass is the same label the retry log uses.
	Error      string
	ErrorClass string
	// Retries is how many times the identical request was resent.
	Retries int
	// Duration spans the first send to the final outcome, retry waits
	// included.
	Duration  time.Duration
	CreatedAt time.Time
}

// WithRequestRecorder records every provider request and its outcome. A nil
// recorder leaves the loop exactly as it is without this option.
func WithRequestRecorder(r RequestRecorder) Option {
	return func(l *Loop) { l.recorder = r }
}

// complete sends one turn's request through send, recording it first and its
// outcome after when a recorder is configured.
//
// Recording here, around the retry loop, gives one record per logical
// request: a resend is the same request, so it only bumps Retries on the
// response. Run and Resume both reach the provider only through this function,
// so both are covered without either knowing about the recorder.
//
// A recording failure never fails the turn - the user's work matters more
// than its log. Each failure is logged once and the turn carries on; a request
// that could not be stored gets no response row either.
func (l *Loop) complete(ctx context.Context, run RunRequest, turn int, req ProviderRequest, onEvent func(router.StreamEvent)) (ProviderResult, int, error) {
	return l.completeVia(ctx, l.mainTarget(run.AccountID), run, turn, req, onEvent)
}

// completeVia is complete against target t: a compaction summarizer's
// request (WithSummarizer) is recorded under its own account and adapter,
// never the session's.
func (l *Loop) completeVia(ctx context.Context, t requestTarget, run RunRequest, turn int, req ProviderRequest, onEvent func(router.StreamEvent)) (ProviderResult, int, error) {
	if l.recorder == nil || run.SessionID == "" {
		return l.sendVia(ctx, t, turn, req, onEvent)
	}
	// The log must outlive a cancelled turn: a request the user aborted is
	// still a request the model received.
	recCtx := context.WithoutCancel(ctx)
	start := time.Now()
	id, err := l.recordRequest(recCtx, RequestRecord{
		SessionID: run.SessionID,
		AgentID:   run.AgentID,
		AccountID: t.accountID,
		Adapter:   t.info.Name,
		TurnSeq:   turn,
		Request:   req,
		CreatedAt: start,
	})
	if err != nil {
		log.Printf("harness: turn %d: istek günlüğe yazılamadı, tur sürüyor: %v", turn, err)
	}

	res, retries, sendErr := l.sendVia(ctx, t, turn, req, onEvent)

	if err == nil {
		rec := ResponseRecord{OK: sendErr == nil, Retries: retries, Duration: time.Since(start), CreatedAt: time.Now()}
		if sendErr == nil {
			rec.Result = res
		} else {
			rec.Error, rec.ErrorClass = sendErr.Error(), errorClass(sendErr)
			if t.side {
				// Never the summarizer's provider text (sideErrorText).
				rec.Error = sideErrorText(sendErr)
			}
		}
		if err := l.recordResponse(recCtx, id, rec); err != nil {
			log.Printf("harness: turn %d: yanıt günlüğe yazılamadı, tur sürüyor: %v", turn, err)
		}
	}
	return res, retries, sendErr
}

// recordRequest and recordResponse turn a panicking recorder into an error:
// the log is an observer, and an observer's bug must not take the turn down.
func (l *Loop) recordRequest(ctx context.Context, rec RequestRecord) (id string, err error) {
	defer func() {
		if r := recover(); r != nil {
			id, err = "", fmt.Errorf("kaydedici panikledi: %v", r)
		}
	}()
	return l.recorder.RecordRequest(ctx, rec)
}

func (l *Loop) recordResponse(ctx context.Context, id string, rec ResponseRecord) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("kaydedici panikledi: %v", r)
		}
	}()
	return l.recorder.RecordResponse(ctx, id, rec)
}
