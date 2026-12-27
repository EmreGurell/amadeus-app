package openai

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

func sse(data []byte) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write(data)
	}
}

// probeCapabilities measures what the adapter really does, independently of
// Describe, so the two can be compared field by field.
func probeCapabilities(t *testing.T) harness.Capabilities {
	t.Helper()
	ctx := context.Background()
	build := func(srv *httptest.Server) *Provider {
		return New(Credential{AccessToken: "tok"}, WithBaseURL(srv.URL), WithHTTPClient(srv.Client()))
	}
	var got harness.Capabilities

	// Tools, SystemPrompt, Images, ReportsCost from one captured tool turn.
	tooled, err := os.ReadFile(filepath.Join("testdata", "single_tool_call.sse"))
	if err != nil {
		t.Fatal(err)
	}
	srv, body := probeServer(t, sse(tooled))
	res, err := build(srv).Complete(ctx, harness.ProviderRequest{
		Model: "m", System: "SYS-PROMPT", Images: []string{imageB64},
		Messages: []harness.Message{{Role: harness.RoleUser, Content: "q"}},
		Tools:    []harness.ToolSchema{{Name: "read_file", Parameters: json.RawMessage(`{"type":"object"}`)}},
	}, nil)
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	var wire map[string]any
	if err := json.Unmarshal(*body, &wire); err != nil {
		t.Fatal(err)
	}
	got.Tools = bytes.Contains(*body, []byte(`"read_file"`)) && len(res.ToolCalls) == 1
	got.SystemPrompt = wire["instructions"] == "SYS-PROMPT"
	got.Images = bytes.Contains(*body, []byte(imageB64))
	got.ReportsCost = res.CostUSD != nil

	// ToolResultImages: a tool result's Message.Media reaches the wire.
	media := mapMedia{}
	toolImage := media.add("tool-image-bytes", 2, 2)
	srv, body = probeServer(t, sse(tooled))
	if _, err := build(srv).Complete(ctx, harness.ProviderRequest{Model: "m", Media: media, Messages: []harness.Message{
		{Role: harness.RoleUser, Content: "q", Media: []harness.MediaRef{media.add("user-image-bytes", 2, 2)}},
		{Role: harness.RoleAssistant, ToolCalls: []harness.ToolCall{{ID: "t1", Name: "ReadMediaFile", Input: json.RawMessage(`{}`)}}},
		{Role: harness.RoleTool, ToolCallID: "t1", Content: "s", Media: []harness.MediaRef{toolImage}},
	}}, nil); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	got.ToolResultImages = bytes.Contains(*body, []byte(base64.StdEncoding.EncodeToString([]byte("tool-image-bytes"))))
	got.UserImages = bytes.Contains(*body, []byte(base64.StdEncoding.EncodeToString([]byte("user-image-bytes"))))

	// Thinking and CacheUsage: a reasoning summary delta, and a completed
	// usage that carries cached_tokens (the live backend sends them, see
	// testdata/text_only.sse).
	stream := []byte(`data: {"type":"response.reasoning_summary_text.delta","delta":"düşünüyorum"}` + "\n\n" +
		`data: {"type":"response.output_text.delta","delta":"tamam"}` + "\n\n" +
		`data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":60},"output_tokens":5}}}` + "\n\n")
	srv, _ = probeServer(t, sse(stream))
	var thinking bool
	res, err = build(srv).Complete(ctx, harness.ProviderRequest{Model: "m"}, func(e harness.ProviderEvent) {
		if e.Type == harness.EventThinking && e.Delta != "" {
			thinking = true
		}
	})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	got.Thinking = thinking
	got.CacheUsage = res.CacheReadInputTokens > 0 || res.CacheCreationInputTokens > 0

	// RetryAfter.
	srv, _ = probeServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	_, err = build(srv).Complete(ctx, harness.ProviderRequest{Model: "m"}, nil)
	var pe *harness.ProviderError
	got.RetryAfter = errors.As(err, &pe) && pe.RetryAfter == 7*time.Second

	// TransientStreamErrors: even an overload-sounding failure is final.
	srv, _ = probeServer(t, sse([]byte(`data: {"type":"response.failed","response":{"status":"failed","error":{"message":"server overloaded"}}}`+"\n\n")))
	_, err = build(srv).Complete(ctx, harness.ProviderRequest{Model: "m"}, nil)
	if err == nil {
		t.Fatal("response.failed did not fail the turn")
	}
	got.TransientStreamErrors = harness.IsRetryable(err)

	return got
}

func TestDescribeMatchesBehavior(t *testing.T) {
	info := New(Credential{AccessToken: "tok"}).Describe()
	if info.Name != "openai-responses" {
		t.Fatalf("Name = %q", info.Name)
	}
	want := harness.Capabilities{Tools: true, ToolResultImages: true, UserImages: true, SystemPrompt: true, Thinking: true, CacheUsage: true, RetryAfter: true}
	if info.Capabilities != want {
		t.Fatalf("Describe\n got %+v\nwant %+v", info.Capabilities, want)
	}
	if probed := probeCapabilities(t); probed != info.Capabilities {
		t.Fatalf("Describe claims differ from behavior\nclaimed %+v\nprobed  %+v", info.Capabilities, probed)
	}
}
