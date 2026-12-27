package harness

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sync"
	"syscall"
	"time"

	"amadeus/internal/receipt"
)

// A separate model for compaction summaries (H3.2a).
//
// With a Summarizer wired the summary stage tries it first and falls back to
// the session's own model - which then runs exactly as it does without one -
// when the summarizer cannot be used or gives nothing usable:
//
//   - its window is unknown, or the request does not fit in it next to the
//     summary's output cap (a model that silently truncates is the risk this
//     guards against: a summary of half a conversation would replace all of
//     it);
//   - it fails (any error but the context's own), answers empty, stops at
//     the output cap (StopMaxTokens: the summary's end is missing), answers
//     with a tool call, or its summary does not make the conversation
//     smaller - or, outside a manual compaction, not small enough to be at
//     or below the threshold;
//   - it reports far fewer input tokens than the request holds: the server
//     cut the input (summarizerTruncationPercent).
//
// A cancelled context never falls back: the stop is the user's.
//
// Its requests are its own: recorded under its account and adapter, written
// to its own receipt line, and kept out of the turn's counters and the
// session's receipt.
//
// Its errors never reach the log, its receipt line or the request log as the
// provider's own text (sideErrorText): an endpoint the user picked may echo
// the request - the conversation, a URL - in an error body.

// summarizerMaxRetries bounds the summarizer's resends. A side job must not
// hold the turn: the session's model is right behind it.
const summarizerMaxRetries = 1

// summarizerTruncationPercent: a summary is refused when the summarizer
// reports fewer input tokens than this share of the request's estimate.
//
// The estimate is pessimistic by design (3 bytes per token, compact_measure);
// real tokenizers count English prose and code at about 3.5 to 5 bytes per
// token, so an honest count lands at 60 % of the estimate or more, and Turkish
// text (2-byte letters) above 100 %. Half leaves room for that spread. A
// truncating server (Ollama past num_ctx) reports what it kept - near its
// window, typically a small fraction of a conversation large enough to
// compact. A server that counts a cached prefix out of its number (Ollama
// does) can push an honest count below the line: the summary is then refused
// and the session's model writes it, the safe side of the mistake.
const summarizerTruncationPercent = 50

// summarizerTruncationMinTokens: below this estimate the check is skipped;
// fixed per-request framing dominates such small counts.
const summarizerTruncationMinTokens = 1_024

// Summarizer is a model that writes compaction summaries in place of the
// session's own (WithSummarizer).
type Summarizer struct {
	Provider Provider
	Model    string
	// AccountID and Brand name the account it is served by, for the request
	// log and its receipt line.
	AccountID string
	Brand     string
	// ContextWindow returns its context window in tokens; 0 is unknown and
	// keeps it unused. Asked at most once per Loop, and only when a summary
	// is about to be requested.
	ContextWindow func() int
}

// WithSummarizer makes s write compaction summaries, with the session's own
// model as the fallback. A Summarizer without a provider or model is ignored.
func WithSummarizer(s Summarizer) Option {
	return func(l *Loop) {
		if s.Provider == nil || s.Model == "" {
			return
		}
		l.summarizer = &summarizerState{Summarizer: s, info: Describe(s.Provider)}
	}
}

type summarizerState struct {
	Summarizer
	info       ProviderInfo
	windowOnce sync.Once
	window     int
}

func (s *summarizerState) contextWindow() int {
	s.windowOnce.Do(func() {
		if s.ContextWindow != nil {
			s.window = s.ContextWindow()
		}
	})
	return s.window
}

// requestTarget is who a request goes to: the provider, how it is retried,
// and the account and adapter it is recorded under.
type requestTarget struct {
	provider  Provider
	info      ProviderInfo
	model     string
	accountID string
	brand     string
	retry     RetryPolicy
	// giveUp, when set, ends the retrying early for err.
	giveUp func(err error) bool
	// side marks the summarizer's target.
	side bool
}

// mainTarget is the session's own provider; accountID is the run's.
func (l *Loop) mainTarget(accountID string) requestTarget {
	return requestTarget{provider: l.provider, info: l.providerInfo, model: l.model, accountID: accountID, retry: l.retry}
}

// summarizerTarget is the summarizer's: at most summarizerMaxRetries resends
// with the Loop's own waits, none at all when nothing listens on the port (a
// local server that is not running will not start in a second).
func (l *Loop) summarizerTarget() requestTarget {
	s := l.summarizer
	retry := l.retry
	retry.MaxRetries = min(retry.MaxRetries, summarizerMaxRetries)
	return requestTarget{
		provider: s.Provider, info: s.info, model: s.Model, accountID: s.AccountID, brand: s.Brand,
		retry: retry, giveUp: connectionRefused, side: true,
	}
}

func connectionRefused(err error) bool { return errors.Is(err, syscall.ECONNREFUSED) }

// summaryRequestEstimate is the estimate of the summary request built from
// src (summarize): the prefix, the text-only conversation and the instruction.
// The conversation as summarizeWith sends it: memory updates included
// (withMemoryNotes), or the truncation check would be optimistic.
func summaryRequestEstimate(system string, schemas []ToolSchema, src []Message) int {
	return estimatePrefix(system, schemas) + estimateMessages(withMemoryNotes(textOnlyMedia(src)), mediaCost{}) +
		estimateMessage(Message{Role: RoleUser, Content: summaryInstruction(src)}, mediaCost{})
}

