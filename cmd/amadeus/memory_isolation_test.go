package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/harness/memory"
)

// H4.1c, kabul 3: `amadeus chat` reads its roster from YAML; an agent marked
// memory.isolated there gets no shared layer, native and bridge alike.

// seedChatMemory fills the chat's own memory store (<state-dir>/memory): the
// shared layer with a secret, hera's agent layer with a note.
func seedChatMemory(t *testing.T, env *chatEnv) *memory.Store {
	t.Helper()
	mem, err := memory.Open(filepath.Join(env.home, "harness", "memory"))
	if err != nil {
		t.Fatal(err)
	}
	if err := mem.Write(memory.FileMemory, "ORTAK-CHAT-SIRRI"); err != nil {
		t.Fatal(err)
	}
	sc, _ := memory.AgentScope("hera")
	if err := mem.WriteScope(sc, memory.FileMemory, "HERA-CHAT-NOTU"); err != nil {
		t.Fatal(err)
	}
	return mem
}

func isolateHeraInYAML(t *testing.T, env *chatEnv) {
	t.Helper()
	path := filepath.Join(env.home, "agents.yaml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	updated := strings.Replace(string(data), "  - id: hera\n    name: Hera\n",
		"  - id: hera\n    name: Hera\n    memory:\n      isolated: true\n", 1)
	if updated == string(data) {
		t.Fatalf("hera entry not found in:\n%s", data)
	}
	if err := os.WriteFile(path, []byte(updated), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Native: the model's write naming the shared layer is refused by the tool
// bound to the isolated view, and the shared file stays. The gate does not
// ask about a layer outside the view (H4.1c fix 1); the "1" on stdin would
// approve it if it did, and the tool would refuse it all the same.
func TestChatNativeIsolatedAgentCannotReachTheSharedLayer(t *testing.T) {
	fake := &fakeOllama{turns: []string{
		toolTurn("Memory", `{"action":"add","scope":"shared","content":"sızıntı"}`),
		finalTurn("tamam"),
	}}
	env := newChatEnv(t, fake.start(t))
	isolateHeraInYAML(t, env)
	mem := seedChatMemory(t, env)

	out, _, err := env.run(t, "1\n", "-p", "belleğe yaz")
	if err != nil {
		t.Fatalf("runChat: %v", err)
	}
	if !strings.Contains(out, `scope "shared" bu oturumda yok`) {
		t.Fatalf("the tool did not refuse the shared layer:\n%s", out)
	}
	if got, _ := mem.Read(memory.FileMemory); got != "ORTAK-CHAT-SIRRI" {
		t.Fatalf("shared MEMORY = %q", got)
	}
}

// Bridge: the CLI reads memory through the bridge with no scope and sees its
// own layer, never the shared one.
func TestChatBridgeIsolatedAgentReadsNoSharedLayer(t *testing.T) {
	env := newBridgeEnv(t, fakeClaude(t, "Memory", `{"action":"read"}`))
	isolateHeraInYAML(t, env)
	seedChatMemory(t, env)

	out, _, err := env.run(t, "", "-p", "belleğe bak")
	if err != nil {
		t.Fatalf("runChat: %v", err)
	}
	if strings.Contains(out, "ORTAK-CHAT-SIRRI") || !strings.Contains(out, "HERA-CHAT-NOTU") {
		t.Fatalf("bridge read:\n%s", out)
	}
}
