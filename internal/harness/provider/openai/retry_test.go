package openai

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

type classCase struct {
	name      string
	handler   http.HandlerFunc
	transient bool
	class     string
}

// TestErrorClassification pins which failures the loop may resend (H2.10).
func TestErrorClassification(t *testing.T) {
	status := func(code int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
			w.Write([]byte(body))
		}
	}
	cases := []classCase{
		{"mid-stream EOF", func(w http.ResponseWriter, _ *http.Request) {
			body := `data: {"type":"response.output_text.delta","delta":"yarı"}` + "\n\n"
			w.Header().Set("Content-Length", strconv.Itoa(len(body)+500))
			w.Write([]byte(body))
		}, true, "stream_read"},
		{"in-stream error", status(200, `data: {"type":"response.failed","response":{"error":{"message":"server_error"}}}`+"\n\n"), false, ""},
	}
	for _, s := range []int{408, 409, 425, 429, 500, 502, 503, 504, 520, 521, 522, 523, 524, 529} {
		cases = append(cases, classCase{"HTTP " + strconv.Itoa(s), status(s, "x"), true, ""})
	}
	for _, s := range []int{400, 401, 403, 404, 413, 422} {
		cases = append(cases, classCase{"HTTP " + strconv.Itoa(s), status(s, "x"), false, ""})
	}
	cases = append(cases, extraCases()...)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()
			_, err := newProvider(t, srv).Complete(context.Background(), harness.ProviderRequest{Model: "gpt-5.5"}, nil)
			var pe *harness.ProviderError
			if !errors.As(err, &pe) {
				t.Fatalf("err %v is not classified", err)
			}
			if tc.class != "" && pe.Class != tc.class {
				t.Fatalf("class = %s, want %s (err %v)", pe.Class, tc.class, err)
			}
			if got := harness.IsRetryable(err); got != tc.transient {
				t.Fatalf("retryable = %v, want %v (class %s, err %v)", got, tc.transient, pe.Class, err)
			}
		})
	}
}

func TestCancelledContextIsPermanent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := newProvider(t, srv).Complete(ctx, harness.ProviderRequest{Model: "gpt-5.5"}, nil)
	if err == nil || harness.IsRetryable(err) || !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want a permanent context.Canceled", err)
	}
}

// A connection reset in the middle of an answer: neither the error nor an
// event names an address or a port, and it is retried as before.
func TestMidStreamResetNamesNoAddress(t *testing.T) {
	// seen says the first text arrived: the server resets after it, never
	// before the response.
	seen := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nContent-Length: 5000\r\n\r\n" +
			`data: {"type":"response.output_text.delta","delta":"yarı"}` + "\n\n")
		buf.Flush()
		select {
		case <-seen:
		case <-time.After(10 * time.Second):
			t.Error("the client never got the text")
		}
		// Linger 0: the close is a reset, not a clean end.
		conn.(*net.TCPConn).SetLinger(0)
	}))
	defer srv.Close()
	var deltas strings.Builder
	_, err := newProvider(t, srv).Complete(context.Background(), harness.ProviderRequest{Model: "gpt-5.5"},
		func(e harness.ProviderEvent) {
			deltas.WriteString(e.Delta)
			seen <- struct{}{}
		})

	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	var opErr *net.OpError
	if !errors.As(err, &opErr) || !strings.Contains(opErr.Error(), port) {
		t.Fatalf("the test needs a read error naming the address, got %v", err)
	}
	var pe *harness.ProviderError
	if !errors.As(err, &pe) || pe.Class != "stream_read" || !pe.Transient {
		t.Fatalf("classification changed: %#v", pe)
	}
	if !strings.HasSuffix(err.Error(), ": bağlantı kesildi") || strings.Contains(err.Error(), port) ||
		strings.Contains(err.Error(), "127.0.0.1") || deltas.String() != "yarı" {
		t.Fatalf("text %q, events %q", err, deltas.String())
	}
}

// A 429 that says the plan or balance is used up is quota exhaustion, not a
// rate limit: final.
func extraCases() []classCase {
	quota := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
			w.Write([]byte(body))
		}
	}
	return []classCase{
		{"429 usage_limit_reached", quota(`{"error":{"type":"usage_limit_reached"}}`), false, "quota_exhausted"},
		{"429 insufficient_quota", quota(`{"error":{"code":"insufficient_quota"}}`), false, "quota_exhausted"},
		{"429 rate limit", quota(`{"error":{"type":"rate_limit_exceeded"}}`), true, "http_429"},
	}
}
