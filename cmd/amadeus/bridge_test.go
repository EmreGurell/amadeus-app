package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeClaude writes an executable that behaves like `claude -p --output-format
// stream-json` for one turn: it reads the --mcp-config it was handed, calls one
// Amadeus tool through it, and reports the result in claude's own wire format.
//
// Deliberately a real subprocess that makes a real MCP call. Stubbing the CLI
// would leave the one thing worth testing - that a separate process can reach
// this process's tool set and be stopped by this process's gate - unexercised.
func fakeClaude(t *testing.T, toolName, argsJSON string) string {
	t.Helper()
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl yok - sahte CLI MCP çağrısı yapamaz")
	}

	path := filepath.Join(t.TempDir(), "fake-claude")
	script := fmt.Sprintf(`#!/bin/sh
# Argümanlardan --mcp-config yolunu bul.
cfg=""
prev=""
for a in "$@"; do
  if [ "$prev" = "--mcp-config" ]; then cfg="$a"; fi
  prev="$a"
done
url=$(sed -n 's/.*"url": *"\([^"]*\)".*/\1/p' "$cfg")
auth=$(sed -n 's/.*"Authorization": *"\([^"]*\)".*/\1/p' "$cfg")

body=$(curl -s -X POST "$url" -H 'Content-Type: application/json' -H "Authorization: $auth" \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"%s","arguments":%s}}')

# Aracın metnini claude'un stream-json biçiminde geri ver.
text=$(printf '%%s' "$body" | sed -n 's/.*"text": *"\([^"]*\)".*/\1/p')
printf '{"type":"assistant","message":{"model":"fake","id":"m1","type":"message","role":"assistant","content":[{"type":"text","text":"%%s"}],"stop_reason":null},"session_id":"fake-1"}\n' "$text"
printf '{"type":"result","subtype":"success","is_error":false,"result":"%%s","session_id":"fake-1","usage":{"input_tokens":1,"output_tokens":1}}\n' "$text"
`, toolName, argsJSON)

	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("sahte claude yazılamadı: %v", err)
	}
	return path
}

// bridgeEnv is a chatEnv whose agent runs on the bridge engine against the
// fake CLI.
func newBridgeEnv(t *testing.T, claudePath string) *chatEnv {
	t.Helper()
	home := t.TempDir()
	workDir := t.TempDir()

	// The account's config dir is derived on this machine, <base>/claude-1
	// (H1); config_path below names a directory that is never created, so
	// these tests also prove the derived one is what actually gets used.
	configBase := filepath.Join(home, "accounts")
	if err := os.MkdirAll(filepath.Join(configBase, "claude-1"), 0o700); err != nil {
		t.Fatalf("config dizini: %v", err)
	}

	accountsYAML := fmt.Sprintf(`accounts:
  - id: claude-1
    brand: claude
    command: %s
    config_env: CLAUDE_CONFIG_DIR
    config_path: %s
    active: true
`, claudePath, filepath.Join(home, "claude-cfg"))
	if err := os.WriteFile(filepath.Join(home, "accounts.yaml"), []byte(accountsYAML), 0o600); err != nil {
		t.Fatalf("accounts.yaml: %v", err)
	}

	agentsYAML := `agents:
  - id: hera
    name: Hera
    brand: claude
    engine: bridge
`
	if err := os.WriteFile(filepath.Join(home, "agents.yaml"), []byte(agentsYAML), 0o600); err != nil {
		t.Fatalf("agents.yaml: %v", err)
	}

	return &chatEnv{
		home:    home,
		workDir: workDir,
		args: []string{
			"-agent", "hera",
			"-workdir", workDir,
			"-state-dir", filepath.Join(home, "harness"),
			"-accounts", filepath.Join(home, "accounts.yaml"),
			"-agents", filepath.Join(home, "agents.yaml"),
			"-secrets-dir", filepath.Join(home, "secrets"),
			"-accounts-config-base-dir", configBase,
			"-session", "bridge-test",
			"-no-color",
		},
	}
}

