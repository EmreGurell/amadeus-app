package anthropic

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
	statusCase := func(status int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			w.Write([]byte(`{"error":{"message":"x"}}`))
		}
	}
	streamError := func(typ string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Write([]byte(`data: {"type":"error","error":{"type":"` + typ + `","message":"m"}}` + "\n\n"))
		}
	}
	cases := []struct {
		name      string
		handler   http.HandlerFunc
		transient bool
	}{
		{"mid-stream EOF", func(w http.ResponseWriter, _ *http.Request) {
			// Declared length longer than what is written: the server cuts the
			// connection and the client sees io.ErrUnexpectedEOF mid-stream,
			// the exact failure the 2026-11-13 benchmark hit.
			body := `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"yarı"}}` + "\n\n"
			w.Header().Set("Content-Length", strconv.Itoa(len(body)+500))
			w.Write([]byte(body))
		}, true},
		{"overloaded_error event", streamError("overloaded_error"), true},
		{"api_error event", streamError("api_error"), true},
		{"rate_limit_error event", streamError("rate_limit_error"), true},
		{"invalid_request_error event", streamError("invalid_request_error"), false},
		{"authentication_error event", streamError("authentication_error"), false},
		{"permission_error event", streamError("permission_error"), false},
		{"refusal", func(w http.ResponseWriter, _ *http.Request) {
			w.Write([]byte(`data: {"type":"message_delta","delta":{"stop_reason":"refusal"}}` + "\n\n"))
		}, false},
	}
	for _, s := range []int{408, 409, 425, 429, 500, 502, 503, 504, 520, 521, 522, 523, 524, 529} {
		cases = append(cases, struct {
			name      string
			handler   http.HandlerFunc
			transient bool
		}{"HTTP " + strconv.Itoa(s), statusCase(s), true})
	}
	for _, s := range []int{400, 401, 402, 403, 404, 413, 422} {
		cases = append(cases, struct {
			name      string
			handler   http.HandlerFunc
			transient bool
		}{"HTTP " + strconv.Itoa(s), statusCase(s), false})
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()
			_, err := newProvider(t, srv, AuthAPIKey).Complete(context.Background(),
				harness.ProviderRequest{Model: "claude-opus-5"}, nil)
			if err == nil {
				t.Fatal("Complete = nil error")
			}
			var pe *harness.ProviderError
			if !errors.As(err, &pe) {
				t.Fatalf("err %v is not classified", err)
			}
			if tc.name == "mid-stream EOF" && pe.Class != "stream_read" {
				t.Fatalf("class = %s, want stream_read (err %v)", pe.Class, err)
			}
			if got := harness.IsRetryable(err); got != tc.transient {
				t.Fatalf("retryable = %v, want %v (class %s, err %v)", got, tc.transient, pe.Class, err)
			}
		})
	}
}

// The oauth+tools 400 reads like a billing failure; it stays final and keeps
// its actionable message.
func TestOAuthToolsRejectionIsPermanent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":{"message":"You're out of extra usage"}}`))
	}))
	defer srv.Close()
	_, err := newProvider(t, srv, AuthOAuthToken).Complete(context.Background(),
		harness.ProviderRequest{Model: "claude-opus-5", Tools: []harness.ToolSchema{{Name: "x"}}}, nil)
	if err == nil || harness.IsRetryable(err) {
		t.Fatalf("err = %v, want a permanent error", err)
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
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"yarı"}}` + "\n\n")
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
	_, err := newProvider(t, srv, AuthAPIKey).Complete(context.Background(), harness.ProviderRequest{Model: "claude-opus-5"},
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

func TestRetryAfterHeaderIsCarried(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "12")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	_, err := newProvider(t, srv, AuthAPIKey).Complete(context.Background(),
		harness.ProviderRequest{Model: "claude-opus-5"}, nil)
	var pe *harness.ProviderError
	if !errors.As(err, &pe) || pe.RetryAfter != 12*time.Second || !pe.Transient {
		t.Fatalf("err = %#v, want a transient error with RetryAfter 12s", err)
	}
}

func TestCancelledContextIsPermanent(t *testing.T) {
	srv := serveFixture(t, "text_with_thinking.sse")
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := newProvider(t, srv, AuthAPIKey).Complete(ctx, harness.ProviderRequest{Model: "claude-opus-5"}, nil)
	if err == nil || harness.IsRetryable(err) || !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want a permanent context.Canceled", err)
	}
}

func TestUnreachableServerIsTransient(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close() // nothing listens there any more: connection refused
	_, err := New(Credential{Kind: AuthAPIKey, Secret: "s"}, WithBaseURL(url)).Complete(context.Background(),
		harness.ProviderRequest{Model: "claude-opus-5"}, nil)
	if err == nil || !harness.IsRetryable(err) {
		t.Fatalf("err = %v, want a transient connection error", err)
	}
}
