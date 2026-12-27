package tools

import (
	"context"
	"errors"
	"fmt"
	"log"
	"runtime/debug"
	"strings"
	"sync"
	"time"
)

// Images a person attached to a message (H3.6b): the gateway hands their
// bytes here and sends the model what comes back, the same image a
// ReadMediaFile of that file would show it. One preparation for both paths
// (prepareImage): the type is read from the content, never from a declared
// MIME; the pixel and memory bounds are checked on the header before a
// decoder allocates; an image over the long edge or byte bound is scaled
// down; it runs in the same decode slots (ImageSlot).

// PreparedImage is an image ready for the model.
type PreparedImage struct {
	Data []byte
	// MIME is the prepared bytes' type (a downscale may turn a PNG into a
	// JPEG).
	MIME string
	// Width and Height are the prepared image's.
	Width, Height int
}

// ImageRefusal is why an attached image cannot be given to a model, worded
// for the person who attached it. It never carries the image's bytes or a
// path, and does not quote a decoder.
type ImageRefusal struct{ Reason string }

func (e *ImageRefusal) Error() string { return e.Reason }

// ImageSlot is one of the process-wide image slots (mediaDecodeSlots), the
// single bound on image memory every image path shares: ReadMediaFile and
// Read reading an image, Read rendering a PDF page, and an attached image a
// native turn prepares. An attached image is read from disk, decoded, scaled,
// encoded and stored inside its slot, as ReadMediaFile reads inside one, so
// the raw and prepared bytes of at most ImageSlots images are in memory at
// once however many requests and tool calls there are; a caller waiting for
// a slot has read nothing yet.
//
// The slot is held by the caller, not taken inside PrepareImage: an attached
// image has to be read inside it, and a function that took a slot of its own
// would deadlock a caller already holding the last one.
type ImageSlot struct{ once sync.Once }

// ImageSlots is how many images are read and prepared at once, process-wide.
const ImageSlots = mediaMaxConcurrentDecodes

// ErrImageSlotsBusy is AcquireImageSlot's answer when every slot stayed busy
// for the whole wait.
var ErrImageSlotsBusy = errors.New("tools: every image slot is busy")

// AcquireImageSlot waits for a slot, at most wait and no longer than ctx: a
// wait that runs out is ErrImageSlotsBusy, a ctx that ends is ctx's error.
// The caller releases the slot (Release) once it no longer holds the
// image's bytes.
func AcquireImageSlot(ctx context.Context, wait time.Duration) (*ImageSlot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case mediaDecodeSlots <- struct{}{}:
		return &ImageSlot{}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, ErrImageSlotsBusy
	}
}

// Release gives the slot back; calling it again does nothing.
func (s *ImageSlot) Release() { s.once.Do(func() { <-mediaDecodeSlots }) }

// PrepareImage validates data as a PNG, JPEG, GIF or WebP from its content
// and brings it within the limits ReadMediaFile applies, in the slot s the
// caller holds. A refusal is an *ImageRefusal; a cancelled ctx is ctx's
// error. A decoder that panics is an error, not a crash: the file a person
// attached is untrusted input.
func (s *ImageSlot) PrepareImage(ctx context.Context, data []byte) (prepared PreparedImage, err error) {
	defer func() {
		if p := recover(); p != nil {
			log.Printf("tools: görsel hazırlanırken panik: %v\n%s", p, debug.Stack())
			prepared, err = PreparedImage{}, errors.New("tools: image preparation panicked")
		}
	}()
	if len(data) > mediaMaxFileBytes {
		return PreparedImage{}, &ImageRefusal{fmt.Sprintf("görsel dosyası çok büyük (en çok %s)", humanSize(mediaMaxFileBytes))}
	}
	mime := sniffImageMagic(data)
	if !supportedImageMIME(mime) {
		if mime != "" {
			return PreparedImage{}, &ImageRefusal{mediaFormatName(mime) + " görseli desteklenmiyor (desteklenen: PNG, JPEG, GIF, WebP)"}
		}
		return PreparedImage{}, &ImageRefusal{"dosya desteklenen bir görsel değil (desteklenen: PNG, JPEG, GIF, WebP)"}
	}
	img, err := prepareImage(ctx, data, mime)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return PreparedImage{}, err
		}
		var limit *mediaLimitError
		if errors.As(err, &limit) {
			return PreparedImage{}, &ImageRefusal{limit.brief()}
		}
		return PreparedImage{}, &ImageRefusal{"bozuk ya da çözülemeyen " + mediaFormatName(mime) + " görseli"}
	}
	return PreparedImage{Data: img.data, MIME: img.mime, Width: img.w, Height: img.h}, nil
}

// brief is the limit without the advice for the model (shrinkAdvice tells it
// to run sips and read the file again, which a person attaching it cannot).
func (e *mediaLimitError) brief() string {
	return strings.TrimSuffix(strings.TrimSuffix(e.msg, shrinkAdvice), "; ")
}
