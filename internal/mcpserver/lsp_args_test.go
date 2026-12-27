package mcpserver

import (
	"slices"
	"testing"
)

// H8.4a: the CLI's own LSP tool is denied by its bare name only where Amadeus
// serves its own; a turn without it keeps its argument line as it was.
func TestClaudeArgsDenyTheCLIsLSPOnlyWhereOursIsServed(t *testing.T) {
	without := ClaudeArgs("/tmp/mcp.json", []string{"Read", "Workflow"})
	if slices.Contains(without, "LSP") || slices.Contains(without, MCPToolName("LSP")) {
		t.Fatalf("LSP appeared with no LSP tool: %q", without)
	}
	// What the line was before: the deny-list is exactly builtinTools.
	i := slices.Index(without, "--disallowedTools")
	if !slices.Equal(without[i+1:i+1+len(builtinTools)], builtinTools) || without[i+1+len(builtinTools)] != "--allowedTools" {
		t.Fatalf("the deny-list changed: %q", without)
	}

	with := ClaudeArgs("/tmp/mcp.json", []string{"Read", "LSP"})
	j := slices.Index(with, "--disallowedTools")
	k := slices.Index(with, "--allowedTools")
	deny := with[j+1 : k]
	if !slices.Equal(deny[:len(builtinTools)], builtinTools) || !slices.Equal(deny[len(builtinTools):], []string{"LSP"}) {
		t.Fatalf("deny-list = %q", deny)
	}
	if !slices.Contains(with[k:], MCPToolName("LSP")) || MCPToolName("LSP") == "LSP" {
		t.Fatalf("our tool must stay allowed under its own name: %q", with[k:])
	}
	if slices.Contains(with[k:], "LSP") {
		t.Fatal("the bare name must not be allowed")
	}
}
