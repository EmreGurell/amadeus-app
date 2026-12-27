package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// PrepareImage (H3.6b) is ReadMediaFile's preparation, for bytes a person
// attached: the same image comes out for the same file.
func TestPrepareImageIsWhatReadMediaFileSends(t *testing.T) {
	dir := t.TempDir()
	wd, err := NewWorkdir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		"small.png": pngBytes(t, testImage(40, 20)),
		"wide.png":  pngBytes(t, testImage(2000, 600)),
		"photo.jpg": jpegBytes(t, testImage(1800, 1800)),
		"anim.gif":  gifBytes(t, 30, 20, 3),
		"pic.webp":  webpLossless(300, 200),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
		input, _ := json.Marshal(map[string]string{"path": name})
		res := NewReadMediaFile(wd).Execute(context.Background(), input)
		blocks := res.ImageBlocks()
		if res.IsError || len(blocks) != 1 {
			t.Fatalf("%s: ReadMediaFile %+v", name, res.Output)
		}
		got, err := prepareInSlot(t, data)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !bytes.Equal(got.Data, blocks[0].Data) || got.MIME != blocks[0].MIME || got.Width != blocks[0].Width || got.Height != blocks[0].Height {
			t.Fatalf("%s: prepared %s %dx%d (%d bytes), tool %s %dx%d (%d bytes)", name, got.MIME, got.Width, got.Height, len(got.Data),
				blocks[0].MIME, blocks[0].Width, blocks[0].Height, len(blocks[0].Data))
		}
		if max(got.Width, got.Height) > mediaMaxLongEdge || len(got.Data) > mediaMaxBytes {
			t.Fatalf("%s: over the limits %dx%d %d", name, got.Width, got.Height, len(got.Data))
		}
	}
}

// What cannot be given is refused with a reason for a person: no bytes, no
// decoder text, no advice to run a command; the pixel bound is checked on
// the header, before anything is decoded.
func TestPrepareImageRefusals(t *testing.T) {
	var decodes atomic.Int32
	countDecodes(t, func() { decodes.Add(1) })
	for name, tc := range map[string]struct {
		data []byte
		want string
	}{
		"svg":            {[]byte(`<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg"></svg>`), "desteklenen bir görsel değil"},
		"text":           {[]byte("merhaba dünya"), "desteklenen bir görsel değil"},
		"heic":           {append([]byte("\x00\x00\x00\x18ftypheic"), make([]byte, 16)...), "HEIC görseli desteklenmiyor"},
		"corrupt png":    {[]byte("\x89PNG\r\n\x1a\nfixture-gizli"), "bozuk ya da çözülemeyen PNG görseli"},
		"pixel bomb":     {pngHeaderOnly(20000, 20000), "en çok 25 megapiksel"},
		"animated webp":  {webpExtended(100, 100, 0x02), "animasyonlu WebP desteklenmiyor"},
		"oversized webp": {webpLossless(3000, 200), "WebP burada küçültülemiyor"},
		"too big":        {append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, mediaMaxFileBytes)...), "görsel dosyası çok büyük"},
	} {
		_, err := prepareInSlot(t, tc.data)
		var refusal *ImageRefusal
		if !errors.As(err, &refusal) || !strings.Contains(refusal.Reason, tc.want) {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if strings.Contains(refusal.Reason, "sips") || strings.Contains(refusal.Reason, "gizli") || strings.Contains(refusal.Reason, "<yol>") {
			t.Errorf("%s: reason %q", name, refusal.Reason)
		}
	}
	if n := decodes.Load(); n != 0 {
		t.Fatalf("%d decodes started for refused images", n)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	slot, err := AcquireImageSlot(context.Background(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer slot.Release()
	if _, err := slot.PrepareImage(ctx, pngBytes(t, testImage(8, 8))); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
}

// prepareInSlot prepares data in a slot of its own, as a caller does.
func prepareInSlot(t *testing.T, data []byte) (PreparedImage, error) {
	t.Helper()
	slot, err := AcquireImageSlot(context.Background(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer slot.Release()
	return slot.PrepareImage(context.Background(), data)
}

// With every slot busy, a wait ends with ErrImageSlotsBusy once it runs out,
// or at once with the context's error when the caller goes away; neither
// takes a slot.
func TestAcquireImageSlotBoundedWait(t *testing.T) {
	for range ImageSlots {
		mediaDecodeSlots <- struct{}{}
	}
	t.Cleanup(func() {
		for range ImageSlots {
			<-mediaDecodeSlots
		}
	})
	if _, err := AcquireImageSlot(context.Background(), 20*time.Millisecond); !errors.Is(err, ErrImageSlotsBusy) {
		t.Fatalf("busy: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := AcquireImageSlot(ctx, time.Hour)
		done <- err
	}()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a canceled wait did not return")
	}
	if n := len(mediaDecodeSlots); n != ImageSlots {
		t.Fatalf("slots in use = %d, want %d (only the test's)", n, ImageSlots)
	}
}

// A decoder that panics fails the preparation instead of the process, and
// the slot is given back; Release is idempotent, so a second release does
// not free a slot someone else holds.
func TestImageSlotPrepareRecoversAPanic(t *testing.T) {
	countDecodes(t, func() { panic("decoder bug") })
	slot, err := AcquireImageSlot(context.Background(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_, err = slot.PrepareImage(context.Background(), pngBytes(t, testImage(8, 8)))
	var refusal *ImageRefusal
	if err == nil || errors.As(err, &refusal) {
		t.Fatalf("panic: %v", err)
	}
	mediaDecodeSlots <- struct{}{} // someone else's slot
	slot.Release()
	slot.Release()
	if n := len(mediaDecodeSlots); n != 1 {
		t.Fatalf("slots in use after release = %d, want 1", n)
	}
	<-mediaDecodeSlots
}
