package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// --- fixtures, all generated here ---

func testImage(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.NRGBA{R: 220, G: 30, B: 30, A: 255} // red left half
			if x >= w/2 {
				c = color.NRGBA{R: 30, G: 60, B: 220, A: 255} // blue right half
			}
			img.SetNRGBA(x, y, c)
		}
	}
	return img
}

func pngBytes(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func jpegBytes(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func gifBytes(t *testing.T, w, h, frames int) []byte {
	t.Helper()
	pal := color.Palette{color.White, color.Black, color.NRGBA{R: 255, A: 255}}
	anim := &gif.GIF{}
	for i := 0; i < frames; i++ {
		f := image.NewPaletted(image.Rect(0, 0, w, h), pal)
		for x := 0; x < w; x++ {
			f.SetColorIndex(x, i%h, uint8(1+i%2))
		}
		anim.Image = append(anim.Image, f)
		anim.Delay = append(anim.Delay, 10)
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, anim); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// webpLossless is a VP8L header for a w x h canvas. The tool never decodes
// WebP, so the payload after the header is filler.
func webpLossless(w, h int) []byte {
	payload := make([]byte, 5, 64)
	payload[0] = 0x2f
	binary.LittleEndian.PutUint32(payload[1:], uint32(w-1)|uint32(h-1)<<14)
	payload = append(payload, bytes.Repeat([]byte{0x11}, 40)...)
	return riffWebP("VP8L", payload)
}

// webpExtended is a VP8X header; flags 0x02 marks an animation.
func webpExtended(w, h int, flags byte) []byte {
	payload := make([]byte, 10)
	payload[0] = flags
	payload[4], payload[5], payload[6] = byte(w-1), byte((w-1)>>8), byte((w-1)>>16)
	payload[7], payload[8], payload[9] = byte(h-1), byte((h-1)>>8), byte((h-1)>>16)
	return riffWebP("VP8X", append(payload, bytes.Repeat([]byte{0x22}, 20)...))
}

func riffWebP(chunk string, payload []byte) []byte {
	var b bytes.Buffer
	b.WriteString("RIFF")
	_ = binary.Write(&b, binary.LittleEndian, uint32(4+8+len(payload)))
	b.WriteString("WEBP")
	b.WriteString(chunk)
	_ = binary.Write(&b, binary.LittleEndian, uint32(len(payload)))
	b.Write(payload)
	return b.Bytes()
}

// pngHeaderOnly is a PNG signature plus a valid IHDR declaring w x h and
// nothing else: enough for DecodeConfig, a decompression-bomb stand-in.
func pngHeaderOnly(w, h int) []byte {
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:], uint32(w))
	binary.BigEndian.PutUint32(ihdr[4:], uint32(h))
	ihdr[8], ihdr[9] = 8, 6 // 8-bit RGBA
	var b bytes.Buffer
	b.WriteString("\x89PNG\r\n\x1a\n")
	_ = binary.Write(&b, binary.BigEndian, uint32(len(ihdr)))
	chunk := append([]byte("IHDR"), ihdr...)
	b.Write(chunk)
	_ = binary.Write(&b, binary.BigEndian, crc32.ChecksumIEEE(chunk))
	return b.Bytes()
}

func writeBytes(t *testing.T, root, rel string, data []byte) string {
	t.Helper()
	return writeFixture(t, root, rel, string(data))
}

func readMedia(t *testing.T, w *Workdir, path string) Result {
	t.Helper()
	return run(t, NewReadMediaFile(w), map[string]any{"path": path})
}

type imageBlock struct {
	Type     string `json:"type"`
	Data     string `json:"data"`
	MimeType string `json:"mimeType"`
	Text     string `json:"text"`
}

// wantImage checks the Result shape every image read must have and returns
// the image block's decoded bytes and MIME type.
func wantImage(t *testing.T, res Result) ([]byte, string) {
	t.Helper()
	if res.IsError {
		t.Fatalf("unexpected failure: %s", res.Output)
	}
	if len(res.Content) != 2 {
		t.Fatalf("Content has %d blocks, want text + image", len(res.Content))
	}
	var text, img imageBlock
	if err := json.Unmarshal(res.Content[0], &text); err != nil || text.Type != "text" || text.Text != res.Output {
		t.Fatalf("first block = %s, want a text block equal to Output %q", res.Content[0], res.Output)
	}
	if err := json.Unmarshal(res.Content[1], &img); err != nil || img.Type != "image" {
		t.Fatalf("second block = %.200s, want an image block", res.Content[1])
	}
	data, err := base64.StdEncoding.DecodeString(img.Data)
	if err != nil {
		t.Fatalf("image data is not base64: %v", err)
	}
	if len(data) > mediaMaxBytes {
		t.Fatalf("image is %d bytes, over mediaMaxBytes %d", len(data), mediaMaxBytes)
	}
	// The bytes are never in the text the rest of the system reads.
	if strings.Contains(res.Output, img.Data[:min(len(img.Data), 32)]) || len(res.Output) > 1000 {
		t.Fatalf("Output carries image data: %.300q", res.Output)
	}
	return data, img.MimeType
}

func decodedSize(t *testing.T, data []byte) (int, int) {
	t.Helper()
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("returned image does not decode: %v", err)
	}
	return cfg.Width, cfg.Height
}

