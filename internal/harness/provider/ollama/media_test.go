package ollama

import (
	"encoding/base64"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"amadeus/internal/harness"
)

// H2.9a-2: tool messages stay text; right after a run of tool results one
// derived user message carries the run's images in order.
func TestToolResultImagesFollowTheToolRun(t *testing.T) {
	media := mapMedia{}
	msgs := append(imageTurn(media),
		// A message that joined the turn right after the results, then a
		// second turn whose single result has an image.
		harness.Message{Role: harness.RoleUser, Content: "araya giren", MidTurn: true},
		harness.Message{Role: harness.RoleAssistant, ToolCalls: []harness.ToolCall{{ID: "t5", Name: "ReadMediaFile", Input: json.RawMessage(`{}`)}}},
		harness.Message{Role: harness.RoleTool, ToolCallID: "t5", ToolName: "ReadMediaFile", Content: "üçüncü", Media: []harness.MediaRef{media.add("gama", 3, 4)}},
	)
	p := New()
	w := p.buildRequest(harness.ProviderRequest{Model: "m", Messages: msgs, Media: media})
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	type row struct {
		role, content string
		images        []string
	}
	var got []row
	for _, m := range w.Messages {
		got = append(got, row{m.Role, m.Content, m.Images})
	}
	want := []row{
		{"user", "bak", nil},
		{"assistant", "", nil},
		{"tool", "iki görsel", nil},
		{"tool", "silinmiş\n[görsel artık yok: gone.png 7x8]", nil},
		{"tool", "metin", nil},
		{"tool", "invalid_input: bozuk", nil},
		{"user", toolImagesIntro + "\n1. alfa.png 10x20\n2. beta.png 30x40]", []string{b64("alfa"), b64("beta")}},
		{"user", "araya giren", nil},
		{"assistant", "", nil},
		{"tool", "üçüncü", nil},
		{"user", toolImagesIntro + "\n1. gama.png 3x4]", []string{b64("gama")}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("messages\n got %+v\nwant %+v", got, want)
	}
	// Derived the same way on every request: byte-identical bodies.
	a, _ := json.Marshal(w)
	b, _ := json.Marshal(p.buildRequest(harness.ProviderRequest{Model: "m", Messages: append([]harness.Message(nil), msgs...), Media: media}))
	if string(a) != string(b) {
		t.Fatal("same conversation, different bodies")
	}
	// A run whose images all are gone adds no derived message.
	none := p.buildRequest(harness.ProviderRequest{Model: "m", Messages: msgs})
	if len(none.Messages) != len(msgs) {
		t.Fatalf("without a reader: %d messages, want %d", len(none.Messages), len(msgs))
	}
}

// req.Images (the CLI attachment path) still goes to the conversation's own
// last user message, never to a derived one.
func TestAttachmentImagesSkipTheDerivedMessage(t *testing.T) {
	media := mapMedia{}
	msgs := imageTurn(media)
	w := New().buildRequest(harness.ProviderRequest{Model: "m", Messages: msgs, Media: media, Images: []string{"ZWs="}})
	if len(w.Messages[0].Images) != 1 || w.Messages[0].Images[0] != "ZWs=" {
		t.Fatalf("attachment went elsewhere: %+v", w.Messages[0])
	}
	if last := w.Messages[len(w.Messages)-1]; len(last.Images) != 2 {
		t.Fatalf("derived message = %+v", last)
	}
}

// An old or hand-edited reference whose Name is a full path names only the
// file in the derived message; no directory reaches the request.
func TestDerivedMessageDropsDirectoryOfName(t *testing.T) {
	media := mapMedia{}
	ref := media.add("delta", 5, 6)
	ref.Name = `/home/kisi/gizli/proje/delta.png`
	win := media.add("eps", 1, 1)
	win.Name = `C:\Users\kisi\eps.png`
	msgs := []harness.Message{
		{Role: harness.RoleUser, Content: "bak"},
		{Role: harness.RoleAssistant, ToolCalls: []harness.ToolCall{{ID: "t1", Name: "ReadMediaFile", Input: json.RawMessage(`{}`)}}},
		{Role: harness.RoleTool, ToolCallID: "t1", ToolName: "ReadMediaFile", Content: "özet", Media: []harness.MediaRef{ref, win}},
	}
	w := New().buildRequest(harness.ProviderRequest{Model: "m", Messages: msgs, Media: media})
	body, _ := json.Marshal(w)
	for _, leak := range []string{"kisi", "gizli", "Users", "home"} {
		if strings.Contains(string(body), leak) {
			t.Fatalf("request carries %q: %s", leak, body)
		}
	}
	last := w.Messages[len(w.Messages)-1]
	if want := toolImagesIntro + "\n1. delta.png 5x6\n2. eps.png 1x1]"; last.Content != want {
		t.Fatalf("derived message = %q, want %q", last.Content, want)
	}
}
