package openaicompat

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"amadeus/internal/harness"
)

func TestCutNotice(t *testing.T) {
	for _, tc := range []struct {
		name               string
		size, window, read int
		hint               string
		want               bool
	}{
		{"over the loaded context", 48000, 4096, 2050, hintLine, true},
		{"context unknown, far too few read", 48000, 0, 2050, hintLine, true},
		{"fits", 48000, 32768, 12000, hintLine, false},
		{"small", 4000, 4096, 100, hintLine, false},
		{"not Ollama", 48000, 0, 2050, "", false},
		{"no counts", 48000, 0, 0, hintLine, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"tamam\"},\"finish_reason\":\"stop\"}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":%d,\"completion_tokens\":1}}\n\ndata: [DONE]\n\n", tc.read)
			}))
			defer srv.Close()
			p := New(named(t, "openai-compat"), "", WithBaseURL(srv.URL+"/v1"), WithHTTPClient(srv.Client()),
				WithContextHint(func(context.Context) string { return tc.hint }),
				WithCutNotice(func(context.Context, string) int { return tc.window }))
			req := harness.ProviderRequest{Model: "m", Messages: []harness.Message{{Role: harness.RoleUser, Content: strings.Repeat("a", tc.size)}}}
			var notices []string
			for range 2 {
				res, err := p.Complete(context.Background(), req, func(e harness.ProviderEvent) {
					if e.Type == harness.EventNotice {
						notices = append(notices, e.Delta)
					}
				})
				if err != nil || res.Content != "tamam" {
					t.Fatalf("%+v %v", res, err)
				}
			}
			if want := map[bool]int{true: 1}[tc.want]; len(notices) != want {
				t.Fatalf("notices %q, want %d", notices, want)
			}
			if tc.want && !strings.HasSuffix(notices[0], tc.hint) {
				t.Fatalf("no hint in %q", notices[0])
			}
		})
	}
}
