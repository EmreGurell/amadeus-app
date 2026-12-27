package httpapi

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"runtime/debug"
	"sort"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/harness"
	"amadeus/internal/harness/tools"
	"amadeus/internal/redact"
	"amadeus/internal/router"
)

// Attachments on a native main chat turn. Text files (H3.6a) are embedded in
// the prompt the model gets the way the bridge embeds them
// (embeddedTextSection), never handed over as a path. Images (H3.6b) go in
// the user message itself (harness.RunRequest.PromptMedia): read from the
// store, prepared as ReadMediaFile prepares an image (tools.ImageSlot),
// kept in the media store, referenced by the conversation; the model sees
// them without calling a tool. A text that does not fit the embedded bound
// and every PDF (H3.6e, only where Read can read one) are read by the model
// with Read from a read-only copy (chat_native_read.go).
//
// What cannot be taken is refused before the turn runs, so a refusal leaves
// nothing behind: no record, no conversation, no mark, and the files are not
// marked as sent. Images are read only once the loop is built and its model
// is known to see them (nativeTurn, storeNativeImages); an image refused
// then may leave the prepared bytes of the message's earlier images in the
// media store, which its sweep removes once unused (mediastore.Retention).
//
// The messages say which rule a file broke and never name its path or show
// its content: a stat or read error says only that a file could not be read.
// A paired device is told less still: whatever keeps a file from being
// resolved or read, it hears the same as for a file that is not there.

// maxNativeTextAttachmentBytes bounds the text a native turn embeds, for one
// file and for the message's text attachments together.
const maxNativeTextAttachmentBytes int64 = 256 << 10

// nativeImagePrepareTimeout bounds reading, preparing and storing a
// message's images (waiting for the slots included).
const nativeImagePrepareTimeout = 60 * time.Second

// nativeImageSlotWait is how long one image waits for an image slot before
// the message is refused as busy. Preparing an image takes milliseconds to
// about a second, so a wait this long passes only behind a burst; a request
// waiting holds no image bytes. A variable for the tests.
var nativeImageSlotWait = 10 * time.Second

// nativeImagesBusyRetryAfter is the busy refusal's Retry-After, in seconds.
const nativeImagesBusyRetryAfter = "5"

// nativeImageBufferHook, when set (tests only), is told +1 when an image's
// raw bytes are in memory and -1 once they are dropped.
var nativeImageBufferHook func(delta int)

// errNativeImagesBusy: every image slot stayed busy (or the preparation ran
// out of time); nothing was kept, and the same message may be sent again.
var errNativeImagesBusy = errors.New("Gateway şu an başka görselleri hazırlıyor; birkaç saniye sonra mesajı yeniden gönderin")

var (
	errNativeTextUnreadable  = attachmentInputError{message: "Metin eki okunamadı"}
	errNativeImageUnreadable = attachmentInputError{message: "Görsel eki okunamadı"}
	errNativeImageNotStored  = attachmentInputError{message: "Görsel eki saklanamadı; mesajı yeniden gönderin"}
	errNativeAttachmentStore = attachmentInputError{message: "Ek okunamadı"}
	errNativeDeviceUnknown   = attachmentInputError{message: unknownDeviceAttachmentMessage}
	// The model of the turn does not take the images (nativeTurn).
	errNativeImageNotSeen     = attachmentInputError{message: "Bu model görsel kabul etmiyor; görseli kaldırın ya da görsel destekleyen bir model seçin"}
	errNativeImageUnknownSeen = attachmentInputError{message: "Bu modelin görsel desteği bilinmiyor; görseli kaldırın ya da görsel desteği bilinen bir model seçin"}
)

// nativeAttachments is what a native turn takes from its message's
// attachments.
type nativeAttachments struct {
	// text follows the prompt the model gets: the embedded text attachments
	// ("" when there are none).
	text string
	// images are the message's images, in the message's order, not read yet:
	// nativeTurn prepares and stores them (storeNativeImages) once the loop
	// is built and its model takes them.
	images []Attachment
	// reads are the message's attachments the model reads with Read (H3.6e):
	// texts past the embedded bound and PDFs, in the message's order. Their
	// views are made by nativeTurn (nativeReadRoots).
	reads []nativeReadInput
}