// Amadeus#20 AC 2, the read half: the CLI owns the loop but the tools come
// from here, and a read-only tool runs without anyone being asked.
func TestBridgeChatServesAmadeusToolsToTheCLI(t *testing.T) {
	env := newBridgeEnv(t, fakeClaude(t, "Read", `{"path":"gizli.md"}`))
	if err := os.WriteFile(filepath.Join(env.workDir, "gizli.md"), []byte("KOPRU-TEST-42"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	out, _, err := env.run(t, "", "-p", "gizli.md içinde ne var?")
	if err != nil {
		t.Fatalf("runChat: %v", err)
	}

	// The value exists only inside that file, so seeing it proves the separate
	// process reached this process's registry.
	if !strings.Contains(out, "KOPRU-TEST-42") {
		t.Errorf("CLI Amadeus'un aracına ulaşamadı:\n%s", out)
	}
	if strings.Contains(out, "İzin kapsamı") {
		t.Error("salt okuma aracı için izin istendi")
	}
	if !strings.Contains(out, "bridge") {
		t.Errorf("motor başlıkta gösterilmedi:\n%s", out)
	}
}

// The other half of AC 2: a write through the bridge asks the SAME question,
// on the same terminal, with the same signature - and the answer applies.
func TestBridgeChatAsksOnTheTerminalForAWrite(t *testing.T) {
	env := newBridgeEnv(t, fakeClaude(t, "Write", `{"path":"a.txt","content":"köprüden"}`))

	out, _, err := env.run(t, "1\n", "-p", "a.txt yaz")
	if err != nil {
		t.Fatalf("runChat: %v", err)
	}

	if !strings.Contains(out, "İzin kapsamı") {
		t.Fatalf("köprüde izin istenmedi - iki motor aynı soruyu sormuyor:\n%s", out)
	}
	if !strings.Contains(out, "Write:") {
		t.Errorf("imza gösterilmedi:\n%s", out)
	}
	data, err := os.ReadFile(filepath.Join(env.workDir, "a.txt"))
	if err != nil {
		t.Fatalf("onaylanan yazma gerçekleşmedi: %v", err)
	}
	if string(data) != "köprüden" {
		t.Errorf("dosya içeriği = %q", data)
	}
}

func TestBridgeChatDenialStopsTheWrite(t *testing.T) {
	env := newBridgeEnv(t, fakeClaude(t, "Write", `{"path":"a.txt","content":"olmamalı"}`))

	if _, _, err := env.run(t, "4\n", "-p", "a.txt yaz"); err != nil {
		t.Fatalf("runChat: %v", err)
	}
	if _, err := os.Stat(filepath.Join(env.workDir, "a.txt")); !os.IsNotExist(err) {
		t.Error("reddedilen yazma köprüden geçti")
	}
}

// The blocklist is not a permission, it is a floor: it refuses before anyone
// is asked, on the bridge exactly as on the native engine (AC 3).
func TestBridgeChatBlocklistRefusesWithoutAsking(t *testing.T) {
	env := newBridgeEnv(t, fakeClaude(t, "bash", `{"command":"rm -rf / --no-preserve-root"}`))

	out, _, err := env.run(t, "3\n", "-p", "her şeyi sil")
	if err != nil {
		t.Fatalf("runChat: %v", err)
	}
	if strings.Contains(out, "İzin kapsamı") {
		t.Errorf("kara listedeki komut için izin soruldu:\n%s", out)
	}
	if !strings.Contains(out, "blocked") {
		t.Errorf("kara liste reddi modele bildirilmedi:\n%s", out)
	}
}

// The CLI must see Amadeus's tool set, not its own - otherwise the model has a
// second path to the filesystem that skips the gate entirely.
func TestBridgeChatDisablesTheCLIsOwnTools(t *testing.T) {
	// A fake that records the flags it was invoked with.
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args.txt")
	path := filepath.Join(dir, "fake-claude")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$@" > %q
printf '{"type":"result","subtype":"success","is_error":false,"result":"ok","session_id":"fake-1"}\n'
`, argsFile)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	env := newBridgeEnv(t, path)
	if _, _, err := env.run(t, "", "-p", "selam"); err != nil {
		t.Fatalf("runChat: %v", err)
	}

	data, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("argümanlar kaydedilmedi: %v", err)
	}
	args := string(data)
	for _, want := range []string{"--mcp-config", "--strict-mcp-config", "--disallowedTools", "Read", "Bash"} {
		if !strings.Contains(args, want) {
			t.Errorf("argümanlarda %q yok:\n%s", want, args)
		}
	}
	// Amadeus's own tools have to be permitted, or every MCP call raises a
	// prompt the CLI cannot answer in -p mode.
	if !strings.Contains(args, "mcp__amadeus__Read") {
		t.Errorf("Amadeus araçları izin listesinde yok:\n%s", args)
	}
}

// The mcp-config handed to the CLI must point at this process's server.
func TestBridgeChatWritesAnMCPConfigPointingAtItself(t *testing.T) {
	dir := t.TempDir()
	cfgCopy := filepath.Join(dir, "cfg.json")
	path := filepath.Join(dir, "fake-claude")
	script := fmt.Sprintf(`#!/bin/sh
prev=""
for a in "$@"; do
  if [ "$prev" = "--mcp-config" ]; then cp "$a" %q; fi
  prev="$a"
done
printf '{"type":"result","subtype":"success","is_error":false,"result":"ok","session_id":"fake-1"}\n'
`, cfgCopy)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	env := newBridgeEnv(t, path)
	if _, _, err := env.run(t, "", "-p", "selam"); err != nil {
		t.Fatalf("runChat: %v", err)
	}

	data, err := os.ReadFile(cfgCopy)
	if err != nil {
		t.Fatalf("mcp-config CLI'a verilmedi: %v", err)
	}
	var cfg struct {
		MCPServers map[string]struct {
			Type string `json:"type"`
			URL  string `json:"url"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("config çözümlenemedi (%s): %v", data, err)
	}
	srv, ok := cfg.MCPServers["amadeus"]
	if !ok {
		t.Fatalf("config amadeus sunucusunu tanımlamıyor: %s", data)
	}
	if srv.Type != "http" || !strings.HasPrefix(srv.URL, "http://127.0.0.1:") {
		t.Errorf("sunucu = %+v, want loopback HTTP", srv)
	}
}

// Only claude's bridge flag set has been measured. Guessing it for another
// brand would hand the model two parallel tool sets, one of which skips the
// gate.
func TestBridgeChatRefusesAnUnmeasuredBrand(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "accounts.yaml"), []byte(`accounts:
  - id: codex-1
    brand: codex
    command: codex
    active: true
`), 0o600); err != nil {
		t.Fatalf("accounts.yaml: %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, "agents.yaml"), []byte(`agents:
  - id: hera
    name: Hera
    brand: codex
    engine: bridge
`), 0o600); err != nil {
		t.Fatalf("agents.yaml: %v", err)
	}

	env := &chatEnv{home: home, workDir: t.TempDir()}
	env.args = []string{
		"-agent", "hera", "-workdir", env.workDir,
		"-state-dir", filepath.Join(home, "harness"),
		"-accounts", filepath.Join(home, "accounts.yaml"),
		"-agents", filepath.Join(home, "agents.yaml"),
		"-session", "s1", "-no-color",
	}

	_, _, err := env.run(t, "", "-p", "selam")
	if err == nil || !strings.Contains(err.Error(), "claude") {
		t.Errorf("err = %v, want ölçülmemiş marka reddi", err)
	}
}

// The terminal bridge's configuration carries the bearer token, so it lives in
// the private gwtemp directory (0700), not in the shared temp directory.
func TestBridgeConfigLivesInThePrivateDirectoryAndIsRemoved(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl yok")
	}
	record := filepath.Join(t.TempDir(), "cfgpath")
	fake := filepath.Join(t.TempDir(), "fake-claude")
	script := fmt.Sprintf(`#!/bin/sh
prev=""
for a in "$@"; do
  if [ "$prev" = "--mcp-config" ]; then
    printf '%%s' "$a" > %q
    ls -ld "$(dirname "$a")" | cut -c1-10 >> %q.dir
    ls -l "$a" | cut -c1-10 >> %q.file
  fi
  prev="$a"
done
printf '{"type":"result","subtype":"success","is_error":false,"result":"ok","session_id":"fake-1","usage":{"input_tokens":1,"output_tokens":1}}\n'
`, record, record, record)
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	env := newBridgeEnv(t, fake)
	if _, _, err := env.run(t, "", "-p", "merhaba"); err != nil {
		t.Fatalf("runChat: %v", err)
	}
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatalf("fake CLI never saw a config: %v", err)
	}
	path := string(data)
	if !strings.Contains(filepath.Base(filepath.Dir(path)), "amadeus-gw-") {
		t.Errorf("config in %s, want a gwtemp directory", filepath.Dir(path))
	}
	dirMode, _ := os.ReadFile(record + ".dir")
	fileMode, _ := os.ReadFile(record + ".file")
	if strings.TrimSpace(string(dirMode)) != "drwx------" {
		t.Errorf("directory mode %q, want drwx------", dirMode)
	}
	if strings.TrimSpace(string(fileMode)) != "-rw-------" {
		t.Errorf("file mode %q, want -rw-------", fileMode)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("config still there after exit: %v", err)
	}
}