// --- tests ---

func TestReadMediaFileReturnsEachSupportedFormat(t *testing.T) {
	w, root := newTestWorkdir(t)
	cases := []struct {
		name, mime, label string
		data              []byte
		dims              string
	}{
		{"a.png", "image/png", "PNG", pngBytes(t, testImage(40, 20)), "40×20 piksel"},
		{"b.jpg", "image/jpeg", "JPEG", jpegBytes(t, testImage(40, 20)), "40×20 piksel"},
		{"c.gif", "image/gif", "GIF", gifBytes(t, 30, 10, 1), "30×10 piksel"},
		{"d.webp", "image/webp", "WebP", webpLossless(64, 32), "64×32 piksel"},
	}
	for _, tc := range cases {
		writeBytes(t, root, tc.name, tc.data)
		res := readMedia(t, w, tc.name)
		data, mime := wantImage(t, res)
		if mime != tc.mime {
			t.Errorf("%s: mimeType = %q, want %q", tc.name, mime, tc.mime)
		}
		if !bytes.Equal(data, tc.data) {
			t.Errorf("%s: an image within the limits must be passed on byte for byte", tc.name)
		}
		for _, want := range []string{tc.name, tc.label + " görsel", tc.dims, humanSize(int64(len(tc.data)))} {
			if !strings.Contains(res.Output, want) {
				t.Errorf("%s: summary %q lacks %q", tc.name, res.Output, want)
			}
		}
		if strings.Contains(res.Output, "küçültüldü") {
			t.Errorf("%s: nothing was resized: %q", tc.name, res.Output)
		}
	}
}

func TestReadMediaFileTypeComesFromContentNotExtension(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeBytes(t, root, "photo.jpg", pngBytes(t, testImage(8, 8)))
	writeBytes(t, root, "noext", jpegBytes(t, testImage(8, 8)))

	if _, mime := wantImage(t, readMedia(t, w, "photo.jpg")); mime != "image/png" {
		t.Fatalf("a PNG named .jpg went out as %q", mime)
	}
	if _, mime := wantImage(t, readMedia(t, w, "noext")); mime != "image/jpeg" {
		t.Fatalf("a JPEG without extension went out as %q", mime)
	}
}

