package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"amadeus/internal/harness"
)

const cacheMarker = `,"cache_control":{"type":"ephemeral"}`

var twoTools = []harness.ToolSchema{
	{Name: "read_file", Description: "okur", Parameters: json.RawMessage(`{"type":"object"}`)},
	{Name: "bash", Description: "çalıştırır", Parameters: json.RawMessage(`{"type":"object"}`)},
}

// markers lists where cache_control sits in a built request: "system",
// "tool:<i>", "msg:<i>/<block>".
func markers(w wireRequest) []string {
	var out []string
	if blocks, ok := w.System.([]wireBlock); ok {
		for i, b := range blocks {
			if b.CacheControl != nil {
				out = append(out, fmt.Sprintf("system:%d", i))
			}
		}
	}
	for i, t := range w.Tools {
		if t.CacheControl != nil {
			out = append(out, fmt.Sprintf("tool:%d", i))
		}
	}
	for mi, m := range w.Messages {
		for bi, b := range m.Content {
			if b.CacheControl != nil {
				out = append(out, fmt.Sprintf("msg:%d/%d", mi, bi))
			}
			if b.CacheControl != nil && b.Type == "text" && b.Text == "" {
				out = append(out, "EMPTY-TEXT-MARKED")
			}
		}
	}
	return out
}

func toolTurn(id string, n int) []harness.Message {
	calls := make([]harness.ToolCall, n)
	results := make([]harness.Message, n)
	for i := range calls {
		cid := fmt.Sprintf("%s_%d", id, i)
		calls[i] = harness.ToolCall{ID: cid, Name: "bash", Input: json.RawMessage(`{"command":"ls"}`)}
		results[i] = harness.Message{Role: harness.RoleTool, Content: "out", ToolCallID: cid, ToolName: "bash"}
	}
	return append([]harness.Message{{Role: harness.RoleAssistant, ToolCalls: calls}}, results...)
}

func TestCacheBreakpointPlacement(t *testing.T) {
	user := harness.Message{Role: harness.RoleUser, Content: "soru"}
	multi := append([]harness.Message{user}, toolTurn("a", 1)...)
	multi = append(multi, toolTurn("b", 1)...)
	many := append([]harness.Message{user}, toolTurn("m", 25)...)
	textThenTools := []harness.Message{user,
		{Role: harness.RoleAssistant, Content: "bakıyorum", ToolCalls: []harness.ToolCall{{ID: "t1", Name: "bash", Input: json.RawMessage(`{}`)}}},
		{Role: harness.RoleTool, Content: "", ToolCallID: "t1", ToolName: "bash"},
	}
	finishedThenNewPrompt := []harness.Message{user,
		{Role: harness.RoleAssistant, Content: "cevap"},
		{Role: harness.RoleUser, Content: "yeni soru"},
	}
	// A trailing user message with no text (never produced by the loop, but
	// the adapter must not mark an empty text block): the marker falls back
	// to the previous eligible block, the assistant's tool_use.
	emptyTail := append(append([]harness.Message{user}, toolTurn("e", 1)[:1]...),
		harness.Message{Role: harness.RoleUser, Content: ""})

	for _, tc := range []struct {
		name   string
		system string
		tools  []harness.ToolSchema
		msgs   []harness.Message
		want   []string
	}{
		{"no tools", "SYS", nil, []harness.Message{user}, []string{"system:0", "msg:0/0"}},
		{"no system", "", twoTools, []harness.Message{user}, []string{"tool:1", "msg:0/0"}},
		{"system and tools", "SYS", twoTools, []harness.Message{user}, []string{"system:0", "tool:1", "msg:0/0"}},
		{"neither", "", nil, []harness.Message{user}, []string{"msg:0/0"}},
		{"no messages", "SYS", twoTools, nil, []string{"system:0", "tool:1"}},
		// Turn 3 of a tool loop: marker on the last tool_result and on the
		// previous request's end (the tool_result before the last assistant).
		{"multi turn with tool results", "SYS", twoTools, multi, []string{"system:0", "tool:1", "msg:2/0", "msg:4/0"}},
		// 25 calls in one turn: 1 assistant + 25 result messages appended,
		// past the 20-position lookback; marker 3 still sits on msg 0.
		{"many tool calls in one turn", "SYS", twoTools, many, []string{"system:0", "tool:1", "msg:0/0", "msg:26/0"}},
		// An assistant message carrying only tool_use: its last tool_use block
		// is eligible; an empty tool_result is a tool_result, still eligible.
		{"assistant with only tool_use", "SYS", twoTools, emptyTail, []string{"system:0", "tool:1", "msg:0/0", "msg:1/0"}},
		{"text then tool_use, empty result", "SYS", twoTools, textThenTools, []string{"system:0", "tool:1", "msg:0/0", "msg:2/0"}},
		{"new prompt after a finished turn", "SYS", twoTools, finishedThenNewPrompt, []string{"system:0", "tool:1", "msg:0/0", "msg:2/0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := New(Credential{Kind: AuthAPIKey, Secret: "s"})
			w := p.buildRequest(harness.ProviderRequest{Model: "m", System: tc.system, Tools: tc.tools, Messages: tc.msgs})
			got := markers(w)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("markers = %v, want %v", got, tc.want)
			}
			if len(got) > maxCacheBreakpoints {
				t.Fatalf("%d markers, the API allows %d", len(got), maxCacheBreakpoints)
			}
			body, err := json.Marshal(w)
			if err != nil {
				t.Fatal(err)
			}
			if n := bytes.Count(body, []byte(`"cache_control"`)); n != len(tc.want) {
				t.Fatalf("body carries %d markers, want %d: %s", n, len(tc.want), body)
			}
			if tc.system == "" && bytes.Contains(body, []byte(`"system"`)) {
				t.Fatalf("empty system prompt sent: %s", body)
			}
		})
	}
}

