package harness

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"amadeus/internal/router"
)

// Account failover at a request boundary (H3.2c).
//
// A Loop given an AccountFailover (WithAccountFailover) may move the rest of a
// Run to another account when a model request fails because the serving
// account cannot be used now: its quota is spent, it must be paid for, its key
// is refused, or it is rate limited past what the retry policy waits for. The
// failed request is sent again, unchanged, to the next account: the
// conversation is the loop's own, so nothing that already ran (a tool call, an
// earlier response) runs again, and a failed attempt's partial output never
// entered it. The Run is never started over.
//
// What a failover changes inside the Run: the provider later requests go to
// (the main one; a compaction summarizer, WithSummarizer, is a side job and
// keeps its own), and the account the rest of the Run is attributed to - the
// request log, tool receipts and the turn receipt. The account that failed
// gets a turn receipt line of its own with what it spent up to then.
//
// Without one, a Loop's requests, events and errors are byte for byte what
// they were: every other path (rooms, /v1/harness/stream, tasks, the terminal)
// is untouched.

// Failover reasons: AccountFailure.Class, the error_class of the account_switch
// event and of a Run's last error.
const (
	FailoverRateLimited     = "rate_limited"
	FailoverQuotaExhausted  = "quota_exhausted"
	FailoverPaymentRequired = "payment_required"
	FailoverAuth            = "auth"
)

// FailoverClass reports whether err - the final error of a main request, after
// the retry policy - says the serving account cannot be used now, and which
// reason. Only a classified ProviderError counts; its text is never read:
//
//   - quota_exhausted: a 429 the adapter classified as a spent quota
//     (Class "quota_exhausted"), which no wait lifts;
//   - payment_required: HTTP 402;
//   - auth: HTTP 401 or 403;
//   - rate_limited: any other 429. A transient 429 leaves send only once the
//     retries are spent or its Retry-After is longer than the policy waits.
//
// A network or stream failure, a 5xx, a 400 (a context overflow among them), a
// cancellation, a timeout and an unclassified error are not account failures:
// another account would fail the same way, or the stop is the user's.
func FailoverClass(err error) (string, bool) {
	var pe *ProviderError
	if err == nil || !errors.As(err, &pe) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "", false
	}
	switch {
	case pe.Class == FailoverQuotaExhausted:
		return FailoverQuotaExhausted, true
	case pe.Status == http.StatusPaymentRequired:
		return FailoverPaymentRequired, true
	case pe.Status == http.StatusUnauthorized, pe.Status == http.StatusForbidden:
		return FailoverAuth, true
	case pe.Status == http.StatusTooManyRequests:
		return FailoverRateLimited, true
	}
	return "", false
}

// AccountFailure is what AccountFailover is told about a failed request.
type AccountFailure struct {
	// AccountID is the account the request went to.
	AccountID string
	// Class is FailoverClass's reason.
	Class string
	// RetryAfter is the server's Retry-After hint, 0 when it gave none.
	RetryAfter time.Duration
}

// AccountTarget is the account a Run moves to.
type AccountTarget struct {
	AccountID string
	// Provider serves the account: the same adapter, model and endpoint as
	// the one it replaces (the caller's to guarantee).
	Provider Provider
}

// AccountFailover is asked, once per failed request, for the account the
// request goes to next. It is told which account failed and why (and is
// where that account's health is recorded); ok false means there is none
// left, and the Run ends on the failed request's error as it would without a
// failover. The Loop asks it only from the Run's own goroutine.
type AccountFailover func(ctx context.Context, failure AccountFailure) (next AccountTarget, ok bool)

// WithAccountFailover lets a Run move to another account at a request
// boundary (see the top of this file). Nil leaves the Loop as it is.
func WithAccountFailover(f AccountFailover) Option {
	return func(l *Loop) { l.failover = f }
}

// failoverNotice is the account_switch event's human line.
func failoverNotice(from, to, class string) string {
	return fmt.Sprintf("Hesap değişti: %s → %s (%s)", from, to, FailoverReasonText(class))
}

// FailoverReasonText is a failover reason in the words the chat shows.
func FailoverReasonText(class string) string {
	switch class {
	case FailoverQuotaExhausted:
		return "kota doldu"
	case FailoverPaymentRequired:
		return "ödeme gerekli"
	case FailoverAuth:
		return "kimlik reddedildi"
	case FailoverRateLimited:
		return "hız sınırı"
	}
	return class
}

