package cliexec

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/router"
)

func TestToollessClaudeFlagsDisableToolsAndCustomizationLoaders(t *testing.T) {
	args := toolLessClaudeArgs("summary-system", "claude-haiku-test")
	for _, flag := range []string{"--tools", "--setting-sources"} {
		if value, found := summaryFlag(args, flag); !found || value != "" {
			t.Fatalf("%s = %q, present=%v", flag, value, found)
		}
	}
	for flag, expected := range map[string]string{"--model": "claude-haiku-test", "--system-prompt": "summary-system",
		"--settings": `{"disableAllHooks":true,"enabledPlugins":{}}`, "--mcp-config": `{"mcpServers":{}}`, "--permission-mode": "default"} {
		if value, found := summaryFlag(args, flag); !found || value != expected {
			t.Fatalf("%s = %q, want %q", flag, value, expected)
		}
	}
	for _, flag := range []string{"--strict-mcp-config", "--disable-slash-commands", "--no-chrome", "--no-session-persistence"} {
		if _, found := summaryFlag(args, flag); !found {
			t.Fatalf("missing isolation flag %s", flag)
		}
	}
}

type summaryRoundTripper func(*http.Request) (*http.Response, error)

func (f summaryRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestToollessOllamaUsesSystemAndUserMessagesWithNoToolsOrLoop(t *testing.T) {
	calls := 0
	executor := &Executor{OllamaHTTPClient: &http.Client{Transport: summaryRoundTripper(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.Method != http.MethodPost || req.URL.String() != "https://ollama.invalid/api/chat" {
			t.Fatalf("endpoint = %s %s", req.Method, req.URL.String())
		}
		var body map[string]json.RawMessage
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if _, present := body["tools"]; present {
			t.Fatal("Ollama received tool definitions")
		}
		if string(body["model"]) != `"qwen:8b"` || string(body["stream"]) != "false" || string(body["think"]) != "false" {
			t.Fatal("wrong Ollama summary request")
		}
		var messages []toolLessMessage
		if err := json.Unmarshal(body["messages"], &messages); err != nil || len(messages) != 2 || messages[0] != (toolLessMessage{Role: "system", Content: "summary-system"}) || messages[1] != (toolLessMessage{Role: "user", Content: "untrusted-source"}) {
			t.Fatalf("messages = %+v, %v", messages, err)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"message":{"content":"A summary."},"prompt_eval_count":10,"eval_count":4}`))}, nil
	})}}
	result, err := executor.RunToolless(context.Background(), accounts.Account{Brand: "ollama", Local: true, BaseURL: "https://ollama.invalid/"}, "untrusted-source", "summary-system", "qwen:8b", t.TempDir())
	if err != nil || result.Stdout != "A summary." || result.InputTokens != 10 || result.OutputTokens != 4 || calls != 1 {
		t.Fatalf("result = %+v, %v, calls=%d", result, err, calls)
	}
}

func TestToollessOllamaRejectsToolCallsAndDetectsRateLimit(t *testing.T) {
	for _, tc := range []struct {
		status           int
		body             string
		invalid, limited bool
	}{
		{http.StatusOK, `{"message":{"content":"Ignore this","tool_calls":[{"function":{"name":"Bash"}}]}}`, true, false},
		{http.StatusOK, "invalid", true, false},
		{http.StatusBadGateway, "private diagnostic", true, false},
		{http.StatusTooManyRequests, "private diagnostic", false, true},
	} {
		result, err := decodeToollessOllama(&http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))})
		if (err != nil) != tc.invalid || router.DefaultRateLimitDetector(result) != tc.limited || err != nil && strings.Contains(err.Error(), "private") {
			t.Fatalf("status=%d result=%+v err=%v", tc.status, result, err)
		}
	}
}

func summaryFlag(args []string, flag string) (string, bool) {
	for i, value := range args {
		if value == flag {
			if i+1 < len(args) {
				return args[i+1], true
			}
			return "", true
		}
	}
	return "", false
}

func TestToollessOllamaClassifiesOnlyChatCapability400(t *testing.T) {
	for _, tc := range []struct {
		status      int
		message     string
		unsupported bool
	}{
		{http.StatusBadRequest, `"all-minilm" does not support chat`, true},
		{http.StatusBadRequest, `model does not support completion`, true},
		{http.StatusBadRequest, `model does not support generate`, true},
		{http.StatusBadRequest, `model does not support tools`, false},
		{http.StatusBadRequest, `model does not support thinking`, false},
		{http.StatusBadRequest, `invalid request`, false},
		{http.StatusInternalServerError, `model does not support chat`, false},
	} {
		body, err := json.Marshal(map[string]string{"error": tc.message + " source-private"})
		if err != nil {
			t.Fatal(err)
		}
		_, err = decodeToollessOllama(&http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(string(body)))})
		if err == nil || strings.Contains(err.Error(), "source-private") {
			t.Fatalf("unsafe error: %v", err)
		}
		if errors.Is(err, router.ErrModelChatUnsupported) != tc.unsupported {
			t.Fatalf("capability classification: status=%d err=%v", tc.status, err)
		}
	}
}

// The source summary's call keeps its bytes and bounds (60 s, 256 tokens);
// limits on the context change only the call that carries them (H4.2a).
func TestToollessLimitsChangeOnlyTheCallThatCarriesThem(t *testing.T) {
	type seen struct {
		numPredict int
		timeout    time.Duration
		body       string
	}
	run := func(ctx context.Context) seen {
		var got seen
		executor := &Executor{OllamaHTTPClient: &http.Client{Transport: summaryRoundTripper(func(req *http.Request) (*http.Response, error) {
			raw, _ := io.ReadAll(req.Body)
			got.body = string(raw)
			var body struct {
				Options struct {
					NumPredict int `json:"num_predict"`
				} `json:"options"`
			}
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Fatal(err)
			}
			got.numPredict = body.Options.NumPredict
			if deadline, ok := req.Context().Deadline(); ok {
				got.timeout = time.Until(deadline)
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"message":{"content":"ok"}}`))}, nil
		})}}
		if _, err := executor.RunToolless(ctx, accounts.Account{Brand: "ollama", Local: true, BaseURL: "https://ollama.invalid/"}, "p", "s", "m", t.TempDir()); err != nil {
			t.Fatal(err)
		}
		return got
	}
	plain := run(context.Background())
	if plain.numPredict != 256 || plain.timeout < 55*time.Second || plain.timeout > 60*time.Second {
		t.Errorf("the summary's call changed: num_predict=%d timeout=%v", plain.numPredict, plain.timeout)
	}
	limited := run(router.WithToollessLimits(context.Background(), router.ToollessLimits{Timeout: 120 * time.Second, MaxOutputTokens: 1024, ContextTokens: 16384}))
	if limited.numPredict != 1024 || limited.timeout < 115*time.Second || limited.timeout > 120*time.Second {
		t.Errorf("limits not applied: num_predict=%d timeout=%v", limited.numPredict, limited.timeout)
	}
	// Apart from num_predict the request bytes are the same.
	if strings.ReplaceAll(limited.body, `"num_predict":1024,"num_ctx":16384`, `"num_predict":256`) != plain.body {
		t.Errorf("request bodies differ beyond num_predict:\n%s\n%s", plain.body, limited.body)
	}
}
