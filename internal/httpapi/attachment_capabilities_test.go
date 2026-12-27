package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

type attachmentCapabilitiesRoundTripper func(*http.Request) (*http.Response, error)

func (f attachmentCapabilitiesRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestChatAttachmentCapabilitiesForCodexTarget(t *testing.T) {
	pool := accounts.New()
	if err := pool.Add(accounts.Account{ID: "codex-local", Brand: "codex", Command: "codex", Active: true}); err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil,
		testRoomsDeps(t), testSkillsDeps(t), pool, testAccountAuthDeps(t), nil)
	rec := doRequest(t, handler, http.MethodGet, "/v1/chat/attachment-capabilities?account_id=codex-local", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var got chatAttachmentCapabilities
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Brand != "codex" || !got.Image || got.PDF || !got.Text || got.Reason != codexBridgePDFUnsupportedReason {
		t.Fatalf("capabilities = %+v", got)
	}
}

func TestChatAttachmentCapabilitiesRejectsOllamaAgentExtrasForImages(t *testing.T) {
	showCalls := 0
	previousClient := http.DefaultClient
	http.DefaultClient = &http.Client{Transport: attachmentCapabilitiesRoundTripper(func(req *http.Request) (*http.Response, error) {
		showCalls++
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"capabilities":["completion","vision"]}`)),
			Request:    req,
		}, nil
	})}
	defer func() { http.DefaultClient = previousClient }()

	pool := accounts.New()
	if err := pool.Add(accounts.Account{
		ID: "ollama-agent-account", Brand: "ollama", Command: "ollama", Active: true,
		BaseURL: "http://ollama.invalid", Model: "qwen3-vl", Local: true,
	}); err != nil {
		t.Fatal(err)
	}
	roster := agents.New()
	if err := roster.Add(agents.Agent{
		ID: "optioned-vision-agent", Name: "Optioned vision", Brand: "ollama",
		ExtraArgs: []string{"--num-ctx", "4096"},
	}); err != nil {
		t.Fatal(err)
	}
	r := router.New(pool, &fakeExecutor{}, receipt.NewWriter(t.TempDir()), router.WithAgents(roster))
	handler := NewHandler(r, testVaultStore(t), "", testMemDeps(t), roster,
		testRoomsDeps(t), testSkillsDeps(t), pool, testAccountAuthDeps(t), nil)

	rec := doRequest(t, handler, http.MethodGet, "/v1/chat/attachment-capabilities?agent_id=optioned-vision-agent", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var got chatAttachmentCapabilities
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Brand != "ollama" || got.Model != "qwen3-vl" || got.Image || got.PDF || !got.Text || got.Reason != ollamaImageArgsUnsupportedReason {
		t.Fatalf("capabilities = %+v, want image unsupported with a reason for Ollama agent ExtraArgs", got)
	}
	if showCalls != 0 {
		t.Fatalf("Ollama /api/show calls = %d, want none when agent arguments already disable image attachments", showCalls)
	}
}

func TestChatAttachmentCapabilitiesFallsBackFromInactiveAgentAccount(t *testing.T) {
	backupModel := "qwen-vision:backup"
	defaultClient := http.DefaultClient
	http.DefaultClient = &http.Client{Transport: attachmentCapabilitiesRoundTripper(func(req *http.Request) (*http.Response, error) {
		var body struct {
			Model string `json:"model"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Errorf("decode Ollama request: %v", err)
		}
		if body.Model != backupModel {
			t.Errorf("Ollama model = %q, want backup model %q", body.Model, backupModel)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"capabilities":["completion","vision"]}`)),
			Request:    req,
		}, nil
	})}
	defer func() { http.DefaultClient = defaultClient }()

	pool := accounts.New()
	if err := pool.Add(accounts.Account{
		ID: "ollama-pinned", Brand: "ollama", Command: "ollama", Active: false,
		BaseURL: "http://ollama.invalid", Model: "qwen-text:pinned",
	}); err != nil {
		t.Fatal(err)
	}
	if err := pool.Add(accounts.Account{
		ID: "ollama-backup", Brand: "ollama", Command: "ollama", Active: true,
		BaseURL: "http://ollama.invalid", Model: backupModel,
	}); err != nil {
		t.Fatal(err)
	}
	roster := agents.New()
	if err := roster.Add(agents.Agent{
		ID: "vision-agent", Name: "Vision", Brand: "ollama", AccountID: "ollama-pinned",
	}); err != nil {
		t.Fatal(err)
	}
	r := router.New(pool, &fakeExecutor{}, receipt.NewWriter(t.TempDir()), router.WithAgents(roster))
	handler := NewHandler(r, testVaultStore(t), "", testMemDeps(t), roster,
		testRoomsDeps(t), testSkillsDeps(t), pool, testAccountAuthDeps(t), nil)

	rec := doRequest(t, handler, http.MethodGet, "/v1/chat/attachment-capabilities?agent_id=vision-agent", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var got chatAttachmentCapabilities
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Brand != "ollama" || got.Model != backupModel || !got.Image || !got.Text || got.PDF {
		t.Fatalf("capabilities = %+v, want vision capability from the active backup account", got)
	}
}
