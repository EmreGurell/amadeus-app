package tools

import (
	"context"
	"testing"

	"amadeus/internal/harness/room"
)

func mustBeginWorkerTurn(t *testing.T, ctx context.Context, store *room.Store, sessionID string) *WorkerTurn {
	t.Helper()
	turn, err := BeginWorkerTurn(ctx, store, sessionID)
	if err != nil {
		t.Errorf("BeginWorkerTurn(%s): %v", sessionID, err)
		return &WorkerTurn{}
	}
	return turn
}

// A turn whose worktree record cannot be read does not run ungated.
func TestBeginWorkerTurnFailsClosedWhenTheRecordCannotBeRead(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a")
	if res := f.inviteIso("coder-a"); res.IsError {
		t.Fatal(res.Output)
	}
	session := room.SessionIDFor(f.roomID(), "coder-a")
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the lookup fails
	if turn, err := BeginWorkerTurn(ctx, f.store, session); err == nil {
		turn.End()
		t.Fatal("a failed lookup gave an ungated turn")
	}
	// The failed begin left no mark behind: the next one goes through.
	mustBeginWorkerTurn(t, context.Background(), f.store, session).End()
	if workerTurnActive(f.roomID(), "coder-a") {
		t.Fatal("a turn mark leaked")
	}
}

// The seat of a finished worktree is taken when the turn starts, atomically:
// with four live ones the turn does not start, and nothing is left marked.
func TestBeginWorkerTurnRefusesAFifthLiveWorktree(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo)
	for _, agent := range []string{"coder-a", "coder-b", "coder-c", "coder-d"} {
		if res := f.inviteIso(agent); res.IsError {
			t.Fatalf("%s: %s", agent, res.Output)
		}
	}
	ctx := context.Background()
	if err := FinalizeWorkspace(ctx, f.store, f.roomID(), "coder-a"); err != nil {
		t.Fatal(err)
	}
	if res := f.inviteIso("coder-e"); res.IsError {
		t.Fatal(res.Output)
	}
	if turn, err := BeginWorkerTurn(ctx, f.store, room.SessionIDFor(f.roomID(), "coder-a")); err == nil {
		turn.End()
		t.Fatal("a fifth live worktree started a turn")
	}
	if f.workspace("coder-a").State != room.WorkspaceFinished || workerTurnActive(f.roomID(), "coder-a") {
		t.Fatal("the refused turn left a seat or a mark")
	}
}
