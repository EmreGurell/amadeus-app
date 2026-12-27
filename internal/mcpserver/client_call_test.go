package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
)

// Codex's ids of a bridged call are bound to the approval it waits on, and
// only when they are well formed; anything else leaves the call as it was.
func TestToolsCallBindsCodexIDsToItsApproval(t *testing.T) {
	long := strings.Repeat("a", maxClientIDLen+1)
	for name, tc := range map[string]struct {
		meta       string
		call, item bool
	}{
		"codex":             {`{"callId":"exec-1","itemId":"ctc_1","threadId":"thread-1","progressToken":1}`, true, true},
		"no thread":         {`{"callId":"exec-1","itemId":"ctc_1"}`, true, true},
		"call only":         {`{"callId":"exec-1"}`, true, false},
		"item only":         {`{"itemId":"ctc_1"}`, false, true},
		"other thread":      {`{"callId":"exec-1","itemId":"ctc_1","threadId":"thread-2"}`, false, false},
		"none":              {`{"progressToken":1}`, false, false},
		"no meta":           {``, false, false},
		"bad characters":    {`{"callId":"exec 1","itemId":"../ctc_1"}`, false, false},
		"not ascii":         {`{"callId":"exec-ı","itemId":"ctc_ı"}`, false, false},
		"too long":          {`{"callId":"` + long + `","itemId":"` + long + `"}`, false, false},
		"not strings":       {`{"callId":1,"itemId":{"a":"ctc_1"},"threadId":[]}`, false, false},
		"one of them wrong": {`{"callId":["exec-1"],"itemId":"ctc_1"}`, false, true},
		// Claude's id names the call on its stream already.
		"claude": {`{"claudecode/toolUseId":"toolu_1","callId":"exec-1","itemId":"ctc_1"}`, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			b := approval.NewBroker()
			registry := tools.NewRegistry()
			server, err := New(registry, WithGate(approval.NewGate(b)), WithSessionID("sess-1"))
			if err != nil {
				t.Fatal(err)
			}
			var asked approval.Request
			seen := make(chan struct{})
			defer b.Attach("sess-1", func(r approval.Request) { asked = r; close(seen) })()
			meta := ""
			if tc.meta != "" {
				meta = `,"_meta":` + tc.meta
			}
			done := make(chan []byte, 1)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go func() {
				done <- server.Handle(ctx, []byte(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"Bash","arguments":{"command":"touch x"}`+meta+`}}`))
			}()
			select {
			case <-seen:
			case reply := <-done:
				t.Fatalf("call was not asked about: %s", reply)
			case <-time.After(5 * time.Second):
				t.Fatal("no approval")
			}
			if asked.CallID != "" {
				t.Fatalf("published call id = %q", asked.CallID)
			}
			if got := b.AwaitingClientCall("sess-1"); got != (tc.call || tc.item || name == "other thread") {
				t.Fatalf("AwaitingClientCall = %t", got)
			}
			if !tc.call && b.WithdrawClientCall("sess-1", "thread-1", "exec-1") {
				t.Fatal("matched by call id")
			}
			if !tc.item && b.WithdrawClientItem("sess-1", "thread-1", "ctc_1") {
				t.Fatal("matched by item id")
			}
			switch {
			case tc.call:
				if !b.WithdrawClientCall("sess-1", "thread-1", "exec-1") {
					t.Fatal("not matched by call id")
				}
			case tc.item:
				if !b.WithdrawClientItem("sess-1", "thread-1", "ctc_1") {
					t.Fatal("not matched by item id")
				}
			default:
				// The id the streams know it by still works, as before.
				id := "rpc:7"
				if name == "claude" {
					id = "toolu_1"
				}
				if !b.WithdrawCall("sess-1", id) {
					t.Fatalf("not matched by %s", id)
				}
			}
			var reply struct {
				Result struct {
					IsError bool `json:"isError"`
				} `json:"result"`
			}
			if err := json.Unmarshal(<-done, &reply); err != nil || !reply.Result.IsError {
				t.Fatalf("withdrawn call's reply = %+v, %v", reply, err)
			}
		})
	}
}
