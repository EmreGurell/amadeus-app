package httpapi

import (
	"encoding/base64"
	"net/http"
	"strings"
	"testing"
)

// A message whose images do not fit one request together (H3.6b): refused
// before the turn runs, not sent with its images silently left out. The
// bounds are the loop's; the test lowers them to the size of small images.
func TestNativeChatImagesOverTheRequestBudget(t *testing.T) {
	origImages, origBytes := nativeImageRequestMaxImages, nativeImageRequestMaxBase64Bytes
	t.Cleanup(func() {
		nativeImageRequestMaxImages, nativeImageRequestMaxBase64Bytes = origImages, origBytes
		nativeImageBufferHook = nil
	})
	f := newImageChat(t, imageModels)
	cli, sessionID := f.firstTurn(t)
	recordBefore := recordFile(t, f.nativeChatFixture, cli)
	pics := [][]byte{noisyPNG(t, 21, 30, 30), noisyPNG(t, 22, 30, 30), noisyPNG(t, 23, 30, 30)}
	var ids []string
	encoded := 0
	for i, pic := range pics {
		ids = append(ids, f.uploadAttachment(t, []string{"a.png", "b.png", "c.png"}[i], "image/png", string(pic), "").ID)
		// A small PNG goes as it is (TestNativeChatImageReachesTheModelInTheUserMessage).
		encoded += base64.StdEncoding.EncodedLen(len(pic))
	}
	two := base64.StdEncoding.EncodedLen(len(pics[0])) + base64.StdEncoding.EncodedLen(len(pics[1]))
	var prepared int
	nativeImageBufferHook = func(delta int) {
		if delta > 0 {
			prepared++
		}
	}

	before := f.trace(t)
	requests := f.llm.count()
	for name, tc := range map[string]struct {
		ids      []string
		bound    int
		prepared int
	}{
		// Two images one byte over: both prepared, then refused.
		"two": {ids[:2], two - 1, 2},
		// Three, the first two already over: the third is not prepared.
		"three": {ids, two - 1, 2},
		// Three, over only with the third.
		"three, last": {ids, encoded - 1, 3},
	} {
		for _, resumed := range []bool{false, true} {
			nativeImageRequestMaxBase64Bytes, prepared = tc.bound, 0
			extra := map[string]any{"prompt": "bak", "attachments": tc.ids, "model": "vendor/goren"}
			if resumed {
				extra["cli_session_id"] = cli
			} else {
				extra["workdir"] = nil
			}
			rec := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(extra))
			body := rec.Body.String()
			if rec.Code != http.StatusBadRequest || !strings.Contains(body, "Görseller birlikte çok büyük") || !strings.Contains(body, "daha az ya da daha küçük görsel") {
				t.Errorf("%s (resumed %v): %d %s", name, resumed, rec.Code, body)
			}
			if strings.Contains(body, f.attachments.Dir()) || strings.Contains(body, ".png") {
				t.Errorf("%s: the answer names a file: %s", name, body)
			}
			for _, pic := range pics {
				assertNoBytes(t, name+" answer", body, pic)
			}
			if prepared != tc.prepared {
				t.Errorf("%s (resumed %v): %d images prepared, want %d", name, resumed, prepared, tc.prepared)
			}
		}
	}
	if got := f.trace(t); got != before {
		t.Fatalf("refused turns left a trace: %+v, before %+v", got, before)
	}
	if got := recordFile(t, f.nativeChatFixture, cli); got != recordBefore {
		t.Fatalf("record %s, before %s", got, recordBefore)
	}
	if saved := f.conversation(t, sessionID); len(saved) != 2 {
		t.Fatalf("conversation %+v", saved)
	}
	if f.llm.count() != requests {
		t.Fatalf("a refused turn reached the provider: %d requests, before %d", f.llm.count(), requests)
	}
	for _, id := range ids {
		if f.attachmentSent(t, id) {
			t.Fatal("a refused turn marked a file sent")
		}
	}
	if !f.deps.startSession(sessionID) {
		t.Fatal("a refused turn left the session running")
	}
	f.deps.finishSession(sessionID)

	// The count bound: three images over a bound of two.
	nativeImageRequestMaxBase64Bytes, nativeImageRequestMaxImages, prepared = encoded, 2, 0
	rec := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(map[string]any{"attachments": ids, "model": "vendor/goren"}))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "en çok 2 görsel") || prepared != 0 {
		t.Fatalf("count bound: %d %s, %d prepared", rec.Code, rec.Body.String(), prepared)
	}
	nativeImageRequestMaxImages = origImages

	// Exactly at the bound: the turn runs and the provider gets every image.
	f.llm.queue(sseText("üçünü de gördüm"))
	s := f.start(t, map[string]any{"cli_session_id": cli, "prompt": "bak", "attachments": ids, "model": "vendor/goren"})
	s.expect(t, "session")
	if rest := s.rest(t); len(eventsOfTypeTurn(rest, "done")) != 1 {
		t.Fatalf("turn %s", turnEventTypes(rest))
	}
	users := providerUsers(t, f.llm.request(t, f.llm.count()-1))
	last := users[len(users)-1]
	if len(last.images) != 3 {
		t.Fatalf("the provider got %d of 3 images", len(last.images))
	}
	for i, pic := range pics {
		if last.images[i] != dataURI("image/png", pic) {
			t.Fatalf("image %d differs", i+1)
		}
	}
	for _, id := range ids {
		if !f.attachmentSent(t, id) {
			t.Fatal("the turn's images are not marked sent")
		}
	}
}
