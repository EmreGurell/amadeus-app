package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/sandbox"
	"amadeus/internal/harness/tools"
)

// H5.2e: Bash's request to run one command outside the cage reaches the person
// as the gate's card only where a person reads the turn (Request.UnsandboxCard).

func TestUnsandboxedCardOnlyWhereAPersonReadsTheTurn(t *testing.T) {
	restore := sandbox.SetProbeForTest(func() (bool, string) { return true, "" })
	defer restore()
	sandbox.Configure(sandbox.Config{Mode: sandbox.Auto})
	t.Cleanup(func() { sandbox.Configure(sandbox.Config{}) })

	var mu sync.Mutex
	var cards []approval.Request
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	d.Asker = approval.AskerFunc(func(_ context.Context, r approval.Request) (approval.Decision, error) {
		mu.Lock()
		defer mu.Unlock()
		cards = append(cards, r)
		return approval.DecisionDeny, nil
	})
	wd := t.TempDir()
	// The command failed in the cage in an earlier turn of this session (a new
	// Workdir is built every turn, so the record must live with the session).
	tools.RecordCageFailureForTest("chat-1", "echo x > ran.txt", resolved(t, wd), false)
	run := func(person bool) tools.Result {
		b, err := d.BuildBridge(Request{SessionID: "chat-1", AgentID: "hera", WorkDir: wd, UnsandboxCard: person})
		if err != nil {
			t.Fatal(err)
		}
		tool, ok := b.Registry.Get(tools.ToolBash)
		if !ok {
			t.Fatal("no Bash")
		}
		in, _ := json.Marshal(map[string]any{"command": "echo x > ran.txt", "unsandboxed": true})
		return tool.Execute(context.Background(), in)
	}

	if res := run(false); !res.IsError || len(cards) != 0 {
		t.Fatalf("no person: %+v, cards %d", res, len(cards))
	}
	res := run(true)
	if !res.IsError || !strings.Contains(strings.ToLower(res.Output), "declined") {
		t.Fatalf("person who declines: %+v", res)
	}
	if len(cards) != 1 || cards[0].Rule != approval.UnsandboxedRule || cards[0].Tool != approval.UnsandboxedTool {
		t.Fatalf("cards: %+v", cards)
	}
	if !strings.Contains(cards[0].Summary, "Güvenlik kafesinin dışında çalıştırılsın mı?") {
		t.Errorf("card text: %q", cards[0].Summary)
	}
	if _, err := os.Stat(filepath.Join(wd, "ran.txt")); err == nil {
		t.Fatal("a declined command ran")
	}
	// A workdir kept across turns does not keep the last turn's person.
	if res := run(false); !res.IsError || len(cards) != 1 {
		t.Fatalf("a turn with no person after one with: %+v, cards %d", res, len(cards))
	}
}

func resolved(t *testing.T, dir string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
