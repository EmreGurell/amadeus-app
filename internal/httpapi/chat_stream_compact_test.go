package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/chatjournal"
	"amadeus/internal/router"
)

// fakeCompactExecutor records which path a turn took: RunStream for an
// ordinary turn, RunCompactStream for a compaction.
type fakeCompactExecutor struct {
	fakeStreamExecutor
	compactCalls   int
	compactArgs    []string
	compactSession string
	compactEvents  []router.StreamEvent
}

func (f *fakeCompactExecutor) RunCompactStream(_ context.Context, account accounts.Account, args []string, _ string, cliSessionID string, _ *agents.Agent, onEvent func(router.StreamEvent)) (router.Result, error) {
	f.compactCalls++
	f.gotAccountID = account.ID
	f.compactArgs = append([]string(nil), args...)
	f.compactSession = cliSessionID
	for _, e := range f.compactEvents {
		onEvent(e)
	}
	return router.Result{ExitCode: 0}, nil
}

var compactStreamEvents = []router.StreamEvent{
	{Type: "compacting"},
	{Type: "compact", CompactTrigger: "manual", PreTokens: 3954, PostTokens: 739},
	{Type: "done", CLISessionID: "cli-1", ContextTokens: 739, ContextWindow: 1000000,
		ContextBreakdown: &router.ContextBreakdown{Source: "claude", Categories: []router.ContextCategory{{ID: "system_prompt", Kind: "used", Tokens: 3175}}}},
}

func TestChatStream_CompactRequestValidation(t *testing.T) {
	exec := &fakeCompactExecutor{}
	h := testChatStreamHandler(t, testRouter(t, exec))
	for name, tc := range map[string]struct {
		body, want string
		code       int
	}{
		"no session":     {`{"brand":"claude","action":"compact","prompt":""}`, "Sıkıştırmak için önce sohbette bir tur olmalı", http.StatusBadRequest},
		"unknown action": {`{"brand":"claude","action":"rewind","prompt":"x","cli_session_id":"cli-1"}`, "Geçersiz eylem", http.StatusBadRequest},
		"ollama":         {`{"brand":"ollama","action":"compact","prompt":"","cli_session_id":"cli-1"}`, errNativeChatNotFound.Error(), http.StatusConflict},
	} {
		t.Run(name, func(t *testing.T) {
			rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream", tc.body, nil)
			if rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.want) {
				t.Fatalf("status = %d body = %s, want %d %q", rec.Code, rec.Body.String(), tc.code, tc.want)
			}
		})
	}
	if exec.calls != 0 || exec.compactCalls != 0 {
		t.Fatalf("a rejected request reached the executor: %d/%d", exec.calls, exec.compactCalls)
	}
}

