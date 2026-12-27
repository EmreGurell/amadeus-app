package ollama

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

func probeServer(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) (*httptest.Server, *[]byte) {
	t.Helper()
	var last []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		last, _ = io.ReadAll(r.Body)
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, &last
}

func ndjson(data []byte) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Write(data)
	}
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// probeCapabilities measures what the adapter really does, independently of
// Describe, so the two can be compared field by field.
func probeCapabilities(t *testing.T, opts ...Option) harness.Capabilities {
	t.Helper()
	ctx := context.Background()
	build := func(srv *httptest.Server) *Provider {
		return New(append([]Option{WithBaseURL(srv.URL), WithHTTPClient(srv.Client())}, opts...)...)
	}
	var got harness.Capabilities

	// Tools, SystemPrompt, Images, ReportsCost from one captured tool turn.
	srv, body := probeServer(t, ndjson(fixture(t, "single_tool_call.jsonl")))
	res, err := build(srv).Complete(ctx, harness.ProviderRequest{
		Model: "m", System: "SYS-PROMPT", Images: []string{imageB64},
		Messages: []harness.Message{{Role: harness.RoleUser, Content: "q"}},
		Tools:    []harness.ToolSchema{{Name: "read_file", Parameters: json.RawMessage(`{"type":"object"}`)}},
	}, nil)
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	var wire struct {
		Messages []struct {
			Role    string   `json:"role"`
			Content string   `json:"content"`
			Images  []string `json:"images"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(*body, &wire); err != nil {
		t.Fatal(err)
	}
	got.Tools = bytes.Contains(*body, []byte(`"read_file"`)) && len(res.ToolCalls) == 1
	got.SystemPrompt = len(wire.Messages) > 0 && wire.Messages[0].Role == "system" && wire.Messages[0].Content == "SYS-PROMPT"
	for _, m := range wire.Messages {
		if m.Role == "user" && len(m.Images) == 1 && m.Images[0] == imageB64 {
			got.Images = true
		}
	}
	got.ReportsCost = res.CostUSD != nil

	// ToolResultImages: a tool result's Message.Media reaches the wire.
	media := mapMedia{}
	toolImage := media.add("tool-image-bytes", 2, 2)
	srv, body = probeServer(t, ndjson(fixture(t, "single_tool_call.jsonl")))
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
	srv, body = probeServer(t, ndjson(fixture(t, "text_with_thinking.jsonl")))
	var thinking bool
	res, err = build(srv).Complete(ctx, harness.ProviderRequest{Model: "m"}, func(e harness.ProviderEvent) {
		if e.Type == harness.EventThinking && e.Delta != "" {
			thinking = true
		}
	})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	var asked struct {
		Think *bool `json:"think"`
	}
	if err := json.Unmarshal(*body, &asked); err != nil {
		t.Fatal(err)
	}
	got.Thinking = asked.Think != nil && *asked.Think && thinking
	got.CacheUsage = res.CacheReadInputTokens > 0 || res.CacheCreationInputTokens > 0

	// RetryAfter.
	srv, _ = probeServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	_, err = build(srv).Complete(ctx, harness.ProviderRequest{Model: "m"}, nil)
	var pe *harness.ProviderError
	got.RetryAfter = errors.As(err, &pe) && pe.RetryAfter == 7*time.Second

	// TransientStreamErrors.
	srv, _ = probeServer(t, ndjson([]byte(`{"error":"server busy"}`+"\n")))
	_, err = build(srv).Complete(ctx, harness.ProviderRequest{Model: "m"}, nil)
	if err == nil {
		t.Fatal("in-stream error did not fail the turn")
	}
	got.TransientStreamErrors = harness.IsRetryable(err)

	return got
}

func TestDescribeMatchesBehavior(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts []Option
		want harness.Capabilities
	}{
		{"default", nil, harness.Capabilities{Tools: true, ToolResultImages: true, UserImages: true, SystemPrompt: true, Images: true, Thinking: true, RetryAfter: true}},
		{"thinking off", []Option{WithThinking(false)}, harness.Capabilities{Tools: true, ToolResultImages: true, UserImages: true, SystemPrompt: true, Images: true, RetryAfter: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := New(tc.opts...).Describe()
			if info.Name != "ollama-chat" {
				t.Fatalf("Name = %q", info.Name)
			}
			if info.Capabilities != tc.want {
				t.Fatalf("Describe\n got %+v\nwant %+v", info.Capabilities, tc.want)
			}
			if probed := probeCapabilities(t, tc.opts...); probed != info.Capabilities {
				t.Fatalf("Describe claims differ from behavior\nclaimed %+v\nprobed  %+v", info.Capabilities, probed)
			}
		})
	}
}
