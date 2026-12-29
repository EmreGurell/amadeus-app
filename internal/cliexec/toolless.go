package cliexec

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/modelcatalog"
	"amadeus/internal/router"
)

const (
	toolLessTimeout          = 60 * time.Second
	toolLessMaxResponseBytes = 64 << 10
	toolLessMaxTokens        = 256
	toolLessClaudeSettings   = `{"disableAllHooks":true,"enabledPlugins":{}}`
)

func (e *Executor) RunToolless(ctx context.Context, account accounts.Account, prompt, systemPrompt, model, workDir string) (router.Result, error) {
	if !router.SupportsToollessAccount(account) || workDir == "" {
		return router.Result{}, router.ErrToollessUnsupported
	}
	limits := router.ToollessLimitsFrom(ctx)
	timeout := toolLessTimeout
	if limits.Timeout > 0 {
		timeout = limits.Timeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if account.Brand == "ollama" {
		maxTokens := toolLessMaxTokens
		if limits.MaxOutputTokens > 0 {
			maxTokens = limits.MaxOutputTokens
		}
		return e.runToollessOllama(ctx, account, prompt, systemPrompt, model, maxTokens, limits.ContextTokens)
	}
	return e.Run(ctx, account, prompt, toolLessClaudeArgs(systemPrompt, model), workDir, nil)
}

func toolLessClaudeArgs(systemPrompt, model string) []string {
	return []string{"--model", model, "--system-prompt", systemPrompt,
		"--tools", "", "--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`,
		"--setting-sources", "", "--settings", toolLessClaudeSettings,
		"--disable-slash-commands", "--no-chrome", "--permission-mode", "default", "--no-session-persistence"}
}

type toolLessMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func (e *Executor) runToollessOllama(ctx context.Context, account accounts.Account, prompt, systemPrompt, model string, maxTokens, contextTokens int) (router.Result, error) {
	body, err := json.Marshal(struct {
		Model    string            `json:"model"`
		Messages []toolLessMessage `json:"messages"`
		Stream   bool              `json:"stream"`
		Think    bool              `json:"think"`
		Options  struct {
			NumPredict int `json:"num_predict"`
			NumCtx     int `json:"num_ctx,omitempty"`
		} `json:"options"`
	}{Model: model, Messages: []toolLessMessage{{Role: "system", Content: systemPrompt}, {Role: "user", Content: prompt}},
		Options: struct {
			NumPredict int `json:"num_predict"`
			NumCtx     int `json:"num_ctx,omitempty"`
		}{NumPredict: maxTokens, NumCtx: contextTokens}})
	if err != nil {
		return router.Result{}, errors.New("cliexec: summary request invalid")
	}
	baseURL := strings.TrimRight(account.BaseURL, "/")
	if baseURL == "" {
		baseURL = modelcatalog.OllamaBaseURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/chat", bytes.NewReader(body))
	if err != nil {
		return router.Result{}, errors.New("cliexec: summary request invalid")
	}
	req.Header.Set("Content-Type", "application/json")
	client := e.OllamaHTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return router.Result{}, errors.New("cliexec: summary model unavailable")
	}
	defer resp.Body.Close()
	return decodeToollessOllama(resp)
}

func decodeToollessOllama(resp *http.Response) (router.Result, error) {
	if resp.StatusCode == http.StatusTooManyRequests {
		return router.Result{ExitCode: 1, Stderr: "rate limit"}, nil
	}
	if resp.StatusCode == http.StatusBadRequest && ollamaChatUnsupported(resp.Body) {
		return router.Result{}, router.ErrModelChatUnsupported
	}
	if resp.StatusCode != http.StatusOK {
		return router.Result{}, errors.New("cliexec: summary model unavailable")
	}
	var reply struct {
		Message struct {
			Content   string            `json:"content"`
			ToolCalls []json.RawMessage `json:"tool_calls"`
		} `json:"message"`
		PromptEvalCount int `json:"prompt_eval_count"`
		EvalCount       int `json:"eval_count"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, toolLessMaxResponseBytes)).Decode(&reply); err != nil || len(reply.Message.ToolCalls) != 0 {
		return router.Result{}, errors.New("cliexec: summary model response invalid")
	}
	return router.Result{Stdout: reply.Message.Content, InputTokens: reply.PromptEvalCount, OutputTokens: reply.EvalCount}, nil
}

func ollamaChatUnsupported(body io.Reader) bool {
	var reply struct {
		Error string `json:"error"`
	}
	if json.NewDecoder(io.LimitReader(body, toolLessMaxResponseBytes)).Decode(&reply) != nil {
		return false
	}
	message := strings.ToLower(reply.Error)
	for _, unsupported := range []string{
		"does not support chat", "doesn't support chat", "does not support completion",
		"does not support generate", "does not support text generation", "only supports embedding",
	} {
		if strings.Contains(message, unsupported) {
			return true
		}
	}
	return false
}
