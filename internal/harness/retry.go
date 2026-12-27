package harness

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ProviderError is a provider failure the adapter has classified.
//
// The adapters already build human-readable messages; this type carries the
// one decision the loop needs on top of the text - whether sending the same
// request again could succeed - without the loop parsing that text. Error()
// is the wrapped error's message unchanged, so classification adds no noise to
// what the user, the event stream and the logs already showed.
//
// Measured cause (2026-11-13 benchmark): 3 of 24 native runs died on a single
// "unexpected EOF" or a Cloudflare 520, unrelated to the task. Those are the
// cases this type exists to tell apart from a 401 that will fail every time.
type ProviderError struct {
	// Class is a short, stable label for logs: "http_503", "stream_read",
	// "network", "overloaded_error", ...
	Class string
	// Status is the HTTP status when the failure was one, 0 otherwise.
	Status int
	// RetryAfter is the server's own Retry-After hint, 0 when absent.
	RetryAfter time.Duration
	// Transient reports whether retrying the identical request may succeed.
	Transient bool
	Err       error
}

func (e *ProviderError) Error() string { return e.Err.Error() }
func (e *ProviderError) Unwrap() error { return e.Err }

// Retryable reports whether the request may succeed if sent again.
func (e *ProviderError) Retryable() bool { return e.Transient }

// IsRetryable reports whether err carries a transient classification. An
// unclassified error is NOT retryable: an adapter that did not say otherwise
// keeps today's fail-fast behavior.
func IsRetryable(err error) bool {
	var pe *ProviderError
	return errors.As(err, &pe) && pe.Transient
}

// Transient marks err as worth retrying.
func Transient(class string, err error) error {
	return &ProviderError{Class: class, Transient: true, Err: err}
}

// Permanent marks err as final.
func Permanent(class string, err error) error {
	return &ProviderError{Class: class, Err: err}
}

// transientStatuses are the HTTP statuses a retry can fix: request timeout,
// conflict, too early, rate limit, and server/edge failures including
// Cloudflare's 520-524 and Anthropic's 529 overload. Every other status -
// 400, 401, 403, 404, 413, 422, 402 billing and anything unlisted - is final.
var transientStatuses = map[int]bool{
	408: true, 409: true, 425: true, 429: true,
	500: true, 502: true, 503: true, 504: true,
	520: true, 521: true, 522: true, 523: true, 524: true,
	529: true,
}

// TransientStatus reports whether an HTTP status is worth retrying.
func TransientStatus(status int) bool { return transientStatuses[status] }

// HTTPError classifies a non-200 response. Retry-After is read from header;
// transient may be forced false by the caller for a status that is
// transient in general but final in this body (quota exhaustion on a 429).
func HTTPError(status int, header http.Header, err error) *ProviderError {
	return &ProviderError{
		Class:      "http_" + strconv.Itoa(status),
		Status:     status,
		RetryAfter: ParseRetryAfter(header.Get("Retry-After"), time.Now()),
		Transient:  TransientStatus(status),
		Err:        err,
	}
}

// maxRetryAfterHint bounds what ParseRetryAfter returns. It only has to be
// larger than any policy's MaxRetryAfter so "too long to wait" stays visible.
const maxRetryAfterHint = 24 * time.Hour

// ParseRetryAfter reads a Retry-After value: delay-seconds or an HTTP date.
// Anything unparseable or in the past is 0 (no hint).
func ParseRetryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if secs, err := strconv.ParseFloat(v, 64); err == nil {
		// NaN fails both comparisons' intent, so test for the valid range
		// instead of the invalid one; a huge or infinite value is clamped
		// before it can overflow time.Duration.
		if !(secs > 0) {
			return 0
		}
		if secs > maxRetryAfterHint.Seconds() {
			return maxRetryAfterHint
		}
		return time.Duration(secs * float64(time.Second))
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := t.Sub(now); d > maxRetryAfterHint {
			return maxRetryAfterHint
		} else if d > 0 {
			return d
		}
	}
	return 0
}

// TransportError classifies a failure of client.Do: the request never got a
// response. ctx is the request's context - when it is done, the failure is
// the caller's cancellation or deadline, which is final by definition.
func TransportError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return Permanent("canceled", err)
	}
	if transientNetErr(err) {
		return Transient("network", err)
	}
	return Permanent("network", err)
}

