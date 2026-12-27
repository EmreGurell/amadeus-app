package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
)

func visibilityBridge(t *testing.T) engine.Bridge {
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
	workdir := t.TempDir()
	if _, err := store.CreateRoom(ctx, "r", "root", "root-s", workdir, 20, 10); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Invite(ctx, "r", "coder", "coder-s", "work"); err != nil {
		t.Fatal(err)
	}
	if _, err := events.Append(ctx, sessionlog.Event{SessionID: "coder-s", TurnID: "t", Type: sessionlog.TurnStarted}); err != nil {
		t.Fatal(err)
	}
	if _, err := events.Append(ctx, sessionlog.Event{SessionID: "coder-s", TurnID: "t", Type: sessionlog.ApprovalAsked, ItemID: "p", Payload: json.RawMessage(`{"tool":"bash","summary":"git push"}`)}); err != nil {
		t.Fatal(err)
	}
	deps := &engine.Deps{Room: store, RoomEvents: events, Asker: approval.DenyAll, Agents: agents.New()}
	bridge, err := deps.BuildBridge(engine.Request{SessionID: "root-s", AgentID: "root", WorkDir: workdir})
	if err != nil {
		t.Fatal(err)
	}
	return bridge
}

func TestMCPRoomStatusSharesNativeRegistryWithoutApproval(t *testing.T) {
	ctx := context.Background()
	bridge := visibilityBridge(t)
	server, err := New(bridge.Registry, WithGate(bridge.Gate), WithSessionID("root-s"))
	if err != nil {
		t.Fatal(err)
	}
	native := bridge.Registry.Dispatch(ctx, tools.Call{Name: "RoomStatus", Input: json.RawMessage(`{}`)})
	if native.IsError {
		t.Fatal(native.Output)
	}
	_, asks := bridge.Gate.WouldAsk(tools.Call{Name: "RoomStatus", Input: json.RawMessage(`{}`)})
	if asks {
		t.Fatal("RoomStatus asked in default ask mode")
	}
	response := call(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"RoomStatus","arguments":{}}}`)
	result := response["result"].(map[string]any)
	content := result["content"].([]any)[0].(map[string]any)["text"].(string)
	for _, output := range []string{native.Output, content} {
		if !strings.Contains(output, "coder: izin bekliyor") || !strings.Contains(output, "bash · git push") || !strings.Contains(output, "root: çalışıyor") {
			t.Fatal("native and MCP room state differ")
		}
	}
}
