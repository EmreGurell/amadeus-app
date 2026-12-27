package anthropic

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"amadeus/internal/harness"
)

const imageB64 = "aW1hZ2UtYnl0ZXMtZm9yLXRlc3Q="

// probeServer answers every request with handler and keeps the last body.
func probeServer(t *testing.T, handler func(w http.ResponseWriter, r *http.Request, body []byte)) (*httptest.Server, *[]byte) {
	t.Helper()
	var last []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		last = body
		handler(w, r, body)
	}))
	t.Cleanup(srv.Close)
	return srv, &last
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func sse(data []byte) func(http.ResponseWriter, *http.Request, []byte) {
	return func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write(data)
	}
}

// probeCapabilities measures, for one configuration, what the adapter really
// does - independently of Describe - so the two can be compared field by
// field.
func probeCapabilities(t *testing.T, kind AuthKind, opts ...Option) harness.Capabilities {
	t.Helper()
	ctx := context.Background()
	build := func(srv *httptest.Server) *Provider {
		return New(Credential{Kind: kind, Secret: "s"},
			append([]Option{WithBaseURL(srv.URL), WithHTTPClient(srv.Client())}, opts...)...)
	}
	var got harness.Capabilities

	// Tools: the schema reaches the wire and the reply's tool_use is parsed,
	// whichever credential is used. The server's own rule about oauth tokens
	// and tools is an account fact, not an adapter one, and is not played here.
	tooled := fixture(t, "single_tool_call.sse")
	srv, body := probeServer(t, sse(tooled))
	res, err := build(srv).Complete(ctx, harness.ProviderRequest{
		Model: "m", System: "SYS-PROMPT", Images: []string{imageB64},
		Messages: []harness.Message{{Role: harness.RoleUser, Content: "q"}},
		Tools:    []harness.ToolSchema{{Name: "read_file", Parameters: json.RawMessage(`{"type":"object"}`)}},
	}, nil)
	got.Tools = err == nil && bytes.Contains(*body, []byte(`"read_file"`)) && len(res.ToolCalls) == 1
	// PromptCache: a breakpoint marker reaches the wire.
	got.PromptCache = bytes.Contains(*body, []byte(`"cache_control"`))

	// SystemPrompt and Images, from a tool-free request any credential sends.
	srv, body = probeServer(t, sse(fixture(t, "text_with_thinking.sse")))
	var thinking bool
	res, err = build(srv).Complete(ctx, harness.ProviderRequest{
		Model: "m", System: "SYS-PROMPT", Images: []string{imageB64},
		Messages: []harness.Message{{Role: harness.RoleUser, Content: "q"}},
	}, func(e harness.ProviderEvent) {
		if e.Type == harness.EventThinking && e.Delta != "" {
			thinking = true
		}
	})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	var wire map[string]any
	if err := json.Unmarshal(*body, &wire); err != nil {
		t.Fatal(err)
	}
	got.SystemPrompt = systemText(wire["system"]) == "SYS-PROMPT"
	got.Images = bytes.Contains(*body, []byte(imageB64))

	// ToolResultImages: a tool result's Message.Media reaches the wire.
	media := mapMedia{}
	toolImage := media.add("tool-image-bytes", 2, 2)
	srv, body = probeServer(t, sse(fixture(t, "text_with_thinking.sse")))
	if _, err := build(srv).Complete(ctx, harness.ProviderRequest{Model: "m", Media: media, Messages: []harness.Message{
		{Role: harness.RoleUser, Content: "q", Media: []harness.MediaRef{media.add("user-image-bytes", 2, 2)}},
		{Role: harness.RoleAssistant, ToolCalls: []harness.ToolCall{{ID: "t1", Name: "ReadMediaFile", Input: json.RawMessage(`{}`)}}},
		{Role: harness.RoleTool, ToolCallID: "t1", Content: "s", Media: []harness.MediaRef{toolImage}},
	}}, nil); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	got.ToolResultImages = bytes.Contains(*body, []byte(base64.StdEncoding.EncodeToString([]byte("tool-image-bytes"))))
	got.UserImages = bytes.Contains(*body, []byte(base64.StdEncoding.EncodeToString([]byte("user-image-bytes"))))
	// Thinking: requested on the wire and emitted as events.
	_, asked := wire["thinking"]
	got.Thinking = asked && thinking
	got.ReportsCost = res.CostUSD != nil

	// CacheUsage.
	srv, _ = probeServer(t, sse(fixture(t, "cache_usage.sse")))
	res, err = build(srv).Complete(ctx, harness.ProviderRequest{Model: "m"}, nil)
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	got.CacheUsage = res.CacheReadInputTokens > 0 || res.CacheCreationInputTokens > 0

	// RetryAfter.
	srv, _ = probeServer(t, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	_, err = build(srv).Complete(ctx, harness.ProviderRequest{Model: "m"}, nil)
	var pe *harness.ProviderError
	got.RetryAfter = errors.As(err, &pe) && pe.RetryAfter == 7*time.Second

	// TransientStreamErrors.
	srv, _ = probeServer(t, sse([]byte(`data: {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`+"\n\n")))
	_, err = build(srv).Complete(ctx, harness.ProviderRequest{Model: "m"}, nil)
	got.TransientStreamErrors = err != nil && harness.IsRetryable(err)

	return got
}

func TestDescribeMatchesBehavior(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind AuthKind
		opts []Option
		want harness.Capabilities
	}{
		{"api-key", AuthAPIKey, nil, harness.Capabilities{
			Tools: true, ToolResultImages: true, UserImages: true, SystemPrompt: true, Thinking: true, CacheUsage: true, PromptCache: true, RetryAfter: true, TransientStreamErrors: true,
		}},
		{"oauth-token", AuthOAuthToken, nil, harness.Capabilities{
			Tools: true, ToolResultImages: true, UserImages: true, SystemPrompt: true, Thinking: true, CacheUsage: true, PromptCache: true, RetryAfter: true, TransientStreamErrors: true,
		}},
		{"api-key, thinking off", AuthAPIKey, []Option{WithThinking(false)}, harness.Capabilities{
			Tools: true, ToolResultImages: true, UserImages: true, SystemPrompt: true, Thinking: false, CacheUsage: true, PromptCache: true, RetryAfter: true, TransientStreamErrors: true,
		}},
		{"api-key, prompt cache off", AuthAPIKey, []Option{WithPromptCache(false)}, harness.Capabilities{
			Tools: true, ToolResultImages: true, UserImages: true, SystemPrompt: true, Thinking: true, CacheUsage: true, PromptCache: false, RetryAfter: true, TransientStreamErrors: true,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := New(Credential{Kind: tc.kind, Secret: "s"}, tc.opts...).Describe()
			if info.Name != "anthropic-messages" {
				t.Fatalf("Name = %q", info.Name)
			}
			if info.Capabilities != tc.want {
				t.Fatalf("Describe\n got %+v\nwant %+v", info.Capabilities, tc.want)
			}
			if probed := probeCapabilities(t, tc.kind, tc.opts...); probed != info.Capabilities {
				t.Fatalf("Describe claims differ from behavior\nclaimed %+v\nprobed  %+v", info.Capabilities, probed)
			}
		})
	}
}

// systemText reads the system prompt back from a decoded body: a plain string,
// or (prompt cache on) an array of text blocks.
func systemText(v any) string {
	switch s := v.(type) {
	case string:
		return s
	case []any:
		var out string
		for _, b := range s {
			if m, ok := b.(map[string]any); ok {
				if t, ok := m["text"].(string); ok {
					out += t
				}
			}
		}
		return out
	}
	return ""
}
