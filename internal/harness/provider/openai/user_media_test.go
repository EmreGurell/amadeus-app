package openai

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"amadeus/internal/harness"
)

// userImageTurn: user messages with images a person attached (H3.6b), one
// with text, an image and one the store no longer has, one with an image
// only.
func userImageTurn(media mapMedia) []harness.Message {
	gone := harness.MediaRef{MIME: "image/png", SHA256: strings.Repeat("0", 64), Width: 7, Height: 8, Name: "gone.png"}
	return []harness.Message{
		{Role: harness.RoleUser, Content: "bak şuna", Media: []harness.MediaRef{media.add("alfa", 10, 20), gone}},
		{Role: harness.RoleAssistant, Content: "gördüm"},
		{Role: harness.RoleUser, Media: []harness.MediaRef{media.add("beta", 30, 40)}},
	}
}

func inputJSON(t *testing.T, w wireRequest) string {
	t.Helper()
	b, err := json.Marshal(w.Input)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A user message's images are input_image parts after its input_text (no
// empty text part); nothing is dropped: without a reader each is a
// placeholder.
func TestUserMessageImagesOnTheWire(t *testing.T) {
	media := mapMedia{}
	msgs := userImageTurn(media)
	p := New(Credential{AccessToken: "tok"})
	url := func(s string) string { return "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte(s)) }
	got := inputJSON(t, p.buildRequest(harness.ProviderRequest{Model: "m", Messages: msgs, Media: media}))
	want := `[{"role":"user","content":[{"type":"input_text","text":"bak şuna\n[görsel artık yok: gone.png 7x8]"},` +
		`{"type":"input_image","image_url":"` + url("alfa") + `"}]},` +
		`{"role":"assistant","content":[{"type":"output_text","text":"gördüm"}]},` +
		`{"role":"user","content":[{"type":"input_image","image_url":"` + url("beta") + `"}]}]`
	if got != want {
		t.Fatalf("input\n got %s\nwant %s", got, want)
	}

	got = inputJSON(t, p.buildRequest(harness.ProviderRequest{Model: "m", Messages: msgs}))
	want = `[{"role":"user","content":[{"type":"input_text","text":"bak şuna\n[görsel artık yok: alfa.png 10x20]\n[görsel artık yok: gone.png 7x8]"}]},` +
		`{"role":"assistant","content":[{"type":"output_text","text":"gördüm"}]},` +
		`{"role":"user","content":[{"type":"input_text","text":"[görsel artık yok: beta.png 30x40]"}]}]`
	if got != want {
		t.Fatalf("without a reader\n got %s\nwant %s", got, want)
	}
}

// A user message without images is the input_text part it always was, the
// text field present even when empty.
func TestUserMessageWithoutImagesKeepsItsBytes(t *testing.T) {
	p := New(Credential{AccessToken: "tok"})
	for content, want := range map[string]string{
		"selam": `[{"role":"user","content":[{"type":"input_text","text":"selam"}]}]`,
		"":      `[{"role":"user","content":[{"type":"input_text","text":""}]}]`,
	} {
		plain := inputJSON(t, p.buildRequest(harness.ProviderRequest{Model: "m", Messages: []harness.Message{{Role: harness.RoleUser, Content: content}}}))
		empty := inputJSON(t, p.buildRequest(harness.ProviderRequest{Model: "m", Media: mapMedia{}, Messages: []harness.Message{{Role: harness.RoleUser, Content: content, Media: []harness.MediaRef{}}}}))
		if plain != want || empty != want {
			t.Fatalf("%q: plain %s\nempty %s", content, plain, empty)
		}
	}
}
