package mcpclient

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// npx is a batch file on Windows, usually below "C:\Program Files": it has to
// start from a folder with a space, find node, the person's folders and what the
// connection gives it.
func TestStartRunsABatchFile(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("no Node.js here")
	}
	dir := filepath.Join(t.TempDir(), "Program Files")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"npx.cmd": "@ECHO off\r\nnode \"%~dp0server.js\" %*\r\n",
		"server.js": `const e = process.env;
if (!e.APPDATA || !e.LOCALAPPDATA || !e.USERPROFILE || !e.SystemRoot || e.GIVEN !== "a&b" || e.SOME_API_KEY) process.exit(4);
if (process.argv.slice(2).join(" ") !== "-y @scope/server --transport stdio") process.exit(5);
require("readline").createInterface({ input: process.stdin }).on("line", (line) => {
  const { id, method } = JSON.parse(line);
  if (id === undefined) return;
  const result = method === "initialize" ? { protocolVersion: "2025-06-18", capabilities: { tools: {} }, serverInfo: { name: "x", version: "1" } }
    : method === "tools/list" ? { tools: [] } : undefined;
  console.log(JSON.stringify(result ? { jsonrpc: "2.0", id, result } : { jsonrpc: "2.0", id, error: { code: -32601, message: "no" } }));
}).on("close", () => process.exit(0));
`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SOME_API_KEY", "x")
	got := Start(context.Background(), map[string]any{"transport": "stdio", "command": "npx",
		"args": []any{"-y", "@scope/server", "--transport", "stdio"}, "env": map[string]any{"GIVEN": "a&b"}})
	if got != ProbeOK {
		t.Fatalf("got %q", got)
	}
}
