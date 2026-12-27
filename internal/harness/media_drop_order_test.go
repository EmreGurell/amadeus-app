package harness

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"amadeus/internal/harness/tools"
)

// The drop order of the request budget (mediaDropCount): older images, a
// person's or a tool's, all go before one of the turn's own user message.

// legacyMediaDropCount is mediaDropCount before the turn's own message's
// images came last: the oldest first, in whole batches, else all.
func legacyMediaDropCount(messages []Message) int {
	var sizes []int
	for _, m := range messages {
		if m.IsError {
			continue
		}
		for _, r := range m.Media {
			sizes = append(sizes, base64Len(r.Bytes))
		}
	}
	suffix := make([]int, len(sizes)+1)
	for i := len(sizes) - 1; i >= 0; i-- {
		suffix[i] = suffix[i+1] + sizes[i]
	}
	for d := 0; d < len(sizes); d += mediaRequestDropBatch {
		if len(sizes)-d <= mediaRequestMaxImages && suffix[d] <= mediaRequestMaxBase64Bytes {
			return d
		}
	}
	return len(sizes)
}

// withPrompt is msgs followed by a user message carrying images of the given
// raw sizes, numbered from first.
func withPrompt(msgs []Message, first int, sizes ...int) []Message {
	var refs []MediaRef
	for i, n := range sizes {
		refs = append(refs, ref(first+i, n))
	}
	return append(append([]Message(nil), msgs...), Message{Role: RoleUser, Content: "yeni", Media: refs})
}

func repeated(count, n int) []int {
	out := make([]int, count)
	for i := range out {
		out[i] = n
	}
	return out
}

// Without images in the turn's own user message the count, and the request,
// are what they were: tool images (and a person's earlier ones) cut exactly
// as before.
func TestMediaDropWithoutPromptImagesIsUnchanged(t *testing.T) {
	l := newLoop(t, withUserImages{&scriptedProvider{}}, tools.NewRegistry(), WithMediaStore(newMemMedia()), WithImageInput(true))
	for _, each := range []int{1000, 400_000, 1_500_000, 3_000_000, 3_750_000} {
		for n := 0; n <= 70; n++ {
			for name, conv := range map[string][]Message{
				"tool":         imageConversation(n, each),
				"text prompt":  append(imageConversation(n, each), Message{Role: RoleUser, Content: "devam"}),
				"tool after":   append(userImageConversation(n, each), Message{Role: RoleUser, Content: "devam"}, Message{Role: RoleTool, Content: "özet", Media: []MediaRef{ref(99, each)}}),
				"midturn last": append(imageConversation(n, each), Message{Role: RoleUser, Content: "ek", MidTurn: true}),
			} {
				want := legacyMediaDropCount(conv)
				if got := mediaDropCount(conv); got != want {
					t.Fatalf("%s, %d images of %d: drop %d, before %d", name, n, each, got, want)
				}
				// The request: the first want images in conversation order.
				seen, kept := 0, 0
				for i, m := range l.requestMessages(conv) {
					kept += len(m.Media)
					for range conv[i].Media {
						if seen < want && len(m.Media) == len(conv[i].Media) {
							t.Fatalf("%s, %d images of %d: message %d kept an image under the cut", name, n, each, i)
						}
						seen++
					}
					if len(m.Media) > 0 && !reflect.DeepEqual(m.Media, conv[i].Media) {
						t.Fatalf("%s: message %d partly cut", name, i)
					}
				}
				if kept != seen-want {
					t.Fatalf("%s, %d images of %d: kept %d of %d, cut %d", name, n, each, kept, seen, want)
				}
			}
		}
	}
}

func TestMediaDropCountKeepsThePromptsImagesLast(t *testing.T) {
	for i, tc := range []struct {
		conv []Message
		want int
	}{
		// 25 older and 3 new: the batch of ten fits and stays in the older.
		{withPrompt(imageConversation(25, 1000), 100, 1000, 1000, 1000), 10},
		// 5 older and 16 new are 21: the batch of ten would take five of the
		// new; the five older alone are enough.
		{withPrompt(imageConversation(5, 1000), 100, repeated(16, 1000)...), 5},
		// 5 older of 2 MB base64 and two new of 4.5 MB: no batch fits; the
		// older go, the new stay.
		{withPrompt(imageConversation(5, 1_500_000), 100, 3_375_000, 3_375_000), 5},
		// Two new images of ~4.9 MB base64 after a tool's 3 MB: before, all
		// three went.
		{withPrompt(imageConversation(1, 2_250_000), 100, 3_700_000, 3_700_000), 1},
		// A new message over the bound alone (the gateway refuses one): the
		// older go, then its own oldest first.
		{withPrompt(imageConversation(2, 1000), 100, 3_700_000, 3_700_000, 3_700_000), 3},
	} {
		if got := mediaDropCount(tc.conv); got != tc.want {
			t.Errorf("case %d: drop %d, want %d", i, got, tc.want)
		}
	}
}

// A conversation full of images, then a message with its own: the request
// carries every image of the new message; the older are placeholders, a
// tool's after the prompt included, before any of the new one's goes.
func TestRequestKeepsTheNewMessagesImages(t *testing.T) {
	l := newLoop(t, withUserImages{&scriptedProvider{}}, tools.NewRegistry(), WithMediaStore(newMemMedia()), WithImageInput(true))
	history := userImageConversation(3, 1_500_000) // 3 x 2 MB base64
	conv := withPrompt(history, 100, 3_375_000, 3_375_000)
	// A tool result of this turn, after the prompt.
	conv = append(conv,
		Message{Role: RoleAssistant, ToolCalls: []ToolCall{toolCall("c", tools.ToolReadMediaFile, `{"path":"x"}`)}},
		Message{Role: RoleTool, ToolCallID: "c", ToolName: tools.ToolReadMediaFile, Content: "özet", Media: []MediaRef{ref(200, 1_500_000)}},
	)
	out := l.requestMessages(conv)
	if prompt := out[6]; prompt.Role != RoleUser || len(prompt.Media) != 2 || prompt.Content != "yeni" {
		t.Fatalf("the new message %+v", prompt)
	}
	for _, i := range []int{0, 2, 4, 8} {
		if len(out[i].Media) != 0 || !strings.Contains(out[i].Content, "[eski görsel bu istekten çıkarıldı") {
			t.Fatalf("message %d kept its image: %+v", i, out[i])
		}
	}
	if len(conv[8].Media) != 1 {
		t.Fatal("the saved conversation was modified")
	}

	// Through a Run: the history in Messages, the new images in PromptMedia.
	p := &scriptedProvider{}
	refs := []MediaRef{ref(100, 3_375_000), ref(101, 3_375_000)}
	if _, err := newLoop(t, withUserImages{p}, tools.NewRegistry(), WithMediaStore(newMemMedia()), WithImageInput(true)).
		Run(context.Background(), RunRequest{Prompt: "yeni", PromptMedia: refs, Messages: history}, nil); err != nil {
		t.Fatal(err)
	}
	req := p.request(0).Messages
	last := req[len(req)-1]
	if last.Role != RoleUser || !reflect.DeepEqual(last.Media, refs) {
		t.Fatalf("the new message in the request %+v", last)
	}
	for i, m := range req[:len(req)-1] {
		if len(m.Media) != 0 {
			t.Fatalf("older message %d kept its image", i)
		}
	}
}
