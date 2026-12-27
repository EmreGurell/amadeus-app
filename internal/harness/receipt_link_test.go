package harness

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/harness/tools"
	"amadeus/internal/receipt"
)

func readReceiptLines(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) == 0 {
		t.Fatalf("no receipt file written: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// A sub-agent's turn line and its tool line carry the room link; an ordinary
// run's lines carry none of the three keys, byte for byte as before.
func TestReceiptLinkOnTurnAndToolLines(t *testing.T) {
	run := func(link receipt.Link) []string {
		dir := t.TempDir()
		reg := tools.NewRegistry()
		reg.Register(&echoTool{name: "Bash"})
		p := &scriptedProvider{turns: []ProviderResult{
			{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("1", "Bash", `{"command":"ls"}`)}},
			{StopReason: StopEndTurn, Content: "ok"},
		}}
		l := newLoop(t, p, reg, WithReceipts(receipt.NewWriter(dir)))
		if _, err := l.Run(context.Background(), RunRequest{
			SessionID: "room1.hera", AgentID: "hera", AccountID: "ollama-1", Brand: "ollama", Prompt: "x", Receipt: link,
		}, nil); err != nil {
			t.Fatal(err)
		}
		return readReceiptLines(t, dir)
	}

	lines := run(receipt.Link{RoomID: "room1", ParentSessionID: "chat1", Origin: receipt.OriginSubagent})
	if len(lines) != 2 {
		t.Fatalf("lines = %d, want tool + turn", len(lines))
	}
	for _, line := range lines {
		var rec receipt.Receipt
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatal(err)
		}
		if rec.RoomID != "room1" || rec.ParentSessionID != "chat1" || rec.Origin != receipt.OriginSubagent {
			t.Fatalf("line lacks the link: %s", line)
		}
	}

	for _, line := range run(receipt.Link{}) {
		for _, key := range []string{"room_id", "parent_session_id", "origin"} {
			if strings.Contains(line, key) {
				t.Fatalf("ordinary line carries %s: %s", key, line)
			}
		}
	}
}
