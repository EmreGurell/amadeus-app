package harness_test

// H2.9a: an image a tool returns must not leak, as base64 or otherwise, into
// anything the native loop streams, logs or saves. Since H2.9a-2 the bytes
// may be in exactly three places: the MCP bridge's answer (internal/
// mcpserver), the body an adapter sends the provider, and the media store.
//
// Everything downstream of a native tool call is built in Loop.finishCall:
// the tool_result StreamEvent (which the session log, the chat journal and
// the desktop/mobile clients are fed from; the event has no field for content
// blocks), history.db, the receipt, and the tool result message - text plus a
// reference (Message.Media) - hence the ProviderRequest, the request log, the
// conversation file and a pending-session file. This test runs the real Read
// and ReadMediaFile tools through a Loop that gives the model images, parks
// it on an approval, resumes it in a second Loop, and searches every one of
// those for the image bytes, then finds them in the store.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/harness"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/history"
	"amadeus/internal/harness/mediastore"
	"amadeus/internal/harness/pending"
	"amadeus/internal/harness/provider/anthropic"
	"amadeus/internal/harness/tools"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

// imageCapable is a captureProvider whose adapter can send tool result
// images (Capabilities.ToolResultImages), like the three real ones.
type imageCapable struct{ *captureProvider }

func (imageCapable) Describe() harness.ProviderInfo {
	return harness.ProviderInfo{Name: "fake-images", Capabilities: harness.Capabilities{Tools: true, ToolResultImages: true}}
}

// noisePNG is a PNG of random pixels, so its base64 has no repeating runs a
// search could miss or match by accident.
func noisePNG(t *testing.T, seed int64, side int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, side, side))
	rand.New(rand.NewSource(seed)).Read(img.Pix)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// imageNeedles: base64 middle, start, PNG's base64 prefix; and the marker a
// bridge CLI adds for a saved image (internal/cliexec), which a native turn
// must never produce either.
func imageNeedles(data []byte) []string {
	b64 := base64.StdEncoding.EncodeToString(data)
	return []string{b64[len(b64)/2 : len(b64)/2+24], b64[:24], "iVBORw0KGgo", "[Image: source:", "tool-results"}
}

