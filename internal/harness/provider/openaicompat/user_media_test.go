package openaicompat

import (
	"encoding/base64"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"amadeus/internal/harness"
)

// userImageTurn is a conversation whose user messages carry images a person
// attached (H3.6b): one with text, an image and an image the store no
// longer has; one with an image and no text.
func userImageTurn(media mapMedia) []harness.Message {
	gone := harness.MediaRef{MIME: "image/png", SHA256: strings.Repeat("0", 64), Width: 7, Height: 8, Name: "gone.png"}
	return []harness.Message{
		{Role: harness.RoleUser, Content: "bak şuna", Media: []harness.MediaRef{media.add("alfa", 10, 20), gone}},
		{Role: harness.RoleAssistant, Content: "gördüm"},
		{Role: harness.RoleUser, Media: []harness.MediaRef{media.add("beta", 30, 40)}},
	}
}

// A user message with images is the parts array: its text (placeholders for
// what the store lacks), then one image_url data URI per image. Nothing is
// dropped: without a reader every image is a placeholder line.
func TestUserMessageImagesAreParts(t *testing.T) {
	media := mapMedia{}
	msgs := userImageTurn(media)
	p := New(named(t, "openrouter"), "")
	w := p.buildRequest(harness.ProviderRequest{Model: "m", Messages: msgs, Media: media}, p.dialect)
	url := func(s string) string { return "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte(s)) }
	want := []wireMessage{
		{Role: "user", Content: []wirePart{
			{Type: "text", Text: "bak şuna\n[görsel artık yok: gone.png 7x8]"},
			{Type: "image_url", ImageURL: &wireImageURL{URL: url("alfa")}},
		}},
		{Role: "assistant", Content: "gördüm"},
		{Role: "user", Content: []wirePart{{Type: "image_url", ImageURL: &wireImageURL{URL: url("beta")}}}},
	}
	if !reflect.DeepEqual(w.Messages, want) {
		got, _ := json.Marshal(w.Messages)
		t.Fatalf("messages %s", got)
	}

	none := p.buildRequest(harness.ProviderRequest{Model: "m", Messages: msgs}, p.dialect)
	wantNone := []wireMessage{
		{Role: "user", Content: "bak şuna\n[görsel artık yok: alfa.png 10x20]\n[görsel artık yok: gone.png 7x8]"},
		{Role: "assistant", Content: "gördüm"},
		{Role: "user", Content: "[görsel artık yok: beta.png 30x40]"},
	}
	if !reflect.DeepEqual(none.Messages, wantNone) {
		got, _ := json.Marshal(none.Messages)
		t.Fatalf("without a reader %s", got)
	}
}

// A user message without images is the string it always was, whether its
// Media is nil or empty.
func TestUserMessageWithoutImagesKeepsItsBytes(t *testing.T) {
	p := New(named(t, "openrouter"), "")
	plain, _ := json.Marshal(p.buildRequest(harness.ProviderRequest{Model: "m", Messages: []harness.Message{{Role: harness.RoleUser, Content: "selam"}}}, p.dialect))
	empty, _ := json.Marshal(p.buildRequest(harness.ProviderRequest{Model: "m", Media: mapMedia{}, Messages: []harness.Message{{Role: harness.RoleUser, Content: "selam", Media: []harness.MediaRef{}}}}, p.dialect))
	if string(plain) != string(empty) || !strings.Contains(string(plain), `"messages":[{"role":"user","content":"selam"}]`) {
		t.Fatalf("plain %s\nempty %s", plain, empty)
	}
}