// WithoutURL is what an adapter wraps a failed client.Do in: err with neither
// the request's URL (*url.Error) nor the server's name or address in its
// text. A base URL may carry a secret (a gateway key, a tenant token, a
// private host) that redact.Text does not know, and this text reaches the
// stream, the receipts, the request log, the saved conversation and the log.
// The text says only what kind of failure it was (transportFailure); the
// inner error stays underneath, so every classification transientNetErr and
// errors.Is/As make is unchanged, and the timeout flag is kept.
func WithoutURL(err error) error {
	ue, ok := err.(*url.Error)
	if !ok {
		return err
	}
	timeout := ue.Timeout()
	inner := ue.Err
	for {
		next, ok := inner.(*url.Error)
		if !ok {
			break
		}
		inner = next.Err
	}
	if inner == nil {
		inner = errors.New("istek başarısız")
	}
	return requestError{err: inner, timeout: timeout, text: transportFailure(inner, timeout)}
}

// requestError is a *url.Error without its URL (WithoutURL). It is a
// net.Error, like the error it replaces. Its text is only what kind of
// failure it was (transportFailure): the inner error's own text names the
// host, its address or the port (a DNS error, a refused dial), so it is
// kept for errors.Is/As and never printed.
type requestError struct {
	err     error
	timeout bool
	text    string
}

// transportFailure is the fixed text for a request that got no response:
// no host, address, port or URL, whatever the inner error says.
func transportFailure(err error, timeout bool) string {
	var dnsErr *net.DNSError
	var certErr *tls.CertificateVerificationError
	var unknownAuth x509.UnknownAuthorityError
	var hostErr x509.HostnameError
	var invalid x509.CertificateInvalidError
	var record tls.RecordHeaderError
	var alert tls.AlertError
	switch {
	case errors.Is(err, context.Canceled):
		// The stop's own text: the chat client reads it as stopped.
		return context.Canceled.Error()
	// Before the DNS case: a lookup that timed out did not find the name
	// missing.
	case timeout, isNetTimeout(err), errors.Is(err, context.DeadlineExceeded), errors.Is(err, syscall.ETIMEDOUT):
		return "zaman aşımı"
	case errors.As(err, &dnsErr):
		return "sunucu adı çözülemedi"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "bağlantı reddedildi"
	case errors.As(err, &certErr), errors.As(err, &unknownAuth), errors.As(err, &hostErr), errors.As(err, &invalid),
		errors.As(err, &record), errors.As(err, &alert),
		// net/http's own text for a TLS request a plain server answered.
		strings.Contains(err.Error(), "HTTP response to HTTPS client"):
		return "TLS hatası"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, syscall.ECONNRESET),
		errors.Is(err, syscall.ECONNABORTED), errors.Is(err, syscall.EPIPE):
		return "bağlantı kesildi"
	default:
		return noConnectionText
	}
}

// noConnectionText is transportFailure's text for a failure it has no name for.
const noConnectionText = "bağlantı kurulamadı"

// WithoutAddress is WithoutURL for a failed read of an accepted response body:
// such an error ("read tcp a->b: ...") names both ends of the connection, so
// only its kind is said (transportFailure). The error stays underneath for
// errors.Is/As and its timeout flag is kept, so StreamError classifies it as
// before. An over-long line and a body that is not the JSON expected say
// nothing about the connection and are returned as they are.
func WithoutAddress(err error) error {
	var syntax *json.SyntaxError
	var mistyped *json.UnmarshalTypeError
	if err == nil || errors.Is(err, bufio.ErrTooLong) || errors.As(err, &syntax) || errors.As(err, &mistyped) {
		return err
	}
	timeout := isNetTimeout(err)
	text := transportFailure(err, timeout)
	if text == noConnectionText {
		// The connection was there: the response had begun.
		text = "bağlantı hatası"
	}
	return requestError{err: err, timeout: timeout, text: text}
}

func (e requestError) Error() string   { return e.text }
func (e requestError) Unwrap() error   { return e.err }
func (e requestError) Timeout() bool   { return e.timeout }
func (e requestError) Temporary() bool { return false }

// StreamError classifies a failure while reading an already-accepted response
// body: a connection cut mid-stream. The partial response is discarded by the
// loop, so retrying is safe; only cancellation and an over-long line (which
// would repeat identically) are final.
func StreamError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return Permanent("canceled", err)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) && !isNetTimeout(err) {
		return Permanent("canceled", err)
	}
	if errors.Is(err, bufio.ErrTooLong) {
		return Permanent("stream_too_long", err)
	}
	return Transient("stream_read", err)
}

