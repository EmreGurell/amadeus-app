package openaicompat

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
		harness.Message{Role: harness.RoleUser, Content: "araya giren", MidTurn: true},
		harness.Message{Role: harness.RoleAssistant, ToolCalls: []harness.ToolCall{{ID: "t5", Name: "ReadMediaFile", Input: json.RawMessage(`{}`)}}},
		harness.Message{Role: harness.RoleTool, ToolCallID: "t5", ToolName: "ReadMediaFile", Content: "üçüncü", Media: []harness.MediaRef{media.add("gama", 3, 4)}},
	)
	p := New(named(t, "openrouter"), "")
	w := p.buildRequest(harness.ProviderRequest{Model: "m", Messages: msgs, Media: media}, p.dialect)
	type row struct {
		role, text string
		images     []string
	}
	var got []row
	for _, m := range w.Messages {
		r := row{role: m.Role}
		switch c := m.Content.(type) {
		case string:
			r.text = c
		case []wirePart:
			r.text = c[0].Text
			for _, part := range c[1:] {
				if part.Type != "image_url" || part.Text != "" {
					t.Fatalf("part %+v", part)
				}
				r.images = append(r.images, part.ImageURL.URL)
			}
		}
		got = append(got, r)
	}
	url := func(s string) string { return "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte(s)) }
	want := []row{
		{"user", "bak", nil},
		{"assistant", "", nil},
		{"tool", "iki görsel", nil},
		{"tool", "silinmiş\n[görsel artık yok: gone.png 7x8]", nil},
		{"tool", "metin", nil},
		{"tool", "invalid_input: bozuk", nil},
		{"user", toolImagesIntro + "\n1. alfa.png 10x20\n2. beta.png 30x40]", []string{url("alfa"), url("beta")}},
		{"user", "araya giren", nil},
		{"assistant", "", nil},
		{"tool", "üçüncü", nil},
		{"user", toolImagesIntro + "\n1. gama.png 3x4]", []string{url("gama")}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("messages\n got %+v\nwant %+v", got, want)
	}
	a, _ := json.Marshal(w)
	b, _ := json.Marshal(p.buildRequest(harness.ProviderRequest{Model: "m", Messages: append([]harness.Message(nil), msgs...), Media: media}, p.dialect))
	if string(a) != string(b) {
		t.Fatal("same conversation, different bodies")
	}
	none := p.buildRequest(harness.ProviderRequest{Model: "m", Messages: msgs}, p.dialect)
	if len(none.Messages) != len(msgs) {
		t.Fatalf("without a reader: %d messages, want %d", len(none.Messages), len(msgs))
	}
}

// A reference whose Name is a full path names only the file.
func TestDerivedMessageDropsDirectoryOfName(t *testing.T) {
	media := mapMedia{}
	ref := media.add("delta", 5, 6)
	ref.Name = `/home/kisi/gizli/delta.png`
	p := New(named(t, "openrouter"), "")
	body, _ := json.Marshal(p.buildRequest(harness.ProviderRequest{Model: "m", Media: media, Messages: []harness.Message{
		{Role: harness.RoleAssistant, ToolCalls: []harness.ToolCall{{ID: "t1", Name: "ReadMediaFile", Input: json.RawMessage(`{}`)}}},
		{Role: harness.RoleTool, ToolCallID: "t1", Content: "özet", Media: []harness.MediaRef{ref}},
	}}, p.dialect))
	if strings.Contains(string(body), "kisi") || !strings.Contains(string(body), "delta.png 5x6") {
		t.Fatalf("request: %s", body)
	}
}
