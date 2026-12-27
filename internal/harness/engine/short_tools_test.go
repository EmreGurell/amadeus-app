package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness"
	"amadeus/internal/harness/modelcaps"
)

func TestShortToolsHoldsForASession(t *testing.T) {
	for _, c := range []struct {
		session string
		window  int
		want    bool
	}{
		{"", 32_768, true}, {"", ShortToolsMaxWindow, true}, {"", ShortToolsMaxWindow + 1, false}, {"", 0, false},
		// The first answer stays, whatever is known later.
		{"short-tools-a", 0, false}, {"short-tools-a", 32_768, false},
		{"short-tools-b", 32_768, true}, {"short-tools-b", 0, true},
	} {
		if got := shortTools(c.session, "m", c.window); got != c.want {
			t.Fatalf("%+v: %v", c, got)
		}
	}
	if !shortTools("short-tools-a", "other", 32_768) {
		t.Fatal("another model of the session took the first one's answer")
	}
}

// On the wire: a small window gets the same tools in the same order with less
// to read, a large one and -short-tools=false the whole texts.
func TestShortToolsOnTheWire(t *testing.T) {
	sent := func(window int, full bool) []byte {
		t.Helper()
		var body []byte
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				body, _ = io.ReadAll(r.Body)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
				return
			}
			_, _ = io.WriteString(w, `{"data":[]}`)
		}))
		defer srv.Close()
		d := testDeps(t, []accounts.Account{chatAccount("short-tools", srv.URL)}, []agents.Agent{nativeAgent("hera", "openai-compat")})
		d.FullToolTexts = full
		b, err := d.Build(Request{AgentID: "hera", WorkDir: t.TempDir(), Model: "m", SkipInstructionFiles: true, ModelCaps: modelcaps.Caps{ContextWindow: window}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.Loop.Run(context.Background(), harness.RunRequest{Prompt: "selam"}, nil); err != nil {
			t.Fatal(err)
		}
		var req struct {
			Tools json.RawMessage `json:"tools"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			t.Fatal(err)
		}
		return req.Tools
	}
	small, large, off := sent(32_768, false), sent(200_000, false), sent(32_768, true)
	if !bytes.Equal(large, off) {
		t.Fatal("-short-tools=false is not the list a large window gets")
	}
	if !slices.Equal(wireNames(t, small), wireNames(t, large)) {
		t.Fatal("the short descriptions changed which tools there are")
	}
	if len(small)*10 > len(large)*9 {
		t.Fatalf("saved too little: %d of %d bytes", len(small), len(large))
	}
}
