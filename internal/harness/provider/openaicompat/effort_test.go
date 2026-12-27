package openaicompat

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"amadeus/internal/harness"
)

// With an effort the request is the preset's golden body plus one field at
// its end, where the preset's EffortStyle says (H3.6d); LM Studio's has no
// place for one and stays as it is, as does a level of no effort's shape.
func TestEffortGoesWhereThePresetSays(t *testing.T) {
	for name, tail := range map[string]string{
		"openrouter":    `,"reasoning":{"effort":"high"}}`,
		"deepseek":      `,"reasoning_effort":"high"}`,
		"moonshot":      `,"reasoning_effort":"high"}`,
		"openai-compat": `,"reasoning_effort":"high"}`,
		"lmstudio":      `}`,
	} {
		for effort, want := range map[string]string{"high": tail, `hi"gh`: "}", "": "}"} {
			srv, body := probeServer(t, sse(fixture(t, "no_usage.sse")))
			p := New(named(t, name), testKey, WithBaseURL(srv.URL+"/v1/"), WithHTTPClient(srv.Client()), WithEffort(effort))
			if _, err := p.Complete(context.Background(), goldenRequest(mapMedia{}), nil); err != nil {
				t.Fatal(err)
			}
			golden, err := os.ReadFile(filepath.Join("testdata", "request."+name+".golden.json"))
			if err != nil {
				t.Fatal(err)
			}
			wantBody := append(bytes.TrimSuffix(golden, []byte("}")), want...)
			if !bytes.Equal(*body, wantBody) {
				t.Errorf("%s / %q\n got ...%s\nwant ...%s", name, effort, tail40(*body), tail40(wantBody))
			}
		}
	}
}

func tail40(b []byte) string { return string(b[max(0, len(b)-40):]) }

// A refused effort is not given up (decision 6): one request, and the turn
// fails with the provider's own answer. The fields the adapter does concede
// still are, with the effort kept on the resent request.
func TestRefusedEffortIsNotConceded(t *testing.T) {
	var n atomic.Int32
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		buf := new(bytes.Buffer)
		buf.ReadFrom(r.Body)
		bodies = append(bodies, buf.String())
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":{"message":"Unrecognized request argument supplied: reasoning_effort","type":"invalid_request_error","param":"reasoning_effort"}}`))
	}))
	defer srv.Close()
	p := New(named(t, "deepseek"), "", WithBaseURL(srv.URL), WithHTTPClient(srv.Client()), WithEffort("high"))
	_, err := p.Complete(context.Background(), harness.ProviderRequest{Model: "m"}, nil)
	if err == nil || !strings.Contains(err.Error(), "HTTP 400") || !strings.Contains(err.Error(), "reasoning_effort") {
		t.Fatalf("err %v", err)
	}
	if n.Load() != 1 || !strings.Contains(bodies[0], `"reasoning_effort":"high"`) {
		t.Fatalf("%d requests: %v", n.Load(), bodies)
	}
	if harness.IsRetryable(err) {
		t.Fatal("a refused effort is retried")
	}
}

// A conceded field keeps the effort on the resent request.
func TestConcessionKeepsTheEffort(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := new(bytes.Buffer)
		buf.ReadFrom(r.Body)
		bodies = append(bodies, buf.String())
		if len(bodies) == 1 {
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"error":{"message":"Unrecognized request argument supplied: stream_options","param":"stream_options"}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write([]byte(fixture(t, "no_usage.sse")))
	}))
	defer srv.Close()
	p := New(named(t, "openrouter"), "", WithBaseURL(srv.URL), WithHTTPClient(srv.Client()), WithEffort("low"))
	if _, err := p.Complete(context.Background(), harness.ProviderRequest{Model: "m"}, nil); err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 2 || strings.Contains(bodies[1], "stream_options") || !strings.HasSuffix(bodies[1], `,"reasoning":{"effort":"low"}}`) {
		t.Fatalf("bodies %v", bodies)
	}
}
