package ollama

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"amadeus/internal/harness"
)

// The server refuses a request with tools or with think for a model without
// that capability; one that states nothing keeps getting both.
func TestRequestFitsWhatTheModelCanDo(t *testing.T) {
	const info = `"model_info":{"general.architecture":"a","a.context_length":8192}`
	for _, tc := range []struct {
		name, show     string
		tools, thinks  bool
		refusesTheList bool
	}{
		{"everything", `{"capabilities":["completion","tools","thinking"],` + info + `}`, true, true, false},
		{"tools only", `{"capabilities":["completion","tools"],` + info + `}`, true, false, false},
		{"plain", `{"capabilities":["completion"],` + info + `}`, false, false, true},
		{"nothing stated", `{` + info + `}`, true, true, false},
		{"unreadable", ``, true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			shows := 0
			var wire map[string]json.RawMessage
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/show" {
					shows++
					if tc.show == "" {
						http.Error(w, "boom", http.StatusInternalServerError)
						return
					}
					_, _ = io.WriteString(w, tc.show)
					return
				}
				wire = nil
				_ = json.NewDecoder(r.Body).Decode(&wire)
				_, _ = io.WriteString(w, `{"message":{"role":"assistant","content":"tamam"},"done":true}`+"\n")
			}))
			defer srv.Close()
			p := New(WithBaseURL(srv.URL))
			if got := p.RefusesTools(context.Background(), "m"); got != tc.refusesTheList {
				t.Errorf("RefusesTools = %v, want %v", got, tc.refusesTheList)
			}
			req := harness.ProviderRequest{Model: "m", Messages: []harness.Message{{Role: harness.RoleUser, Content: "selam"}},
				Tools: []harness.ToolSchema{{Name: "Read", Parameters: json.RawMessage(`{"type":"object"}`)}}}
			if _, err := p.Complete(context.Background(), req, nil); err != nil {
				t.Fatal(err)
			}
			if shows > 2 { // the capabilities once, the length once more after a failed read
				t.Errorf("/api/show asked %d times", shows)
			}
			if _, ok := wire["tools"]; ok != tc.tools {
				t.Errorf("tools sent %v, want %v", ok, tc.tools)
			}
			if string(wire["think"]) == "true" != tc.thinks {
				t.Errorf("think %s, want on %v", wire["think"], tc.thinks)
			}
		})
	}
}
