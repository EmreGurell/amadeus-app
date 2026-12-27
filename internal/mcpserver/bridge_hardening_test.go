package mcpserver

import (
	"encoding/json"
	"io"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// H2.9b-0: a tool call that waits on a human must outlast Claude Code's 300s
// silence limit on HTTP servers; the per-server timeout raises it.
func TestHTTPConfigCarriesTheBridgeToolTimeout(t *testing.T) {
	data, err := HTTPConfig("http://127.0.0.1:1", nil)
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Servers map[string]map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatal(err)
	}
	got, ok := parsed.Servers[ServerName]["timeout"].(float64)
	if !ok || int64(got) != BridgeToolTimeoutMS {
		t.Fatalf("timeout = %v, want %d: %s", parsed.Servers[ServerName]["timeout"], BridgeToolTimeoutMS, data)
	}
	// Above Claude Code's own total default (1e8 ms), so it never shortens a
	// wait, and under the 2^31-1 ms its timers clamp to.
	if BridgeToolTimeoutMS <= 100_000_000 || BridgeToolTimeoutMS >= 1<<31-1 {
		t.Fatalf("BridgeToolTimeoutMS = %d is outside (1e8, 2^31-1)", BridgeToolTimeoutMS)
	}
}

// The allow-list removes every CLI tool, including ones the deny-list has
// never heard of; the deny-list stays behind it. --tools sits before
// --allowedTools because the desktop chat keeps only what follows that flag.
func TestClaudeArgsDisableBuiltinsByAllowListFirst(t *testing.T) {
	args := ClaudeArgs("/tmp/mcp.json", []string{"Read"})
	tools := slices.Index(args, "--tools")
	deny := slices.Index(args, "--disallowedTools")
	allow := slices.Index(args, "--allowedTools")
	if tools < 0 || tools+1 >= len(args) || args[tools+1] != "" {
		t.Fatalf("args = %q, want --tools \"\"", args)
	}
	if deny < 0 || allow < 0 || !(tools < deny && deny < allow) {
		t.Fatalf("args = %q, want --tools, then --disallowedTools, then --allowedTools", args)
	}
	for _, name := range []string{"Workflow", "EnterPlanMode", "SendToProject", "SendToProjectContext", "AskUserQuestion",
		// H7.3d-1: the CLI's own ways of putting a page on the web and files out.
		"Artifact", "ArtifactComments", "ArtifactData", "ArtifactCheck", "SendUserFile"} {
		if !slices.Contains(args[deny:allow], name) {
			t.Errorf("deny-list misses %s: %q", name, args[deny:allow])
		}
	}
}

func TestClaudeBuiltinToolArgs(t *testing.T) {
	if got := ClaudeBuiltinToolArgs(false); !slices.Equal(got, []string{"--tools", ""}) {
		t.Fatalf("ClaudeBuiltinToolArgs(false) = %q", got)
	}
	if got := ClaudeBuiltinToolArgs(true); !slices.Equal(got, []string{"--tools", "ExitPlanMode"}) {
		t.Fatalf("ClaudeBuiltinToolArgs(true) = %q", got)
	}
}

// A comment line does not reset Claude Code's tool silence limit; a progress
// notification on the call's own token does. Sent only when the client sent a
// token, with a value that grows every time, and the result still ends the
// stream.
func TestHTTPSlowToolsCallReportsProgressOnTheCallsToken(t *testing.T) {
	srv := httptest.NewServer(httpHandler(delayedHandler(400*time.Millisecond, `{"jsonrpc":"2.0","id":7,"result":"ok"}`), 50*time.Millisecond, 60*time.Millisecond))
	defer srv.Close()

	body := `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"bash","arguments":{},"_meta":{"progressToken":"tok-7","claudecode/toolUseId":"toolu_1"}}}`
	resp := postMCP(t, srv.URL, body, "application/json, text/event-stream")
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	text := string(raw)

	if strings.Contains(text, ": keepalive") {
		t.Fatalf("a call with a progress token still got comments: %q", text)
	}
	var progress []float64
	var result bool
	for _, chunk := range strings.Split(text, "\n\n") {
		data, ok := strings.CutPrefix(chunk, "event: message\ndata: ")
		if !ok {
			continue
		}
		var message struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				ProgressToken json.RawMessage `json:"progressToken"`
				Progress      float64         `json:"progress"`
			} `json:"params"`
		}
		if err := json.Unmarshal([]byte(data), &message); err != nil {
			t.Fatalf("event data is not JSON: %q", data)
		}
		switch {
		case message.Method == "notifications/progress":
			if result {
				t.Fatalf("progress after the result: %q", text)
			}
			if string(message.Params.ProgressToken) != `"tok-7"` || message.ID != nil {
				t.Fatalf("progress notification = %s", data)
			}
			progress = append(progress, message.Params.Progress)
		case string(message.ID) == "7":
			result = true
		}
	}
	if len(progress) < 2 || !result {
		t.Fatalf("progress = %v, result = %v in %q", progress, result, text)
	}
	for i := 1; i < len(progress); i++ {
		if progress[i] <= progress[i-1] {
			t.Fatalf("progress does not increase: %v", progress)
		}
	}
}

// Without a token there is nothing a progress notification could refer to,
// so a slow call keeps the plain keepalive comments and no notification at all.
func TestHTTPSlowToolsCallWithoutATokenSendsNoProgress(t *testing.T) {
	srv := httptest.NewServer(httpHandler(delayedHandler(400*time.Millisecond, `{"jsonrpc":"2.0","id":8,"result":"ok"}`), 50*time.Millisecond, 60*time.Millisecond))
	defer srv.Close()

	body := `{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"bash","arguments":{},"_meta":{"claudecode/toolUseId":"toolu_2"}}}`
	resp := postMCP(t, srv.URL, body, "application/json, text/event-stream")
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	text := string(raw)

	if strings.Contains(text, "notifications/progress") {
		t.Fatalf("a call without a progress token got progress notifications: %q", text)
	}
	if strings.Count(text, ": keepalive") < 2 {
		t.Fatalf("a slow call without a token lost its keepalive comments: %q", text)
	}
	if !strings.Contains(text, `"id":8`) {
		t.Fatalf("the result did not arrive: %q", text)
	}
}

func TestProgressTokenAcceptsOnlyStringOrNumber(t *testing.T) {
	for body, want := range map[string]string{
		`{"params":{"_meta":{"progressToken":"a"}}}`:  `"a"`,
		`{"params":{"_meta":{"progressToken":42}}}`:   `42`,
		`{"params":{"_meta":{"progressToken":-1}}}`:   `-1`,
		`{"params":{"_meta":{"progressToken":{}}}}`:   ``,
		`{"params":{"_meta":{"progressToken":null}}}`: ``,
		`{"params":{"_meta":{}}}`:                     ``,
		`not json`:                                    ``,
	} {
		if got := string(progressToken([]byte(body))); got != want {
			t.Errorf("progressToken(%s) = %q, want %q", body, got, want)
		}
	}
}