func TestReadMediaFileRefusesWhatItCannotShow(t *testing.T) {
	w, root := newTestWorkdir(t)
	cases := []struct {
		name, content string
		want          []string
	}{
		{"a.heic", "\x00\x00\x00\x18ftypheic\x00\x00\x00\x00mif1heic", []string{"HEIC görseli desteklenmiyor", "sips -s format png"}},
		{"a.heif", "\x00\x00\x00\x18ftypmif1\xff\xfe", []string{"HEIF", "sips -s format png"}},
		{"a.avif", "\x00\x00\x00\x1cftypavif\xff\xfe", []string{"AVIF", "sips -s format png"}},
		{"a.tiff", "II*\x00\x08\x00\x00\x00\xff\xfe\xfd", []string{"TIFF", "sips -s format png"}},
		{"a.bmp", "BM\x3a\x00\x00\x00\x00\x00\x00\x00\x36\x00\x00\x00", []string{"BMP", "sips -s format png"}},
		{"tiff.png", "MM\x00*\x00\x00\x00\x08\xff", []string{"TIFF"}},
		{"logo.svg", `<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg"></svg>`, []string{"SVG", "Read kullan"}},
		{"d.pdf", "%PDF-1.7\n%\xE2\xE3\xCF\xD3\n1 0 obj\n", []string{"PDF için Read kullan", "pages"}},
		// An all-ASCII PDF is valid UTF-8 text to the sniffer; its header
		// still makes it a PDF (H2.9a-3).
		{"ascii.pdf", "%PDF-1.4\n1 0 obj\n<< /Type /Catalog >>\nendobj\n", []string{"PDF için Read kullan"}},
		{"notes.txt", "merhaba\n", []string{"metin dosyası", "Read kullan"}},
		{"blob.bin", "abc\x00def", []string{"görsel değil", "PNG, JPEG, GIF ve WebP"}},
	}
	for _, tc := range cases {
		writeFixture(t, root, tc.name, tc.content)
		res := readMedia(t, w, tc.name)
		if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+": ") {
			t.Errorf("%s: result = %q (error=%v), want invalid_input", tc.name, res.Output, res.IsError)
		}
		for _, want := range tc.want {
			if !strings.Contains(res.Output, want) {
				t.Errorf("%s: %q lacks %q", tc.name, res.Output, want)
			}
		}
		if len(res.Content) != 0 {
			t.Errorf("%s: a refusal carries content blocks", tc.name)
		}
	}
}

func TestReadMediaFileUsesReadsPathRules(t *testing.T) {
	w, root := newTestWorkdir(t)
	img := pngBytes(t, testImage(4, 4))
	writeBytes(t, root, "img/ok.png", img)
	writeBytes(t, root, ".secrets/shot.png", img)
	outside := t.TempDir()
	writeBytes(t, outside, "out.png", img)
	if err := os.Symlink(filepath.Join(outside, "out.png"), filepath.Join(root, "escape.png")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "img/ok.png"), filepath.Join(root, "alias.png")); err != nil {
		t.Fatal(err)
	}

	wantClass(t, readMedia(t, w, "img"), ClassInvalidInput) // a directory
	wantClass(t, readMedia(t, w, "missing.png"), ClassNotFound)
	wantClass(t, readMedia(t, w, ".secrets/shot.png"), ClassDenied)
	wantClass(t, readMedia(t, w, filepath.Join(outside, "out.png")), ClassOutsideWorkdir)
	wantClass(t, readMedia(t, w, "escape.png"), ClassOutsideWorkdir)
	wantClass(t, run(t, NewReadMediaFile(w), map[string]any{}), ClassInvalidInput)
	wantClass(t, run(t, NewReadMediaFile(w), map[string]any{"path": "img/ok.png", "offset": 2}), ClassInvalidInput)
	if _, mime := wantImage(t, readMedia(t, w, "alias.png")); mime != "image/png" {
		t.Fatalf("a symlink inside the workdir must resolve like Read: %s", mime)
	}
	// Each of these mirrors Read on the same path.
	for _, p := range []string{"img", "missing.png", ".secrets/shot.png", "escape.png"} {
		r, m := read(t, w, p), readMedia(t, w, p)
		if r.IsError != m.IsError || strings.SplitN(r.Output, ":", 2)[0] != strings.SplitN(m.Output, ":", 2)[0] {
			t.Errorf("%s: Read = %q, ReadMediaFile = %q", p, r.Output, m.Output)
		}
	}
}