func TestNativeLoopKeepsImageBytesOnlyInTheMediaStore(t *testing.T) {
	dir := t.TempDir()
	pic := noisePNG(t, 7, 32)
	if err := os.WriteFile(filepath.Join(dir, "board.png"), pic, 0o644); err != nil {
		t.Fatal(err)
	}
	needles := imageNeedles(pic)
	digest := mediastore.Digest(pic) // 32x32 fits the limits: sent as is

	wd, err := tools.NewWorkdir(dir)
	if err != nil {
		t.Fatal(err)
	}
	reg := tools.NewRegistry()
	reg.Register(tools.NewReadFile(wd))
	reg.Register(tools.NewReadMediaFile(wd))
	reg.Register(fileTool{name: "Write"})

	media, err := mediastore.Open(filepath.Join(t.TempDir(), "media"))
	if err != nil {
		t.Fatal(err)
	}
	hist, err := history.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hist.Close() })
	receiptDir := t.TempDir()
	reqlog := openLog(t)
	parked, err := pending.NewStore(filepath.Join(t.TempDir(), "pending"))
	if err != nil {
		t.Fatal(err)
	}

	// 1. Read the image twice in one turn, then park on a Write.
	ctx, cancel := context.WithCancel(context.Background())
	parkGate := approval.NewGate(approval.AskerFunc(func(ctx context.Context, _ approval.Request) (approval.Decision, error) {
		cancel()
		<-ctx.Done()
		return approval.DecisionDeny, ctx.Err()
	}))
	first := &captureProvider{steps: []captureStep{
		{result: harness.ProviderResult{StopReason: harness.StopToolUse, ToolCalls: []harness.ToolCall{
			call("m1", tools.ToolReadMediaFile, `{"path":"board.png"}`),
			call("r1", tools.ToolRead, `{"path":"board.png"}`),
		}}},
		{result: harness.ProviderResult{StopReason: harness.StopToolUse, ToolCalls: []harness.ToolCall{
			call("w1", "Write", `{"path":"notes.txt"}`),
		}}},
	}}
	opts := func(extra ...harness.Option) []harness.Option {
		return append([]harness.Option{harness.WithHistory(hist), harness.WithReceipts(receipt.NewWriter(receiptDir)),
			harness.WithRequestRecorder(reqlog), harness.WithModel("m"), harness.WithMediaStore(media), harness.WithImageInput(true)}, extra...)
	}
	l1, err := harness.New(imageCapable{first}, reg, opts(harness.WithGate(parkGate), harness.WithPending(parked))...)
	if err != nil {
		t.Fatal(err)
	}
	var events []router.StreamEvent
	collect := func(ev router.StreamEvent) { events = append(events, ev) }
	_, _ = l1.Run(ctx, harness.RunRequest{SessionID: "s-img", Prompt: "tahtaya bak"}, collect)

	sess, err := parked.Load("s-img")
	if err != nil {
		t.Fatalf("no parked session: %v", err)
	}
	msgs, err := harness.UnmarshalMessages(sess.Messages)
	if err != nil {
		t.Fatal(err)
	}

	// 2. Resume in a second Loop (a restarted gateway) on the same store.
	second := &captureProvider{steps: []captureStep{{result: harness.ProviderResult{StopReason: harness.StopEndTurn, Content: "gördüm"}}}}
	l2, err := harness.New(imageCapable{second}, reg, opts(harness.WithGate(approval.NewGate(nil)))...)
	if err != nil {
		t.Fatal(err)
	}
	res, err := l2.Resume(context.Background(), harness.ResumeRequest{
		RunRequest: harness.RunRequest{SessionID: "s-img", Messages: msgs},
		Call:       harness.ToolCall{ID: sess.PendingCall.ID, Name: sess.PendingCall.Name, Input: sess.PendingCall.Input},
		Decision:   approval.DecisionOnce,
		Request:    sess.Request,
	}, collect)
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}

	noBytes := func(what string, data []byte) {
		t.Helper()
		for _, n := range needles {
			if bytes.Contains(data, []byte(n)) {
				t.Errorf("%s carries image bytes (%q)", what, n)
			}
		}
	}

	// Stream events: tool_result has the summary and no note (the model
	// got the image).
	results := 0
	for _, ev := range events {
		raw, _ := json.Marshal(ev)
		noBytes("stream event "+ev.Type, raw)
		if ev.Type == "tool_result" && ev.Tool != "Write" {
			results++
			if ev.IsError || !strings.Contains(ev.Output, "PNG görsel, 32×32 piksel") || strings.Contains(ev.Output, "[not:") {
				t.Errorf("tool_result %s = %q", ev.CallID, ev.Output)
			}
		}
	}
	if results != 2 {
		t.Fatalf("%d image tool_result events, want 2", results)
	}

	// Provider requests: references, no bytes; the bytes the adapter would
	// read back are exactly the image.
	reqs := append(first.requests(), second.requests()...)
	if len(reqs) < 3 {
		t.Fatalf("provider got %d requests", len(reqs))
	}
	last := reqs[len(reqs)-1]
	refs := 0
	for _, r := range reqs {
		raw, _ := json.Marshal(r)
		noBytes("provider request", raw)
	}
	for _, m := range last.Messages {
		if len(m.Media) == 0 {
			continue
		}
		refs++
		if m.Role != harness.RoleTool || len(m.Media) != 1 || m.Media[0].SHA256 != digest || m.Media[0].Name != "board.png" ||
			m.Media[0].Width != 32 || m.Media[0].Height != 32 || m.Media[0].Bytes != len(pic) || m.Media[0].MIME != "image/png" {
			t.Errorf("tool message %s media = %+v", m.ToolCallID, m.Media)
		}
		parts, missing := harness.ResolveMedia(last.Media, m)
		if missing != "" || len(parts) != 1 || !bytes.Equal(parts[0].Data, pic) {
			t.Errorf("resolved %d parts, missing %q", len(parts), missing)
		}
	}
	if refs != 2 {
		t.Fatalf("last request has %d messages with images, want 2", refs)
	}

	// The pending-session file and the conversation: references only.
	noBytes("pending session", sess.Messages)
	if !bytes.Contains(sess.Messages, []byte(digest)) {
		t.Error("pending session lacks the image reference")
	}
	conv, err := harness.MarshalMessages(res.Messages)
	if err != nil {
		t.Fatal(err)
	}
	noBytes("conversation", conv)
	if !bytes.Contains(conv, []byte(digest)) {
		t.Error("conversation lacks the image reference")
	}

	// history.db.
	hmsgs, err := hist.Session(context.Background(), "s-img", 0)
	if err != nil || len(hmsgs) == 0 {
		t.Fatalf("history: %d messages, %v", len(hmsgs), err)
	}
	raw, _ := json.Marshal(hmsgs)
	noBytes("history", raw)

	// The request log, rebuilt.
	list, err := reqlog.List(context.Background(), "s-img")
	if err != nil || len(list) != len(reqs) {
		t.Fatalf("request log: %d, %v", len(list), err)
	}
	for i := range list {
		rebuilt, err := reqlog.Reconstruct(context.Background(), "s-img", int64(i+1))
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(rebuilt)
		noBytes("request log", raw)
	}

	// Receipts.
	receipts := 0
	filepath.WalkDir(receiptDir, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			data, _ := os.ReadFile(path)
			receipts += bytes.Count(data, []byte("\n"))
			noBytes("receipt "+filepath.Base(path), data)
		}
		return nil
	})
	if receipts == 0 {
		t.Fatal("no receipt lines were written; the check above saw nothing")
	}

	// The store holds the image once (two reads, one blob), byte for byte.
	var blobs []string
	filepath.WalkDir(media.Dir(), func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			blobs = append(blobs, path)
		}
		return nil
	})
	if len(blobs) != 1 || filepath.Base(blobs[0]) != digest {
		t.Fatalf("store holds %v, want one blob %s", blobs, digest)
	}
	if data, _ := os.ReadFile(blobs[0]); !bytes.Equal(data, pic) {
		t.Fatal("stored blob differs from the image")
	}
}

