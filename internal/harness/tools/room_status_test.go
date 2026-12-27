package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/roomstate"
	"amadeus/internal/harness/sessionlog"
)

func roomStatusFixture(t *testing.T) (*room.Store, *sessionlog.Store) {
	t.Helper()
	ctx := context.Background()
	store, err := room.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	events, err := sessionlog.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = events.Close() })
	if _, err := store.CreateRoom(ctx, "r", "root", "root-s", t.TempDir(), 20, 10); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"coder", "idle", "departed"} {
		if _, err := store.Invite(ctx, "r", id, id+"-s", "work"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.Leave(ctx, "r", "departed", "done"); err != nil {
		t.Fatal(err)
	}
	return store, events
}

func seedRoomStatusEvents(t *testing.T, events *sessionlog.Store) *agents.Table {
	t.Helper()
	ctx := context.Background()
	started := time.Now().Add(-47 * time.Minute)
	for _, id := range []string{"root", "coder"} {
		if _, err := events.Append(ctx, sessionlog.Event{SessionID: id + "-s", TurnID: id + "-turn", Type: sessionlog.TurnStarted, CreatedAt: started}); err != nil {
			t.Fatal(err)
		}
	}
	summary := strings.Repeat("ç", 100)
	payload, _ := json.Marshal(map[string]string{"tool": "bash", "summary": summary})
	if _, err := events.Append(ctx, sessionlog.Event{SessionID: "coder-s", TurnID: "coder-turn", ItemID: "permission", Type: sessionlog.ApprovalAsked, Payload: payload, CreatedAt: time.Now().Add(-12 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if _, err := events.Enqueue(ctx, sessionlog.Command{ID: "queued", SessionID: "coder-s", Type: "turn.steer", Payload: json.RawMessage(`{"prompt":"next"}`)}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	roster := agents.New()
	if err := roster.Add(agents.Agent{ID: "coder", Name: "Coder", Brand: "claude"}); err != nil {
		t.Fatal(err)
	}
	return roster
}

func TestRoomStatusSharesAllParticipantStates(t *testing.T) {
	ctx := context.Background()
	store, events := roomStatusFixture(t)
	roster := seedRoomStatusEvents(t, events)
	tool := NewRoomStatus(store, events, roster, "root-s")
	result := tool.Execute(ctx, json.RawMessage(`{}`))
	if result.IsError {
		t.Fatal(result.Output)
	}
	for _, want := range []string{"root: çalışıyor", "Coder: izin bekliyor", "idle: boşta", "departed: ayrıldı", "tur 47 dk", "sıradaki mesaj 1", "bash · " + strings.Repeat("ç", 80) + " · 12 dk"} {
		if !strings.Contains(result.Output, want) {
			t.Errorf("missing %q in %s", want, result.Output)
		}
	}
	participants, _ := store.Participants(ctx, "r")
	summaries, _ := store.AgentSummaries(ctx, "r")
	views, err := roomstate.Participants(ctx, events, participants, summaries, "")
	if err != nil || len(views) != 4 {
		t.Fatalf("shared view: %v", err)
	}
	for _, view := range views {
		if view.AgentID == "coder" && (!view.AwaitingApproval || len(view.Approvals) != 1 || view.Approvals[0].ID != "permission" || len(view.Queued) != 1) {
			t.Fatal("shared chat view differs from RoomStatus")
		}
	}
	if !strings.Contains(tool.Schema().Description, "a participant waiting for a permission shows as awaiting approval, not as working.") {
		t.Fatal("missing status instruction")
	}
	if !tool.Execute(ctx, json.RawMessage(`{"extra":true}`)).IsError {
		t.Fatal("RoomStatus must accept only empty input")
	}
}

func TestRoomStatusRegistrationIsRoomScoped(t *testing.T) {
	wd, err := NewWorkdir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := NewFullRegistry(wd, nil, nil, nil).Get("RoomStatus"); ok {
		t.Fatal("non-room session exposed RoomStatus")
	}
	store, err := room.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	cfg := &RoomConfig{Store: store, AgentID: "root", SessionID: "s"}
	for _, registry := range []*Registry{NewFullRegistry(wd, nil, nil, cfg), NewReadOnlyRegistry(wd, nil, nil, cfg), NewNoFilesystemRegistry(wd, nil, nil, cfg)} {
		if _, ok := registry.Get("RoomStatus"); !ok {
			t.Fatal("room registry lost RoomStatus")
		}
	}
}

func TestM10105FailedParticipantStateAndRoomStatus(t *testing.T) {
	store, events := roomStatusFixture(t)
	ctx := context.Background()
	for _, typ := range []sessionlog.Type{sessionlog.TurnStarted, sessionlog.TurnFailed} {
		if _, err := events.Append(ctx, sessionlog.Event{SessionID: "coder-s", TurnID: "failed-turn", Type: typ}); err != nil {
			t.Fatal(err)
		}
	}
	ps, _ := store.Participants(ctx, "r")
	views, err := roomstate.Participants(ctx, events, ps, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range views {
		if v.AgentID == "coder" && v.State != "failed" {
			t.Fatalf("failed state=%s", v.State)
		}
	}
	result := NewRoomStatus(store, events, nil, "root-s").Execute(ctx, json.RawMessage(`{}`))
	if result.IsError || !strings.Contains(result.Output, "coder: başarısız") {
		t.Fatalf("status=%s", result.Output)
	}
}

func TestM10105RootCompletionDoesNotFinishChildren(t *testing.T) {
	store, events := roomStatusFixture(t)
	ctx := context.Background()
	for _, e := range []sessionlog.Event{{SessionID: "root-s", TurnID: "root-turn", Type: sessionlog.TurnStarted}, {SessionID: "coder-s", TurnID: "child-turn", Type: sessionlog.TurnStarted}, {SessionID: "coder-s", TurnID: "child-turn", ItemID: "child-card", Type: sessionlog.ApprovalAsked}, {SessionID: "root-s", TurnID: "root-turn", Type: sessionlog.TurnCompleted}} {
		if _, err := events.Append(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	ps, _ := store.Participants(ctx, "r")
	views, err := roomstate.Participants(ctx, events, ps, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range views {
		if v.AgentID == "coder" && (v.State != "working" || !v.AwaitingApproval || len(v.Approvals) != 1) {
			t.Fatalf("child lost independent state: %+v", v)
		}
	}
}
