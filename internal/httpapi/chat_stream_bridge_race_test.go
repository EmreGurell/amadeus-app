package httpapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// The bridge can answer before the proxy has seen the end of the call's body.
// The proxy must leave that body alone then: closing it under the transport cut
// the answer off ("unexpected EOF" in the CLI), rarely and only under load. Here
// the body stays open on purpose, and the answer has to come all the same.
func TestChatBridgeProxyAnswersBeforeTheCallsBodyEnds(t *testing.T) {
	bridge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = http.NewResponseController(w).EnableFullDuplex()
		_, _ = io.ReadFull(r.Body, make([]byte, 4))
		_, _ = io.WriteString(w, "yanıt")
	}))
	defer bridge.Close()
	url, cleanup, err := bindChatBridgeProxy(context.Background(), bridge.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	body, send := io.Pipe()
	defer send.Close()
	go func() { _, _ = io.WriteString(send, "call") }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, body)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if got, err := io.ReadAll(res.Body); err != nil || string(got) != "yanıt" {
		t.Fatalf("%q, %v", got, err)
	}
}