// A model that does not take image input gets the summary and a note, and
// nothing is written to the store.
func TestImageResultForAModelWithoutImageInput(t *testing.T) {
	for _, tc := range []struct {
		name     string
		provider func(*captureProvider) harness.Provider
		vision   bool
		note     string
	}{
		{"model does not see", func(p *captureProvider) harness.Provider { return imageCapable{p} }, false, tools.NoImageInputNote},
		{"adapter cannot send", func(p *captureProvider) harness.Provider { return p }, true, tools.NoImageInputNote},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			pic := noisePNG(t, 3, 16)
			if err := os.WriteFile(filepath.Join(dir, "a.png"), pic, 0o644); err != nil {
				t.Fatal(err)
			}
			wd, _ := tools.NewWorkdir(dir)
			reg := tools.NewRegistry()
			reg.Register(tools.NewReadMediaFile(wd))
			media, err := mediastore.Open(filepath.Join(t.TempDir(), "media"))
			if err != nil {
				t.Fatal(err)
			}
			p := &captureProvider{steps: []captureStep{
				{result: harness.ProviderResult{StopReason: harness.StopToolUse, ToolCalls: []harness.ToolCall{call("m1", tools.ToolReadMediaFile, `{"path":"a.png"}`)}}},
			}}
			l, err := harness.New(tc.provider(p), reg, harness.WithMediaStore(media), harness.WithImageInput(tc.vision))
			if err != nil {
				t.Fatal(err)
			}
			res, err := l.Run(context.Background(), harness.RunRequest{Prompt: "bak"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			tool := res.Messages[2]
			if tool.Role != harness.RoleTool || len(tool.Media) != 0 || !strings.HasSuffix(tool.Content, "\n"+tc.note) ||
				!strings.Contains(tool.Content, "PNG görsel, 16×16 piksel") {
				t.Fatalf("tool message = %+v", tool)
			}
			entries, _ := os.ReadDir(media.Dir())
			if len(entries) != 0 {
				t.Fatalf("store was written: %d entries", len(entries))
			}
		})
	}
}

// A conversation saved and loaded again produces, through the real Anthropic
// adapter, a request whose image tool result is byte for byte the one the
// first request carried (the prompt-cache prefix).
func TestReloadedConversationResendsTheSameImageBytes(t *testing.T) {
	dir := t.TempDir()
	pic := noisePNG(t, 5, 24)
	if err := os.WriteFile(filepath.Join(dir, "s.png"), pic, 0o644); err != nil {
		t.Fatal(err)
	}
	wd, _ := tools.NewWorkdir(dir)
	reg := tools.NewRegistry()
	reg.Register(tools.NewReadMediaFile(wd))
	media, err := mediastore.Open(filepath.Join(t.TempDir(), "media"))
	if err != nil {
		t.Fatal(err)
	}

	var (
		mu     sync.Mutex
		bodies [][]byte
	)
	toolUse := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":10}}}\n\n" +
		"data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"ReadMediaFile\"}}\n\n" +
		"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"path\\\":\\\"s.png\\\"}\"}}\n\n" +
		"data: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":5}}\n\n"
	endTurn := "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":10}}}\n\n" +
		"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"gördüm\"}}\n\n" +
		"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		n := len(bodies)
		bodies = append(bodies, body)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 0 {
			io.WriteString(w, toolUse)
			return
		}
		io.WriteString(w, endTurn)
	}))
	defer srv.Close()
	newLoop := func() *harness.Loop {
		prov := anthropic.New(anthropic.Credential{Secret: "k"}, anthropic.WithBaseURL(srv.URL), anthropic.WithHTTPClient(srv.Client()))
		l, err := harness.New(prov, reg, harness.WithModel("claude-opus-5"), harness.WithMediaStore(media), harness.WithImageInput(true))
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	res, err := newLoop().Run(context.Background(), harness.RunRequest{Prompt: "bak"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	saved, _ := harness.MarshalMessages(res.Messages)
	loaded, err := harness.UnmarshalMessages(saved)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := newLoop().Run(context.Background(), harness.RunRequest{Prompt: "devam", Messages: loaded}, nil); err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 3 {
		t.Fatalf("server saw %d requests", len(bodies))
	}
	toolResult := func(body []byte) json.RawMessage {
		var req struct {
			Messages []json.RawMessage `json:"messages"`
		}
		if err := json.Unmarshal(body, &req); err != nil || len(req.Messages) < 3 {
			t.Fatalf("body: %v", err)
		}
		return req.Messages[2]
	}
	a, b := toolResult(bodies[1]), toolResult(bodies[2])
	if !bytes.Equal(a, b) {
		t.Fatalf("image tool result differs after reload\nfirst:  %.300s\nreload: %.300s", a, b)
	}
	if !bytes.Contains(a, []byte(base64.StdEncoding.EncodeToString(pic))) || !bytes.Contains(a, []byte(`"type":"image"`)) {
		t.Fatalf("tool result does not carry the image: %.300s", a)
	}
}