// nativeAttachmentInput resolves body's attachments for a native turn: the
// embedded text and the prepared images. A paired device may attach only the
// files it uploaded itself (ResolveFor), as on a bridge turn.
func (d chatStreamDeps) nativeAttachmentInput(body chatStreamRequest) (nativeAttachments, error) {
	if len(body.Attachments) == 0 {
		return nativeAttachments{}, nil
	}
	if len(body.Attachments) > maxChatAttachments {
		return nativeAttachments{}, attachmentInputError{message: fmt.Sprintf("en fazla %d dosya eklenebilir", maxChatAttachments)}
	}
	if d.attachments == nil {
		return nativeAttachments{}, attachmentInputError{message: "attachment storage is not configured"}
	}
	var (
		attachments []Attachment
		err         error
	)
	if d.deviceID != "" {
		attachments, err = d.attachments.ResolveFor(body.Attachments, d.deviceID)
	} else {
		attachments, err = d.attachments.Resolve(body.Attachments)
	}
	if err != nil && d.deviceID != "" {
		// A missing or foreign file is the ordinary refusal; anything else (a
		// broken or unreadable record, which only an existing file has) is
		// logged and answered the same way.
		if err.Error() != unknownDeviceAttachmentMessage {
			log.Printf("chat: native turun cihaz eki çözülemedi: %v", redact.Text(err.Error()))
		}
		return nativeAttachments{}, errNativeDeviceUnknown
	}
	if err != nil {
		// Resolve's own answers (unknown id, the same id twice, too many)
		// carry no cause; one that wraps a file system or metadata error may
		// carry a path, and is said without it.
		if errors.Unwrap(err) != nil {
			log.Printf("chat: native turun eki çözülemedi: %v", redact.Text(err.Error()))
			return nativeAttachments{}, errNativeAttachmentStore
		}
		return nativeAttachments{}, attachmentInputError{message: err.Error()}
	}
	var (
		images []Attachment
		pdfs   []nativeReadInput
	)
	for index, attachment := range attachments {
		switch attachment.Kind {
		case attachmentImage:
			images = append(images, attachment)
		case attachmentPDF:
			// Read reads a PDF only with poppler; without it the PDF is
			// refused before anything is made, as before H3.6e.
			if !tools.PDFReadAvailable() {
				return nativeAttachments{}, errNativePDFNoPoppler
			}
			pdfs = append(pdfs, nativeReadInput{index: index, attachment: attachment})
		case attachmentText:
		default:
			return nativeAttachments{}, d.nativeUnreadable(errNativeAttachmentStore)
		}
	}
	text, overflow, err := embedNativeTextAttachments(attachments)
	if errors.Is(err, errNativeTextUnreadable) {
		return nativeAttachments{}, d.nativeUnreadable(errNativeTextUnreadable)
	}
	if err != nil {
		return nativeAttachments{}, err
	}
	reads := mergeReadInputs(overflow, pdfs)
	if len(reads) > 0 {
		// Read is the only way the model gets these: an agent without file
		// tools cannot take them.
		if access, ok := d.readAccessOf(body.nativeAgentID()); ok && access == agents.FilesystemAccessNone {
			return nativeAttachments{}, errNativeReadNoFiles
		}
	}
	return nativeAttachments{text: text, images: images, reads: reads}, nil
}

// mergeReadInputs is a and b in the message's order.
func mergeReadInputs(a, b []nativeReadInput) []nativeReadInput {
	out := append(append([]nativeReadInput(nil), a...), b...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].index < out[j].index })
	return out
}

