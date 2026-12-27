package modelcatalog

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"amadeus/internal/accounts"
)

// The account's own program is asked, and a child of it that keeps the pipe
// open cannot hold the answer back.
func TestAntigravityModelsFromTheAccountsCommand(t *testing.T) {
	dir := t.TempDir()
	command := filepath.Join(dir, "my-agy")
	script := `#!/bin/sh
sleep 40 &
echo $! > "$0.pid"
while read -r line; do
  case "$line" in
    *'"initialize"'*) echo '{"jsonrpc":"2.0","id":1,"result":{}}' ;;
    *'"session/new"'*) echo '{"jsonrpc":"2.0","id":2,"result":{"sessionId":"s","configOptions":[{"id":"model","category":"model","type":"select","currentValue":"gemini-helium","options":[{"value":"gemini-helium","name":"Gemini Helium"}]}]}}' ;;
  esac
done
`
	if err := os.WriteFile(command, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "antigravity-1")
	if err := os.MkdirAll(config, 0o700); err != nil {
		t.Fatal(err)
	}
	c := New(Dependencies{ConfigBaseDir: dir, LookPath: exec.LookPath})
	started := time.Now()
	models, err := c.listAntigravity(context.Background(), accounts.Account{ID: "antigravity-1", Brand: "antigravity", Command: command, ConfigEnv: "AMADEUS_ANTIGRAVITY_DIR", Active: true})
	if pid, readErr := os.ReadFile(command + ".pid"); readErr == nil {
		t.Cleanup(func() { killPID(string(pid)) })
	}
	if err != nil || len(models) != 1 || models[0].ID != "gemini-helium" {
		t.Fatalf("models = %+v err = %v", models, err)
	}
	if took := time.Since(started); took > 20*time.Second {
		t.Fatalf("took %s", took)
	}
}

func killPID(text string) {
	if pid, err := strconv.Atoi(strings.TrimSpace(text)); err == nil {
		if p, err := os.FindProcess(pid); err == nil {
			_ = p.Kill()
		}
	}
}