func TestReadMediaFileShrinksOversizedImagesKeepingAspect(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeBytes(t, root, "wide.png", pngBytes(t, testImage(3000, 1000)))
	writeBytes(t, root, "tall.jpg", jpegBytes(t, testImage(1000, 2400)))

	res := readMedia(t, w, "wide.png")
	data, mime := wantImage(t, res)
	if gw, gh := decodedSize(t, data); mime != "image/png" || gw != 1568 || gh != 523 {
		t.Fatalf("wide PNG became %s %dx%d, want image/png 1568x523", mime, gw, gh)
	}
	for _, want := range []string{"3000×1000 piksel", "küçültüldü: 1568×523 piksel, PNG", "uzun kenar 1568"} {
		if !strings.Contains(res.Output, want) {
			t.Errorf("summary %q lacks %q", res.Output, want)
		}
	}
	// The colours survive: left red, right blue.
	img, _ := png.Decode(bytes.NewReader(data))
	if r, _, b, _ := img.At(100, 200).RGBA(); r>>8 < 200 || b>>8 > 60 {
		t.Errorf("left side is not red after scaling")
	}
	if r, _, b, _ := img.At(1400, 200).RGBA(); r>>8 > 60 || b>>8 < 200 {
		t.Errorf("right side is not blue after scaling")
	}

	data, mime = wantImage(t, readMedia(t, w, "tall.jpg"))
	if gw, gh := decodedSize(t, data); mime != "image/jpeg" || gw != 653 || gh != 1568 {
		t.Fatalf("tall JPEG became %s %dx%d, want image/jpeg 653x1568", mime, gw, gh)
	}
}

func TestReadMediaFileFitsTheByteLimit(t *testing.T) {
	w, root := newTestWorkdir(t)
	// Noise does not compress: a 1500x1500 RGBA PNG is ~9 MB while within
	// the pixel limit, so only the byte limit forces a re-encode.
	noise := image.NewNRGBA(image.Rect(0, 0, 1500, 1500))
	rand.New(rand.NewSource(1)).Read(noise.Pix)
	raw := pngBytes(t, noise)
	if len(raw) <= mediaMaxBytes {
		t.Fatalf("fixture is only %d bytes", len(raw))
	}
	writeBytes(t, root, "noise.png", raw)

	res := readMedia(t, w, "noise.png")
	data, mime := wantImage(t, res)
	if mime != "image/jpeg" || !strings.Contains(res.Output, "küçültüldü") {
		t.Fatalf("got %s, summary %q; want a JPEG fallback under the limit", mime, res.Output)
	}
	if gw, gh := decodedSize(t, data); gw != gh {
		t.Fatalf("aspect changed: %dx%d", gw, gh)
	}
}

func TestReadMediaFileRefusesBeyondTheInputLimits(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeBytes(t, root, "bomb.png", pngHeaderOnly(8000, 8000))
	res := readMedia(t, w, "bomb.png")
	wantClass(t, res, ClassInvalidInput)
	if !strings.Contains(res.Output, "8000×8000") || !strings.Contains(res.Output, "sips -Z 1568") {
		t.Fatalf("pixel limit refusal = %q", res.Output)
	}

	huge := filepath.Join(root, "huge.png")
	writeBytes(t, root, "huge.png", []byte("\x89PNG\r\n\x1a\n"))
	if err := os.Truncate(huge, mediaMaxFileBytes+1); err != nil { // sparse
		t.Fatal(err)
	}
	res = readMedia(t, w, "huge.png")
	wantClass(t, res, ClassInvalidInput)
	if !strings.Contains(res.Output, "çok büyük") {
		t.Fatalf("file size refusal = %q", res.Output)
	}
}

func TestReadMediaFileRejectsCorruptImages(t *testing.T) {
	w, root := newTestWorkdir(t)
	good := pngBytes(t, testImage(20, 20))
	writeBytes(t, root, "cut.png", good[:len(good)/2])
	writeBytes(t, root, "junk.png", append([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), bytes.Repeat([]byte{1}, 100)...))
	writeBytes(t, root, "bad.jpg", []byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 0x10, 'J', 'F', 'I', 'F', 0, 1})
	writeBytes(t, root, "bad.webp", []byte("RIFF\x10\x00\x00\x00WEBPVP8L"))
	for _, name := range []string{"cut.png", "junk.png", "bad.jpg", "bad.webp"} {
		res := readMedia(t, w, name)
		wantClass(t, res, ClassInvalidInput)
		if !strings.Contains(res.Output, "bozuk ya da okunamayan") {
			t.Errorf("%s: %q", name, res.Output)
		}
	}
}

