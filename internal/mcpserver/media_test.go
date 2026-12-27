package mcpserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/harness/approval"
)

func writeTestPNG(t *testing.T, path string) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 12, 6))
	for i := range img.Pix {
		img.Pix[i] = 0xff
	}
	img.SetNRGBA(1, 1, color.NRGBA{R: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// H2.9a: ReadMediaFile reaches the bridge with the rest of the registry, with
// its one-field schema and readOnlyHint (plan mode in Claude's CLI).
func TestToolsListOffersReadMediaFile(t *testing.T) {
	s, _, _ := newTestServer(t)
	resp := call(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	for _, item := range resp["result"].(map[string]any)["tools"].([]any) {
		tool := item.(map[string]any)
		if tool["name"] != "ReadMediaFile" {
			continue
		}
		schema := tool["inputSchema"].(map[string]any)
		props := schema["properties"].(map[string]any)
		if len(props) != 1 || props["path"] == nil || schema["additionalProperties"] != false {
			t.Fatalf("inputSchema = %v", schema)
		}
		if hint, _ := tool["annotations"].(map[string]any)["readOnlyHint"].(bool); !hint {
			t.Fatal("ReadMediaFile lacks readOnlyHint")
		}
		return
	}
	t.Fatal("ReadMediaFile not listed")
}

// The tools/call answer carries the image as an MCP image block (type, data,
// mimeType) after a text block, with no approval asked; Read on the same file
// answers the same way.
func TestToolsCallReturnsAnImageBlock(t *testing.T) {
	var asked int
	gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		asked++
		return approval.DecisionDeny, nil
	}))
	s, _, root := newTestServer(t, WithGate(gate))
	want := writeTestPNG(t, filepath.Join(root, "shot.png"))

	for _, name := range []string{"ReadMediaFile", "Read"} {
		params, _ := json.Marshal(map[string]any{"name": name, "arguments": map[string]any{"path": "shot.png"}})
		resp := call(t, s, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":`+string(params)+`}`)
		result := resp["result"].(map[string]any)
		if result["isError"] != false {
			t.Fatalf("%s: isError = %v (%v)", name, result["isError"], result)
		}
		content := result["content"].([]any)
		if len(content) != 2 {
			t.Fatalf("%s: content = %v, want text + image", name, content)
		}
		text := content[0].(map[string]any)
		if text["type"] != "text" || !strings.Contains(text["text"].(string), "PNG görsel, 12×6 piksel") {
			t.Fatalf("%s: text block = %v", name, text)
		}
		img := content[1].(map[string]any)
		if img["type"] != "image" || img["mimeType"] != "image/png" || len(img) != 3 {
			t.Fatalf("%s: image block keys = %v", name, keys(img))
		}
		data, err := base64.StdEncoding.DecodeString(img["data"].(string))
		if err != nil || !bytes.Equal(data, want) {
			t.Fatalf("%s: image data does not round-trip (%v)", name, err)
		}
	}
	if asked != 0 {
		t.Fatalf("an image read asked for approval %d times", asked)
	}
}

func keys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// Plan mode lets read-only tools through; ReadMediaFile is one.
func TestReadMediaFileWorksInPlanMode(t *testing.T) {
	s, _, root := planFileServer(t, &PlanLock{}, nil)
	writeTestPNG(t, filepath.Join(root, "shot.png"))
	if text, isError := toolCall(t, s, "ReadMediaFile", map[string]any{"path": "shot.png"}); isError || !strings.Contains(text, "PNG görsel") {
		t.Fatalf("ReadMediaFile in plan mode = %q (isError %v)", text, isError)
	}
}
