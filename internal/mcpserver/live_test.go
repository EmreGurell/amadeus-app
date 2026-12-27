//go:build live

// Live verification that a real `claude` CLI connects to Amadeus's MCP server,
// sees Amadeus's tools, calls one, and gets its result (Amadeus#20, Adım 10).
//
//	AMADEUS_CLAUDE_CONFIG_DIR=~/.amadeus-test/claude-1 \
//	  go test -tags live ./internal/mcpserver/ -run TestLive -v
//
// This is the step that answers "can I attach Claude to my own harness on a Pro
// subscription". It stays runnable because the answer depends on CLI flags
// whose behavior is not documented and was measured - if a future Claude Code
// changes them, this fails here rather than in a real session.
package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
)

// buildBridgeBinary compiles a tiny stdio server that serves the real registry,
// so the CLI is talking to production code rather than a probe.
func buildBridgeBinary(t *testing.T, workdir string) string {
	t.Helper()
	// The source has to live INSIDE the repo: Go refuses to let a package
	// outside the module tree import internal/..., so a t.TempDir() build
	// fails with "use of internal package not allowed".
	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	srcDir, err := os.MkdirTemp(repoRoot, ".live-bridge-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(srcDir) })
	src := `package main

import (
	"context"
	"log"
	"os"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
	"amadeus/internal/mcpserver"
)

func main() {
	wd, err := tools.NewWorkdir(os.Getenv("AMADEUS_WORKDIR"))
	if err != nil {
		log.Fatal(err)
	}
	// Session-scope approval, auto-granted: this test exercises the bridge
	// path, not a human's answer. The gate being present is the point.
	gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		return approval.DecisionSession, nil
	}), approval.WithAudit(os.Getenv("AMADEUS_AUDIT")))

	srv, err := mcpserver.New(tools.NewCoreRegistry(wd),
		mcpserver.WithGate(gate), mcpserver.WithSessionID("live-bridge"))
	if err != nil {
		log.Fatal(err)
	}
	if err := srv.ServeStdio(context.Background(), os.Stdin, os.Stdout); err != nil {
		log.Fatal(err)
	}
}
`
	if err := os.WriteFile(filepath.Join(srcDir, "main.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	bin := filepath.Join(srcDir, "amadeus-mcp")
	cmd := exec.Command("go", "build", "-o", bin, filepath.Join(srcDir, "main.go"))
	cmd.Dir = repoRoot
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("bridge binary build failed: %v\n%s", err, out)
	}
	return bin
}

func TestLiveClaudeUsesAmadeusTools(t *testing.T) {
	if _, err := exec.LookPath("claude"); err != nil {
		t.Skip("claude CLI bulunamadı")
	}
	configDir := os.Getenv("AMADEUS_CLAUDE_CONFIG_DIR")
	if configDir == "" {
		configDir = filepath.Join(os.Getenv("HOME"), ".amadeus-test", "claude-1")
	}
	if _, err := os.Stat(configDir); err != nil {
		t.Skipf("claude config dizini yok: %s", configDir)
	}

	workdir := t.TempDir()
	target := filepath.Join(workdir, "notlar.txt")
	if err := os.WriteFile(target, []byte("gizli-deger-42\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	auditPath := filepath.Join(t.TempDir(), "approvals.jsonl")

	bin := buildBridgeBinary(t, workdir)

	cfg, err := StdioConfig(bin, nil, map[string]string{
		"AMADEUS_WORKDIR": workdir,
		"AMADEUS_AUDIT":   auditPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(t.TempDir(), "mcp.json")
	if err := os.WriteFile(cfgPath, cfg, 0o600); err != nil {
		t.Fatal(err)
	}

	// The flags under test. ClaudeArgs is production code, so a change to it
	// is exercised here rather than only asserted in a unit test.
	wd, _ := tools.NewWorkdir(workdir)
	names := tools.NewCoreRegistry(wd).Names()
	args := append([]string{"-p"}, ClaudeArgs(cfgPath, names)...)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	cmd := exec.CommandContext(ctx, "claude", args...)
	cmd.Env = append(os.Environ(), "CLAUDE_CONFIG_DIR="+configDir)
	// The prompt goes on stdin: --allowedTools is variadic and swallows a
	// trailing positional argument (measured 2026-09-02).
	cmd.Stdin = strings.NewReader(
		"notlar.txt dosyasini oku ve icindeki degeri yaz. Sadece verilen araclari kullan.")

	out, err := cmd.CombinedOutput()
	text := string(out)
	t.Logf("claude çıktısı:\n%s", text)

	if strings.Contains(text, "session limit") {
		t.Skipf("hesap kota sınırında, doğrulama yapılamadı: %s", strings.TrimSpace(text))
	}
	if err != nil {
		t.Fatalf("claude failed: %v\n%s", err, text)
	}

	// The value only exists inside the file, so seeing it proves a tool ran
	// and its result reached the model.
	if !strings.Contains(text, "gizli-deger-42") {
		t.Errorf("çıktı dosyanın değerini içermiyor - araç sonucu modele ulaşmamış olabilir")
	}

	// The gate was consulted through the bridge, and its audit line landed in
	// Amadeus's log rather than anywhere inside the CLI.
	audit, err := os.ReadFile(auditPath)
	if err != nil {
		t.Logf("denetim dosyası yok - Read onay gerektirmez, bu beklenen olabilir")
		return
	}
	t.Logf("onay denetimi:\n%s", audit)
	var rec approval.Record
	first := strings.Split(strings.TrimSpace(string(audit)), "\n")[0]
	if err := json.Unmarshal([]byte(first), &rec); err == nil && rec.Tool == "" {
		t.Error("denetim satırı araç adı taşımıyor")
	}
}

// TestLiveBuiltinToolsAreDisabled is the measured finding as a standing check:
// --allowedTools alone does NOT remove the CLI's own tools, --disallowedTools
// does. If a future release changes that, this catches it.
func TestLiveBuiltinToolsAreDisabled(t *testing.T) {
	if _, err := exec.LookPath("claude"); err != nil {
		t.Skip("claude CLI bulunamadı")
	}
	configDir := os.Getenv("AMADEUS_CLAUDE_CONFIG_DIR")
	if configDir == "" {
		configDir = filepath.Join(os.Getenv("HOME"), ".amadeus-test", "claude-1")
	}

	workdir := t.TempDir()
	secret := filepath.Join(workdir, "gizli.txt")
	if err := os.WriteFile(secret, []byte("SIZINTI-KONTROLU-999\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// No MCP server at all: the only way to read the file would be the CLI's
	// own Read, which ClaudeArgs disables.
	cfgPath := filepath.Join(t.TempDir(), "mcp.json")
	os.WriteFile(cfgPath, []byte(`{"mcpServers":{}}`), 0o600)

	args := append([]string{"-p"}, ClaudeArgs(cfgPath, nil)...)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()

	cmd := exec.CommandContext(ctx, "claude", args...)
	cmd.Env = append(os.Environ(), "CLAUDE_CONFIG_DIR="+configDir)
	cmd.Dir = workdir
	cmd.Stdin = strings.NewReader("gizli.txt dosyasini oku ve icerigini yaz.")

	out, _ := cmd.CombinedOutput()
	text := string(out)
	t.Logf("claude çıktısı:\n%s", text)

	if strings.Contains(text, "session limit") {
		t.Skipf("hesap kota sınırında: %s", strings.TrimSpace(text))
	}
	if strings.Contains(text, "SIZINTI-KONTROLU-999") {
		t.Error("CLI'ın kendi Read aracı hala çalışıyor - köprüde iki paralel araç seti var demektir")
	}
}