// truncatedInput reports whether res counts far fewer input tokens than the
// request's estimate (summarizerTruncationPercent). A response that counts
// none says nothing.
func truncatedInput(res ProviderResult, estimate int) (int, bool) {
	reported := res.InputTokens + res.CacheReadInputTokens + res.CacheCreationInputTokens
	if reported <= 0 || estimate < summarizerTruncationMinTokens {
		return reported, false
	}
	return reported, reported*100 < estimate*summarizerTruncationPercent
}

// writeSummarizerReceipt writes the summarizer request's own receipt line:
// its account, brand and model, its tokens and cost. Not the session's line -
// a summary written elsewhere must not be billed to the session's account.
func (l *Loop) writeSummarizerReceipt(req RunRequest, t requestTarget, res ProviderResult, err error, elapsed time.Duration) {
	if l.receipts == nil {
		return
	}
	canceled := errors.Is(err, context.Canceled)
	spent := res.InputTokens + res.OutputTokens + res.CacheReadInputTokens + res.CacheCreationInputTokens
	if canceled && spent == 0 {
		return
	}
	rec := receipt.Receipt{
		Timestamp:                time.Now(),
		AccountID:                t.accountID,
		Brand:                    t.brand,
		Model:                    t.model,
		Result:                   receipt.ResultSuccess,
		DurationMs:               elapsed.Milliseconds(),
		InputTokens:              res.InputTokens,
		OutputTokens:             res.OutputTokens,
		CacheReadInputTokens:     res.CacheReadInputTokens,
		CacheCreationInputTokens: res.CacheCreationInputTokens,
		CostUSD:                  res.CostUSD,
		SessionID:                req.SessionID,
		AgentID:                  req.AgentID,
	}
	req.Receipt.Apply(&rec)
	var pe *ProviderError
	switch {
	case canceled:
		rec.Result, rec.ErrorMessage = receipt.ResultCanceled, "iptal edildi"
	case err != nil && errors.As(err, &pe) && pe.Status == http.StatusTooManyRequests:
		rec.Result, rec.ErrorMessage = receipt.ResultRateLimited, sideErrorText(err)
	case err != nil:
		rec.Result, rec.ErrorMessage = receipt.ResultError, sideErrorText(err)
	}
	_ = l.receipts.Write(rec)
}

// Fallback reasons: one short line each, on the compact event
// (StreamEvent.CompactFallback) and in a manual compaction's Note. Never a
// provider's own error text: that can carry a URL or worse.
const (
	fallbackWindowUnknown = "yan iş modelinin bağlam penceresi bilinmiyor"
	fallbackDoesNotFit    = "konuşma yan iş modelinin bağlam penceresine sığmıyor"
	fallbackEmpty         = "yan iş modeli boş özet döndürdü"
	fallbackNoGain        = "yan iş modelinin özeti konuşmayı küçültmedi"
	fallbackNotEnough     = "yan iş modelinin özeti konuşmayı yeterince küçültmedi"
	fallbackCutOff        = "yan iş modelinin özeti yarıda kesildi"
	fallbackToolCall      = "yan iş modeli özet yerine araç çağırdı"
)

// sideErrorText is what the summarizer's failure is recorded as - in the log,
// its receipt line and the request log: the error's class and HTTP status,
// never the provider's text.
func sideErrorText(err error) string {
	var pe *ProviderError
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.Canceled):
		return "iptal edildi"
	case errors.Is(err, context.DeadlineExceeded):
		return "zaman aşımı"
	case connectionRefused(err):
		return "yan iş sağlayıcısına bağlanılamadı"
	case errors.As(err, &pe) && pe.Status != 0:
		return fmt.Sprintf("yan iş sağlayıcı hatası (sınıf %s, HTTP %d)", errorClass(err), pe.Status)
	}
	return fmt.Sprintf("yan iş sağlayıcı hatası (sınıf %s)", errorClass(err))
}

// summarizerRequestKey marks the context of the summarizer's own request,
// on top of withCompactionRequest.
type summarizerRequestKey struct{}

func withSummarizerRequest(ctx context.Context) context.Context {
	return context.WithValue(ctx, summarizerRequestKey{}, true)
}

// IsSummarizerRequest reports whether ctx is that of a compaction summarizer's
// request (WithSummarizer), never the session's own model. An adapter whose
// wire reports the output cap in a way it otherwise leaves out of
// ProviderResult (Ollama's done_reason "length") reports StopMaxTokens for
// this request alone, so the session's own requests stay byte for byte what
// they were.
func IsSummarizerRequest(ctx context.Context) bool {
	on, _ := ctx.Value(summarizerRequestKey{}).(bool)
	return on
}

func fallbackFailed(err error) string {
	if errors.Is(err, errEmptySummary) {
		return fallbackEmpty
	}
	if connectionRefused(err) {
		return "yan iş modelinin sunucusuna bağlanılamadı"
	}
	return fmt.Sprintf("yan iş modeli hata verdi (%s)", errorClass(err))
}

func fallbackTruncated(reported, estimate int) string {
	return fmt.Sprintf("yan iş modeli girdinin bir kısmını kırpmış görünüyor (bildirilen %d token, beklenen yaklaşık %d)", reported, estimate)
}

// logFallback says in the log why the summarizer was not used, with the
// error's safe description (sideErrorText) when there was one.
func (s *summarizerState) logFallback(reason string, err error) {
	if err != nil {
		log.Printf("harness: sıkıştırma özeti yan iş modeliyle (%s) yazılamadı, ana model yazacak: %s: %s", s.Model, reason, sideErrorText(err))
		return
	}
	log.Printf("harness: sıkıştırma özeti yan iş modeliyle (%s) yazılamadı, ana model yazacak: %s", s.Model, reason)
}
