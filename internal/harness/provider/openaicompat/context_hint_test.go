package openaicompat

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"amadeus/internal/harness"
)

// refuse answers every request with status and body.
func refuse(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

const hintLine = "İPUCU: bağlamı büyütün"

// K1 (/v1 path): a refusal for a prompt too long for the context gets the
// hint as one more line; any other refusal, or no hint, keeps its text and
// classification.
func TestContextHint(t *testing.T) {
	const ollamaLong = `{"error":{"message":"the prompt is longer than the context length currently available to the model","type":"api_error"}}`
	for _, tc := range []struct {
		name   string
		status int
		body   string
		hinted bool
	}{
		{"ollama wording", 400, ollamaLong, true},
		{"ollama wording, 500", 500, ollamaLong, true},
		{"openai wording", 400, `{"error":{"code":"context_length_exceeded","message":"This model's maximum context length is 4096 tokens"}}`, true},
		{"another 400", 400, `{"error":{"message":"model 'x' not found"}}`, false},
		{"rate limit", 429, `{"error":{"message":"slow down"}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := refuse(t, tc.status, tc.body)
			var asked atomic.Int32
			hinted := New(named(t, "openai-compat"), "", WithBaseURL(srv.URL+"/v1"), WithHTTPClient(srv.Client()),
				WithContextHint(func(context.Context) string { asked.Add(1); return hintLine }))
			plain := New(named(t, "openai-compat"), "", WithBaseURL(srv.URL+"/v1"), WithHTTPClient(srv.Client()))
			req := harness.ProviderRequest{Model: "m", Messages: []harness.Message{{Role: harness.RoleUser, Content: "selam"}}}
			_, got := hinted.Complete(context.Background(), req, nil)
			_, want := plain.Complete(context.Background(), req, nil)
			if got == nil || want == nil {
				t.Fatalf("errors %v / %v", got, want)
			}
			if tc.hinted {
				if got.Error() != want.Error()+"\n"+hintLine {
					t.Fatalf("hinted error %q, plain %q", got, want)
				}
			} else if got.Error() != want.Error() || asked.Load() != 0 {
				t.Fatalf("error %q (hint asked %d times), plain %q", got, asked.Load(), want)
			}
			var pg, pw *harness.ProviderError
			if !errors.As(got, &pg) || !errors.As(want, &pw) || pg.Status != pw.Status || pg.Transient != pw.Transient || pg.Class != pw.Class ||
				harness.IsContextOverflow(got) != harness.IsContextOverflow(want) {
				t.Fatalf("classification changed: %+v vs %+v", pg, pw)
			}
		})
	}
}

// A hint that has nothing to say ("") leaves the error as it was.
func TestContextHintEmpty(t *testing.T) {
	srv := refuse(t, 400, `{"error":{"message":"the prompt is longer than the context length currently available to the model"}}`)
	p := New(named(t, "openai-compat"), "", WithBaseURL(srv.URL+"/v1"), WithHTTPClient(srv.Client()),
		WithContextHint(func(context.Context) string { return "" }))
	_, err := p.Complete(context.Background(), harness.ProviderRequest{Model: "m"}, nil)
	if err == nil || strings.Contains(err.Error(), "\n") {
		t.Fatalf("err %q", err)
	}
}
