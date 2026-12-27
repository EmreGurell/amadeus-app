package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"amadeus/internal/bridgeauth"
	"amadeus/internal/harness/engine"
	"amadeus/internal/skills"
)

// H7.4a: both CLI bridges offer Workflow to the main chat only, and only when
// the gateway has it on.
func TestWorkflowOnTheBridges(t *testing.T) {
	for _, brand := range []string{"claude", "codex"} {
		for _, c := range []struct{ on, mainChat, want bool }{{false, true, false}, {true, true, true}, {true, false, false}} {
			deps := &engine.Deps{Agents: testAgentsTable(t), Skills: skills.New()}
			if c.on {
				h := &HarnessDeps{Engine: deps}
				h.EnableWorkflow()
			}
			args, _, cleanup, err := startHarnessBridge(context.Background(), deps, engine.Request{SessionID: "wf-" + brand, AgentID: "hera", WorkDir: t.TempDir(), MainChat: c.mainChat}, brand)
			if err != nil {
				t.Fatal(err)
			}
			url, auth := bridgeEndpoint(t, brand, args)
			req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", auth)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			list, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if got := strings.Contains(string(list), `"name":"Workflow"`); got != c.want {
				t.Errorf("%s %+v: tools/list Workflow=%v", brand, c, got)
			}
			if brand == "claude" {
				allow := slices.Index(args, "--allowedTools")
				if got := slices.Contains(args[allow+1:], "mcp__amadeus__Workflow"); got != c.want {
					t.Errorf("%+v: allow list Workflow=%v", c, got)
				}
			}
			cleanup()
		}
	}
}

// bridgeEndpoint is a started bridge's address and authorization header.
func bridgeEndpoint(t *testing.T, brand string, args []string) (url, auth string) {
	t.Helper()
	if brand == "claude" {
		data, err := os.ReadFile(args[1])
		if err != nil {
			t.Fatal(err)
		}
		var cfg struct {
			Servers map[string]struct {
				URL     string            `json:"url"`
				Headers map[string]string `json:"headers"`
			} `json:"mcpServers"`
		}
		if err := json.Unmarshal(data, &cfg); err != nil {
			t.Fatal(err)
		}
		s := cfg.Servers["amadeus"]
		return s.URL, s.Headers["Authorization"]
	}
	var helper string
	for _, a := range args {
		if v, ok := strings.CutPrefix(a, "mcp_servers.amadeus.url="); ok {
			url = strings.Trim(v, `"`)
		}
		if v, ok := strings.CutPrefix(a, "mcp_servers.amadeus."+bridgeauth.HelperKey+"="); ok {
			helper = strings.Trim(v, `"`)
		}
	}
	fields := strings.Fields(helper)
	if len(fields) != 3 {
		t.Fatalf("headers helper yok: %q", args)
	}
	var out bytes.Buffer
	if err := bridgeauth.RunHeaders(fields[2:], &out); err != nil {
		t.Fatal(err)
	}
	var headers map[string]string
	if err := json.Unmarshal(out.Bytes(), &headers); err != nil {
		t.Fatal(err)
	}
	return url, headers["Authorization"]
}
