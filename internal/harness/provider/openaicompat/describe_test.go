package openaicompat

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"amadeus/internal/harness"
	"amadeus/internal/harness/modelcaps"
)

const imageB64 = "aW1hZ2UtYnl0ZXMtZm9yLXRlc3Q="

func probeServer(t *testing.T, handler http.HandlerFunc) (*httptest.Server, *[]byte) {
	t.Helper()
	var last []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		last, _ = io.ReadAll(r.Body)
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, &last
}

func sse(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, body)
	}
}

// probeCapabilities measures what the adapter really does, independently of
// Describe, so the two can be compared field by field.
func probeCapabilities(t *testing.T) harness.Capabilities {
	t.Helper()
	ctx := context.Background()
	var got harness.Capabilities

	srv, body := probeServer(t, sse(fixture(t, "fragmented_call.sse")))
	media := mapMedia{}
	res, err := custom(srv).Complete(ctx, harness.ProviderRequest{
		Model: "m", System: "SYS-PROMPT", Images: []string{imageB64}, Media: media,
		Messages: []harness.Message{
			{Role: harness.RoleUser, Content: "q", Media: []harness.MediaRef{media.add("user-image-bytes", 2, 2)}},
			{Role: harness.RoleAssistant, ToolCalls: []harness.ToolCall{{ID: "t1", Name: "ReadMediaFile", Input: json.RawMessage(`{}`)}}},
			{Role: harness.RoleTool, ToolCallID: "t1", Content: "s", Media: []harness.MediaRef{media.add("tool-image-bytes", 2, 2)}},
		},
		Tools: []harness.ToolSchema{{Name: "Read", Parameters: json.RawMessage(`{"type":"object"}`)}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	got.Tools = bytes.Contains(*body, []byte(`"name":"Read"`)) && len(res.ToolCalls) == 1
	got.SystemPrompt = bytes.Contains(*body, []byte(`{"role":"system","content":"SYS-PROMPT"}`))
	got.Images = bytes.Contains(*body, []byte(imageB64))
	got.ToolResultImages = bytes.Contains(*body, []byte(base64.StdEncoding.EncodeToString([]byte("tool-image-bytes"))))
	got.UserImages = bytes.Contains(*body, []byte(base64.StdEncoding.EncodeToString([]byte("user-image-bytes"))))
	got.PromptCache = bytes.Contains(*body, []byte("cache_control"))
	got.ReportsCost = res.CostUSD != nil
	got.CacheUsage = res.CacheReadInputTokens > 0

	for _, f := range []string{"reasoning.sse", "reasoning_content.sse"} {
		var ev events
		if _, err := custom(serve(t, fixture(t, f))).Complete(ctx, harness.ProviderRequest{Model: "m"}, collect(&ev)); err != nil {
			t.Fatal(err)
		}
		got.Thinking = ev.thinking != ""
		if !got.Thinking {
			break
		}
	}

	srv, _ = probeServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	_, err = custom(srv).Complete(ctx, harness.ProviderRequest{Model: "m"}, nil)
	var pe *harness.ProviderError
	got.RetryAfter = errors.As(err, &pe) && pe.RetryAfter == 7*time.Second

	_, err = custom(serve(t, fixture(t, "midstream_error.sse"))).Complete(ctx, harness.ProviderRequest{Model: "m"}, nil)
	got.TransientStreamErrors = harness.IsRetryable(err)
	return got
}

func TestDescribeMatchesBehavior(t *testing.T) {
	info := New(named(t, "openrouter"), "").Describe()
	if info.Name != "openai-chat" {
		t.Fatalf("Name = %q", info.Name)
	}
	// The model table's rows are scoped by this name.
	if info.Name != modelcaps.OpenAIChat {
		t.Fatalf("modelcaps calls it %q", modelcaps.OpenAIChat)
	}
	want := harness.Capabilities{Tools: true, SystemPrompt: true, ToolResultImages: true, UserImages: true, Thinking: true, CacheUsage: true, RetryAfter: true, TransientStreamErrors: true}
	if info.Capabilities != want {
		t.Fatalf("Describe\n got %+v\nwant %+v", info.Capabilities, want)
	}
	if probed := probeCapabilities(t); probed != info.Capabilities {
		t.Fatalf("Describe claims differ from behavior\nclaimed %+v\nprobed  %+v", info.Capabilities, probed)
	}
}

func TestContextWindowTable(t *testing.T) {
	var p harness.ContextWindower = New(named(t, "openrouter"), "")
	for model, want := range map[string]int{
		"openai/gpt-5": 272_000, "gpt-5": 272_000, "openai/gpt-4o": 128_000, "gpt-4o-audio-preview": 0,
		"anthropic/claude-opus-5": 1_000_000, "anthropic/claude-sonnet-4.5": 200_000,
		"deepseek-flash": 1_048_576, "moonshotai/kimi-k2.6": 262_144, "qwen3:8b": 0, "": 0,
	} {
		if got := p.ContextWindow(model); got != want {
			t.Errorf("ContextWindow(%q) = %d, want %d", model, got, want)
		}
	}
}
