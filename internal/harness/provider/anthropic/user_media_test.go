package anthropic

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"amadeus/internal/harness"
	"amadeus/internal/redact"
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

// A user message's images are image blocks after its text block (no empty
// text block); nothing is dropped: without a reader each is a placeholder.
func TestUserMessageImagesOnTheWire(t *testing.T) {
	media := mapMedia{}
	msgs := userImageTurn(media)
	p := New(Credential{Secret: "s"}, WithPromptCache(false))
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	got := messagesJSON(t, p.buildRequest(harness.ProviderRequest{Model: "m", Messages: msgs, Media: media}))
	want := `[{"role":"user","content":[{"type":"text","text":"bak şuna\n[görsel artık yok: gone.png 7x8]"},` +
		`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + b64("alfa") + `"}}]},` +
		`{"role":"assistant","content":[{"type":"text","text":"gördüm"}]},` +
		`{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + b64("beta") + `"}}]}]`
	if got != want {
		t.Fatalf("messages\n got %s\nwant %s", got, want)
	}

	got = messagesJSON(t, p.buildRequest(harness.ProviderRequest{Model: "m", Messages: msgs}))
	want = `[{"role":"user","content":[{"type":"text","text":"bak şuna\n[görsel artık yok: alfa.png 10x20]\n[görsel artık yok: gone.png 7x8]"}]},` +
		`{"role":"assistant","content":[{"type":"text","text":"gördüm"}]},` +
		`{"role":"user","content":[{"type":"text","text":"[görsel artık yok: beta.png 30x40]"}]}]`
	if got != want {
		t.Fatalf("without a reader\n got %s\nwant %s", got, want)
	}

	// The cache marker lands on the image block that ends the request.
	cached := messagesJSON(t, New(Credential{Secret: "s"}).buildRequest(harness.ProviderRequest{Model: "m", Messages: msgs, Media: media}))
	if !strings.HasSuffix(cached, `"data":"`+b64("beta")+`"},"cache_control":{"type":"ephemeral"}}]}]`) {
		t.Fatalf("cache marker %s", cached)
	}
}

// A user message without images is the text block it always was.
func TestUserMessageWithoutImagesKeepsItsBytes(t *testing.T) {
	p := New(Credential{Secret: "s"})
	plain := messagesJSON(t, p.buildRequest(harness.ProviderRequest{Model: "m", Messages: []harness.Message{{Role: harness.RoleUser, Content: "selam"}}}))
	empty := messagesJSON(t, p.buildRequest(harness.ProviderRequest{Model: "m", Media: mapMedia{}, Messages: []harness.Message{{Role: harness.RoleUser, Content: "selam", Media: []harness.MediaRef{}}}}))
	if plain != empty || plain != `[{"role":"user","content":[{"type":"text","text":"selam","cache_control":{"type":"ephemeral"}}]}]` {
		t.Fatalf("plain %s\nempty %s", plain, empty)
	}
}

// A refusal quoting the request's source.data back, a tiny image's few dozen
// characters of raw base64, does not carry them into the error.
func TestHTTPErrorEchoingATinyImageKeepsItOut(t *testing.T) {
	const raw = "GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff!\xf9\x04\x01\x00\x00\x00\x00,\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x01D\x00;"
	b64 := base64.StdEncoding.EncodeToString([]byte(raw))
	var sent string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Content []struct {
					Source json.RawMessage `json:"source"`
				} `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err == nil && len(body.Messages) == 1 && len(body.Messages[0].Content) == 1 {
			sent = string(body.Messages[0].Content[0].Source)
		}
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, `{"error":{"message":"invalid image","source":%s}}`, sent)
	}))
	defer server.Close()

	media := mapMedia{}
	p := New(Credential{Secret: "s"}, WithBaseURL(server.URL))
	_, err := p.Complete(context.Background(), harness.ProviderRequest{
		Model: "m", Media: media,
		Messages: []harness.Message{{Role: harness.RoleUser, Media: []harness.MediaRef{media.add(raw, 1, 1)}}},
	}, func(harness.ProviderEvent) {})
	if !strings.Contains(sent, `"data":"`+b64+`"`) {
		t.Fatalf("the server got the source %q", sent)
	}
	if err == nil || !strings.Contains(err.Error(), redact.MediaMark) {
		t.Fatalf("error %v", err)
	}
	for i := 0; i+16 <= len(b64); i++ {
		if strings.Contains(err.Error(), b64[i:i+16]) {
			t.Fatalf("the error carries the image's base64: %v", err)
		}
	}
}
