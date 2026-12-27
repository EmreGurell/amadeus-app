package anthropic

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"amadeus/internal/harness"
)

var updateGolden = flag.Bool("update-golden", false, "rewrite testdata/*.golden.json from the current code")

// goldenRequest exercises every block shape buildRequest emits: system,
// several tools, a user text, an assistant text + two tool_use, two tool
// results (one an error), an assistant that carries only a tool_use, and a
// final user text.
func goldenRequest() harness.ProviderRequest {
	return harness.ProviderRequest{
		Model:  "claude-haiku-5-5",
		System: "Sen Amadeus'sun.\n\nKalıcı bellek: yok.",
		Tools: []harness.ToolSchema{
			{Name: "read_file", Description: "okur", Parameters: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`)},
			{Name: "bash", Description: "komut çalıştırır", Parameters: json.RawMessage(`{"type":"object","properties":{"command":{"type":"string"}}}`)},
		},
		Messages: []harness.Message{
			{Role: harness.RoleUser, Content: "a.go'yu oku ve testleri koş"},
			{Role: harness.RoleAssistant, Content: "bakıyorum", ToolCalls: []harness.ToolCall{
				{ID: "toolu_1", Name: "read_file", Input: json.RawMessage(`{"path":"a.go"}`)},
				{ID: "toolu_2", Name: "bash", Input: json.RawMessage(`{"command":"go test ./..."}`)},
			}},
			{Role: harness.RoleTool, Content: "package a", ToolCallID: "toolu_1", ToolName: "read_file"},
			{Role: harness.RoleTool, Content: "FAIL", ToolCallID: "toolu_2", ToolName: "bash", IsError: true},
			{Role: harness.RoleAssistant, ToolCalls: []harness.ToolCall{
				{ID: "toolu_3", Name: "bash", Input: json.RawMessage(`{"command":"go vet ./..."}`)},
			}},
			{Role: harness.RoleTool, Content: "ok", ToolCallID: "toolu_3", ToolName: "bash"},
			{Role: harness.RoleUser, Content: "devam"},
		},
	}
}

// TestGoldenBodyWithoutPromptCache pins the request body the adapter sent
// before prompt caching existed (H2.2a). With the cache switched off the body
// must stay byte-for-byte what it was, so a proxy that rejects cache_control
// sees exactly the request it accepted before.
func TestGoldenBodyWithoutPromptCache(t *testing.T) {
	p := New(Credential{Kind: AuthAPIKey, Secret: "s"}, WithPromptCache(false))
	got, err := json.Marshal(p.buildRequest(goldenRequest()))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join("testdata", "no_cache_body.golden.json")
	if *updateGolden {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("golden: %v (run with -update-golden on the pre-change code)", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("body changed with the cache off\n got %s\nwant %s", got, want)
	}
	if bytes.Contains(got, []byte("cache_control")) {
		t.Fatal("cache_control sent while the prompt cache is off")
	}
}
