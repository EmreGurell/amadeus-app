package openai

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"amadeus/internal/harness"
)

// H2.9a-2: a tool result's images travel in its function_call_output.output.
func TestToolResultImagesOnTheWire(t *testing.T) {
	media := mapMedia{}
	msgs := imageTurn(media)
	p := New(Credential{AccessToken: "tok"})
	body, err := json.Marshal(p.buildRequest(harness.ProviderRequest{Model: "m", Messages: msgs, Media: media}))
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Input []json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatal(err)
	}
	// user, 4 function_call, 4 function_call_output.
	if len(wire.Input) != 9 {
		t.Fatalf("input = %s", body)
	}
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	for i, want := range []string{
		`{"type":"function_call_output","call_id":"t1","output":[{"type":"input_text","text":"iki görsel"},` +
			`{"type":"input_image","image_url":"data:image/png;base64,` + b64("alfa") + `"},` +
			`{"type":"input_image","image_url":"data:image/png;base64,` + b64("beta") + `"}]}`,
		`{"type":"function_call_output","call_id":"t2","output":"silinmiş\n[görsel artık yok: gone.png 7x8]"}`,
		`{"type":"function_call_output","call_id":"t3","output":"metin"}`,
		`{"type":"function_call_output","call_id":"t4","output":"invalid_input: bozuk"}`,
	} {
		if got := string(wire.Input[5+i]); got != want {
			t.Errorf("output %d\n got %s\nwant %s", i, got, want)
		}
	}
	// Deterministic, and without a reader every image is a placeholder.
	again, _ := json.Marshal(p.buildRequest(harness.ProviderRequest{Model: "m", Messages: msgs, Media: media}))
	if string(again) != string(body) {
		t.Fatal("same conversation, different bodies")
	}
	none, _ := json.Marshal(p.buildRequest(harness.ProviderRequest{Model: "m", Messages: msgs}))
	if strings.Contains(string(none), "input_image") || !strings.Contains(string(none), `"iki görsel\n[görsel artık yok: alfa.png 10x20]\n[görsel artık yok: beta.png 30x40]"`) {
		t.Fatalf("no reader: %s", none)
	}
}
