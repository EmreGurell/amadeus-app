package mcpclient

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestToToolResultNilInput(t *testing.T) {
	if _, err := ToToolResult(nil); err == nil {
		t.Fatal("ToToolResult(nil) succeeded, want an error")
	}
}

func TestToToolResultJoinsTextContentIntoOutput(t *testing.T) {
	res, err := ToToolResult(&mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: "line one"},
			&mcp.TextContent{Text: "line two"},
		},
	})
	if err != nil {
		t.Fatalf("ToToolResult: %v", err)
	}
	if res.Output != "line one\nline two" {
		t.Fatalf("Output = %q, want joined text", res.Output)
	}
	if !res.HasRichContent() {
		t.Fatal("HasRichContent() = false, want true (2 content blocks)")
	}
	if len(res.Content) != 2 {
		t.Fatalf("Content = %v, want 2 blocks", res.Content)
	}
}

func TestToToolResultPreservesImageContentVerbatim(t *testing.T) {
	res, err := ToToolResult(&mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.ImageContent{Data: []byte("abc"), MIMEType: "image/png"},
		},
	})
	if err != nil {
		t.Fatalf("ToToolResult: %v", err)
	}
	if res.Output != "" {
		t.Fatalf("Output = %q, want empty (no TextContent to summarize)", res.Output)
	}
	if len(res.Content) != 1 {
		t.Fatalf("Content = %v, want 1 block", res.Content)
	}
	var decoded map[string]any
	if err := json.Unmarshal(res.Content[0], &decoded); err != nil {
		t.Fatalf("Content[0] isn't valid JSON: %v", err)
	}
	if decoded["type"] != "image" || decoded["mimeType"] != "image/png" {
		t.Fatalf("Content[0] = %v, want an image block", decoded)
	}
}

func TestToToolResultCarriesStructuredContentAndMeta(t *testing.T) {
	callRes := &mcp.CallToolResult{
		StructuredContent: map[string]any{"count": float64(3)},
	}
	callRes.SetMeta(map[string]any{"vendor/hint": "penpot"})

	res, err := ToToolResult(callRes)
	if err != nil {
		t.Fatalf("ToToolResult: %v", err)
	}
	if !res.HasRichContent() {
		t.Fatal("HasRichContent() = false, want true (StructuredContent set)")
	}
	var structured map[string]any
	if err := json.Unmarshal(res.StructuredContent, &structured); err != nil {
		t.Fatalf("StructuredContent isn't valid JSON: %v", err)
	}
	if structured["count"] != float64(3) {
		t.Fatalf("StructuredContent = %v", structured)
	}
	if res.Meta["vendor/hint"] != "penpot" {
		t.Fatalf("Meta = %v", res.Meta)
	}
}

func TestToToolResultPropagatesIsError(t *testing.T) {
	res, err := ToToolResult(&mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{&mcp.TextContent{Text: "upstream tool failed"}},
	})
	if err != nil {
		t.Fatalf("ToToolResult: %v", err)
	}
	if !res.IsError {
		t.Fatal("IsError = false, want true")
	}
	if !strings.Contains(res.Output, "upstream tool failed") {
		t.Fatalf("Output = %q", res.Output)
	}
}

func TestToToolResultEmptyContentIsNotRich(t *testing.T) {
	res, err := ToToolResult(&mcp.CallToolResult{})
	if err != nil {
		t.Fatalf("ToToolResult: %v", err)
	}
	if res.HasRichContent() {
		t.Fatalf("HasRichContent() = true for an empty CallToolResult, want false")
	}
}