// storeNativeImages prepares images (all of kind image) and puts them in the
// media store, one after the other, returning their references in order.
// A prepared image is what the model is sent, so its digest, size and type
// are the reference's.
//
// Memory: each image is read, prepared and stored inside one of the
// process-wide image slots (tools.ImageSlot, shared with ReadMediaFile), and
// its bytes are dropped before the next image takes a slot, so a message
// never holds more than one image in memory and the gateway never more than
// tools.ImageSlots, however many requests arrive. A request waits for a slot
// at most nativeImageSlotWait, holding nothing read; past that it is refused
// as busy (errNativeImagesBusy, 503) for the client to send again. The whole
// preparation ends with the request (ctx) and within
// nativeImagePrepareTimeout.
//
// A file is opened without following a link and read with its size bounded
// by the upload limit; its type is read from its content (what the store
// recorded, or the client declared, is not trusted). A refusal names the
// image by its place in the message and the rule, never its bytes. An image
// refused after an earlier one was stored leaves that one's bytes in the
// media store, unreferenced, for its sweep (mediastore.Retention).
//
// The message's images must fit one request of the loop on their own
// (nativeImagesTooBig): more images than its bound is refused before any is
// read, and once the prepared images' base64 is over its byte bound the
// rest are not prepared.
func (d chatStreamDeps) storeNativeImages(store harness.MediaStore, images []Attachment) ([]harness.MediaRef, error) {
	if len(images) == 0 {
		return nil, nil
	}
	if store == nil {
		return nil, errNativeImageNotStored
	}
	parent := d.requestCtx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, nativeImagePrepareTimeout)
	defer cancel()
	if len(images) > nativeImageRequestMaxImages {
		return nil, nativeImagesTooBig()
	}
	refs := make([]harness.MediaRef, 0, len(images))
	encoded := 0
	for i, attachment := range images {
		ref, err := d.storeNativeImage(ctx, store, attachment, i, len(images))
		if err != nil {
			return nil, err
		}
		// The request carries the prepared bytes base64-encoded; once the
		// message's images are over the request's bound on their own, the
		// rest are not prepared.
		encoded += base64.StdEncoding.EncodedLen(ref.Bytes)
		if encoded > nativeImageRequestMaxBase64Bytes {
			return nil, nativeImagesTooBig()
		}
		refs = append(refs, ref)
	}
	return refs, nil
}

// nativeImageRequestMaxImages and nativeImageRequestMaxBase64Bytes are the
// native loop's request bounds (harness.MediaRequestMaxImages,
// harness.MediaRequestMaxBase64Bytes): a message's images must fit them on
// their own, or the loop would have to leave some of them out of every
// request. Variables for the tests only.
var (
	nativeImageRequestMaxImages      = harness.MediaRequestMaxImages
	nativeImageRequestMaxBase64Bytes = harness.MediaRequestMaxBase64Bytes
)

// nativeImagesTooBig is the refusal for a message whose images do not fit one
// request together.
func nativeImagesTooBig() error {
	return attachmentInputError{message: fmt.Sprintf(
		"Görseller birlikte çok büyük: bir mesajın görselleri modele tek istekte gider (en çok %d görsel, hazırlanmış hâlleriyle toplam yaklaşık %d MB); daha az ya da daha küçük görsel gönderin",
		nativeImageRequestMaxImages, nativeImageRequestMaxBase64Bytes/1_000_000)}
}

// storeNativeImage reads, prepares and stores one image in a slot of its
// own (storeNativeImages). The slot is given back however this ends, a
// panic included, which fails the request instead of the gateway.
func (d chatStreamDeps) storeNativeImage(ctx context.Context, store harness.MediaStore, attachment Attachment, index, count int) (ref harness.MediaRef, err error) {
	slot, err := tools.AcquireImageSlot(ctx, nativeImageSlotWait)
	if err != nil {
		return harness.MediaRef{}, nativeImageWaitError(ctx, err)
	}
	defer slot.Release()
	defer func() {
		if p := recover(); p != nil {
			log.Printf("chat: native turun görsel eki hazırlanırken panik: %v\n%s", p, debug.Stack())
			ref, err = harness.MediaRef{}, d.nativeUnreadable(errNativeImageUnreadable)
		}
	}()
	data, err := readStoredImage(attachment.Path)
	if err != nil {
		log.Printf("chat: native turun görsel eki okunamadı: %v", redact.Text(err.Error()))
		return harness.MediaRef{}, d.nativeUnreadable(errNativeImageUnreadable)
	}
	if nativeImageBufferHook != nil {
		nativeImageBufferHook(1)
		defer nativeImageBufferHook(-1)
	}
	prepared, err := slot.PrepareImage(ctx, data)
	var refusal *tools.ImageRefusal
	switch {
	case errors.As(err, &refusal):
		// A rule the file breaks is said, as a text over its limit is: the
		// file is the caller's own (ResolveFor), so this tells a device
		// nothing about anyone else's.
		return harness.MediaRef{}, attachmentInputError{message: nativeImageRefusalMessage(index, count, refusal.Reason)}
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return harness.MediaRef{}, nativeImageWaitError(ctx, err)
	case err != nil:
		log.Printf("chat: native turun görsel eki hazırlanamadı: %v", redact.Text(err.Error()))
		return harness.MediaRef{}, d.nativeUnreadable(errNativeImageUnreadable)
	}
	digest, err := store.PutMedia(prepared.Data)
	if err != nil {
		log.Printf("chat: native turun görsel eki saklanamadı: %v", redact.Text(err.Error()))
		return harness.MediaRef{}, errNativeImageNotStored
	}
	return harness.MediaRef{
		MIME: prepared.MIME, SHA256: digest, Width: prepared.Width, Height: prepared.Height, Bytes: len(prepared.Data),
		Name: harness.MediaRef{Name: router.SanitizeAttachmentName(attachment.Name)}.CleanName(),
	}, nil
}

