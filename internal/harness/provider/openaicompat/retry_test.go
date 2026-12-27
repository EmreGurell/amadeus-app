package openaicompat

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"amadeus/internal/harness"
)

// TestErrorClassification pins which failures the loop may resend (H2.10).
func TestErrorClassification(t *testing.T) {
	status := func(code int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
			w.Write([]byte(body))
		}
	}
	streamErr := func(e string) http.HandlerFunc { return sse(`data: {"error":` + e + `}` + "\n\n") }
	type tc struct {
		name      string
		handler   http.HandlerFunc
		transient bool
		class     string
	}
	cases := []tc{
		{"mid-stream EOF", func(w http.ResponseWriter, _ *http.Request) {
			body := `data: {"choices":[{"delta":{"content":"yarı"}}]}` + "\n\n"
			w.Header().Set("Content-Length", strconv.Itoa(len(body)+500))
			w.Write([]byte(body))
		}, true, "stream_read"},
		{"closed before [DONE]", sse(fixture(t, "cut.sse")), true, "stream_read"},
		{"empty stream", sse(""), true, "stream_read"},
		{"OpenRouter mid-stream 502", sse(fixture(t, "midstream_error.sse")), true, "stream_502"},
		{"stream code 429", streamErr(`{"code":429,"message":"m"}`), true, "stream_429"},
		{"stream code 400", streamErr(`{"code":400,"message":"m","metadata":{"error_type":"server"}}`), false, "stream_400"},
		{"stream code 402", streamErr(`{"code":402,"message":"m"}`), false, "stream_402"},
		{"stream named overload", streamErr(`{"type":"engine_overloaded_error","message":"m"}`), true, "engine_overloaded_error"},
		{"stream named server error", streamErr(`{"code":"server_error","message":"m"}`), true, "server_error"},
		{"stream named auth", streamErr(`{"code":"invalid_api_key","type":"invalid_request_error","message":"m"}`), false, "invalid_api_key"},
		{"stream quota", streamErr(`{"code":429,"type":"exceeded_current_quota_error","message":"m"}`), false, "quota_exhausted"},
		{"stream unnamed", streamErr(`{"message":"m"}`), false, "stream_error"},
		{"stream error as text", streamErr(`"model runner crashed"`), false, "stream_error"},
		{"choice error", sse(`data: {"choices":[{"delta":{},"error":{"code":503,"message":"m"}}]}` + "\n\n"), true, "stream_503"},
		{"finish error", sse(oneChunk(`{}`, `"error"`)), false, "stream_error"},
		{"content filter", sse(oneChunk(`{"content":"x"}`, `"content_filter"`)), false, "content_filter"},
		{"DeepSeek interrupted", sse(oneChunk(`{"content":"x"}`, `"insufficient_system_resource"`)), true, "insufficient_system_resource"},
		{"429 insufficient_quota", status(429, `{"error":{"code":"insufficient_quota"}}`), false, "quota_exhausted"},
		{"429 Moonshot quota", status(429, `{"error":{"type":"exceeded_current_quota_error"}}`), false, "quota_exhausted"},
		{"429 rate limit", status(429, `{"error":{"type":"rate_limit_reached_error"}}`), true, "http_429"},
	}
	for _, s := range []int{408, 409, 425, 429, 500, 502, 503, 504, 520, 521, 522, 523, 524, 529} {
		cases = append(cases, tc{"HTTP " + strconv.Itoa(s), status(s, "x"), true, "http_" + strconv.Itoa(s)})
	}
	for _, s := range []int{400, 401, 402, 403, 404, 413, 422} {
		cases = append(cases, tc{"HTTP " + strconv.Itoa(s), status(s, "x"), false, "http_" + strconv.Itoa(s)})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()
			res, err := custom(srv).Complete(context.Background(), harness.ProviderRequest{Model: "m"}, nil)
			var pe *harness.ProviderError
			if !errors.As(err, &pe) {
				t.Fatalf("err %v is not classified (%+v)", err, res)
			}
			if pe.Class != tc.class || harness.IsRetryable(err) != tc.transient {
				t.Fatalf("class %s retryable %v, want %s %v (%v)", pe.Class, harness.IsRetryable(err), tc.class, tc.transient, err)
			}
		})
	}
}

// afterHeaders reports on got that a response reached the client, so that the
// server resets the connection during the body read and never before.
type afterHeaders struct{ got chan struct{} }

func (a afterHeaders) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(r)
	if err == nil {
		a.got <- struct{}{}
	}
	return resp, err
}

// A connection reset in the middle of an answer, streamed or not: the error
// names no address or port and is retried as before.
func TestMidStreamResetNamesNoAddress(t *testing.T) {
	for contentType, partial := range map[string]string{
		"text/event-stream": `data: {"choices":[{"delta":{"content":"yarım yanıt "}}]}` + "\n\n",
		"application/json":  `{"choices":[`,
	} {
		t.Run(contentType, func(t *testing.T) {
			got := make(chan struct{}, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body)
				conn, buf, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close()
				buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: " + contentType + "\r\nContent-Length: 5000\r\n\r\n" + partial)
				buf.Flush()
				select {
				case <-got:
				case <-time.After(10 * time.Second):
					t.Error("the client never got the headers")
				}
				// Linger 0: the close is a reset, not a clean end.
				conn.(*net.TCPConn).SetLinger(0)
			}))
			defer srv.Close()
			provider := New(named(t, "openai-compat"), testKey, WithBaseURL(srv.URL+"/v1"), WithHTTPClient(&http.Client{Transport: afterHeaders{got}}))
			_, err := provider.Complete(context.Background(), harness.ProviderRequest{Model: "m"}, func(harness.ProviderEvent) {})

			_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
			var opErr *net.OpError
			if !errors.As(err, &opErr) || !strings.Contains(opErr.Error(), port) {
				t.Fatalf("the test needs a read error naming the address, got %v", err)
			}
			var pe *harness.ProviderError
			if !errors.As(err, &pe) || pe.Class != "stream_read" || !pe.Transient {
				t.Fatalf("classification changed: %#v", pe)
			}
			if !strings.HasSuffix(err.Error(), ": bağlantı kesildi") || strings.Contains(err.Error(), port) || strings.Contains(err.Error(), "127.0.0.1") {
				t.Fatalf("text %q", err)
			}
		})
	}
}

func TestRetryAfterHeaderIsCarried(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "12")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	_, err := custom(srv).Complete(context.Background(), harness.ProviderRequest{Model: "m"}, nil)
	var pe *harness.ProviderError
	if !errors.As(err, &pe) || pe.RetryAfter != 12*time.Second || !pe.Transient {
		t.Fatalf("err = %#v", err)
	}
}

func TestCancelledContextIsPermanent(t *testing.T) {
	srv := serve(t, fixture(t, "no_usage.sse"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := custom(srv).Complete(ctx, harness.ProviderRequest{Model: "m"}, nil)
	if err == nil || harness.IsRetryable(err) || !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want a permanent context.Canceled", err)
	}
}

func TestUnreachableServerIsTransient(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	p := custom(srv)
	srv.Close()
	if _, err := p.Complete(context.Background(), harness.ProviderRequest{Model: "m"}, nil); !harness.IsRetryable(err) {
		t.Fatalf("err = %v, want a transient connection error", err)
	}
}
