package httpapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amadeus/internal/harness/tools"
)

// Memory of a native turn's images (H3.6b review M1): each image is read
// only inside one of the process-wide image slots (tools.ImageSlot, shared
// with ReadMediaFile), a request waits for one a bounded time holding
// nothing read, and the slot comes back however the preparation ends.

// takeImageSlots holds every image slot until the returned release runs
// (or the test ends).
func takeImageSlots(t *testing.T) (release func()) {
	t.Helper()
	slots := make([]*tools.ImageSlot, 0, tools.ImageSlots)
	for range tools.ImageSlots {
		slot, err := tools.AcquireImageSlot(context.Background(), time.Second)
		if err != nil {
			t.Fatalf("a slot is already taken: %v", err)
		}
		slots = append(slots, slot)
	}
	release = func() {
		for _, slot := range slots {
			slot.Release()
		}
	}
	t.Cleanup(release)
	return release
}

// assertImageSlotsFree fails unless every image slot can be taken at once.
func assertImageSlotsFree(t *testing.T) {
	t.Helper()
	takeImageSlots(t)()
}

// watchImageBuffers installs nativeImageBufferHook: reads counts the images
// read into memory, and peak the most held at once. extra, when set, runs on
// each read, inside the slot.
func watchImageBuffers(t *testing.T, extra func()) (reads, peak *atomic.Int32) {
	t.Helper()
	reads, peak = new(atomic.Int32), new(atomic.Int32)
	var held atomic.Int32
	nativeImageBufferHook = func(delta int) {
		now := held.Add(int32(delta))
		if delta > 0 {
			reads.Add(1)
			for {
				p := peak.Load()
				if now <= p || peak.CompareAndSwap(p, now) {
					break
				}
			}
			if extra != nil {
				extra()
			}
		}
	}
	t.Cleanup(func() { nativeImageBufferHook = nil })
	return reads, peak
}

func setImageSlotWait(t *testing.T, wait time.Duration) {
	t.Helper()
	old := nativeImageSlotWait
	nativeImageSlotWait = wait
	t.Cleanup(func() { nativeImageSlotWait = old })
}

// With every slot busy, a turn with an image waits out its bound without
// reading the file, then is refused with a 503 the client may retry: worded,
// Retry-After set, nothing left behind, the file not marked sent. The same
// message goes through once a slot is free.
func TestNativeChatImagesBusyRefusedBeforeReading(t *testing.T) {
	f := newImageChat(t, imageModels)
	pic := noisyPNG(t, 21, 24, 24)
	img := f.uploadAttachment(t, "kalabalik.png", "image/png", string(pic), "")
	reads, _ := watchImageBuffers(t, nil)
	setImageSlotWait(t, 30*time.Millisecond)
	release := takeImageSlots(t)

	before := f.trace(t)
	media, _ := os.ReadDir(f.media.Dir())
	rec := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(map[string]any{"attachments": []string{img.ID}, "model": "vendor/goren"}))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "yeniden gönderin") {
		t.Fatalf("busy: %d %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Fatal("no Retry-After on the busy refusal")
	}
	if n := reads.Load(); n != 0 {
		t.Fatalf("%d images read while every slot was busy", n)
	}
	if got := f.trace(t); got != before {
		t.Fatalf("a busy refusal left a trace: %+v, before %+v", got, before)
	}
	if after, _ := os.ReadDir(f.media.Dir()); len(after) != len(media) {
		t.Fatalf("media store %d entries, before %d", len(after), len(media))
	}
	if f.attachmentSent(t, img.ID) {
		t.Fatal("a busy refusal marked the file sent")
	}

	release()
	f.llm.queue(sseText("gördüm"))
	s := f.start(t, map[string]any{"attachments": []string{img.ID}, "model": "vendor/goren"})
	s.expect(t, "session")
	if rest := s.rest(t); len(eventsOfTypeTurn(rest, "done")) != 1 {
		t.Fatalf("retry: %s", turnEventTypes(rest))
	}
	if n := reads.Load(); n != 1 {
		t.Fatalf("retry read %d images, want 1", n)
	}
	assertImageSlotsFree(t)
}

