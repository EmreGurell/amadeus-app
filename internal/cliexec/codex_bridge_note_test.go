package cliexec

import (
	"strings"
	"testing"
)

// K3: on a bridged turn Codex's own shell is switched off (httpapi's
// codexBridgeIsolationArgs); the note says so, rather than describing a
// read-only sandbox the model would try its shell in first.
func TestCodexBridgeNoteSaysCodexShellIsOff(t *testing.T) {
	if !strings.Contains(codexBridgeSandboxNote, "kendi kabuk aracı kapalıdır") {
		t.Fatalf("bridge note does not say Codex's own shell is off:\n%s", codexBridgeSandboxNote)
	}
}
