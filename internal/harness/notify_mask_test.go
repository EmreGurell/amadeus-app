package harness

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"amadeus/internal/harness/tools"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

// H7.3a fix round 1, finding 1: a NotifyUser call's arguments are masked
// before its tool_use event goes out and before its receipt is written, not
// only in the notice: a key the model put in the message is in none of the
// events, the receipt or the result. Another tool's event is what it was.
func TestNotifyUserCallIsMaskedBeforeItIsShown(t *testing.T) {
	const body = "SAHTE0000SAHTE0000"
	input, _ := json.Marshal(map[string]string{"message": "anahtar sk-" + string(rune(0x200b)) + body + " burada", "title": "token=" + body})
	p := &stepProvider{name: "a", steps: []failStep{
		{res: ProviderResult{StopReason: StopToolUse, ToolCalls: []ToolCall{
			toolCall("c1", tools.ToolNotifyUser, string(input)),
			toolCall("c2", "echo", `{"x":"sk-`+body+`"}`),
		}}},
	}}
	var published []tools.Notice
	reg := tools.NewRegistry()
	reg.Register(tools.NewNotifyUser(&tools.NoticeHost{SessionID: "s1", Publish: func(_ context.Context, n tools.Notice) error {
		published = append(published, n)
		return nil
	}}))
	reg.Register(&echoTool{name: "echo"})
	dir := t.TempDir()
	l := newLoop(t, p, reg, WithReceipts(receipt.NewWriter(dir)))
	var events []router.StreamEvent
	if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", AccountID: "acc", Brand: "openai-compat", Prompt: "selam"}, collect(&events)); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(published) != 1 || strings.Contains(published[0].Message, body) {
		t.Fatalf("published %+v", published)
	}
	var notifyUse, echoUse *router.StreamEvent
	for i, ev := range events {
		data, _ := json.Marshal(ev)
		if ev.CallID == "c1" && strings.Contains(string(data), body) {
			t.Fatalf("event %s carries the key: %s", ev.Type, data)
		}
		if ev.Type == "tool_use" && ev.CallID == "c1" {
			notifyUse = &events[i]
		}
		if ev.Type == "tool_use" && ev.CallID == "c2" {
			echoUse = &events[i]
		}
	}
	if notifyUse == nil || !strings.Contains(string(notifyUse.Input), "[gizlendi]") || notifyUse.Tool != tools.ToolNotifyUser {
		t.Fatalf("tool_use %+v", notifyUse)
	}
	// Only NotifyUser's: the echo call is shown as the model made it.
	if echoUse == nil || string(echoUse.Input) != `{"x":"sk-`+body+`"}` {
		t.Fatalf("echo tool_use %+v", echoUse)
	}
	found := false
	for _, r := range readReceipts(t, dir) {
		if r.ToolName != tools.ToolNotifyUser {
			continue
		}
		found = true
		if strings.Contains(r.ToolInput, body) || !strings.Contains(r.ToolInput, "[gizlendi]") {
			t.Fatalf("receipt input %s", r.ToolInput)
		}
	}
	if !found {
		t.Fatal("no NotifyUser receipt")
	}
}