// TestCacheMarkersNeverExceedLimit sweeps conversation shapes and checks the
// marker count, and that no empty text block is ever marked.
func TestCacheMarkersNeverExceedLimit(t *testing.T) {
	p := New(Credential{Kind: AuthAPIKey, Secret: "s"})
	msgs := []harness.Message{{Role: harness.RoleUser, Content: "q"}}
	for turn := 0; turn < 30; turn++ {
		for _, sys := range []string{"", "SYS"} {
			for _, tools := range [][]harness.ToolSchema{nil, twoTools} {
				got := markers(p.buildRequest(harness.ProviderRequest{System: sys, Tools: tools, Messages: msgs}))
				if len(got) > maxCacheBreakpoints {
					t.Fatalf("turn %d: %d markers %v", turn, len(got), got)
				}
				for _, m := range got {
					if m == "EMPTY-TEXT-MARKED" {
						t.Fatalf("turn %d: empty text block marked", turn)
					}
				}
			}
		}
		msgs = append(msgs, toolTurn(fmt.Sprintf("t%d", turn), turn%4+1)...)
		if turn%5 == 4 {
			msgs = append(msgs, harness.Message{Role: harness.RoleAssistant, Content: "ara"},
				harness.Message{Role: harness.RoleUser, Content: "devam"})
		}
	}
}

// TestCacheMarkersDoNotTouchTheRequest: the caller's slices are shared with
// the request log; markers live only in the wire struct.
func TestCacheMarkersDoNotTouchTheRequest(t *testing.T) {
	req := goldenRequest()
	snapshot, _ := json.Marshal(req)
	p := New(Credential{Kind: AuthAPIKey, Secret: "s"})
	first, _ := json.Marshal(p.buildRequest(req))
	second, _ := json.Marshal(p.buildRequest(req))
	after, _ := json.Marshal(req)
	if !bytes.Equal(snapshot, after) {
		t.Fatalf("buildRequest modified the ProviderRequest\nbefore %s\nafter  %s", snapshot, after)
	}
	if !bytes.Equal(first, second) {
		t.Fatal("two builds of the same request differ")
	}
}

// TestCacheOnBodyIsTheGoldenBodyPlusMarkers: switching the cache on adds the
// markers and turns the system string into one block, nothing else.
func TestCacheOnBodyIsTheGoldenBodyPlusMarkers(t *testing.T) {
	p := New(Credential{Kind: AuthAPIKey, Secret: "s"})
	on, _ := json.Marshal(p.buildRequest(goldenRequest()))
	off, _ := json.Marshal(New(Credential{Kind: AuthAPIKey, Secret: "s"}, WithPromptCache(false)).buildRequest(goldenRequest()))
	sys, _ := json.Marshal(goldenRequest().System)
	stripped := bytes.ReplaceAll(on, []byte(cacheMarker), nil)
	stripped = bytes.Replace(stripped, []byte(`"system":[{"type":"text","text":`+string(sys)+`}]`), []byte(`"system":`+string(sys)), 1)
	if !bytes.Equal(stripped, off) {
		t.Fatalf("cache-on body minus markers differs from the cache-off body\n on  %s\n off %s", stripped, off)
	}
}