// nativeImageWaitError is the answer when the images could not be prepared
// in time: busy, for the client to send again, unless the request itself
// went away (then nobody reads the answer, and ctx's error says why).
func nativeImageWaitError(ctx context.Context, err error) error {
	if errors.Is(err, tools.ErrImageSlotsBusy) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return errNativeImagesBusy
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return errNativeImagesBusy
}

// nativeImageRefusalMessage is a refused image's answer: which one, when the
// message has several, and why.
func nativeImageRefusalMessage(index, count int, reason string) string {
	if count > 1 {
		return fmt.Sprintf("Görsel eki %d kullanılamıyor: %s", index+1, reason)
	}
	return "Görsel eki kullanılamıyor: " + reason
}

// readStoredImage reads an image attachment's payload: not through a link
// (openStoredAttachment), at most the upload limit.
func readStoredImage(path string) ([]byte, error) {
	file, err := openStoredAttachment(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxAttachmentBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxAttachmentBytes {
		return nil, errors.New("görsel eki yükleme sınırını aşıyor")
	}
	return data, nil
}

// nativeImageSupportError is the refusal for a turn whose model does not take
// the message's images: nil when it does.
func nativeImageSupportError(support harness.ImageInputSupport) error {
	switch support {
	case harness.ImageInputYes:
		return nil
	case harness.ImageInputUnknown:
		return errNativeImageUnknownSeen
	default:
		return errNativeImageNotSeen
	}
}

// nativeUnreadable is the answer for a file that resolved but cannot be used:
// ownerAnswer, or the unknown-file one for a paired device.
func (d chatStreamDeps) nativeUnreadable(ownerAnswer error) error {
	if d.deviceID != "" {
		return errNativeDeviceUnknown
	}
	return ownerAnswer
}

// embedNativeTextAttachments reads the text attachments among attachments
// into the prompt's suffix, each numbered by its place in the message as the
// bridge numbers it. A symbolic link is not followed (openStoredAttachment).
// Each file's size is checked on the opened handle before it is read, and the
// read itself is bounded, so a file larger than the limit (or one that grew
// since) never goes into memory whole. A file that does not fit what is left
// of the bound (maxNativeTextAttachmentBytes for the message's text together)
// is not embedded but returned in overflow, for Read (H3.6e); the files after
// it may still fit, as on a bridge turn (appendBridgeTextAttachments).
func embedNativeTextAttachments(attachments []Attachment) (string, []nativeReadInput, error) {
	var (
		sections []string
		overflow []nativeReadInput
		embedded int64
	)
	for index, attachment := range attachments {
		if attachment.Kind != attachmentText {
			continue
		}
		file, err := openStoredAttachment(attachment.Path)
		if err != nil {
			return "", nil, nativeTextUnreadable(err)
		}
		info, err := file.Stat()
		if err != nil {
			_ = file.Close()
			return "", nil, nativeTextUnreadable(err)
		}
		remaining := maxNativeTextAttachmentBytes - embedded
		if info.Size() > remaining {
			_ = file.Close()
			overflow = append(overflow, nativeReadInput{index: index, attachment: attachment})
			continue
		}
		content, fits, err := readTextAttachmentWithinLimit(file, remaining)
		if err != nil {
			return "", nil, nativeTextUnreadable(err)
		}
		if !fits {
			overflow = append(overflow, nativeReadInput{index: index, attachment: attachment})
			continue
		}
		embedded += int64(len(content))
		sections = append(sections, embeddedTextSection(index, router.SanitizeAttachmentName(attachment.Name), content))
	}
	return withEmbeddedTextSections("", sections), overflow, nil
}

// nativeTextUnreadable logs why a text attachment could not be read and
// answers without it.
func nativeTextUnreadable(cause error) error {
	log.Printf("chat: native turun metin eki okunamadı: %v", redact.Text(cause.Error()))
	return errNativeTextUnreadable
}

// errNativeAttachmentsNotMarked: the turn's attachments could not be marked
// as sent, so it does not run (the bridge's OnStart fails the same way).
var errNativeAttachmentsNotMarked = errors.New("Ekler gönderildi olarak işaretlenemedi; mesajı yeniden gönderin")