func TestReadMediaFileWebPBeyondLimitsIsRefused(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeBytes(t, root, "big.webp", webpLossless(2000, 100))
	writeBytes(t, root, "anim.webp", webpExtended(100, 100, 0x02))
	writeBytes(t, root, "still.webp", webpExtended(300, 200, 0x00))

	res := readMedia(t, w, "big.webp")
	wantClass(t, res, ClassInvalidInput)
	if !strings.Contains(res.Output, "2000×100") || !strings.Contains(res.Output, "WebP burada küçültülemiyor") {
		t.Fatalf("oversized WebP = %q", res.Output)
	}
	if res := readMedia(t, w, "anim.webp"); !strings.Contains(res.Output, "animasyonlu WebP") {
		t.Fatalf("animated WebP = %q", res.Output)
	}
	if !strings.Contains(readMedia(t, w, "still.webp").Output, "300×200 piksel") {
		t.Fatal("VP8X canvas size not read")
	}
}

func TestReadMediaFileAnimatedGIFGivesTheFirstFrame(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeBytes(t, root, "anim.gif", gifBytes(t, 40, 20, 3))
	writeBytes(t, root, "still.gif", gifBytes(t, 40, 20, 1))

	res := readMedia(t, w, "anim.gif")
	data, mime := wantImage(t, res)
	if mime != "image/png" || !strings.Contains(res.Output, "animasyonlu GIF, yalnız ilk kare") {
		t.Fatalf("animated GIF = %s, %q", mime, res.Output)
	}
	if gw, gh := decodedSize(t, data); gw != 40 || gh != 20 {
		t.Fatalf("first frame is %dx%d", gw, gh)
	}
	if strings.Contains(res.Output, "küçültüldü") {
		t.Fatalf("a GIF within the limits is not 'resized': %q", res.Output)
	}
	if _, mime := wantImage(t, readMedia(t, w, "still.gif")); mime != "image/gif" {
		t.Fatalf("a still GIF must stay a GIF, got %s", mime)
	}
}

func TestGIFFrameCount(t *testing.T) {
	for frames := 1; frames <= 3; frames++ {
		got := gifFrameCount(gifBytes(t, 5, 5, frames))
		if want := min(frames, 2); got != want {
			t.Errorf("%d frames counted as %d, want %d", frames, got, want)
		}
	}
	if gifFrameCount([]byte("GIF89a")) != 0 {
		t.Error("a truncated GIF has no frames")
	}
}

// Read on a supported image returns exactly what ReadMediaFile does.
func TestReadReturnsImagesLikeReadMediaFile(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeBytes(t, root, "shot.png", pngBytes(t, testImage(30, 30)))

	viaRead, viaMedia := read(t, w, "shot.png"), readMedia(t, w, "shot.png")
	readData, readMIME := wantImage(t, viaRead)
	mediaData, mediaMIME := wantImage(t, viaMedia)
	if viaRead.Output != viaMedia.Output || readMIME != mediaMIME || !bytes.Equal(readData, mediaData) {
		t.Fatalf("Read = %q (%s), ReadMediaFile = %q (%s)", viaRead.Output, readMIME, viaMedia.Output, mediaMIME)
	}

	paged := run(t, NewReadFile(w), map[string]any{"path": "shot.png", "offset": 5, "limit": 10})
	wantImage(t, paged)
	if !strings.Contains(paged.Output, "offset/limit görsel dosyada yok sayıldı") {
		t.Fatalf("paged Read on an image = %q", paged.Output)
	}

	// A corrupt image fails the same way through both tools.
	writeBytes(t, root, "cut.png", pngBytes(t, testImage(30, 30))[:40])
	if r, m := read(t, w, "cut.png"), readMedia(t, w, "cut.png"); r.Output != m.Output || !r.IsError {
		t.Fatalf("corrupt image: Read = %q, ReadMediaFile = %q", r.Output, m.Output)
	}
}