type wireParts struct {
	System   json.RawMessage   `json:"system"`
	Messages []json.RawMessage `json:"messages"`
	Tools    json.RawMessage   `json:"tools"`
}

// TestEachRequestExtendsThePreviousOnTheWire (1c): across a tool loop, request
// N+1's body with the markers removed has request N's tools and system
// unchanged and request N's messages, byte for byte, as its first messages.
func TestEachRequestExtendsThePreviousOnTheWire(t *testing.T) {
	var bodies [][]byte
	turn := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, b)
		turn++
		w.Header().Set("Content-Type", "text/event-stream")
		if turn <= 3 {
			// Two tool calls per turn, the second turn with text first.
			fmt.Fprintf(w, "data: %s\n\n", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"a`+fmt.Sprint(turn)+`","name":"bash","input":{}}}`)
			fmt.Fprintf(w, "data: %s\n\n", `{"type":"content_block_stop","index":0}`)
			fmt.Fprintf(w, "data: %s\n\n", `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"b`+fmt.Sprint(turn)+`","name":"read_file","input":{}}}`)
			fmt.Fprintf(w, "data: %s\n\n", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"path\":\"x\"}"}}`)
			fmt.Fprintf(w, "data: %s\n\n", `{"type":"content_block_stop","index":1}`)
			fmt.Fprintf(w, "data: %s\n\n", `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":3}}`)
			return
		}
		fmt.Fprintf(w, "data: %s\n\n", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"bitti"}}`)
		fmt.Fprintf(w, "data: %s\n\n", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`)
	}))
	defer srv.Close()
	p := New(Credential{Kind: AuthAPIKey, Secret: "s"}, WithBaseURL(srv.URL), WithHTTPClient(srv.Client()))

	// Drive the provider the way the loop does: append the assistant turn and
	// one tool result per call, then send again.
	msgs := []harness.Message{{Role: harness.RoleUser, Content: "başla"}}
	for i := 0; i < 4; i++ {
		res, err := p.Complete(context.Background(), harness.ProviderRequest{
			Model: "m", System: "SYS", Tools: twoTools, Messages: msgs,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		msgs = append(msgs, harness.Message{Role: harness.RoleAssistant, Content: res.Content, ToolCalls: res.ToolCalls})
		for _, c := range res.ToolCalls {
			msgs = append(msgs, harness.Message{Role: harness.RoleTool, Content: "ok " + c.ID, ToolCallID: c.ID, ToolName: c.Name})
		}
	}
	if len(bodies) != 4 {
		t.Fatalf("%d requests, want 4", len(bodies))
	}
	parse := func(b []byte) wireParts {
		var w wireParts
		if err := json.Unmarshal(bytes.ReplaceAll(b, []byte(cacheMarker), nil), &w); err != nil {
			t.Fatal(err)
		}
		return w
	}
	for i := 1; i < len(bodies); i++ {
		prev, cur := parse(bodies[i-1]), parse(bodies[i])
		if !bytes.Equal(prev.Tools, cur.Tools) || !bytes.Equal(prev.System, cur.System) {
			t.Fatalf("request %d: tools/system changed", i+1)
		}
		if len(cur.Messages) <= len(prev.Messages) {
			t.Fatalf("request %d: %d messages, previous had %d", i+1, len(cur.Messages), len(prev.Messages))
		}
		for j := range prev.Messages {
			if !bytes.Equal(prev.Messages[j], cur.Messages[j]) {
				t.Fatalf("request %d rewrote message %d\n was %s\n now %s", i+1, j, prev.Messages[j], cur.Messages[j])
			}
		}
		// And the marker sits on the previous request's last block too, so
		// the read does not depend on the lookback window.
		raw := bodies[i]
		var w struct {
			Messages []json.RawMessage `json:"messages"`
		}
		_ = json.Unmarshal(raw, &w)
		if !strings.Contains(string(w.Messages[len(prev.Messages)-1]), "cache_control") {
			t.Fatalf("request %d: no marker on the previous request's end (msg %d)", i+1, len(prev.Messages)-1)
		}
	}
}
