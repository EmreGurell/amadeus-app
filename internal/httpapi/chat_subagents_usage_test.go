package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/conversation"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/receipt"
)

type usageFixture struct {
	handler  http.Handler
	receipts *receipt.Writer
	rooms    *room.Store
	chats    map[string]string // cli session -> chat id
}

func newUsageFixture(t *testing.T) *usageFixture {
	t.Helper()
	sessions, err := NewChatStreamSessions(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &usageFixture{chats: map[string]string{}}
	for _, name := range []string{"a", "b"} {
		chat, err := sessions.acquire(chatStreamRequest{AgentID: "hera", SessionID: "hb-" + name}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := sessions.bind(chat, "provider-"+name, "acc"); err != nil {
			t.Fatal(err)
		}
		sessions.release(chat)
		f.chats[name] = chat.ID
	}
	events, err := sessionlog.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = events.Close() })
	f.rooms, err = room.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.rooms.Close() })
	conversations, err := conversation.NewStore(filepath.Join(t.TempDir(), "conversations"))
	if err != nil {
		t.Fatal(err)
	}
	f.receipts = receipt.NewWriter(t.TempDir())
	harness := &HarnessDeps{Engine: &engine.Deps{Receipts: f.receipts}, Broker: approval.NewBroker(), Conversations: conversations, Events: events}
	roomsDeps := &RoomsDeps{Store: f.rooms, Dispatcher: NewRoomDispatcher(events)}
	f.handler = NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil,
		roomsDeps, testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), harness, WithChatStreamSessions(sessions))
	return f
}

func (f *usageFixture) open(t *testing.T, chat, roomID string, agents ...string) {
	t.Helper()
	ctx := context.Background()
	if _, err := f.rooms.CreateRoomFrom(ctx, room.OriginChat, roomID, "hera", f.chats[chat], t.TempDir(), 0, 0); err != nil {
		t.Fatal(err)
	}
	for _, a := range agents {
		if _, err := f.rooms.Invite(ctx, roomID, a, room.SessionIDFor(roomID, a), "iş"); err != nil {
			t.Fatal(err)
		}
	}
}