// H2.5a: seeing an image is not reading the file; Edit and Write still need a
// text Read first.
func TestImageReadIsNotAReadRecord(t *testing.T) {
	for _, tool := range []string{ToolRead, ToolReadMediaFile} {
		t.Run(tool, func(t *testing.T) {
			w, root := newTracked(t)
			writeBytes(t, root, "shot.png", pngBytes(t, testImage(8, 8)))
			var res Result
			if tool == ToolRead {
				res = read(t, w, "shot.png")
			} else {
				res = readMedia(t, w, "shot.png")
			}
			wantImage(t, res)
			wantClass(t, write(t, w, "shot.png", "x"), ClassNotRead)
			wantClass(t, edit(t, w, "shot.png", "PNG", "GIF"), ClassNotRead)
		})
	}
}

func TestReadMediaFileIsReadOnlyAndParallelSafe(t *testing.T) {
	w, _ := newTestWorkdir(t)
	tool := NewReadMediaFile(w)
	if !IsReadOnly(tool) || !IsParallelSafe(tool) {
		t.Fatal("ReadMediaFile must be read-only and parallel-safe, like Read")
	}
	var schema struct {
		Properties           map[string]any `json:"properties"`
		Required             []string       `json:"required"`
		AdditionalProperties bool           `json:"additionalProperties"`
	}
	if err := json.Unmarshal(tool.Schema().Parameters, &schema); err != nil {
		t.Fatal(err)
	}
	if len(schema.Properties) != 1 || schema.Properties["path"] == nil || schema.AdditionalProperties {
		t.Fatalf("schema = %s, want path only", tool.Schema().Parameters)
	}
}

// The repeat warning is in Output for the native loop and an extra text block
// for the bridge, which forwards Content instead of Output.
func TestRepeatWarningReachesRichContent(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeBytes(t, root, "shot.png", pngBytes(t, testImage(8, 8)))
	reg := NewRegistry()
	reg.Register(NewReadMediaFile(w))
	call := Call{ID: "c", Name: ToolReadMediaFile, Input: json.RawMessage(`{"path":"shot.png"}`)}
	var res Result
	for i := 0; i < repeatWarnAt; i++ {
		res = reg.Dispatch(context.Background(), call)
	}
	if !strings.Contains(res.Output, "aynı argümanlarla 3. kez") || len(res.Content) != 3 {
		t.Fatalf("Output = %q, %d blocks", res.Output, len(res.Content))
	}
	var last imageBlock
	if err := json.Unmarshal(res.Content[2], &last); err != nil || last.Type != "text" || !strings.Contains(last.Text, "3. kez") {
		t.Fatalf("last block = %s", res.Content[2])
	}
}

func TestResultHasImageContent(t *testing.T) {
	if Ok("x").HasImageContent() {
		t.Fatal("plain result")
	}
	text := Result{Content: []json.RawMessage{json.RawMessage(`{"type":"text","text":"a"}`)}}
	if text.HasImageContent() {
		t.Fatal("text-only rich result")
	}
	if !imageResult("s", []byte{1}, "image/png").HasImageContent() {
		t.Fatal("image result")
	}
}

// A file outside the workdir asks for the same read-only folder grant as Read
// (fs_access r), and the grant then lets the image through.
func TestReadMediaFileOutsideTheWorkdirAsksLikeRead(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	work, other := filepath.Join(base, "work"), filepath.Join(base, "other")
	for _, dir := range []string{work, other} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	target := filepath.Join(other, "shot.png")
	writeBytes(t, other, "shot.png", pngBytes(t, testImage(4, 4)))
	wd, err := NewWorkdir(work)
	if err != nil {
		t.Fatal(err)
	}
	wd.ConfigurePathAccess([]string{base})
	input, _ := json.Marshal(map[string]any{"path": target})

	readRoot, readWrite, readErr := wd.PathAccessTarget(Call{Name: ToolRead, Input: input})
	root, write, err := wd.PathAccessTarget(Call{Name: ToolReadMediaFile, Input: input})
	if err != nil || readErr != nil || root == "" || root != readRoot || write || readWrite {
		t.Fatalf("ReadMediaFile target = %q/%v/%v, Read = %q/%v/%v", root, write, err, readRoot, readWrite, readErr)
	}
	wantClass(t, readMedia(t, wd, target), ClassOutsideWorkdir)
	if err := wd.GrantRoot(root, false); err != nil {
		t.Fatal(err)
	}
	wantImage(t, readMedia(t, wd, target))
}
