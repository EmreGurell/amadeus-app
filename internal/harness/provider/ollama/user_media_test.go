package ollama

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

func messagesJSON(t *testing.T, w wireRequest) string {
	t.Helper()
	b, err := json.Marshal(w.Messages)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A user message's images go in its own images field; nothing is dropped:
// without a reader each is a placeholder line.
func TestUserMessageImagesOnTheWire(t *testing.T) {
	media := mapMedia{}
	msgs := userImageTurn(media)
	p := New()
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	got := messagesJSON(t, p.buildRequest(harness.ProviderRequest{Model: "m", Messages: msgs, Media: media}))
	want := `[{"role":"user","content":"bak şuna\n[görsel artık yok: gone.png 7x8]","images":["` + b64("alfa") + `"]},` +
		`{"role":"assistant","content":"gördüm"},` +
		`{"role":"user","content":"","images":["` + b64("beta") + `"]}]`
	if got != want {
		t.Fatalf("messages\n got %s\nwant %s", got, want)
	}

	got = messagesJSON(t, p.buildRequest(harness.ProviderRequest{Model: "m", Messages: msgs}))
	want = `[{"role":"user","content":"bak şuna\n[görsel artık yok: alfa.png 10x20]\n[görsel artık yok: gone.png 7x8]"},` +
		`{"role":"assistant","content":"gördüm"},` +
		`{"role":"user","content":"[görsel artık yok: beta.png 30x40]"}]`
	if got != want {
		t.Fatalf("without a reader\n got %s\nwant %s", got, want)
	}

	// The CLI path's req.Images join the last user message after its own.
	got = messagesJSON(t, p.buildRequest(harness.ProviderRequest{Model: "m", Messages: msgs, Media: media, Images: []string{"Y2xp"}}))
	if !strings.HasSuffix(got, `"images":["`+b64("beta")+`","Y2xp"]}]`) {
		t.Fatalf("with req.Images %s", got)
	}
}

// A user message without images is what it always was.
func TestUserMessageWithoutImagesKeepsItsBytes(t *testing.T) {
	p := New()
	plain := messagesJSON(t, p.buildRequest(harness.ProviderRequest{Model: "m", Messages: []harness.Message{{Role: harness.RoleUser, Content: "selam"}}}))
	empty := messagesJSON(t, p.buildRequest(harness.ProviderRequest{Model: "m", Media: mapMedia{}, Messages: []harness.Message{{Role: harness.RoleUser, Content: "selam", Media: []harness.MediaRef{}}}}))
	if plain != empty || plain != `[{"role":"user","content":"selam"}]` {
		t.Fatalf("plain %s\nempty %s", plain, empty)
	}
}
