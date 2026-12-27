package harness

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"

	"amadeus/internal/harness/modelcaps"
	"amadeus/internal/harness/pending"
	"amadeus/internal/harness/tools"
)

// Images in the native loop (H2.9a-2).
//
// A tool that reads an image (ReadMediaFile, Read on an image) returns its
// text summary in Output and the prepared image as an MCP block in Content.
// finishCall moves that image into the media store and puts a reference on
// the tool result message (Message.Media); the text goes everywhere text
// goes, the bytes only to the store and, read back by the adapter, to the
// provider.
//
// What a request carries is decided at request time from the saved
// conversation, never by rewriting it (requestMessages): a model that does
// not take image input gets a placeholder line for every reference, and when
// the conversation holds more images than one request should carry the
// oldest are replaced in batches. Both are pure functions of the
// conversation, so the same conversation always produces the same request -
// after a restart, a resumed approval, a retried turn (N39) or in a branch.
const (
	// mediaRequestMaxImages is the most images one request carries.
	// Anthropic's vision documentation (read 2026-11-22) applies a stricter
	// per-image limit to every image of a request with more than 20; staying
	// at 20 keeps every request on the baseline rules of every provider here
	// (OpenAI allows 1,500, Ollama documents no limit), and bounds the image
	// share of the context near 20 x 3,136 tokens on Claude (a 1568 px
	// square), well under a third of a 200K window. (The estimate,
	// mediaCost, may be higher on purpose.)
	mediaRequestMaxImages = 20
	// mediaRequestMaxBase64Bytes bounds the base64 image bytes of one
	// request, kept under the narrowest request body limit documented for
	// any endpoint these adapters can reach (read 2026-11-22):
	//
	//   - Anthropic, api/overview "Request size limits": Messages 128 MB on
	//     the first-party API; Claude Platform on AWS and Microsoft Foundry
	//     32 MB, Claude Models on Google Cloud (Google managed) 30 MB,
	//     Bedrock 20 MB.
	//   - OpenAI, guides/images-vision "Image input requirements": 512 MB
	//     per request (and image_url of a function_call_output at most
	//     20,971,520 characters in the Responses reference - one image, far
	//     above tools' 5,000,000 cap).
	//   - Ollama documents no request limit.
	//
	// One bound for all, not one per adapter: the adapter is known at
	// request time but the endpoint behind it is not (WithBaseURL takes a
	// proxy or gateway; OpenAI's default is the ChatGPT backend, which
	// documents no limit), and tools already size single images for Bedrock
	// (5 MB). So the narrowest, Bedrock's 20 MB read as decimal megabytes
	// like tools' cap: 12 MB of base64 images leaves 8 MB for the JSON
	// envelope, system prompt, tool schemas and text - a 1M-token window of
	// text is about 3-4 MB at estimateBytesPerToken. At 5,000,000 base64
	// bytes per image this holds two of the largest images, or 20 typical
	// screenshots of a few hundred KB.
	// (Defined in tools, which sizes multi-image tool results from it.)
	mediaRequestMaxBase64Bytes = tools.MediaRequestMaxBase64Bytes
	// mediaRequestDropBatch: over either bound, the oldest images are
	// replaced this many at a time (the smallest multiple that fits), not
	// one by one. The cut then moves only every tenth new image, and each
	// move rewrites the request from the first dropped image on - the prompt
	// cache prefix breaks once per batch instead of on every request.
	mediaRequestDropBatch = 10
	// mediaUnknownSizeEdge: an image whose size is unknown is estimated as
	// the largest image a tool prepares, a 1568 px square.
	mediaUnknownSizeEdge = 1568
)

// MediaRequestMaxImages and MediaRequestMaxBase64Bytes are the request bounds
// above, for the gateway: the images of a new user message must fit them on
// their own (requestMessages drops every older image before one of its own),
// so a message whose images do not is refused before its turn runs.
const (
	MediaRequestMaxImages      = mediaRequestMaxImages
	MediaRequestMaxBase64Bytes = mediaRequestMaxBase64Bytes
)

// mediaNameMaxRunes bounds MediaRef.Name: enough for any ordinary file
// name, short enough that a placeholder stays one line.
const mediaNameMaxRunes = 80