// receiptSegment is the part of a Run one account served: the turn receipt
// line of each account counts only what was spent while it served (base is
// the Run's counters when it took over).
type receiptSegment struct {
	base  RunResult
	start time.Time
}

// since is result's counters minus the segment's base. With no failover the
// base is zero and result comes back unchanged.
func (s receiptSegment) since(result RunResult) RunResult {
	out := result
	out.InputTokens -= s.base.InputTokens
	out.OutputTokens -= s.base.OutputTokens
	out.CacheReadInputTokens -= s.base.CacheReadInputTokens
	out.CacheCreationInputTokens -= s.base.CacheCreationInputTokens
	if result.CostUSD != nil && s.base.CostUSD != nil {
		cost := *result.CostUSD - *s.base.CostUSD
		out.CostUSD = &cost
	}
	return out
}

// completeMain is complete for the Run's own requests: with a failover, a
// request that failed because its account cannot be used is sent again on the
// next account, as many times as the failover hands out one. req is the Run's
// request, whose AccountID follows the switch; seg the serving account's
// receipt segment, closed (its line written) at a switch; result the Run's
// counters so far.
func (l *Loop) completeMain(ctx context.Context, req *RunRequest, seg *receiptSegment, result *RunResult, turn int, preq ProviderRequest, onEvent func(router.StreamEvent)) (ProviderResult, int, error) {
	res, retries, err := l.complete(ctx, *req, turn, preq, onEvent)
	for err != nil && l.failover != nil && ctx.Err() == nil {
		class, ok := FailoverClass(err)
		if !ok {
			break
		}
		var pe *ProviderError
		errors.As(err, &pe)
		next, ok := l.failover(ctx, AccountFailure{AccountID: req.AccountID, Class: class, RetryAfter: pe.RetryAfter})
		if !ok || next.Provider == nil || next.AccountID == "" || next.AccountID == req.AccountID {
			err = &accountsExhausted{class: class, accountID: req.AccountID, err: err}
			break
		}
		from := req.AccountID
		log.Printf("harness: turn %d: hesap kullanılamıyor (%s), istek %s hesabıyla yeniden gönderiliyor", turn, class, next.AccountID)
		// The account that failed keeps what it spent, with the failure.
		l.writeTurnReceipt(*req, seg.since(*result), err, time.Since(seg.start))
		*seg = receiptSegment{base: *result, start: time.Now()}
		l.provider, l.providerInfo = next.Provider, Describe(next.Provider)
		req.AccountID = next.AccountID
		// What the failed request streamed is taken back as a resend's is
		// (provider_retry); a client that knows account_switch also shows the
		// switch.
		now := time.Now()
		onEvent(router.StreamEvent{Type: "provider_retry", Message: failoverNotice(from, next.AccountID, class), RetryAt: now})
		onEvent(router.StreamEvent{
			Type: "account_switch", Message: failoverNotice(from, next.AccountID, class),
			FromAccount: from, ToAccount: next.AccountID, ErrorClass: class,
		})
		var more int
		res, more, err = l.complete(ctx, *req, turn, preq, onEvent)
		retries += more
	}
	return res, retries, err
}

// accountsExhausted is a request's account failure after the failover had no
// account left: the error unchanged (its text, its classification), marked so
// the Run's error event says it (failoverErrorEvent).
type accountsExhausted struct {
	class, accountID string
	err              error
}

func (e *accountsExhausted) Error() string { return e.err.Error() }
func (e *accountsExhausted) Unwrap() error { return e.err }

// failoverErrorEvent is the error event of a Run that ended on a failed
// request or a compaction stop. When no account was left to serve the request
// it also says why and which account failed last (ErrorClass, Account), so a
// client tells a spent account from any other failure without reading the
// text. The text stays what it was; only a Loop with a failover ever marks it.
func (l *Loop) failoverErrorEvent(_ RunRequest, err error) router.StreamEvent {
	ev := router.StreamEvent{Type: "error", Message: err.Error()}
	var exhausted *accountsExhausted
	if errors.As(err, &exhausted) {
		ev.ErrorClass, ev.Account = exhausted.class, exhausted.accountID
	}
	return ev
}
