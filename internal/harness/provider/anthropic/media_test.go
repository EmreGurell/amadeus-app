package anthropic

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"amadeus/internal/harness"
)

// H2.9a-2: a tool result's images travel inside its tool_result.

type mapMedia map[string][]byte

func (m mapMedia) ReadMedia(d string) ([]byte, error) {
	if b, ok := m[d]; ok {
		return b, nil
	}
	return nil, errors.New("yok")
}

func (m mapMedia) add(data string, w, h int) harness.MediaRef {
	sum := sha256.Sum256([]byte(data))
	d := hex.EncodeToString(sum[:])
	m[d] = []byte(data)
	return harness.MediaRef{MIME: "image/png", SHA256: d, Width: w, Height: h, Bytes: len(data), Name: data + ".png"}
}

func imageTurn(media mapMedia) []harness.Message {
	a, b := media.add("alfa", 10, 20), media.add("beta", 30, 40)
	gone := harness.MediaRef{MIME: "image/png", SHA256: strings.Repeat("0", 64), Width: 7, Height: 8, Name: "gone.png"}
	return []harness.Message{
		{Role: harness.RoleUser, Content: "bak"},
		{Role: harness.RoleAssistant, ToolCalls: []harness.ToolCall{
			{ID: "t1", Name: "ReadMediaFile", Input: json.RawMessage(`{"path":"alfa.png"}`)},
			{ID: "t2", Name: "ReadMediaFile", Input: json.RawMessage(`{"path":"x"}`)},
			{ID: "t3", Name: "Read", Input: json.RawMessage(`{"path":"y"}`)},
			{ID: "t4", Name: "ReadMediaFile", Input: json.RawMessage(`{"path":"z"}`)},
		}},
		// Two images in one result, then a parallel result with a missing
		// blob, an error result (with a stray reference), a plain text one.
		{Role: harness.RoleTool, ToolCallID: "t1", Content: "iki görsel", Media: []harness.MediaRef{a, b}},
		{Role: harness.RoleTool, ToolCallID: "t2", Content: "silinmiş", Media: []harness.MediaRef{gone}},
		{Role: harness.RoleTool, ToolCallID: "t3", Content: "metin"},
		{Role: harness.RoleTool, ToolCallID: "t4", Content: "invalid_input: bozuk", IsError: true, Media: []harness.MediaRef{a}},
	}
}

func TestToolResultImagesOnTheWire(t *testing.T) {
	media := mapMedia{}
	msgs := imageTurn(media)
	p := New(Credential{Secret: "s"})
	body, err := json.Marshal(p.buildRequest(harness.ProviderRequest{Model: "m", Messages: msgs, Media: media}))
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Messages []struct {
			Role    string            `json:"role"`
			Content []json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatal(err)
	}
	// Each result is its own user message, as before H2.9a-2.
	if len(wire.Messages) != 6 {
		t.Fatalf("messages = %s", body)
	}
	got := func(i int) string { return string(wire.Messages[2+i].Content[0]) }
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	want0 := `{"type":"tool_result","tool_use_id":"t1","content":[{"type":"text","text":"iki görsel"},` +
		`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + b64("alfa") + `"}},` +
		`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + b64("beta") + `"}}]`
	if !strings.HasPrefix(got(0), want0) {
		t.Fatalf("two-image result\n got %s\nwant %s...", got(0), want0)
	}
	// A blob that is gone: the text carries the placeholder, no image block.
	if want := `{"type":"tool_result","tool_use_id":"t2","content":"silinmiş\n[görsel artık yok: gone.png 7x8]"}`; got(1) != want {
		t.Fatalf("missing blob\n got %s\nwant %s", got(1), want)
	}
	if want := `{"type":"tool_result","tool_use_id":"t3","content":"metin"}`; got(2) != want {
		t.Fatalf("text result = %s", got(2))
	}
	// An error result never carries an image.
	if want := `{"type":"tool_result","tool_use_id":"t4","content":"invalid_input: bozuk","is_error":true,"cache_control":{"type":"ephemeral"}}`; got(3) != want {
		t.Fatalf("error result = %s", got(3))
	}
	// Without a reader every image is a placeholder.
	body, _ = json.Marshal(p.buildRequest(harness.ProviderRequest{Model: "m", Messages: msgs}))
	if strings.Contains(string(body), `"type":"image"`) || !strings.Contains(string(body), `iki görsel\n[görsel artık yok: alfa.png 10x20]\n[görsel artık yok: beta.png 30x40]`) {
		t.Fatalf("no reader: %s", body)
	}
}

// The cache marker of an image result sits on the tool_result itself, never
// on a block inside its content.
func TestCacheMarkerOnAnImageToolResult(t *testing.T) {
	media := mapMedia{}
	ref := media.add("gamma", 5, 5)
	msgs := []harness.Message{
		{Role: harness.RoleUser, Content: "bak"},
		{Role: harness.RoleAssistant, ToolCalls: []harness.ToolCall{{ID: "t1", Name: "ReadMediaFile", Input: json.RawMessage(`{}`)}}},
		{Role: harness.RoleTool, ToolCallID: "t1", Content: "görsel", Media: []harness.MediaRef{ref}},
	}
	w := New(Credential{Secret: "s"}).buildRequest(harness.ProviderRequest{Model: "m", Messages: msgs, Media: media})
	last := w.Messages[len(w.Messages)-1].Content[0]
	if last.Type != "tool_result" || last.CacheControl == nil {
		t.Fatalf("tool_result marker missing: %+v", last)
	}
	for _, b := range last.Content.([]wireBlock) {
		if b.CacheControl != nil {
			t.Fatalf("marker inside the content: %+v", b)
		}
	}
}

// Two builds of the same conversation are byte-identical (prompt prefix).
func TestImageRequestIsDeterministic(t *testing.T) {
	media := mapMedia{}
	msgs := imageTurn(media)
	p := New(Credential{Secret: "s"})
	a, _ := json.Marshal(p.buildRequest(harness.ProviderRequest{Model: "m", Messages: msgs, Media: media}))
	b, _ := json.Marshal(p.buildRequest(harness.ProviderRequest{Model: "m", Messages: append([]harness.Message(nil), msgs...), Media: media}))
	if string(a) != string(b) {
		t.Fatal("same conversation, different bodies")
	}
}