// mediaBaseName is what a reference keeps of the path a tool was asked for:
// the final element only (either separator, whatever the OS - the model may
// write a Windows path on a Mac), control and format characters removed,
// at most mediaNameMaxRunes. The full path stays in the call's own input; a
// reference is copied into placeholders on every request and into the
// request log, where a directory adds nothing and may say too much.
func mediaBaseName(path string) string {
	if i := strings.LastIndexAny(path, `/\`); i >= 0 {
		path = path[i+1:]
	}
	var b strings.Builder
	n := 0
	for _, r := range path {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == utf8.RuneError {
			continue
		}
		if n == mediaNameMaxRunes {
			break
		}
		b.WriteRune(r)
		n++
	}
	name := strings.TrimSpace(b.String())
	if name == "." || name == ".." {
		return ""
	}
	return name
}

// mediaName is how a placeholder names an image. The name is cleaned again
// here, so a reference saved with anything longer still renders one short
// line.
func mediaName(r MediaRef) string {
	if name := r.CleanName(); name != "" {
		return name
	}
	return "görsel"
}

// MediaMissingPlaceholder stands in a request for an image whose bytes the
// media store no longer has (swept, deleted, corrupt). Deterministic: the
// same reference always gives the same line.
func MediaMissingPlaceholder(r MediaRef) string {
	return fmt.Sprintf("[görsel artık yok: %s %dx%d]", mediaName(r), r.Width, r.Height)
}

// mediaNoInputPlaceholder stands in for every image of a request to a model
// that does not take image input.
func mediaNoInputPlaceholder(r MediaRef) string {
	return fmt.Sprintf("[görsel bu modele verilmedi, model görsel girdiyi desteklemiyor: %s %dx%d]", mediaName(r), r.Width, r.Height)
}

// mediaUnknownInputPlaceholder is mediaNoInputPlaceholder for a model whose
// image input is unknown.
func mediaUnknownInputPlaceholder(r MediaRef) string {
	return fmt.Sprintf("[görsel bu modele verilmedi, modelin görsel desteği bilinmiyor: %s %dx%d]", mediaName(r), r.Width, r.Height)
}

// mediaOverBudgetPlaceholder stands in for an old image cut by the request
// budget.
func mediaOverBudgetPlaceholder(r MediaRef) string {
	return fmt.Sprintf("[eski görsel bu istekten çıkarıldı (istek başına görsel sınırı): %s %dx%d]", mediaName(r), r.Width, r.Height)
}

// mediaTextLine is how an image appears in text-only renderings of a
// conversation: the compaction summary request and its transcript.
func mediaTextLine(r MediaRef) string {
	return fmt.Sprintf("[görsel: %s %dx%d]", mediaName(r), r.Width, r.Height)
}

// MediaPart is one image of a message ready for the wire.
type MediaPart struct {
	Ref  MediaRef
	Data []byte
}

// ResolveMedia reads the images of m from src for an adapter: the parts it
// can send, in order, and the placeholder lines (newline-joined, "" when
// none) for the ones it cannot. An error result never carries images. The
// bytes are checked against the digest, so a request never carries other
// bytes than the conversation names.
func ResolveMedia(src MediaReader, m Message) ([]MediaPart, string) {
	if len(m.Media) == 0 || m.IsError {
		return nil, ""
	}
	var (
		parts   []MediaPart
		missing []string
	)
	for _, r := range m.Media {
		var data []byte
		if src != nil {
			if d, err := src.ReadMedia(r.SHA256); err == nil && digestOf(d) == r.SHA256 {
				data = d
			}
		}
		if data == nil {
			missing = append(missing, MediaMissingPlaceholder(r))
			continue
		}
		parts = append(parts, MediaPart{Ref: r, Data: data})
	}
	return parts, strings.Join(missing, "\n")
}

// WithPlaceholders is text followed by the placeholder lines, one per line.
func WithPlaceholders(text, placeholders string) string {
	switch {
	case placeholders == "":
		return text
	case text == "":
		return placeholders
	default:
		return text + "\n" + placeholders
	}
}

func digestOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// mediaCost is how the session's model is charged for an image: the context
// estimate of each image (a low estimate overflows the window, a high one
// only compacts a little early; once a response arrives its measured usage
// replaces the estimate for everything sent so far, so only images added
// since the last response are ever estimated). The figures and their sources
// are the model table's (modelcaps); the zero value is the cautious profile
// for a model the table has no cost for or a call path without one.
//
// The cautious profile is the largest of Anthropic's patches, OpenAI's patches
// at the largest documented multiplier (2.46, gpt-4.1-nano) and gpt-4o's
// tiles. Ollama documents no image cost, and an unknown OpenAI name may be a
// patch model at any listed multiplier. For a 1568 px square this is 5,907
// tokens: 1.9x Claude (3,136), 2x gpt-5-mini (2,882), so it stays on the high
// side of every documented model but one. That one, gpt-4o-mini (25,501), is
// left out on purpose: the request carries up to 20 images, 20 x 25,501 =
// 510K tokens is two and a half 200K windows, and at that rate a few
// screenshots would compact any conversation; 20 x 5,907 = 118K stays under a
// 128K window. gpt-4o-mini itself is named in the table and gets its own
// figures.
type mediaCost modelcaps.ImageCost

const (
	// mediaMaxPatchMultiplierPct is OpenAI's largest documented patch
	// multiplier (2.46, gpt-4.1-nano), used by the cautious profile.
	mediaMaxPatchMultiplierPct = 246
	// mediaCautiousTileBase and mediaCautiousTile are gpt-4o's tile figures,
	// used by the cautious profile.
	mediaCautiousTileBase = 85
	mediaCautiousTile     = 170
)

// mediaCostFor is the image cost profile of a model name.
func mediaCostFor(model string) mediaCost {
	return mediaCost(modelcaps.Lookup(modelcaps.Query{Model: model}).ImageCost)
}

// mediaCost is the image cost profile of the Loop's model.
func (l *Loop) mediaCost() mediaCost { return mediaCostFor(l.model) }

// tokens is the context estimate of one image under c.
func (c mediaCost) tokens(r MediaRef) int {
	w, h := r.Width, r.Height
	if w <= 0 || h <= 0 {
		w, h = mediaUnknownSizeEdge, mediaUnknownSizeEdge
	}
	switch c.Kind {
	case modelcaps.ImageCostPatch28:
		return patch28Tokens(w, h)
	case modelcaps.ImageCostPatch32:
		return patch32Tokens(w, h, c.MulPct)
	case modelcaps.ImageCostTiles:
		return tileTokens(w, h, c.Base, c.Tile)
	}
	return max(patch28Tokens(w, h), patch32Tokens(w, h, mediaMaxPatchMultiplierPct), tileTokens(w, h, mediaCautiousTileBase, mediaCautiousTile))
}

// patch28Tokens is Anthropic's ceil(w/28) * ceil(h/28).
func patch28Tokens(w, h int) int { return ceilDiv(w, 28) * ceilDiv(h, 28) }

// patch32Tokens is OpenAI's ceil(w/32) * ceil(h/32) patches times mulPct/100,
// rounded up.
func patch32Tokens(w, h, mulPct int) int {
	return (ceilDiv(w, 32)*ceilDiv(h, 32)*mulPct + 99) / 100
}

// tileTokens is OpenAI's tile formula at high/auto detail.
func tileTokens(w, h, base, tile int) int {
	fw, fh := float64(w), float64(h)
	if s := 2048 / math.Max(fw, fh); s < 1 {
		fw, fh = fw*s, fh*s
	}
	if short := math.Min(fw, fh); short > 768 {
		s := 768 / short
		fw, fh = math.Floor(fw*s), math.Floor(fh*s)
	}
	n := int(math.Ceil(fw/512) * math.Ceil(fh/512))
	return base + tile*n
}

func ceilDiv(a, b int) int { return (a + b - 1) / b }

// base64Len is the length of n bytes base64-encoded with padding.
func base64Len(n int) int { return (n + 2) / 3 * 4 }

// imagesOn reports whether this Loop gives a model images: the model takes
// image input, the adapter can send it, and there is somewhere to keep the
// bytes.
func (l *Loop) imagesOn() bool {
	return l.providerInfo.Capabilities.ToolResultImages && l.media != nil && l.modelTakesImages()
}

// modelTakesImages: the model is known to take image input.
func (l *Loop) modelTakesImages() bool { return l.imageSupport() == ImageInputYes }

// imageSupport asks imageInputFn once per Loop; unknown without one.
func (l *Loop) imageSupport() ImageInputSupport {
	l.imageInputOnce.Do(func() {
		if l.imageInputFn != nil {
			l.imageInput = l.imageInputFn()
		}
	})
	return l.imageInput
}

// PromptImageSupport says whether a Run of l gives the model the images
// attached to its prompt (RunRequest.PromptMedia, H3.6b): Yes only when the
// adapter sends a user message's images, there is a media store and the
// model is known to take image input. Unknown when nothing says whether the
// model does; No otherwise. It reads the same once-per-Loop decision the
// requests of a Run read, so an answer of Yes is what the next Run does.
func (l *Loop) PromptImageSupport() ImageInputSupport {
	if l.providerInfo.Capabilities.UserImages && l.media != nil && l.imagesOn() {
		return ImageInputYes
	}
	if s := l.imageSupport(); s == ImageInputUnknown {
		return s
	}
	return ImageInputNo
}

// cloneMedia copies refs, nil for none, so a conversation never shares a
// caller's slice.
func cloneMedia(refs []MediaRef) []MediaRef {
	if len(refs) == 0 {
		return nil
	}
	return append([]MediaRef(nil), refs...)
}

// noImageNote is the note for an image result the model does not get
// because of the model or the adapter.
func (l *Loop) noImageNote() string {
	if l.providerInfo.Capabilities.ToolResultImages && l.imageSupport() == ImageInputUnknown {
		return tools.UnknownImageInputNote
	}
	return tools.NoImageInputNote
}

// toolResultMedia turns the image blocks of a finished call into stored
// references, or into the note telling the model it did not get them.
func (l *Loop) toolResultMedia(call ToolCall, res tools.Result) ([]MediaRef, string) {
	if res.IsError || !res.HasImageContent() {
		return nil, ""
	}
	if !l.providerInfo.Capabilities.ToolResultImages || !l.modelTakesImages() {
		return nil, l.noImageNote()
	}
	if l.media == nil {
		return nil, tools.ImageNotStoredNote
	}
	name := mediaBaseName(callPath(call))
	var refs []MediaRef
	for _, img := range res.ImageBlocks() {
		digest, err := l.media.PutMedia(img.Data)
		if err != nil {
			log.Printf("harness: görsel saklanamadı: %v", err)
			return nil, tools.ImageNotStoredNote
		}
		refs = append(refs, MediaRef{
			MIME: img.MIME, SHA256: digest, Width: img.Width, Height: img.Height,
			Bytes: len(img.Data), Name: name,
		})
	}
	if len(refs) == 0 {
		return nil, tools.ImageNotStoredNote
	}
	return refs, ""
}

// callPath is the "path" argument of a call; a reference keeps only its base
// name (mediaBaseName).
func callPath(call ToolCall) string {
	var in struct {
		Path string `json:"path"`
	}
	if json.Unmarshal(call.Input, &in) != nil {
		return ""
	}
	return in.Path
}

// requestMessages is the conversation as the next request carries it. Without
// any image reference it is messages itself. Otherwise references the request
// must not carry become placeholder lines on a copy of their message: all of
// them for a model that does not get images (imagesOn), else the first ones
// over the request budget in drop order (mediaDropCount). The saved
// conversation never changes.
func (l *Loop) requestMessages(messages []Message) []Message {
	total := 0
	for _, m := range messages {
		if !m.IsError {
			total += len(m.Media)
		}
	}
	if total == 0 {
		return messages
	}
	drop, placeholder := total, mediaNoInputPlaceholder
	if l.providerInfo.Capabilities.ToolResultImages && l.imageSupport() == ImageInputUnknown {
		placeholder = mediaUnknownInputPlaceholder
	}
	if l.imagesOn() {
		drop, placeholder = mediaDropCount(messages), mediaOverBudgetPlaceholder
	}
	if drop == 0 {
		return messages
	}
	prompt, older := mediaPromptIndex(messages), total
	if prompt >= 0 {
		older -= len(messages[prompt].Media)
	}
	out := make([]Message, len(messages))
	copy(out, messages)
	seenOlder, seenPrompt := 0, 0
	for i, m := range out {
		if len(m.Media) == 0 || m.IsError {
			continue
		}
		var (
			kept  []MediaRef
			lines []string
		)
		for _, r := range m.Media {
			// The place of r in the drop order (mediaDropCount).
			var rank int
			if i == prompt {
				rank = older + seenPrompt
				seenPrompt++
			} else {
				rank = seenOlder
				seenOlder++
			}
			if rank < drop {
				lines = append(lines, placeholder(r))
			} else {
				kept = append(kept, r)
			}
		}
		if len(lines) == 0 {
			continue
		}
		out[i].Media = kept
		out[i].Content = WithPlaceholders(m.Content, strings.Join(lines, "\n"))
	}
	return out
}

// mediaPromptIndex is the index of the turn's own user message (the last
// user message that is not a mid-turn one) when it carries images, -1
// otherwise.
func mediaPromptIndex(messages []Message) int {
	for i := len(messages) - 1; i >= 0; i-- {
		m := messages[i]
		if m.Role != RoleUser || m.MidTurn {
			continue
		}
		if len(m.Media) > 0 && !m.IsError {
			return i
		}
		return -1
	}
	return -1
}

// mediaDropCount is how many images a request leaves out, counted in drop
// order: every image of the conversation oldest first, except those of the
// turn's own user message (mediaPromptIndex), which come last. Older images,
// a person's or a tool's, all go before one the person just sent.
//
// The count is the smallest multiple of mediaRequestDropBatch after which
// the rest fit both bounds, so without images in the turn's message adding
// an image never lowers it and the cut only moves forward in whole batches
// (the prompt cache prefix). It stops at the turn's message's images: when
// the batch that fits would reach into them but dropping the older ones
// alone fits, only the older ones go; when no batch fits, the older ones go
// and then the message's own, oldest first, until the rest fit (the gateway
// refuses a message whose images do not fit on their own, so they always
// do).
func mediaDropCount(messages []Message) int {
	prompt := mediaPromptIndex(messages)
	var sizes, own []int
	for i, m := range messages {
		if m.IsError {
			continue
		}
		for _, r := range m.Media {
			if i == prompt {
				own = append(own, base64Len(r.Bytes))
			} else {
				sizes = append(sizes, base64Len(r.Bytes))
			}
		}
	}
	older := len(sizes)
	sizes = append(sizes, own...)
	// suffix[i] is the base64 size of images i.. (the ones kept when i are
	// dropped).
	suffix := make([]int, len(sizes)+1)
	for i := len(sizes) - 1; i >= 0; i-- {
		suffix[i] = suffix[i+1] + sizes[i]
	}
	fits := func(d int) bool {
		return len(sizes)-d <= mediaRequestMaxImages && suffix[d] <= mediaRequestMaxBase64Bytes
	}
	for d := 0; d < len(sizes); d += mediaRequestDropBatch {
		if fits(d) {
			if d > older && fits(older) {
				return older
			}
			return d
		}
	}
	for d := older; d < len(sizes); d++ {
		if fits(d) {
			return d
		}
	}
	return len(sizes)
}

// textOnlyMedia returns messages with every image reference turned into its
// text line (mediaTextLine): what the compaction summary request sends, so
// the summary never sees image bytes. messages itself is not modified.
func textOnlyMedia(messages []Message) []Message {
	var out []Message
	for i, m := range messages {
		if len(m.Media) == 0 {
			continue
		}
		if out == nil {
			out = make([]Message, len(messages))
			copy(out, messages)
		}
		lines := make([]string, 0, len(m.Media))
		for _, r := range m.Media {
			lines = append(lines, mediaTextLine(r))
		}
		out[i].Media = nil
		out[i].Content = WithPlaceholders(m.Content, strings.Join(lines, "\n"))
	}
	if out == nil {
		return messages
	}
	return out
}

// PendingMediaDigests returns, for the media store's sweep
// (mediastore.Options.Protected), the digests every paused session in s
// refers to: a turn parked on an approval resumes from its saved
// conversation and sends its images again, however long the decision took.
// An unreadable session is an error (the sweep is then skipped), never
// silently left out. Nil s protects nothing.
func PendingMediaDigests(s *pending.Store) func() (map[string]bool, error) {
	return func() (map[string]bool, error) {
		keep := map[string]bool{}
		if s == nil {
			return keep, nil
		}
		convs, err := s.Conversations()
		if err != nil {
			return nil, err
		}
		for _, raw := range convs {
			messages, err := UnmarshalMessages(raw)
			if err != nil {
				return nil, err
			}
			for _, m := range messages {
				for _, r := range m.Media {
					keep[r.SHA256] = true
				}
			}
		}
		return keep, nil
	}
}