// A compaction runs RunCompactStream: no prompt, skills or attachments reach
// it whatever the body carried, and its events stream like any turn's.
func TestChatStream_CompactTurnUsesTheCompactionPath(t *testing.T) {
	exec := &fakeCompactExecutor{compactEvents: compactStreamEvents}
	h := testChatStreamHandler(t, testRouter(t, exec))
	rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream",
		`{"brand":"claude","action":"compact","prompt":"ignored /etc/passwd","skill_ids":["s-1"],"attachments":["a-1"],"cli_session_id":"cli-1"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if exec.compactCalls != 1 || exec.calls != 0 || exec.compactSession != "cli-1" {
		t.Fatalf("compact calls = %d, stream calls = %d, session = %q", exec.compactCalls, exec.calls, exec.compactSession)
	}
	if joined := strings.Join(exec.compactArgs, " "); strings.Contains(joined, "ignored") || !strings.Contains(joined, "--disable-slash-commands") {
		// The executor, not httpapi, drops the flag; the request side passes
		// the chat's ordinary bridge flags through unchanged.
		t.Fatalf("compact args = %q", exec.compactArgs)
	}
	events := decodeNDJSON(t, rec.Body.Bytes())
	var types []string
	for _, e := range events {
		types = append(types, e.Type)
	}
	if strings.Join(types, ",") != "compacting,compact,done" {
		t.Fatalf("events = %v", types)
	}
	if done := events[2]; done.ContextBreakdown == nil || done.ContextBreakdown.Categories[0].ID != "system_prompt" {
		t.Fatalf("done = %+v", done)
	}
}

func TestChatStream_CompactWhileATurnRunsIsAConflict(t *testing.T) {
	h := testChatStreamHandler(t, testRouter(t, &fakeHarnessMCPExecutor{}))
	server := httptest.NewServer(h)
	defer server.Close()
	decoder, disconnect, turnID := startApprovalChatWithTurnID(t, server.URL, t.TempDir(), "existing-provider")
	defer disconnect()
	pendingChatApproval(t, decoder)
	defer doRequest(t, h, http.MethodPost, "/v1/chat/turns/"+turnID+"/cancel", "", nil)
	conflict := doRequest(t, h, http.MethodPost, "/v1/chat/stream", `{"brand":"claude","action":"compact","prompt":"","cli_session_id":"existing-provider"}`, nil)
	if conflict.Code != http.StatusConflict {
		t.Fatalf("compaction during a turn = %d: %s", conflict.Code, conflict.Body.String())
	}
}

// The journal keeps a compaction as a turn without a user message, and every
// done's breakdown on its terminal row.
func TestChatJournalCompactTurnHasNoUserMessageAndKeepsTheBreakdown(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	exec := &fakeCompactExecutor{compactEvents: compactStreamEvents}
	h := testChatJournalHandler(t, testRouter(t, exec), cj)
	rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream",
		`{"brand":"claude","action":"compact","prompt":"","cli_session_id":"cli-1","conversation_id":"c1","client_message_id":"m-compact"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	flushJournal(t, cj)
	_, resp := getItems(t, h, "")
	if got := strings.Join(kinds(resp.Rows), ","); got != "epoch,item,terminal" {
		t.Fatalf("row kinds = %s, want only the compact item and the terminal", got)
	}
	var item chatjournal.ItemData
	_ = json.Unmarshal(resp.Rows[1].Data, &item)
	if item.Type != chatjournal.TypeCompact || item.PreTokens != 3954 || item.PostTokens != 739 {
		t.Fatalf("compact item = %+v", item)
	}
	var term chatjournal.TerminalData
	if err := json.Unmarshal(resp.Rows[2].Data, &term); err != nil {
		t.Fatal(err)
	}
	if term.Reason != chatjournal.TermDone || term.ContextTokens != 739 ||
		string(term.ContextBreakdown) != `{"source":"claude","categories":[{"id":"system_prompt","kind":"used","tokens":3175}]}` {
		t.Fatalf("terminal = %+v (%s)", term, term.ContextBreakdown)
	}
}

// A reader that predates (or postdates) the breakdown's fields decodes a row
// with unknown fields inside it without failing.
func TestChatJournalTerminalBreakdownToleratesUnknownFields(t *testing.T) {
	row := []byte(`{"reason":"done","context_tokens":10,"context_window":100,"context_breakdown":{"source":"future","categories":[{"id":"new_kind","kind":"weird","tokens":3,"extra":{"x":1}}],"unknown_top":[1,2]},"unknown":true}`)
	var term chatjournal.TerminalData
	if err := json.Unmarshal(row, &term); err != nil || term.ContextTokens != 10 || !json.Valid(term.ContextBreakdown) {
		t.Fatalf("terminal = %+v, %v", term, err)
	}
	var b router.ContextBreakdown
	if err := json.Unmarshal(term.ContextBreakdown, &b); err != nil || b.Categories[0].ID != "new_kind" {
		t.Fatalf("breakdown = %+v, %v", b, err)
	}
}

func TestImportedContextBreakdownKeepsOnlyABoundedObject(t *testing.T) {
	for raw, keep := range map[string]bool{
		`{"source":"claude","categories":[]}`: true,
		`"a string"`:                          false,
		`[1,2]`:                               false,
		`null`:                                false,
		``:                                    false,
		`{"source":"` + strings.Repeat("x", 17<<10) + `"}`:            false,
		`{"source":"codex","categories":[{"id":"x","kind":"free"}]} `: true,
	} {
		got := importedContextBreakdown(json.RawMessage(raw))
		if (got != nil) != keep {
			t.Errorf("importedContextBreakdown(%.40q) = %s, keep = %t", raw, got, keep)
		}
	}
	item := importWireItem{Kind: "done", Input: json.RawMessage(`{"context_tokens":5,"context_window":10,"context_breakdown":"bad"}`)}
	rec, ok := legacyRecord(item)
	if !ok || rec.Data.(chatjournal.ItemData).ContextTokens != 5 || rec.Data.(chatjournal.ItemData).ContextBreakdown != nil {
		t.Fatalf("legacy done = %+v", rec)
	}
}

// worstContextBreakdown fills every list to the gateway's bounds (cliexec:
// 32 categories, 64 MCP servers, 64 memory files, labels up to 128 bytes)
// with labels made of label, and token counts at their widest.
func worstContextBreakdown(label string) *router.ContextBreakdown {
	name := func(i int) string {
		return fmt.Sprintf("%03d", i) + strings.Repeat(label, (128-3)/len(label))
	}
	b := &router.ContextBreakdown{Source: "claude", AutocompactThreshold: math.MaxInt,
		Messages: &router.ContextMessages{ToolCallTokens: math.MaxInt, ToolResultTokens: math.MaxInt, AttachmentTokens: math.MaxInt,
			AssistantTokens: math.MaxInt, UserTokens: math.MaxInt, OtherTokens: math.MaxInt}}
	for i := range 32 {
		b.Categories = append(b.Categories, router.ContextCategory{ID: name(i), Kind: name(i), Tokens: math.MaxInt})
	}
	for i := range 64 {
		b.MCPServers = append(b.MCPServers, router.ContextMCPServer{Server: name(i), Tokens: math.MaxInt})
		b.MemoryFiles = append(b.MemoryFiles, router.ContextMemoryFile{Name: name(i), Tokens: math.MaxInt})
	}
	return b
}

// A breakdown at the list bounds outgrows the journal row share; it is stored
// with its detail lists trimmed, never dropped, and with every category.
func TestJournalContextBreakdownTrimsListsToFit(t *testing.T) {
	b := worstContextBreakdown("x")
	if full, _ := json.Marshal(b); len(full) <= chatjournal.MaxContextBreakdownBytes {
		t.Fatalf("the worst case (%d bytes) must exceed the bound for this test to mean anything", len(full))
	}
	data := journalContextBreakdown(b)
	if data == nil || len(data) > chatjournal.MaxContextBreakdownBytes {
		t.Fatalf("stored %d bytes, want a breakdown within %d", len(data), chatjournal.MaxContextBreakdownBytes)
	}
	var stored router.ContextBreakdown
	if err := json.Unmarshal(data, &stored); err != nil {
		t.Fatal(err)
	}
	if len(stored.Categories) != 32 || stored.Messages == nil || stored.AutocompactThreshold != math.MaxInt {
		t.Fatalf("categories %d, messages %v, threshold %d: only the detail lists may be trimmed",
			len(stored.Categories), stored.Messages, stored.AutocompactThreshold)
	}
	// Memory files go before MCP servers, each from the end of its list.
	if len(stored.MemoryFiles) != 0 || len(stored.MCPServers) == 0 || len(stored.MCPServers) == 64 ||
		stored.MCPServers[0].Server != b.MCPServers[0].Server {
		t.Fatalf("memory files %d, MCP servers %d", len(stored.MemoryFiles), len(stored.MCPServers))
	}
	if b.MemoryFiles == nil || len(b.MCPServers) != 64 {
		t.Fatal("the live breakdown must not be changed")
	}
	// Labels that JSON escapes six-fold make even the categories too big:
	// left out rather than stored partially or over the bound.
	if data := journalContextBreakdown(worstContextBreakdown("<")); data != nil {
		t.Fatalf("stored %d bytes of a breakdown whose categories cannot fit", len(data))
	}
}
