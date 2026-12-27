package httpapi

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

// H3.6b made the capabilities of native agents model aware; the answers for
// claude, codex and ollama targets (agent, account and brand forms, with a
// model and without) are pinned byte for byte, as they were before it.
func TestBridgeAttachmentCapabilitiesBytes(t *testing.T) {
	defaultClient := http.DefaultClient
	http.DefaultClient = &http.Client{Transport: attachmentCapabilitiesRoundTripper(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"capabilities":["completion","vision"]}`)),
			Request:    req,
		}, nil
	})}
	defer func() { http.DefaultClient = defaultClient }()

	pool := accounts.New()
	for _, a := range []accounts.Account{
		{ID: "claude-1", Brand: "claude", Command: "claude", Active: true, Model: "claude-sonnet-5-5"},
		{ID: "codex-1", Brand: "codex", Command: "codex", Active: true, Model: "gpt-6"},
		{ID: "antigravity-1", Brand: "antigravity", Command: "agy", Active: true, Model: "gemini-helium"},
		{ID: "ollama-1", Brand: "ollama", Command: "ollama", Active: true, BaseURL: "http://ollama.invalid", Model: "qwen3-vl"},
	} {
		if err := pool.Add(a); err != nil {
			t.Fatal(err)
		}
	}
	roster := agents.New()
	for _, a := range []agents.Agent{
		{ID: "ajan-claude", Name: "C", Brand: "claude", AccountID: "claude-1"},
		{ID: "ajan-codex", Name: "X", Brand: "codex", AccountID: "codex-1"},
		{ID: "ajan-ollama", Name: "O", Brand: "ollama", AccountID: "ollama-1"},
	} {
		if err := roster.Add(a); err != nil {
			t.Fatal(err)
		}
	}
	r := router.New(pool, &fakeExecutor{}, receipt.NewWriter(t.TempDir()), router.WithAgents(roster))
	handler := NewHandler(r, testVaultStore(t), "", testMemDeps(t), roster,
		testRoomsDeps(t), testSkillsDeps(t), pool, testAccountAuthDeps(t), nil)
	for query, want := range map[string]string{
		"agent_id=ajan-claude":                     `{"brand":"claude","model":"claude-sonnet-5-5","image":true,"pdf":true,"text":true}`,
		"agent_id=ajan-claude&model=claude-opus-5": `{"brand":"claude","model":"claude-opus-5","image":true,"pdf":true,"text":true}`,
		"account_id=codex-1":                       `{"brand":"codex","model":"gpt-6","image":true,"pdf":false,"text":true,"reason":"` + codexBridgePDFUnsupportedReason + `"}`,
		"agent_id=ajan-codex&model=gpt-6-mini":     `{"brand":"codex","model":"gpt-6-mini","image":true,"pdf":false,"text":true,"reason":"` + codexBridgePDFUnsupportedReason + `"}`,
		"account_id=antigravity-1":                 `{"brand":"antigravity","model":"gemini-helium","image":true,"pdf":false,"text":true,"reason":"` + antigravityPDFUnsupportedReason + `"}`,
		"brand=claude":                             `{"brand":"claude","model":"claude-sonnet-5-5","image":true,"pdf":true,"text":true}`,
		"agent_id=ajan-ollama":                     `{"brand":"ollama","model":"qwen3-vl","image":true,"pdf":false,"text":true}`,
		"agent_id=ajan-ollama&model=llava":         `{"brand":"ollama","model":"llava","image":true,"pdf":false,"text":true}`,
	} {
		rec := doRequest(t, handler, http.MethodGet, "/v1/chat/attachment-capabilities?"+query, "", nil)
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != want {
			t.Errorf("%s: %d %s\nwant %s", query, rec.Code, rec.Body.String(), want)
		}
	}
}
