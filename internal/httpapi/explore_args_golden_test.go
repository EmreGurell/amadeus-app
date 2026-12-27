package httpapi

import (
	"context"
	"os"
	"strings"
	"testing"

	"amadeus/internal/harness/room"
	"amadeus/internal/harness/tools"
)

// H3.5a: the project search worker's Claude argv and environment must not change
// when the internet search is added. The golden file was written from the code
// as it was BEFORE the change.

const exploreArgsGoldenPath = "testdata/explore_project_worker_args.golden"

// runClaudeProjectWorker runs one marked Claude search worker turn (the
// project's) on a fake CLI and returns its argv with the config path masked.
func runClaudeProjectWorker(t *testing.T) []string {
	t.Helper()
	f := newDeliveryFixture(t)
	f.deps.EnableExplore()
	ctx := context.Background()
	workerID, roomID := "explore-1a2b3c4d5e", "rm-explore-golden"
	if _, err := f.rooms.CreateRoomFrom(ctx, room.OriginChat, roomID, "pilot", "chat-explore", f.workDir, 10, 5); err != nil {
		t.Fatal(err)
	}
	session := room.SessionIDFor(roomID, workerID)
	if _, err := f.rooms.Invite(ctx, roomID, workerID, session, "Arama: x"); err != nil {
		t.Fatal(err)
	}
	schema, _ := tools.ExploreResultSchema()
	if err := f.rooms.DeclareResultFor(ctx, roomID, workerID, schema, "h", "ref"); err != nil {
		t.Fatal(err)
	}
	f.deps.exploreGate().MarkLive(session)
	f.cli.queue(goalBridgeTurn{})
	body := harnessStreamRequest{AgentID: workerID, AccountID: "claude-1", Model: "claude-haiku-5-5", SessionID: session,
		CommandID: "cmd-g", TurnID: "turn-g", Prompt: "find", WorkDir: f.workDir, MaxTurns: 10}
	cmd := markedExploreCmd(workerID, session)
	cmd.ID, cmd.Payload = "cmd-g", mustJSON(body)
	<-f.attempt(t, cmd, 1, 1)
	runs := f.cli.runArgs()
	if len(runs) != 1 {
		t.Fatalf("CLI %d kez çalıştı", len(runs))
	}
	return maskConfigPath(runs[0])
}

// maskConfigPath replaces the per-run config file path after --mcp-config.
func maskConfigPath(args []string) []string {
	out := append([]string(nil), args...)
	for i := 0; i+1 < len(out); i++ {
		if out[i] == "--mcp-config" {
			out[i+1] = "<config>"
		}
	}
	return out
}

func TestExploreProjectWorkerClaudeArgsMatchTheGolden(t *testing.T) {
	got := strings.Join(runClaudeProjectWorker(t), "\n") + "\n"
	want, err := os.ReadFile(exploreArgsGoldenPath)
	if os.IsNotExist(err) {
		// Delete the file to write it again from the current code.
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(exploreArgsGoldenPath, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Fatalf("altın dosya yoktu, yazıldı; testi yeniden çalıştır")
	}
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("proje işçisinin argümanları değişti:\n%s\nbeklenen:\n%s", got, want)
	}
}
