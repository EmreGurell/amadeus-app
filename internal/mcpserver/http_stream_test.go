package mcpserver

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const toolsCallBody = `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"bash","arguments":{}}}`

func postMCP(t *testing.T, url, body, accept string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func delayedHandler(delay time.Duration, reply string) func(context.Context, []byte) []byte {
	return func(ctx context.Context, _ []byte) []byte {
		select {
		case <-time.After(delay):
			return []byte(reply)
		case <-ctx.Done():
			return nil
		}
	}
}

func TestHTTPFastToolsCallStaysPlainJSON(t *testing.T) {
	srv := httptest.NewServer(httpHandler(delayedHandler(0, `{"id":7,"result":"ok"}`), 200*time.Millisecond, 50*time.Millisecond))
	defer srv.Close()

	resp := postMCP(t, srv.URL, toolsCallBody, "application/json, text/event-stream")
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)

	if got := resp.Header.Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	if string(body) != `{"id":7,"result":"ok"}` {
		t.Fatalf("body = %q", body)
	}
}

func TestHTTPSlowToolsCallIsStreamedWithKeepalive(t *testing.T) {
	srv := httptest.NewServer(httpHandler(delayedHandler(400*time.Millisecond, "{\"id\":7,\n\"result\":\"ok\"}"), 100*time.Millisecond, 60*time.Millisecond))
	defer srv.Close()

	start := time.Now()
	resp := postMCP(t, srv.URL, toolsCallBody, "application/json, text/event-stream")
	defer resp.Body.Close()
	if headerAt := time.Since(start); headerAt > 300*time.Millisecond {
		t.Fatalf("response headers arrived after %v; the stream must open as soon as the grace period ends", headerAt)
	}
	body, _ := io.ReadAll(resp.Body)
	text := string(body)

	if got := resp.Header.Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("Content-Type = %q, want text/event-stream", got)
	}
	if !strings.Contains(text, ": keepalive\n\n") {
		t.Fatalf("no keepalive in stream: %q", text)
	}
	if !strings.HasSuffix(text, "event: message\ndata: {\"id\":7,\"result\":\"ok\"}\n\n") {
		t.Fatalf("final event missing or not compacted onto one line: %q", text)
	}
}

func TestHTTPSlowToolsCallWithoutSSEAcceptWaitsForJSON(t *testing.T) {
	srv := httptest.NewServer(httpHandler(delayedHandler(250*time.Millisecond, `{"id":7,"result":"ok"}`), 50*time.Millisecond, 20*time.Millisecond))
	defer srv.Close()

	resp := postMCP(t, srv.URL, toolsCallBody, "application/json")
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)

	if got := resp.Header.Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	if string(body) != `{"id":7,"result":"ok"}` {
		t.Fatalf("body = %q", body)
	}
}

func TestHTTPOnlyToolsCallIsEverStreamed(t *testing.T) {
	srv := httptest.NewServer(httpHandler(delayedHandler(250*time.Millisecond, `{"id":1,"result":{}}`), 50*time.Millisecond, 20*time.Millisecond))
	defer srv.Close()

	resp := postMCP(t, srv.URL, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, "application/json, text/event-stream")
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)

	if got := resp.Header.Get("Content-Type"); got != "application/json" {
		t.Fatalf("tools/list Content-Type = %q, want application/json", got)
	}
}

func TestHTTPNotificationStillGets202(t *testing.T) {
	srv := httptest.NewServer(httpHandler(func(context.Context, []byte) []byte { return nil }, time.Second, time.Second))
	defer srv.Close()

	resp := postMCP(t, srv.URL, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, "")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", resp.StatusCode)
	}
}

func TestHTTPClientDisconnectCancelsSlowCall(t *testing.T) {
	cancelled := make(chan struct{})
	handle := func(ctx context.Context, _ []byte) []byte {
		<-ctx.Done()
		close(cancelled)
		return nil
	}
	srv := httptest.NewServer(httpHandler(handle, 50*time.Millisecond, 20*time.Millisecond))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, strings.NewReader(toolsCallBody))
	req.Header.Set("Accept", "text/event-stream")
	go func() {
		time.Sleep(150 * time.Millisecond)
		cancel()
	}()
	if resp, err := http.DefaultClient.Do(req); err == nil {
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}

	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("the handler context was not cancelled after the client disconnected")
	}
}