// A request that goes away while it waits for a slot stops waiting at once,
// reading nothing; one that goes away while its image is being prepared
// stops too, and gives its slot back.
func TestNativeChatImagePreparationEndsWithTheRequest(t *testing.T) {
	f := newImageChat(t, imageModels)
	pic := noisyPNG(t, 22, 24, 24)
	img := f.uploadAttachment(t, "iptal.png", "image/png", string(pic), "")
	setImageSlotWait(t, time.Hour)
	body := f.body(map[string]any{"attachments": []string{img.ID}, "model": "vendor/goren"})
	serve := func(ctx context.Context) <-chan *httptest.ResponseRecorder {
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			r := httptest.NewRequest(http.MethodPost, "/v1/chat/stream", strings.NewReader(body)).WithContext(ctx)
			w := httptest.NewRecorder()
			f.handler.ServeHTTP(w, r)
			done <- w
		}()
		return done
	}
	wait := func(done <-chan *httptest.ResponseRecorder, what string) *httptest.ResponseRecorder {
		select {
		case rec := <-done:
			return rec
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: the request did not end with its context", what)
			return nil
		}
	}
	before := f.trace(t)

	// Waiting: every slot busy, an hour's wait, the client gone.
	var gone func()
	reads, _ := watchImageBuffers(t, func() { gone() })
	release := takeImageSlots(t)
	ctx, cancel := context.WithCancel(context.Background())
	gone = cancel
	done := serve(ctx)
	time.Sleep(20 * time.Millisecond)
	cancel()
	if rec := wait(done, "waiting"); rec.Code == http.StatusOK {
		t.Fatalf("waiting: %d %s", rec.Code, rec.Body.String())
	}
	if n := reads.Load(); n != 0 {
		t.Fatalf("waiting: %d images read", n)
	}
	release()

	// Preparing: the client goes away right after the file is read (the
	// hook runs inside the slot); preparing sees it and stops.
	ctx, cancel = context.WithCancel(context.Background())
	gone = cancel
	if rec := wait(serve(ctx), "preparing"); rec.Code == http.StatusOK {
		t.Fatalf("preparing: %d %s", rec.Code, rec.Body.String())
	}
	if n := reads.Load(); n != 1 {
		t.Fatalf("preparing: %d images read, want 1", n)
	}
	assertImageSlotsFree(t)
	if got := f.trace(t); got != before {
		t.Fatalf("an abandoned request left a trace: %+v, before %+v", got, before)
	}
	if f.attachmentSent(t, img.ID) {
		t.Fatal("an abandoned request marked the file sent")
	}
}

// A panic while an image is prepared fails the request, not the gateway,
// and gives the slot back; the next turn runs.
func TestNativeChatImagePanicGivesTheSlotBack(t *testing.T) {
	f := newImageChat(t, imageModels)
	pic := noisyPNG(t, 23, 24, 24)
	img := f.uploadAttachment(t, "panik.png", "image/png", string(pic), "")
	var panicking atomic.Bool
	panicking.Store(true)
	watchImageBuffers(t, func() {
		if panicking.Load() {
			panic("hazırlamada hata")
		}
	})
	before := f.trace(t)
	rec := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(map[string]any{"attachments": []string{img.ID}, "model": "vendor/goren"}))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Görsel eki okunamadı") {
		t.Fatalf("panic: %d %s", rec.Code, rec.Body.String())
	}
	assertImageSlotsFree(t)
	if got := f.trace(t); got != before {
		t.Fatalf("a panicked preparation left a trace: %+v, before %+v", got, before)
	}

	panicking.Store(false)
	f.llm.queue(sseText("tamam"))
	s := f.start(t, map[string]any{"attachments": []string{img.ID}, "model": "vendor/goren"})
	s.expect(t, "session")
	if rest := s.rest(t); len(eventsOfTypeTurn(rest, "done")) != 1 {
		t.Fatalf("after the panic: %s", turnEventTypes(rest))
	}
}

// Many turns with several images each, at once: never more raw images in
// memory than there are slots (a message's images are prepared one after the
// other, and only inside a slot), and every turn still runs.
func TestNativeChatConcurrentImagesStayWithinTheSlots(t *testing.T) {
	f := newImageChat(t, imageModels)
	const turns, perTurn = 12, 3
	ids := make([]string, 0, perTurn)
	for i := range perTurn {
		ids = append(ids, f.uploadAttachment(t, "eszamanli.png", "image/png", string(noisyPNG(t, int64(30+i), 32, 32)), "").ID)
	}
	setImageSlotWait(t, time.Minute)
	reads, peak := watchImageBuffers(t, func() { time.Sleep(2 * time.Millisecond) })
	for range turns {
		f.llm.queue(sseText("gördüm"))
	}

	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []string
	)
	for range turns {
		wg.Add(1)
		go func() {
			defer wg.Done()
			body := f.body(map[string]any{"attachments": ids, "model": "vendor/goren", "workdir": nil})
			res, err := http.Post(f.server.URL+"/v1/chat/stream", "application/json", strings.NewReader(body))
			if err != nil {
				mu.Lock()
				errs = append(errs, err.Error())
				mu.Unlock()
				return
			}
			data, _ := io.ReadAll(res.Body)
			res.Body.Close()
			if res.StatusCode != http.StatusOK || !strings.Contains(string(data), `"done"`) {
				mu.Lock()
				errs = append(errs, res.Status+" "+string(data))
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if len(errs) > 0 {
		t.Fatalf("%d turns failed, first: %s", len(errs), errs[0])
	}
	if n := reads.Load(); n != turns*perTurn {
		t.Fatalf("%d images read, want %d", n, turns*perTurn)
	}
	if p := peak.Load(); p > tools.ImageSlots {
		t.Fatalf("%d raw images in memory at once, the slots allow %d", p, tools.ImageSlots)
	}
	assertImageSlotsFree(t)
}
