package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/cliexec"
	"amadeus/internal/harness/engine"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
	"amadeus/internal/skills"
)

// TestFakeAntigravityCLI is not a test but the `agy acp` stand-in of the chat
// test below: it takes the MCP server from the session and calls the tool the
// message names, with the message's arguments ("<tool> <json>").
func TestFakeAntigravityCLI(t *testing.T) {
	if os.Getenv("FAKE_AGY_CHAT") == "" {
		t.Skip("only run by TestChatStream_AntigravityRunsOnTheBridge")
	}
	type server struct {
		URL     string `json:"url"`
		Headers []struct{ Name, Value string }
	}
	var bridge server
	update := func(body string) {
		fmt.Println(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"agy-session","update":` + body + `}}`)
	}
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(nil, 64<<20)
	for in.Scan() {
		var m struct {
			ID     json.RawMessage
			Method string
			Params struct {
				MCPServers []server `json:"mcpServers"`
				Prompt     []struct{ Text string }
			}
		}
		_ = json.Unmarshal(in.Bytes(), &m)
		result := `{}`
		switch m.Method {
		case "session/new", "session/resume":
			bridge = m.Params.MCPServers[0]
			if m.Method == "session/new" {
				result = `{"sessionId":"agy-session"}`
			}
		case "session/prompt":
			tool, arguments, _ := strings.Cut(m.Params.Prompt[len(m.Params.Prompt)-1].Text, " ")
			update(`{"sessionUpdate":"tool_call","toolCallId":"c1","title":"amadeus/` + tool + `","rawInput":` + arguments + `}`)
			req, _ := http.NewRequest(http.MethodPost, bridge.URL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+tool+`","arguments":`+arguments+`}}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			for _, h := range bridge.Headers {
				req.Header.Set(h.Name, h.Value)
			}
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				os.Exit(4)
			}
			answer, _ := io.ReadAll(res.Body)
			text, _ := json.Marshal(string(answer))
			update(`{"sessionUpdate":"tool_call_update","toolCallId":"c1","status":"completed","rawOutput":` + string(text) + `}`)
			update(`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"bitti"}}`)
			result = `{"stopReason":"end_turn"}`
		}
		fmt.Println(`{"jsonrpc":"2.0","id":` + string(m.ID) + `,"result":` + result + `}`)
	}
	os.Exit(0)
}

// A chat with Antigravity runs on Amadeus's tools: a read answers, the
// conversation resumes, and a write waits for the person.
func TestChatStream_AntigravityRunsOnTheBridge(t *testing.T) {
	base := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "antigravity-1"), 0o700); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(command, []byte("#!/bin/sh\nexport FAKE_AGY_CHAT=1\nexec '"+self+"' -test.run='^TestFakeAntigravityCLI$'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	pool := accounts.New()
	if err := pool.Add(accounts.Account{ID: "antigravity-1", Brand: "antigravity", Command: command, ConfigEnv: "AMADEUS_ANTIGRAVITY_DIR", Active: true}); err != nil {
		t.Fatal(err)
	}
	h := testChatStreamHandler(t, router.New(pool, cliexec.New(base), receipt.NewWriter(t.TempDir())))
	server := httptest.NewServer(h)
	defer server.Close()
	workdir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workdir, "not.txt"), []byte("köprüden okundu"), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// events runs one turn up to its first event of a type in until.
	events := func(session, prompt string, until ...string) []router.StreamEvent {
		body, _ := json.Marshal(chatStreamRequest{Brand: "antigravity", Prompt: prompt, WorkDir: workdir, CLISessionID: session, Effort: "low"})
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/chat/stream", strings.NewReader(string(body)))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { res.Body.Close() })
		if res.StatusCode != http.StatusOK {
			data, _ := io.ReadAll(res.Body)
			t.Fatalf("chat = %d: %s", res.StatusCode, data)
		}
		decoder := json.NewDecoder(res.Body)
		var seen []router.StreamEvent
		for {
			e := nextChatEvent(t, decoder)
			seen = append(seen, e)
			for _, end := range append(until, "error") {
				if e.Type == end {
					if e.Type != "approval_request" {
						_, _ = io.Copy(io.Discard, res.Body) // the chat is free once its stream ended
					}
					return seen
				}
			}
		}
	}

	for _, session := range []string{"", "agy-session"} {
		got := events(session, `Read {"path":"not.txt"}`, "done")
		last := got[len(got)-1]
		if last.Type != "done" || last.CLISessionID != "agy-session" {
			t.Fatalf("read turn = %+v", got)
		}
		read := false
		for _, e := range got {
			if e.Type == "tool_use" && e.Tool != "mcp__amadeus__Read" {
				t.Fatalf("tool = %+v", e)
			}
			read = read || e.Type == "tool_result" && strings.Contains(e.Output, "köprüden okundu")
		}
		if !read {
			t.Fatalf("the bridge's answer did not come back: %+v", got)
		}
	}

	body, _ := json.Marshal(chatStreamRequest{Brand: "antigravity", WorkDir: workdir, CLISessionID: "agy-session", Action: chatActionCompact})
	if res := doRequest(t, h, http.MethodPost, "/v1/chat/stream", string(body), nil); res.Code != http.StatusBadRequest {
		t.Fatalf("compaction = %d: %s", res.Code, res.Body.String())
	}

	got := events("agy-session", `Write {"path":"yeni.txt","content":"x"}`, "approval_request", "done")
	if last := got[len(got)-1]; last.Type != "approval_request" || last.Tool != "Write" {
		t.Fatalf("write turn = %+v", got)
	}
	if _, err := os.Stat(filepath.Join(workdir, "yeni.txt")); !os.IsNotExist(err) {
		t.Fatal("the file was written with nobody's answer")
	}
}

func TestAntigravityAgentsWithMCPAreAlwaysMediated(t *testing.T) {
	table := agents.New()
	catalog := skills.New()
	if err := catalog.Add(skills.Skill{ID: "github", Name: "GitHub", Type: "mcp", Connection: map[string]any{"transport": "stdio", "command": "x"}}); err != nil {
		t.Fatal(err)
	}
	for _, a := range []agents.Agent{
		{ID: "with", Name: "With", Brand: "antigravity", SkillIDs: []string{"github"}},
		{ID: "without", Name: "Without", Brand: "antigravity"},
	} {
		if err := table.Add(a); err != nil {
			t.Fatal(err)
		}
	}
	deps := &engine.Deps{Agents: table, Skills: catalog}
	if !mediationRequested(deps, "with", "antigravity") || mediationRequested(deps, "without", "antigravity") || mediationRequested(deps, "brand:antigravity", "antigravity") {
		t.Fatal("only an agent with an MCP server is mediated")
	}
}
