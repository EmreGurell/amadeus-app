package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Image limits (H2.9a). Checked against the providers' own documentation on
// 2026-11-21 and set to the narrowest of them:
//
//   - Anthropic (platform.claude.com/docs/en/build-with-claude/vision): JPEG,
//     PNG, GIF and WebP; 10 MB per image base64-encoded on the first-party API
//     but 5 MB on Amazon Bedrock; 8000x8000 px at most, stricter when a request
//     carries more than 20 images; anything with a long edge above 1568 px
//     (standard-resolution models) is downscaled server-side before the model
//     sees it; an image inside a tool_result that exceeds the limits is
//     rejected with a validation error rather than downscaled; of an animated
//     GIF only the first frame is used.
//   - OpenAI (developers.openai.com/api/docs/guides/images-vision): PNG, JPEG,
//     WebP and NON-animated GIF; no per-image byte limit, 512 MB per request;
//     tile models fit the image into 2048x2048 first.
//
// So an image the model receives has a long edge of at most 1568 px (Claude
// would shrink it to that anyway, so nothing visible is lost, and it is below
// every hard pixel limit above) and is at most mediaMaxBase64Bytes once
// base64-encoded (Bedrock's limit, the tightest byte limit).
const (
	mediaMaxLongEdge = 1568
	// mediaMaxBase64Bytes is Bedrock's "5 MB" read as decimal megabytes:
	// the documentation does not say MiB, and the smaller reading is the
	// one no provider can refuse.
	mediaMaxBase64Bytes = 5_000_000
	// mediaMaxBytes is the largest raw image whose base64 form fits
	// mediaMaxBase64Bytes: base64 turns every 3 bytes into 4, and 5,000,000
	// is a multiple of 4, so exactly 3,750,000 bytes encode to 5,000,000.
	mediaMaxBytes = mediaMaxBase64Bytes / 4 * 3
	// mediaMaxFileBytes bounds the file read into memory at all. A larger
	// image is refused with advice to shrink it first: 32 MiB already holds a
	// 25-megapixel PNG with room to spare.
	mediaMaxFileBytes = 32 << 20
	// mediaMaxSourcePixels bounds what is decoded at all, for CPU: the
	// box-filter downscale walks every source pixel, and 25 MP (phone and
	// most camera photos) is about a second of it. Memory is bounded
	// separately and more precisely by mediaMaxDecodeBytes, which a
	// 25 MP image passes only at 8 bits per channel: a 16-bit RGBA PNG may
	// have ~16 MP, a progressive JPEG fewer (see estimateDecodeBytes).
	mediaMaxSourcePixels = 25_000_000
	// mediaMaxDecodeBytes is what one image read may hold at once: the
	// file, the decoded image (estimated from the header before decoding,
	// see estimateDecodeBytes) and the scratch of a downscale. 160 MiB fits
	// a 25 MP 8-bit RGBA PNG (100 MB decoded) with its scratch.
	mediaMaxDecodeBytes = 160 << 20
	// mediaMaxConcurrentDecodes bounds image reads process-wide. The tool
	// is parallel-safe, and a native turn runs up to 8 calls at once, more
	// across sessions; the standard decoders do not watch a context and
	// hold the whole image, so at most this many run together and the peak
	// stays near mediaMaxConcurrentDecodes * mediaMaxDecodeBytes (320 MiB)
	// instead of growing with the number of calls. Two keeps a turn that
	// reads a few screenshots fast (each takes milliseconds).
	mediaMaxConcurrentDecodes = 2
	// mediaScratchBytes is a downscale's working memory on top of the
	// decoded source: the scaled RGBA image and, for JPEG, its flattened
	// copy, both at most mediaMaxLongEdge on a side.
	mediaScratchBytes = mediaMaxLongEdge * mediaMaxLongEdge * 4 * 2
	// mediaJPEGQuality is used when a JPEG is re-encoded after downscaling,
	// or a PNG had to fall back to JPEG to fit mediaMaxBytes.
	mediaJPEGQuality = 85
)

// MediaRequestMaxBase64Bytes bounds the base64 image bytes of one native
// provider request; internal/harness (mediaRequestMaxBase64Bytes) gives the
// figure's reasons and enforces it. It is defined here, in the package
// harness imports, so a tool that returns several images in one call (Read
// of a scanned PDF, pdfImageBudget) sizes them from the same number.
const MediaRequestMaxBase64Bytes = 12_000_000

// mediaDecodeSlots holds one token per image read in progress (see
// mediaMaxConcurrentDecodes).
var mediaDecodeSlots = make(chan struct{}, mediaMaxConcurrentDecodes)

// mediaDecodeStarted, when set (tests only), runs inside a slot right before
// an image is decoded.
var mediaDecodeStarted func()