func transientNetErr(err error) bool {
	// A certificate the client rejects will be rejected again.
	var certErr *tls.CertificateVerificationError
	var unknownAuth x509.UnknownAuthorityError
	var hostErr x509.HostnameError
	var invalid x509.CertificateInvalidError
	if errors.As(err, &certErr) || errors.As(err, &unknownAuth) || errors.As(err, &hostErr) || errors.As(err, &invalid) {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		// NXDOMAIN is a configuration problem; a resolver timeout is not.
		return dnsErr.IsTimeout || dnsErr.IsTemporary
	}
	switch {
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF),
		errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.ECONNREFUSED),
		errors.Is(err, syscall.ECONNABORTED), errors.Is(err, syscall.EPIPE),
		errors.Is(err, syscall.ETIMEDOUT), errors.Is(err, syscall.EHOSTUNREACH),
		errors.Is(err, syscall.ENETUNREACH):
		return true
	}
	if isNetTimeout(err) {
		return true
	}
	var opErr *net.OpError
	return errors.As(err, &opErr)
}

func isNetTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// RetryPolicy decides how often and how long the loop waits before resending
// a request that failed transiently. One place for the constants; tests
// inject Sleep and Jitter so nothing really sleeps.
type RetryPolicy struct {
	// MaxRetries is the number of resends after the first request.
	MaxRetries int
	// BaseDelay doubles per retry: 1s, 2s, 4s, 8s with the defaults.
	BaseDelay time.Duration
	// MaxDelay caps the computed backoff.
	MaxDelay time.Duration
	// MaxRetryAfter is the longest Retry-After hint worth waiting for; a
	// longer one ends the retrying (see TooLongToWait).
	MaxRetryAfter time.Duration
	// Jitter scales a computed backoff; nil uses ±20% random.
	Jitter func(time.Duration) time.Duration
	// Sleep waits d or until ctx is done; nil uses a real timer.
	Sleep func(ctx context.Context, d time.Duration) error
}

// DefaultRetryPolicy is the policy every Loop starts with.
func DefaultRetryPolicy() RetryPolicy {
	return RetryPolicy{
		MaxRetries:    4,
		BaseDelay:     time.Second,
		MaxDelay:      30 * time.Second,
		MaxRetryAfter: 60 * time.Second,
	}
}

// TooLongToWait reports whether the server asked for a pause longer than this
// policy is willing to sit through. A usage limit that resets in hours arrives
// as a 429 with such a hint; resending sooner than asked cannot succeed, so
// the loop gives up at once instead of burning its retries.
func (p RetryPolicy) TooLongToWait(err error) bool {
	var pe *ProviderError
	return errors.As(err, &pe) && p.MaxRetryAfter > 0 && pe.RetryAfter > p.MaxRetryAfter
}

// Delay is the wait before retry number n (1-based) after err. Callers check
// TooLongToWait first, so a Retry-After hint reaching here is within the cap.
func (p RetryPolicy) Delay(n int, err error) time.Duration {
	var pe *ProviderError
	if errors.As(err, &pe) && pe.RetryAfter > 0 {
		d := pe.RetryAfter
		if p.MaxRetryAfter > 0 && d > p.MaxRetryAfter {
			d = p.MaxRetryAfter
		}
		return d
	}
	d := p.BaseDelay
	for i := 1; i < n && (p.MaxDelay <= 0 || d < p.MaxDelay); i++ {
		d *= 2
	}
	jitter := p.Jitter
	if jitter == nil {
		jitter = defaultJitter
	}
	d = jitter(d)
	if p.MaxDelay > 0 && d > p.MaxDelay {
		d = p.MaxDelay
	}
	return d
}

func (p RetryPolicy) sleep(ctx context.Context, d time.Duration) error {
	if p.Sleep != nil {
		return p.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func defaultJitter(d time.Duration) time.Duration {
	return time.Duration(float64(d) * (0.8 + 0.4*rand.Float64()))
}

// errorClass is the log label of err.
func errorClass(err error) string {
	var pe *ProviderError
	if errors.As(err, &pe) && pe.Class != "" {
		return pe.Class
	}
	return "unclassified"
}

// retryNotice is the one-line human text a retry event carries.
func retryNotice(next, total int, err error) string {
	return fmt.Sprintf("sağlayıcı hatası (%s), yeniden deneniyor (%d/%d)", errorClass(err), next, total)
}
