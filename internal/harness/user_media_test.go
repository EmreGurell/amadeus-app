package harness

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"amadeus/internal/harness/tools"
)

// Images a person attached to the prompt (RunRequest.PromptMedia, H3.6b).

// withUserImages is a fake provider with the image capabilities the four
// real adapters have.
type withUserImages struct{ Provider }

func (withUserImages) Describe() ProviderInfo {
	return ProviderInfo{Name: "fake-user-images", Capabilities: Capabilities{Tools: true, ToolResultImages: true, UserImages: true}}
}

// userImageConversation has n user messages, one image each, each answered.
func userImageConversation(n, bytesEach int) []Message {
	var msgs []Message
	for i := 0; i < n; i++ {
		msgs = append(msgs,
			Message{Role: RoleUser, Content: fmt.Sprintf("bak %d", i), Media: []MediaRef{ref(i, bytesEach)}},
			Message{Role: RoleAssistant, Content: "gördüm"},
		)
	}
	return msgs
}

// The prompt's images are the new user message's Media, the request carries
// them with the store as its reader, and the conversation does not share the
// caller's slice. An image alone, without text, is a user message too.
func TestPromptMediaIsTheUserMessagesMedia(t *testing.T) {
	store := newMemMedia()
	digest, _ := store.PutMedia([]byte("png-bytes"))
	refs := []MediaRef{{MIME: "image/png", SHA256: digest, Width: 3, Height: 4, Bytes: 9, Name: "ekran.png"}}
	p := &scriptedProvider{}
	l := newLoop(t, withUserImages{p}, tools.NewRegistry(), WithMediaStore(store), WithImageInput(true))
	res, err := l.Run(context.Background(), RunRequest{Prompt: "bu ne?", PromptMedia: refs, TurnID: "t1"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	user := res.Messages[0]
	if user.Role != RoleUser || user.Content != "bu ne?" || !reflect.DeepEqual(user.Media, refs) || user.TurnID != "t1" {
		t.Fatalf("user message %+v", user)
	}
	refs[0].Name = "değişti"
	if user.Media[0].Name != "ekran.png" {
		t.Fatal("the conversation shares the caller's slice")
	}
	req := p.request(0)
	if req.Media == nil || len(req.Messages) != 1 || len(req.Messages[0].Media) != 1 {
		t.Fatalf("request %+v", req.Messages)
	}

	only, err := newLoop(t, withUserImages{&scriptedProvider{}}, tools.NewRegistry(), WithMediaStore(store), WithImageInput(true)).
		Run(context.Background(), RunRequest{PromptMedia: res.Messages[0].Media}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if only.Messages[0].Role != RoleUser || only.Messages[0].Content != "" || len(only.Messages[0].Media) != 1 {
		t.Fatalf("image-only prompt %+v", only.Messages[0])
	}
}

// PromptImageSupport is Yes only with an adapter that sends a user message's
// images, a store, and a model known to see; unknown stays unknown.
func TestPromptImageSupport(t *testing.T) {
	p := &scriptedProvider{}
	for name, tc := range map[string]struct {
		prov Provider
		opts []Option
		want ImageInputSupport
	}{
		"sees":             {withUserImages{p}, []Option{WithMediaStore(newMemMedia()), WithImageInput(true)}, ImageInputYes},
		"does not see":     {withUserImages{p}, []Option{WithMediaStore(newMemMedia()), WithImageInput(false)}, ImageInputNo},
		"unknown":          {withUserImages{p}, []Option{WithMediaStore(newMemMedia())}, ImageInputUnknown},
		"no store":         {withUserImages{p}, []Option{WithImageInput(true)}, ImageInputNo},
		"tool images only": {withImages{p}, []Option{WithMediaStore(newMemMedia()), WithImageInput(true)}, ImageInputNo},
		"no capabilities":  {p, []Option{WithMediaStore(newMemMedia()), WithImageInput(true)}, ImageInputNo},
	} {
		if got := newLoop(t, tc.prov, tools.NewRegistry(), tc.opts...).PromptImageSupport(); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

// User message images count against the request budget like any other:
// over 20, the oldest go in a batch of ten, as placeholders on their own
// (never pruned) user messages; the saved conversation is unchanged.
func TestOldUserImagesLeaveTheRequestInBatches(t *testing.T) {
	saved := userImageConversation(25, 1000)
	l := newLoop(t, withUserImages{&scriptedProvider{}}, tools.NewRegistry(), WithMediaStore(newMemMedia()), WithImageInput(true))
	out := l.requestMessages(saved)
	kept, cut := 0, 0
	for _, m := range out {
		kept += len(m.Media)
		if strings.Contains(m.Content, "[eski görsel bu istekten çıkarıldı") {
			cut++
		}
	}
	if kept != 15 || cut != 10 {
		t.Fatalf("kept %d, cut %d", kept, cut)
	}
	if out[0].Content != "bak 0\n[eski görsel bu istekten çıkarıldı (istek başına görsel sınırı): p0.png 100x50]" || len(out[20].Media) != 1 {
		t.Fatalf("not the oldest cut: %q, %+v", out[0].Content, out[20])
	}
	if len(saved[0].Media) != 1 {
		t.Fatal("the saved conversation was modified")
	}
	// Pruning keeps user messages whole, images included.
	pruned, _ := pruneToolResults(saved, 0, 0, mediaCostFor(""))
	if !reflect.DeepEqual(pruned, saved) {
		t.Fatal("pruning touched a user message")
	}
}

// A chat whose model changes to one that does not see (or is not known to)
// keeps going: the user's images become placeholder lines, the turn runs.
func TestUserImagesForAModelThatDoesNotSee(t *testing.T) {
	saved := userImageConversation(1, 100)
	for support, want := range map[*bool]string{
		boolPtr(false): "bak 0\n[görsel bu modele verilmedi, model görsel girdiyi desteklemiyor: p0.png 100x50]",
		nil:            "bak 0\n[görsel bu modele verilmedi, modelin görsel desteği bilinmiyor: p0.png 100x50]",
	} {
		opts := []Option{WithMediaStore(newMemMedia())}
		if support != nil {
			opts = append(opts, WithImageInput(*support))
		}
		p := &scriptedProvider{}
		if _, err := newLoop(t, withUserImages{p}, tools.NewRegistry(), opts...).
			Run(context.Background(), RunRequest{Prompt: "devam", Messages: saved}, nil); err != nil {
			t.Fatal(err)
		}
		req := p.request(0)
		if got := req.Messages[0]; got.Content != want || len(got.Media) != 0 {
			t.Fatalf("request user message %+v", got)
		}
	}
}

// The estimate, the summary's text-only view and a branch treat a user
// message's images as they treat a tool result's.
func TestUserImagesAreEstimatedSummarizedAndForked(t *testing.T) {
	msgs := userImageConversation(1, 10)
	mc := mediaCostFor("claude-sonnet-5-5")
	text := msgs[0]
	text.Media = nil
	if got := estimateMessage(msgs[0], mc) - estimateMessage(text, mc); got != mc.tokens(msgs[0].Media[0]) {
		t.Fatalf("image tokens %d", got)
	}
	if got := textOnlyMedia(msgs)[0]; got.Content != "bak 0\n[görsel: p0.png 100x50]" || got.Media != nil {
		t.Fatalf("text only %+v", got)
	}
	out, err := ForkMessages(msgs, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(out[0].Media, msgs[0].Media) {
		t.Fatal("branch lost the user's images")
	}
	out[0].Media[0].Name = "değişti"
	if msgs[0].Media[0].Name != "p0.png" {
		t.Fatal("branch shares the user's reference slice")
	}
	data, err := MarshalMessages(msgs)
	if err != nil {
		t.Fatal(err)
	}
	back, err := UnmarshalMessages(data)
	if err != nil || !reflect.DeepEqual(back[0].Media, msgs[0].Media) {
		t.Fatalf("saved form %s: %v", data, err)
	}
}

func boolPtr(v bool) *bool { return &v }
