//go:build darwin || linux

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/envfilter"
)

// Codex runs `<gateway> mcp-headers <file>` as its headers helper: it must
// print the JSON header object, with no log line in front of it and without
// re-executing itself (the helper's environment holds no secrets to move).
func TestMCPHeadersSubcommandPrintsOnlyTheHeaderObject(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "gateway")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	file := filepath.Join(dir, "token")
	if err := os.WriteFile(file, []byte("fake-bridge-token-77"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "mcp-headers", file)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), envfilter.EnvGatewayToken + "=" + fakeGatewayToken}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("run: %v\n%s", err, stderr.String())
	}
	var headers map[string]string
	if err := json.Unmarshal(stdout.Bytes(), &headers); err != nil {
		t.Fatalf("stdout is not one JSON object: %q", stdout.String())
	}
	if headers["Authorization"] != "Bearer fake-bridge-token-77" || len(headers) != 1 {
		t.Fatalf("headers = %v", headers)
	}
	if strings.Contains(stderr.String(), "sır ortamı") {
		t.Fatalf("the helper went through secretenv: %q", stderr.String())
	}

	bad := exec.Command(bin, "mcp-headers", filepath.Join(dir, "missing"))
	var badOut bytes.Buffer
	bad.Stdout = &badOut
	if err := bad.Run(); err == nil || badOut.Len() != 0 {
		t.Fatalf("a missing file must fail with empty stdout: %v %q", err, badOut.String())
	}
}