func (f *usageFixture) line(t *testing.T, chat, roomID, agent string, in, out int, cost *float64, ts time.Time) {
	t.Helper()
	if err := f.receipts.Write(receipt.Receipt{
		Timestamp: ts, Result: receipt.ResultSuccess, SessionID: room.SessionIDFor(roomID, agent), AgentID: agent,
		InputTokens: in, OutputTokens: out, CacheReadInputTokens: 7, CostUSD: cost,
		RoomID: roomID, ParentSessionID: f.chats[chat], Origin: receipt.OriginSubagent,
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *usageFixture) get(t *testing.T, chat string) map[string]any {
	t.Helper()
	rec := doRequest(t, f.handler, http.MethodGet, "/v1/chat/subagents?cli_session_id=provider-"+chat, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func subagentRow(t *testing.T, resp map[string]any, agent string) map[string]any {
	t.Helper()
	list, _ := resp["subagents"].([]any)
	for _, item := range list {
		row, _ := item.(map[string]any)
		if row["agent_id"] == agent {
			return row
		}
	}
	t.Fatalf("no sub-agent %q in %v", agent, resp["subagents"])
	return nil
}

func TestChatSubagentsReportUsagePerAgentAndInTotal(t *testing.T) {
	f := newUsageFixture(t)
	f.open(t, "a", "room-a", "priced", "partial", "free", "idle")
	f.open(t, "b", "room-b", "other")
	base := time.Now().UTC().Truncate(time.Second) // a room cannot spend before it exists
	cost := func(v float64) *float64 { return &v }
	f.line(t, "a", "room-a", "priced", 1000, 100, cost(0.04), base.Add(time.Minute))
	f.line(t, "a", "room-a", "priced", 500, 50, cost(0.01), base.Add(2*time.Minute))
	f.line(t, "a", "room-a", "partial", 200, 20, cost(0.02), base.Add(3*time.Minute))
	f.line(t, "a", "room-a", "partial", 100, 10, nil, base.Add(4*time.Minute))
	f.line(t, "a", "room-a", "free", 300, 30, nil, base)
	// Another chat's room must not leak in.
	f.line(t, "b", "room-b", "other", 99999, 9999, cost(9), base)

	resp := f.get(t, "a")
	priced := subagentRow(t, resp, "priced")["usage"].(map[string]any)
	if priced["turns"] != 2.0 || priced["input_tokens"] != 1500.0 || priced["output_tokens"] != 150.0 ||
		priced["cache_read_input_tokens"] != 14.0 || priced["cost_estimated"] != false {
		t.Fatalf("priced = %v", priced)
	}
	if c, _ := priced["cost_usd"].(float64); c < 0.0499 || c > 0.0501 {
		t.Fatalf("priced cost = %v", priced["cost_usd"])
	}
	partial := subagentRow(t, resp, "partial")["usage"].(map[string]any)
	if partial["cost_usd"] != 0.02 || partial["cost_estimated"] != true {
		t.Fatalf("partial = %v", partial)
	}
	free := subagentRow(t, resp, "free")["usage"].(map[string]any)
	if v, ok := free["cost_usd"]; !ok || v != nil || free["cost_estimated"] != false {
		t.Fatalf("free = %v (cost_usd must be present and null)", free)
	}
	if _, has := subagentRow(t, resp, "idle")["usage"]; has {
		t.Fatalf("a sub-agent with no counted turn has no usage: %v", subagentRow(t, resp, "idle"))
	}
	total := resp["subagents_usage_total"].(map[string]any)
	if total["turns"] != 5.0 || total["input_tokens"] != 2100.0 || total["output_tokens"] != 210.0 || total["cost_estimated"] != true {
		t.Fatalf("total = %v", total)
	}
	if since, _ := resp["usage_since"].(string); since != base.Format(time.RFC3339) {
		t.Fatalf("usage_since = %v", resp["usage_since"])
	}
}

func TestChatSubagentsUsageWithNothingCounted(t *testing.T) {
	f := newUsageFixture(t)
	f.open(t, "a", "room-a", "worker")
	// A line of the old format (no link fields) is not counted.
	if err := f.receipts.Write(receipt.Receipt{Result: receipt.ResultSuccess, SessionID: room.SessionIDFor("room-a", "worker"), AgentID: "worker", InputTokens: 5}); err != nil {
		t.Fatal(err)
	}
	resp := f.get(t, "a")
	if resp["usage_since"] != nil {
		t.Fatalf("usage_since = %v, want null", resp["usage_since"])
	}
	if _, has := subagentRow(t, resp, "worker")["usage"]; has {
		t.Fatal("legacy line counted")
	}
	if total, _ := resp["subagents_usage_total"].(map[string]any); total != nil && total["turns"] != 0.0 {
		t.Fatalf("total = %v", total)
	}
}

func TestChatSubagentsUsageFollowsNewReceiptLines(t *testing.T) {
	f := newUsageFixture(t)
	f.open(t, "a", "room-a", "worker")
	ts := time.Now().UTC().Truncate(time.Second) // a room cannot spend before it exists
	f.line(t, "a", "room-a", "worker", 10, 1, nil, ts)
	if got := subagentRow(t, f.get(t, "a"), "worker")["usage"].(map[string]any)["input_tokens"]; got != 10.0 {
		t.Fatalf("first = %v", got)
	}
	f.line(t, "a", "room-a", "worker", 5, 1, nil, ts.Add(time.Minute))
	if got := subagentRow(t, f.get(t, "a"), "worker")["usage"].(map[string]any)["input_tokens"]; got != 15.0 {
		t.Fatalf("after a new line = %v", got)
	}
}
