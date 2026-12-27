package httpapi

// K2/K4 fix 2: a raw /v1/mcp session keeps one gate for its whole life and
// the gateway never learns where one of its client's turns ends. A .env read
// approved there must not turn into a session-long permission: every read
// asks again. The file is a made-up one in the test's temp dir.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/harness/approval"
)

// mcpCallAsks posts body to session and reports whether it parked a card.
// A parked card is answered with decision; the reply body is returned.
func mcpCallAsks(t *testing.T, f *harnessFixture, session, body, decision string) (bool, string) {
	t.Helper()
	done := make(chan string, 1)
	go func() {
		done <- f.rpc(t, session, f.workDir, body).Body.String()
	}()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case out := <-done:
			return false, out
		default:
		}
		if p := f.broker.Pending(); len(p) == 1 {
			if err := f.broker.Decide(p[0].ID, approval.Decision(decision)); err != nil {
				t.Fatalf("Decide: %v", err)
			}
			return true, <-done
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("köprü çağrısı ne bitti ne de onay bekledi")
	return false, ""
}

const (
	k4ReadEnv = `{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"Read","arguments":{"path":".env"}}}`
	k4CatEnv  = `{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"Bash","arguments":{"command":"cat .env"}}}`
	k4ReadTxt = `{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"Read","arguments":{"path":"notes.md"}}}`
)

func k4Msg(format string, id int) string {
	return fmt.Sprintf(format, id)
}

func k4MCPFixture(t *testing.T) *harnessFixture {
	t.Helper()
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))
	if err := os.WriteFile(filepath.Join(f.workDir, ".env"), []byte("API_KEY=sk-uydurma\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.workDir, "notes.md"), []byte("not"), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

// (a) Two turns of one MCP session, as the client sees them: the first
// approves the read, the second reads the same file and meets the card again.
func TestFix2MCPEnvApprovalDoesNotReachTheNextTurn(t *testing.T) {
	f := k4MCPFixture(t)
	asked, out := mcpCallAsks(t, f, "k4-a", k4Msg(k4ReadEnv, 1), "once")
	if !asked || !strings.Contains(out, "sk-uydurma") {
		t.Fatalf("first turn: asked %v, reply %s", asked, out)
	}
	// Whatever else the client does between its turns.
	if asked, out := mcpCallAsks(t, f, "k4-a", k4Msg(k4ReadTxt, 2), "deny"); asked || !strings.Contains(out, "not") {
		t.Fatalf("plain read: asked %v, reply %s", asked, out)
	}
	asked, out = mcpCallAsks(t, f, "k4-a", k4Msg(k4ReadEnv, 3), "deny")
	if !asked {
		t.Fatalf("second turn read .env without a card: %s", out)
	}
	if strings.Contains(out, "sk-uydurma") {
		t.Fatalf("refused second read returned the content: %s", out)
	}
}

// (b) No turn boundary at all: two reads back to back, by Read and by the
// shell, all ask. The shell card is refused: no command is run here.
func TestFix2MCPEnvReadsWithoutATurnBoundaryAlwaysAsk(t *testing.T) {
	f := k4MCPFixture(t)
	for i, step := range []struct{ msg, decision string }{
		{k4Msg(k4ReadEnv, 1), "once"},
		{k4Msg(k4ReadEnv, 2), "once"},
		{k4Msg(k4CatEnv, 3), "deny"},
	} {
		asked, out := mcpCallAsks(t, f, "k4-b", step.msg, step.decision)
		if !asked {
			t.Fatalf("read %d passed without a card: %s", i+1, out)
		}
	}
}