// acquireMediaSlot waits for a decode slot; a canceled call returns at once
// instead of queueing behind other decodes.
func acquireMediaSlot(ctx context.Context) (release func(), err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case mediaDecodeSlots <- struct{}{}:
		return func() { <-mediaDecodeSlots }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// readMediaFileTool returns an image as an MCP image content block next to a
// text summary. It shares Read's path resolution (Workdir.Resolve: roots,
// grants, secret paths, symlinks) and is read-only like Read; Read itself
// routes a supported image here (readFileLines) so a model does not have to
// know a second tool exists.
type readMediaFileTool struct{ wd *Workdir }

// NewReadMediaFile builds the ReadMediaFile tool over wd.
func NewReadMediaFile(wd *Workdir) Tool { return &readMediaFileTool{wd: wd} }

func (t *readMediaFileTool) Name() string { return ToolReadMediaFile }

// ReadOnly implements ReadOnlyTool.
func (t *readMediaFileTool) ReadOnly() bool { return true }

// ParallelSafe implements ParallelSafeTool: it reads one file and keeps no
// state at all (an image read is deliberately not a read record, see
// readImageFile), so concurrent calls cannot observe each other. Their
// memory and CPU are bounded inside the tool, process-wide, by
// mediaDecodeSlots, so a parallel batch queues there rather than decoding
// eight images at once.
func (t *readMediaFileTool) ParallelSafe() bool { return true }

func (t *readMediaFileTool) Schema() Schema {
	return Schema{
		Name: ToolReadMediaFile,
		Description: "Bir görsel dosyasını (PNG, JPEG, GIF, WebP) görsel olarak okur; tür dosyanın içeriğinden belirlenir. " +
			"Uzun kenarı 1568 pikselden büyük görsel küçültülür, animasyonlu GIF'in yalnız ilk karesi verilir. Metin dosyaları için Read kullan.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "path": {"type": "string", "description": "Çalışma dizinine göreli veya izin verilmiş mutlak dosya yolu"}
  },
  "required": ["path"],
  "additionalProperties": false
}`),
	}
}

func (t *readMediaFileTool) Execute(ctx context.Context, input json.RawMessage) Result {
	var in struct {
		Path string `json:"path"`
	}
	if res, ok := decode(input, &in); !ok {
		return res
	}
	if in.Path == "" {
		return Fail(ClassInvalidInput, "path zorunlu")
	}
	abs, _, res, ok := t.wd.ForContext(ctx).resolveRegularFile(in.Path)
	if !ok {
		return res
	}

	f, err := os.Open(abs)
	if err != nil {
		return Fail(ClassNotFound, "%s: %v", in.Path, err)
	}
	head := make([]byte, readSniffBytes)
	n, rerr := io.ReadFull(f, head)
	f.Close()
	if rerr != nil && rerr != io.EOF && rerr != io.ErrUnexpectedEOF {
		return Fail(ClassNotFound, "%s: %v", in.Path, rerr)
	}
	head = head[:n]
	ext := strings.ToLower(filepath.Ext(abs))
	kind := classifyHead(head, n == readSniffBytes, ext)
	switch {
	case looksLikePDF(head) || kind.mime == "application/pdf":
		return Fail(ClassInvalidInput, "%s: %s", in.Path, unsupportedMediaAdvice("application/pdf"))
	case !kind.binary && looksLikeSVG(head, ext):
		return Fail(ClassInvalidInput, "%s: %s", in.Path, unsupportedMediaAdvice("image/svg+xml"))
	case !kind.binary:
		return Fail(ClassInvalidInput, "%s bir metin dosyası, görsel değil; içeriğini okumak için %s kullan", in.Path, ToolRead)
	case supportedImageMIME(kind.mime):
		res := readImageFile(ctx, in.Path, abs, "")
		if res.IsError && ctx.Err() == nil && !classifyNonImageHead(head, n == readSniffBytes, ext).binary {
			// A text file that happens to begin with an image signature
			// ("GIF89a..."): whatever the image error said (often a giant
			// canvas read from the text), the advice is Read, which reads it
			// as text (readFileLines).
			return Fail(ClassInvalidInput, "%s bir %s imzasıyla başlıyor ama görsel değil, metin gibi görünüyor; içeriğini okumak için %s kullan",
				in.Path, mediaFormatName(kind.mime), ToolRead)
		}
		return res
	case kind.media:
		return Fail(ClassInvalidInput, "%s: %s", in.Path, unsupportedMediaAdvice(kind.mime))
	default:
		return Fail(ClassInvalidInput, "%s görsel değil (%s); %s yalnız PNG, JPEG, GIF ve WebP okur", in.Path, kind.label, ToolReadMediaFile)
	}
}

// resolveRegularFile is the path half Read and ReadMediaFile share: resolve
// through the workdir (roots, grants, secret paths, symlinks), then require
// an existing regular file.
func (w *Workdir) resolveRegularFile(path string) (string, os.FileInfo, Result, bool) {
	abs, err := w.Resolve(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil, w.notFoundWithSuggestions(path), false
		}
		return "", nil, resolveFailure(path, err), false
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", nil, w.notFoundWithSuggestions(path), false
	}
	if info.IsDir() {
		return "", nil, Fail(ClassInvalidInput, "%s bir dizin, dosya değil ("+ToolGlob+" veya "+ToolGrep+" kullan)", path), false
	}
	if !info.Mode().IsRegular() {
		return "", nil, Fail(ClassInvalidInput, "%s düzenli bir dosya değil", path), false
	}
	return abs, info, Result{}, true
}

// sniffImageMagic names an image from its leading bytes alone. Only strong
// signatures are listed: classifyHead runs this before its text test, and a
// weak one (BMP's "BM") would turn a text file into an image. BMP and ICO are
// still found later by http.DetectContentType once a file is binary anyway.
func sniffImageMagic(head []byte) string {
	switch {
	case bytes.HasPrefix(head, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png"
	case bytes.HasPrefix(head, []byte{0xFF, 0xD8, 0xFF}):
		return "image/jpeg"
	case bytes.HasPrefix(head, []byte("GIF87a")), bytes.HasPrefix(head, []byte("GIF89a")):
		return "image/gif"
	case len(head) >= 12 && string(head[:4]) == "RIFF" && string(head[8:12]) == "WEBP":
		return "image/webp"
	case bytes.HasPrefix(head, []byte("II*\x00")), bytes.HasPrefix(head, []byte("MM\x00*")):
		return "image/tiff"
	case len(head) >= 12 && string(head[4:8]) == "ftyp":
		switch string(head[8:12]) {
		case "heic", "heix", "hevc", "hevx", "heim", "heis":
			return "image/heic"
		case "mif1", "msf1":
			return "image/heif"
		case "avif", "avis":
			return "image/avif"
		}
	}
	return ""
}

func supportedImageMIME(mime string) bool {
	switch mime {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return true
	}
	return false
}

func looksLikeSVG(head []byte, ext string) bool {
	return ext == ".svg" || ext == ".svgz" || bytes.Contains(bytes.ToLower(head), []byte("<svg"))
}

// mediaFormatName is the short name a summary or an error uses.
func mediaFormatName(mime string) string {
	switch mime {
	case "image/png":
		return "PNG"
	case "image/jpeg":
		return "JPEG"
	case "image/gif":
		return "GIF"
	case "image/webp":
		return "WebP"
	case "image/heic":
		return "HEIC"
	case "image/heif":
		return "HEIF"
	case "image/avif":
		return "AVIF"
	case "image/tiff":
		return "TIFF"
	case "image/bmp":
		return "BMP"
	case "image/x-icon", "image/vnd.microsoft.icon":
		return "ICO"
	case "image/svg+xml":
		return "SVG"
	case "application/pdf":
		return "PDF"
	}
	return mime
}

// unsupportedMediaAdvice says what to do with an image or document the tools
// cannot show: convert it (macOS ships sips, the gateway's main platform), or
// read it as text when it is text.
func unsupportedMediaAdvice(mime string) string {
	switch mime {
	case "application/pdf":
		return "PDF için " + ToolRead + " kullan (" + strconv.Itoa(pdfPagesWithoutRange) + " sayfadan uzunsa pages ile, ör. pages: \"1-5\")"
	case "image/svg+xml":
		return "SVG görsel olarak okunamıyor (desteklenen: PNG, JPEG, GIF, WebP); SVG bir metin (XML) biçimi, içeriği için " +
			ToolRead + " kullan; görsel olarak görmek gerekiyorsa önce PNG'ye dönüştür (ör. `rsvg-convert -o <yeni>.png <yol>`)"
	}
	return fmt.Sprintf("%s görseli desteklenmiyor (desteklenen: PNG, JPEG, GIF, WebP); macOS'ta "+
		"`sips -s format png <yol> --out <yeni>.png` ile PNG'ye dönüştürüp yeniden oku", mediaFormatName(mime))
}

// shrinkAdvice is the command that brings an image within the limits, for the
// cases this package cannot do itself.
const shrinkAdvice = "macOS'ta `sips -Z 1568 -s format png <yol> --out <yeni>.png` ile küçültüp PNG'ye dönüştürerek yeniden oku"

// readImageFile reads a supported image at abs and returns it as a text
// summary (Output) plus MCP content blocks: the same summary as text, then
// the image. The image bytes never enter Output: everything that logs,
// streams or persists a tool result reads Output only. Content has two
// consumers: the MCP bridge's tools/call answer, and the native loop, which
// moves the image into its media store and keeps a reference (H2.9a-2).
//
// note, when set, is appended to the summary (Read uses it to say offset and
// limit were ignored).
//
// An image read is NOT recorded as a read for read-before-edit (H2.5a): the
// model saw pixels, not the file's text, so an Edit or Write of the same
// path must still read it as text first.
//
// The whole read, file bytes included, runs in a decode slot
// (mediaMaxConcurrentDecodes); a call canceled while it waits returns at
// once.
func readImageFile(ctx context.Context, display, abs, note string) Result {
	release, err := acquireMediaSlot(ctx)
	if err != nil {
		return Fail(ClassTimeout, "görsel okuma iptal edildi: %v", err)
	}
	defer release()
	f, err := os.Open(abs)
	if err != nil {
		return Fail(ClassNotFound, "%s: %v", display, err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, mediaMaxFileBytes+1))
	if err != nil {
		return Fail(ClassNotFound, "%s: %v", display, err)
	}
	if len(data) > mediaMaxFileBytes {
		return Fail(ClassInvalidInput, "%s: görsel dosyası çok büyük (en çok %s okunur); %s", display, humanSize(mediaMaxFileBytes), shrinkAdvice)
	}
	// Sniffed again on the bytes actually read: the file may have changed
	// since the caller looked at its head.
	mime := sniffImageMagic(data)
	if !supportedImageMIME(mime) {
		return Fail(ClassInvalidInput, "%s: dosya okunurken değişti ya da desteklenen bir görsel değil", display)
	}
	img, err := prepareImage(ctx, data, mime)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return Fail(ClassTimeout, "görsel okuma iptal edildi: %v", err)
		}
		var limit *mediaLimitError
		if errors.As(err, &limit) {
			return Fail(ClassInvalidInput, "%s: %s", display, limit.msg)
		}
		name := mediaFormatName(mime)
		return Fail(ClassInvalidInput, "%s: bozuk ya da okunamayan %s görseli (%v); dosya %s imzasıyla başlıyor ama görsel olarak "+
			"çözülemedi: kesilmiş ya da yanlış türde olabilir, türünü `file <yol>` ile denetle ya da görseli yeniden üret",
			display, name, err, name)
	}

	summary := fmt.Sprintf("%s: %s görsel, %d×%d piksel, %s", display, mediaFormatName(mime), img.srcW, img.srcH, humanSize(int64(len(data))))
	if img.animated {
		summary += fmt.Sprintf("; animasyonlu GIF, yalnız ilk kare verildi (%s olarak)", mediaFormatName(img.mime))
	}
	if img.resized {
		summary += fmt.Sprintf("; sınırı aştığı için küçültüldü: %d×%d piksel, %s, %s (sınır: uzun kenar %d piksel, %s)",
			img.w, img.h, mediaFormatName(img.mime), humanSize(int64(len(img.data))), mediaMaxLongEdge, humanSize(mediaMaxBytes))
	}
	if note != "" {
		summary += "; " + note
	}
	return imageResult(summary, img.data, img.mime)
}

// imageResult builds the Result shape every image read returns.
func imageResult(summary string, data []byte, mime string) Result {
	return Result{Output: summary, Content: []json.RawMessage{mcpTextBlock(summary), mcpImageBlock(data, mime)}}
}

// mcpImageBlock is one MCP image content block.
func mcpImageBlock(data []byte, mime string) json.RawMessage {
	block, _ := json.Marshal(struct {
		Type     string `json:"type"`
		Data     string `json:"data"`
		MimeType string `json:"mimeType"`
	}{"image", base64.StdEncoding.EncodeToString(data), mime})
	return block
}

// HasImageContent reports whether r carries an MCP image block.
func (r Result) HasImageContent() bool {
	for _, c := range r.Content {
		var block struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(c, &block) == nil && block.Type == "image" {
			return true
		}
	}
	return false
}

// ImageBlock is one MCP image block of a Result, decoded.
type ImageBlock struct {
	MIME string
	Data []byte
	// Width and Height are read from the image header; 0 when it cannot be
	// read (an external tool's image in a format this package does not
	// parse).
	Width, Height int
}

// ImageBlocks returns r's MCP image blocks in order, decoded from base64. A
// block whose data is not valid base64 is skipped. The native loop stores
// these in its media store (H2.9a-2); the bridge passes Content on as is.
func (r Result) ImageBlocks() []ImageBlock {
	var out []ImageBlock
	for _, c := range r.Content {
		var block struct {
			Type     string `json:"type"`
			Data     string `json:"data"`
			MimeType string `json:"mimeType"`
		}
		if json.Unmarshal(c, &block) != nil || block.Type != "image" {
			continue
		}
		data, err := base64.StdEncoding.DecodeString(block.Data)
		if err != nil || len(data) == 0 {
			continue
		}
		w, h := imageSize(data, block.MimeType)
		out = append(out, ImageBlock{MIME: block.MimeType, Data: data, Width: w, Height: h})
	}
	return out
}

// imageSize reads an image's pixel size from its header, 0x0 when unknown.
func imageSize(data []byte, mime string) (int, int) {
	var (
		cfg image.Config
		err error
	)
	switch mime {
	case "image/png":
		cfg, err = png.DecodeConfig(bytes.NewReader(data))
	case "image/jpeg":
		cfg, err = jpeg.DecodeConfig(bytes.NewReader(data))
	case "image/gif":
		cfg, err = gif.DecodeConfig(bytes.NewReader(data))
	case "image/webp":
		w, h, _, werr := webpInfo(data)
		if werr != nil {
			return 0, 0
		}
		return w, h
	default:
		return 0, 0
	}
	if err != nil {
		return 0, 0
	}
	return cfg.Width, cfg.Height
}

// Notes the native loop appends to an image result's text when the model
// does not get the image (H2.9a-2): the model must not believe it saw it.
const (
	// NoImageInputNote: the session's model is known not to take image
	// input, or its adapter cannot send an image. It says what would help,
	// so the model can pass that on to the user.
	NoImageInputNote = "[not: bu model görsel girdiyi desteklemiyor; görsel modele verilmedi, yalnız yukarıdaki özet görüldü. Görselin görülmesi gerekiyorsa görsel destekleyen bir modele geçilmeli]"
	// UnknownImageInputNote: nothing says whether the session's model takes
	// image input (not in the model catalog, no answer from the provider),
	// so it is treated as not seeing.
	UnknownImageInputNote = "[not: bu modelin görsel desteği bilinmiyor, görsel modele verilmedi; yalnız yukarıdaki özet görüldü. Görselin görülmesi gerekiyorsa görsel desteği bilinen bir modele (Claude, gpt-5 / gpt-4.1 / gpt-4o ailesi, vision yetenekli bir Ollama modeli) geçilmeli]"
	// ImageNotStoredNote: the image could not be kept for the request (no
	// media store configured, or writing it failed).
	ImageNotStoredNote = "[not: görsel saklanamadığı için modele verilemedi; yalnız yukarıdaki özet görüldü]"
)

// mediaLimitError is a limit refusal with its own wording.
type mediaLimitError struct{ msg string }

func (e *mediaLimitError) Error() string { return e.msg }

// preparedImage is what the model is sent.
type preparedImage struct {
	data       []byte
	mime       string
	srcW, srcH int
	w, h       int
	resized    bool
	animated   bool
}

// prepareImage validates data and brings it within the limits. A PNG, JPEG or
// GIF is fully decoded even when it fits (a corrupt image sent to a provider
// fails the whole request, not just this call); one over the limits, and an
// animated GIF, is re-encoded with the standard library. WebP cannot be
// decoded without a new dependency, so it is passed on as is when it fits and
// refused when it does not.
//
// Everything that can refuse an image is decided from its header before a
// decoder allocates anything: pixel count, then the memory the decode would
// take (estimateDecodeBytes). The standard decoders do not watch ctx, so it
// is checked right before decoding and again right after.
func prepareImage(ctx context.Context, data []byte, mime string) (preparedImage, error) {
	var (
		cfg image.Config
		err error
	)
	switch mime {
	case "image/png":
		cfg, err = png.DecodeConfig(bytes.NewReader(data))
	case "image/jpeg":
		cfg, err = jpeg.DecodeConfig(bytes.NewReader(data))
	case "image/gif":
		cfg, err = gif.DecodeConfig(bytes.NewReader(data))
	case "image/webp":
		return prepareWebP(data)
	}
	if err != nil {
		return preparedImage{}, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return preparedImage{}, errors.New("geçersiz boyut")
	}
	if mulCapped(int64(cfg.Width), int64(cfg.Height)) > mediaMaxSourcePixels {
		return preparedImage{}, &mediaLimitError{fmt.Sprintf("görsel çok büyük: %d×%d piksel (en çok %d megapiksel çözülür); %s",
			cfg.Width, cfg.Height, mediaMaxSourcePixels/1_000_000, shrinkAdvice)}
	}
	if need := estimateDecodeBytes(data, mime, cfg); need > mediaMaxDecodeBytes {
		return preparedImage{}, &mediaLimitError{fmt.Sprintf("görsel çözmek için çok bellek gerekiyor: %d×%d piksel, tahminen %d MiB "+
			"(en çok %d MiB; yüksek bit derinliği ya da progresif JPEG daha çok ister); %s",
			cfg.Width, cfg.Height, need>>20, mediaMaxDecodeBytes>>20, shrinkAdvice)}
	}
	if err := ctx.Err(); err != nil {
		return preparedImage{}, err
	}
	if mediaDecodeStarted != nil {
		mediaDecodeStarted()
	}

	var (
		img      image.Image
		animated bool
	)
	switch mime {
	case "image/png":
		img, err = png.Decode(bytes.NewReader(data))
	case "image/jpeg":
		img, err = jpeg.Decode(bytes.NewReader(data))
	case "image/gif":
		img, animated, err = decodeGIFFirstFrame(data, cfg)
	}
	if err != nil {
		return preparedImage{}, err
	}
	if err := ctx.Err(); err != nil {
		return preparedImage{}, err
	}
	out := preparedImage{data: data, mime: mime, srcW: cfg.Width, srcH: cfg.Height, w: cfg.Width, h: cfg.Height, animated: animated}
	over := max(cfg.Width, cfg.Height) > mediaMaxLongEdge || len(data) > mediaMaxBytes
	if !over && !animated {
		return out, nil
	}

	// Lossless sources stay PNG (screenshots and diagrams keep sharp text);
	// a photo stays JPEG.
	asJPEG := mime == "image/jpeg"
	w, h := fitLongEdge(cfg.Width, cfg.Height, mediaMaxLongEdge)
	for {
		scaled := img
		if w != img.Bounds().Dx() || h != img.Bounds().Dy() {
			if scaled, err = scaleDown(ctx, img, w, h); err != nil {
				return preparedImage{}, err
			}
		}
		encoded, encMIME, err := encodeImage(scaled, asJPEG)
		if err != nil {
			return preparedImage{}, err
		}
		if len(encoded) > mediaMaxBytes && encMIME == "image/png" {
			// A noisy PNG can stay large at any size; JPEG almost never does.
			if encoded, encMIME, err = encodeImage(scaled, true); err != nil {
				return preparedImage{}, err
			}
		}
		if len(encoded) <= mediaMaxBytes {
			// An animated GIF within the limits is only re-encoded (first
			// frame); "resized" is for an image that was over them.
			out.data, out.mime, out.w, out.h, out.resized = encoded, encMIME, w, h, over
			return out, nil
		}
		if max(w, h) <= 64 {
			return preparedImage{}, &mediaLimitError{"görsel sınırın altına küçültülemedi; " + shrinkAdvice}
		}
		w, h = max(1, w*3/4), max(1, h*3/4)
	}
}

// estimateDecodeBytes is what reading this image would hold at its peak,
// from its header alone: the file itself, the image the standard decoder
// allocates, and a downscale's scratch. It follows how the Go decoders
// allocate:
//
//   - PNG: one image in the header's colour model (1 byte per pixel for a
//     palette or 8-bit grey up to 8 for 16-bit RGBA); an interlaced PNG
//     also builds each of its seven passes, about one image more.
//   - JPEG: one sample plane per component at its sampling factor (4:2:0
//     colour is 1.5 bytes per pixel); a progressive JPEG also keeps every
//     component's DCT coefficients as int32, 4 bytes per sample; a 4-
//     component (CMYK) JPEG is converted into a 4-byte-per-pixel copy.
//   - GIF: the first frame (paletted, at most the canvas) and the RGBA
//     canvas it may be composed onto (decodeGIFFirstFrame), on a copy of
//     the file cut after that frame.
//
// Header sizes go up to 2^31-1 per side, so every product and sum saturates
// at math.MaxInt64 (mulCapped, addCapped) instead of wrapping to a small or
// negative number that would pass the budget check; a size that is not
// positive counts as over any budget.
func estimateDecodeBytes(data []byte, mime string, cfg image.Config) int64 {
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return math.MaxInt64
	}
	px := mulCapped(int64(cfg.Width), int64(cfg.Height))
	decoded := mulCapped(px, 8) // unknown: the widest model
	switch mime {
	case "image/png":
		decoded = mulCapped(px, int64(pngBytesPerPixel(cfg.ColorModel)))
		if len(data) > 28 && data[28] == 1 { // IHDR interlace method: Adam7
			decoded = mulCapped(decoded, 2)
		}
	case "image/jpeg":
		decoded = jpegDecodeBytes(data, px)
	case "image/gif":
		decoded = addCapped(mulCapped(px, 5), int64(len(data)))
	}
	return addCapped(addCapped(int64(len(data)), decoded), mediaScratchBytes)
}

// mulCapped is a*b for non-negative a and b, math.MaxInt64 when the product
// would overflow; a negative operand also gives math.MaxInt64 (over any
// limit, never under one). The bound is checked by division before
// multiplying.
func mulCapped(a, b int64) int64 {
	if a < 0 || b < 0 {
		return math.MaxInt64
	}
	if a == 0 || b == 0 {
		return 0
	}
	if a > math.MaxInt64/b {
		return math.MaxInt64
	}
	return a * b
}

// addCapped is a+b for non-negative a and b, saturating like mulCapped.
func addCapped(a, b int64) int64 {
	if a < 0 || b < 0 || a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

func pngBytesPerPixel(m color.Model) int {
	switch m {
	case color.GrayModel:
		return 1
	case color.Gray16Model:
		return 2
	case color.RGBAModel, color.NRGBAModel:
		return 4
	case color.RGBA64Model, color.NRGBA64Model:
		return 8
	}
	if _, ok := m.(color.Palette); ok {
		return 1
	}
	return 8
}

// jpegDecodeBytes estimates a JPEG's decoded size from its frame header
// (SOFn: progressive or not, each component's sampling factors). A header
// it cannot read counts as the worst case Go decodes: progressive, three
// full-resolution components.
func jpegDecodeBytes(data []byte, px int64) int64 {
	progressive, comps, ok := jpegFrame(data)
	if !ok || len(comps) == 0 {
		return mulCapped(px, 3*(1+4))
	}
	hmax, vmax, sum := 1, 1, 0
	for _, c := range comps {
		hmax, vmax = max(hmax, c[0]), max(vmax, c[1])
	}
	for _, c := range comps {
		sum += c[0] * c[1]
	}
	perSample := int64(1)
	if progressive {
		perSample += 4
	}
	decoded := mulCapped(mulCapped(px, int64(sum)), perSample)
	if decoded == math.MaxInt64 {
		return decoded
	}
	decoded /= int64(hmax * vmax)
	if len(comps) == 4 {
		decoded = addCapped(decoded, mulCapped(px, 4))
	}
	return decoded
}

// jpegFrame walks a JPEG's marker segments to its frame header and returns
// whether it is progressive and each component's (H, V) sampling factors.
func jpegFrame(data []byte) (progressive bool, comps [][2]int, ok bool) {
	pos := 2 // after SOI
	for pos+4 <= len(data) {
		if data[pos] != 0xFF {
			return false, nil, false
		}
		marker := data[pos+1]
		if marker == 0xFF { // fill byte
			pos++
			continue
		}
		pos += 2
		if marker == 0x01 || (marker >= 0xD0 && marker <= 0xD8) { // no length
			continue
		}
		n := int(binary.BigEndian.Uint16(data[pos:]))
		if n < 2 || pos+n > len(data) {
			return false, nil, false
		}
		if marker >= 0xC0 && marker <= 0xCF && marker != 0xC4 && marker != 0xC8 && marker != 0xCC {
			seg := data[pos+2 : pos+n] // precision, height, width, count, then 3 bytes per component
			if len(seg) < 6 || len(seg) < 6+3*int(seg[5]) {
				return false, nil, false
			}
			for i := 0; i < int(seg[5]); i++ {
				hv := seg[6+3*i+1]
				comps = append(comps, [2]int{max(1, int(hv>>4)), max(1, int(hv&0x0f))})
			}
			return marker == 0xC2 || marker == 0xC6 || marker == 0xCA || marker == 0xCE, comps, true
		}
		pos += n
	}
	return false, nil, false
}

// decodeGIFFirstFrame returns a GIF's first frame as it appears on the
// logical screen. gif.Decode returns the first frame at its own bounds, and
// a frame may be smaller than the screen and offset on it; scaling that to
// the screen size would stretch and shift the picture. Only the first frame
// is decoded: the file is cut right after it (gifScan) and decoded with
// DecodeAll, which keeps the frame's bounds.
//
// Uncovered screen area is transparent, as every browser shows it; the
// background colour index the GIF89a specification mentions for it is
// ignored there too, and a model should see what a person does.
func decodeGIFFirstFrame(data []byte, cfg image.Config) (image.Image, bool, error) {
	frames, end := gifScan(data)
	if end == 0 {
		return nil, false, errors.New("GIF'te tam bir kare yok")
	}
	first := make([]byte, end+1)
	copy(first, data[:end])
	first[end] = 0x3B // trailer
	g, err := gif.DecodeAll(bytes.NewReader(first))
	if err != nil {
		return nil, false, err
	}
	if len(g.Image) == 0 {
		return nil, false, errors.New("GIF'te kare yok")
	}
	frame := g.Image[0]
	screen := image.Rect(0, 0, cfg.Width, cfg.Height)
	if frame.Bounds() == screen {
		return frame, frames > 1, nil
	}
	canvas := image.NewNRGBA(screen) // zero value: fully transparent
	draw.Draw(canvas, frame.Bounds(), frame, frame.Bounds().Min, draw.Src)
	return canvas, frames > 1, nil
}

// prepareWebP checks a WebP's header (size, animation) without decoding it.
func prepareWebP(data []byte) (preparedImage, error) {
	w, h, animated, err := webpInfo(data)
	if err != nil {
		return preparedImage{}, err
	}
	if animated {
		return preparedImage{}, &mediaLimitError{"animasyonlu WebP desteklenmiyor; " + shrinkAdvice}
	}
	if max(w, h) > mediaMaxLongEdge || len(data) > mediaMaxBytes {
		return preparedImage{}, &mediaLimitError{fmt.Sprintf("WebP görseli sınırı aşıyor (%d×%d piksel, %s; sınır: uzun kenar %d piksel, %s) "+
			"ve WebP burada küçültülemiyor; %s", w, h, humanSize(int64(len(data))), mediaMaxLongEdge, humanSize(mediaMaxBytes), shrinkAdvice)}
	}
	return preparedImage{data: data, mime: "image/webp", srcW: w, srcH: h, w: w, h: h}, nil
}

// webpInfo reads a WebP's canvas size from its first chunk (RIFF container,
// then VP8, VP8L or VP8X; see the WebP container specification).
func webpInfo(data []byte) (w, h int, animated bool, err error) {
	if len(data) < 30 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return 0, 0, false, errors.New("WebP başlığı eksik")
	}
	switch string(data[12:16]) {
	case "VP8 ":
		if data[23] != 0x9d || data[24] != 0x01 || data[25] != 0x2a {
			return 0, 0, false, errors.New("VP8 başlangıç kodu yok")
		}
		w = int(binary.LittleEndian.Uint16(data[26:28]) & 0x3fff)
		h = int(binary.LittleEndian.Uint16(data[28:30]) & 0x3fff)
	case "VP8L":
		if data[20] != 0x2f {
			return 0, 0, false, errors.New("VP8L imzası yok")
		}
		bits := binary.LittleEndian.Uint32(data[21:25])
		w = int(bits&0x3fff) + 1
		h = int((bits>>14)&0x3fff) + 1
	case "VP8X":
		animated = data[20]&0x02 != 0
		w = 1 + int(uint32(data[24])|uint32(data[25])<<8|uint32(data[26])<<16)
		h = 1 + int(uint32(data[27])|uint32(data[28])<<8|uint32(data[29])<<16)
	default:
		return 0, 0, false, errors.New("bilinmeyen WebP parçası")
	}
	if w <= 0 || h <= 0 {
		return 0, 0, false, errors.New("geçersiz boyut")
	}
	return w, h, animated, nil
}

// gifFrameCount counts a GIF's frames, stopping at 2 (see gifScan).
func gifFrameCount(data []byte) int {
	frames, _ := gifScan(data)
	return frames
}

// gifScan walks the GIF block structure, counting image descriptors and
// stopping at 2: gif.DecodeAll would decode every frame just to count them.
// firstEnd is the offset just past the first frame's image data, 0 when the
// stream holds no complete frame. A malformed stream counts what it got
// through.
func gifScan(data []byte) (frames, firstEnd int) {
	if len(data) < 13 {
		return 0, 0
	}
	pos := 13
	if data[10]&0x80 != 0 {
		pos += 3 << (int(data[10]&0x07) + 1)
	}
	skipSubBlocks := func() bool {
		for pos < len(data) {
			n := int(data[pos])
			pos++
			if n == 0 {
				return true
			}
			pos += n
		}
		return false
	}
	for pos < len(data) && frames < 2 {
		switch data[pos] {
		case 0x21: // extension: introducer, label, sub-blocks
			pos += 2
			if !skipSubBlocks() {
				return frames, firstEnd
			}
		case 0x2C: // image descriptor: 10 bytes, optional local table, LZW size, sub-blocks
			if pos+10 > len(data) {
				return frames, firstEnd
			}
			packed := data[pos+9]
			pos += 10
			if packed&0x80 != 0 {
				pos += 3 << (int(packed&0x07) + 1)
			}
			pos++ // LZW minimum code size
			if !skipSubBlocks() {
				return frames + 1, firstEnd
			}
			if frames == 0 {
				firstEnd = pos
			}
			frames++
		default: // trailer (0x3B) or garbage
			return frames, firstEnd
		}
	}
	return frames, firstEnd
}

// fitLongEdge scales w x h down so its long edge is at most edge, keeping the
// aspect ratio (rounded, at least 1 px). The short side is computed in
// int64: h*edge stays far below its range for any header size, while it
// could overflow a 32-bit int.
func fitLongEdge(w, h, edge int) (int, int) {
	if max(w, h) <= edge {
		return w, h
	}
	short := func(s, long int) int {
		return int(max(1, (int64(s)*int64(edge)+int64(long)/2)/int64(long)))
	}
	if w >= h {
		return edge, short(h, w)
	}
	return short(w, h), edge
}

// scaleDown resizes src to dw x dh (both no larger than src) by averaging
// each destination pixel's source area. The standard library has no scaler
// (golang.org/x/image/draw would be a new dependency); a box filter is exact
// for downscaling and good enough for a model's eyes. Averaging premultiplied
// RGBA keeps transparent edges from darkening.
func scaleDown(ctx context.Context, src image.Image, dw, dh int) (*image.RGBA, error) {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	xs := make([]int, dw+1)
	for i := 0; i <= dw; i++ {
		xs[i] = i * sw / dw
	}
	for dy := 0; dy < dh; dy++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		y0, y1 := dy*sh/dh, (dy+1)*sh/dh
		if y1 <= y0 {
			y1 = y0 + 1
		}
		for dx := 0; dx < dw; dx++ {
			x0, x1 := xs[dx], xs[dx+1]
			if x1 <= x0 {
				x1 = x0 + 1
			}
			var r, g, bl, a uint64
			for y := y0; y < y1; y++ {
				for x := x0; x < x1; x++ {
					cr, cg, cb, ca := src.At(b.Min.X+x, b.Min.Y+y).RGBA()
					r, g, bl, a = r+uint64(cr), g+uint64(cg), bl+uint64(cb), a+uint64(ca)
				}
			}
			n := uint64((x1 - x0) * (y1 - y0))
			off := dst.PixOffset(dx, dy)
			dst.Pix[off+0] = uint8(r / n >> 8)
			dst.Pix[off+1] = uint8(g / n >> 8)
			dst.Pix[off+2] = uint8(bl / n >> 8)
			dst.Pix[off+3] = uint8(a / n >> 8)
		}
	}
	return dst, nil
}

// encodeImage writes img as PNG, or as JPEG when asJPEG is set; JPEG has no
// alpha, so transparent pixels are composited onto white first (left as is
// they would turn black).
func encodeImage(img image.Image, asJPEG bool) ([]byte, string, error) {
	var buf bytes.Buffer
	if !asJPEG {
		if err := png.Encode(&buf, img); err != nil {
			return nil, "", err
		}
		return buf.Bytes(), "image/png", nil
	}
	if err := jpeg.Encode(&buf, flattenOnWhite(img), &jpeg.Options{Quality: mediaJPEGQuality}); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), "image/jpeg", nil
}

func flattenOnWhite(img image.Image) image.Image {
	if opaque, ok := img.(interface{ Opaque() bool }); ok && opaque.Opaque() {
		return img
	}
	b := img.Bounds()
	out := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			r, g, bl, a := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
			// Premultiplied: over white is c + (1 - a) * white.
			off := out.PixOffset(x, y)
			out.Pix[off+0] = uint8((r + 0xffff - a) >> 8)
			out.Pix[off+1] = uint8((g + 0xffff - a) >> 8)
			out.Pix[off+2] = uint8((bl + 0xffff - a) >> 8)
			out.Pix[off+3] = 0xff
		}
	}
	return out
}
