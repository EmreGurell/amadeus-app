package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// pngHeader is a PNG signature plus a valid IHDR and nothing else: enough
// for DecodeConfig, so it reaches every header check and then fails to
// decode.
func pngHeader(w, h int, depth, colorType, interlace byte) []byte {
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:], uint32(w))
	binary.BigEndian.PutUint32(ihdr[4:], uint32(h))
	ihdr[8], ihdr[9], ihdr[12] = depth, colorType, interlace
	var b bytes.Buffer
	b.WriteString("\x89PNG\r\n\x1a\n")
	_ = binary.Write(&b, binary.BigEndian, uint32(len(ihdr)))
	chunk := append([]byte("IHDR"), ihdr...)
	b.Write(chunk)
	_ = binary.Write(&b, binary.BigEndian, crc32.ChecksumIEEE(chunk))
	return b.Bytes()
}

// countDecodes installs mediaDecodeStarted for one test.
func countDecodes(t *testing.T, fn func()) {
	t.Helper()
	mediaDecodeStarted = fn
	t.Cleanup(func() { mediaDecodeStarted = nil })
}

// The byte limit is Bedrock's 5 MB in decimal bytes, base64-encoded.
func TestMediaByteLimitIsFiveDecimalMegabytesOfBase64(t *testing.T) {
	if mediaMaxBase64Bytes != 5_000_000 || mediaMaxBytes != 3_750_000 {
		t.Fatalf("limits = %d base64 / %d raw", mediaMaxBase64Bytes, mediaMaxBytes)
	}
	if n := base64.StdEncoding.EncodedLen(mediaMaxBytes); n != mediaMaxBase64Bytes {
		t.Fatalf("raw limit encodes to %d", n)
	}
	if n := base64.StdEncoding.EncodedLen(mediaMaxBytes + 1); n <= mediaMaxBase64Bytes {
		t.Fatalf("one byte over encodes to %d, within the limit", n)
	}

	// A JPEG padded after its end marker (decoders stop there) to exactly
	// the limit goes out untouched; one byte more is re-encoded under it.
	w, root := newTestWorkdir(t)
	small := jpegBytes(t, testImage(40, 40))
	pad := func(n int) []byte { return append(append([]byte(nil), small...), make([]byte, n-len(small))...) }
	writeBytes(t, root, "at.jpg", pad(mediaMaxBytes))
	writeBytes(t, root, "over.jpg", pad(mediaMaxBytes+1))

	res := readMedia(t, w, "at.jpg")
	data, _ := wantImage(t, res)
	if len(data) != mediaMaxBytes || strings.Contains(res.Output, "küçültüldü") {
		t.Fatalf("at the limit: %d bytes, %q", len(data), res.Output)
	}
	res = readMedia(t, w, "over.jpg")
	data, _ = wantImage(t, res)
	if len(data) >= mediaMaxBytes || !strings.Contains(res.Output, "küçültüldü") {
		t.Fatalf("one byte over: %d bytes, %q", len(data), res.Output)
	}
	if b64 := base64.StdEncoding.EncodedLen(len(data)); b64 > 5_000_000 {
		t.Fatalf("base64 is %d bytes", b64)
	}
}

// However many calls run, at most mediaMaxConcurrentDecodes decode at once.
func TestReadMediaFileDecodesAtMostTwoAtOnce(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeBytes(t, root, "shot.png", pngBytes(t, testImage(30, 30)))

	entered, release := make(chan struct{}, 16), make(chan struct{})
	var active, peak atomic.Int32
	countDecodes(t, func() {
		n := active.Add(1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		entered <- struct{}{}
		<-release
		active.Add(-1)
	})

	const calls = 8
	var wg sync.WaitGroup
	results := make([]Result, calls)
	for i := range calls {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = NewReadMediaFile(w).Execute(context.Background(), []byte(`{"path":"shot.png"}`))
		}()
	}
	for range mediaMaxConcurrentDecodes {
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("decodes did not start")
		}
	}
	select {
	case <-entered:
		t.Fatalf("a decode started beyond the limit of %d", mediaMaxConcurrentDecodes)
	case <-time.After(150 * time.Millisecond):
	}
	close(release)
	wg.Wait()
	if p := peak.Load(); p != mediaMaxConcurrentDecodes {
		t.Fatalf("peak concurrent decodes = %d, want %d", p, mediaMaxConcurrentDecodes)
	}
	for i, res := range results {
		if res.IsError {
			t.Fatalf("call %d: %s", i, res.Output)
		}
	}
}

// A call waiting for a slot returns as soon as it is canceled, without
// decoding.
func TestReadMediaFileCanceledWhileWaitingReturnsAtOnce(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeBytes(t, root, "shot.png", pngBytes(t, testImage(30, 30)))
	for range mediaMaxConcurrentDecodes { // every slot busy
		mediaDecodeSlots <- struct{}{}
	}
	t.Cleanup(func() {
		for range mediaMaxConcurrentDecodes {
			<-mediaDecodeSlots
		}
	})
	var decodes atomic.Int32
	countDecodes(t, func() { decodes.Add(1) })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan Result, 1)
	go func() { done <- NewReadMediaFile(w).Execute(ctx, []byte(`{"path":"shot.png"}`)) }()
	select {
	case res := <-done:
		t.Fatalf("returned before a slot was free: %q", res.Output)
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	select {
	case res := <-done:
		wantClass(t, res, ClassTimeout)
	case <-time.After(time.Second):
		t.Fatal("a canceled call kept waiting for a slot")
	}

	// Already canceled: no wait at all, through either tool.
	for _, tool := range []Tool{NewReadMediaFile(w), NewReadFile(w)} {
		if res := tool.Execute(ctx, []byte(`{"path":"shot.png"}`)); !res.IsError || !strings.Contains(res.Output, "iptal") {
			t.Fatalf("%s, canceled = %q", tool.Name(), res.Output)
		}
	}
	if decodes.Load() != 0 {
		t.Fatalf("%d decodes after cancellation", decodes.Load())
	}
}

// The memory a decode would take is judged from the header: an image over
// the budget is refused before any decoder runs.
func TestReadMediaFileRefusesOverBudgetHeaderWithoutDecoding(t *testing.T) {
	w, root := newTestWorkdir(t)
	var decodes atomic.Int32
	countDecodes(t, func() { decodes.Add(1) })

	// 5000x5000 is exactly the pixel limit; at 16 bits per RGBA channel it
	// would take 200 MB.
	writeBytes(t, root, "deep.png", pngHeader(5000, 5000, 16, 6, 0))
	res := readMedia(t, w, "deep.png")
	wantClass(t, res, ClassInvalidInput)
	if !strings.Contains(res.Output, "çok bellek") || !strings.Contains(res.Output, "sips -Z 1568") {
		t.Fatalf("over-budget refusal = %q", res.Output)
	}
	if decodes.Load() != 0 {
		t.Fatal("an over-budget image was decoded")
	}

	// The same size at 8 bits passes the header checks and is decoded (and
	// fails, being a header only).
	writeBytes(t, root, "flat.png", pngHeader(5000, 5000, 8, 6, 0))
	if res := readMedia(t, w, "flat.png"); !strings.Contains(res.Output, "bozuk ya da okunamayan") || decodes.Load() != 1 {
		t.Fatalf("8-bit header: %q, %d decodes", res.Output, decodes.Load())
	}
}

func TestEstimateDecodeBytes(t *testing.T) {
	cfgOf := func(data []byte) image.Config {
		cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	decoded := func(data []byte, mime string) int64 {
		return estimateDecodeBytes(data, mime, cfgOf(data)) - int64(len(data)) - mediaScratchBytes
	}
	const px = 1000 * 1000
	for _, c := range []struct {
		name  string
		data  []byte
		bytes int64
	}{
		{"8-bit RGBA", pngHeader(1000, 1000, 8, 6, 0), 4 * px},
		{"16-bit RGBA", pngHeader(1000, 1000, 16, 6, 0), 8 * px},
		{"8-bit grey", pngHeader(1000, 1000, 8, 0, 0), px},
		{"interlaced 8-bit RGBA", pngHeader(1000, 1000, 8, 6, 1), 8 * px},
	} {
		if got := decoded(c.data, "image/png"); got != c.bytes {
			t.Errorf("PNG %s: %d, want %d", c.name, got, c.bytes)
		}
	}

	// The standard encoder writes baseline 4:2:0: 1.5 bytes per pixel.
	if got := decoded(jpegBytes(t, testImage(1000, 1000)), "image/jpeg"); got != px*3/2 {
		t.Errorf("baseline 4:2:0 JPEG: %d", got)
	}
	// A progressive 4:4:4 frame header also keeps 4 bytes of coefficients
	// per sample: 3 * (1 + 4) bytes per pixel.
	sof2 := []byte{0xFF, 0xD8, 0xFF, 0xC2, 0, 17, 8, 0x03, 0xE8, 0x03, 0xE8, 3, 1, 0x11, 0, 2, 0x11, 1, 3, 0x11, 1}
	if got := jpegDecodeBytes(sof2, px); got != 15*px {
		t.Errorf("progressive 4:4:4 JPEG: %d", got)
	}
	if p, comps, ok := jpegFrame(sof2); !ok || !p || len(comps) != 3 {
		t.Errorf("jpegFrame(SOF2) = %v %v %v", p, comps, ok)
	}
	// An unreadable frame header counts as the worst case.
	if got := jpegDecodeBytes([]byte{0xFF, 0xD8, 0x00}, px); got != 15*px {
		t.Errorf("unreadable JPEG header: %d", got)
	}
}

// Header sizes that would overflow a pixel or memory product saturate
// instead: the estimate is never negative or small, and every format's
// largest header size is refused before a decoder runs, without a panic.
func TestHugeHeaderSizesAreRefusedBeforeDecoding(t *testing.T) {
	// PNG's largest: the standard decoder refuses a header whose 8-byte-
	// per-pixel size wraps int64, so 2^31-1 by 2^29 (16-bit RGBA, interlaced:
	// twice that, which does wrap) is the most it reads. JPEG and GIF stop
	// at 65535 a side, WebP at 2^24.
	const maxSide, pngH = math.MaxInt32, 1 << 29
	sof := func(marker byte, w, h uint16, comps int) []byte {
		b := []byte{0xFF, 0xD8, 0xFF, marker, 0, byte(8 + 3*comps), 8, byte(h >> 8), byte(h), byte(w >> 8), byte(w), byte(comps)}
		for i := 1; i <= comps; i++ {
			b = append(b, byte(i), 0x11, 0)
		}
		return append(b, 0xFF, 0xDA, 0, 2) // DecodeConfig stops at SOS
	}
	gifHeader := func(w, h uint16) []byte {
		b := []byte("GIF89a")
		b = binary.LittleEndian.AppendUint16(b, w)
		b = binary.LittleEndian.AppendUint16(b, h)
		return append(b, 0, 0, 0, 0x3B)
	}

	// The estimate alone, at sizes whose products wrap int64.
	for _, c := range []struct {
		name string
		data []byte
		mime string
		cfg  image.Config
	}{
		{"PNG 16-bit interlaced", pngHeader(maxSide, pngH, 16, 6, 1), "image/png", image.Config{ColorModel: color.RGBA64Model, Width: maxSide, Height: pngH}},
		{"PNG square", pngHeader(maxSide, maxSide, 8, 6, 0), "image/png", image.Config{ColorModel: color.RGBAModel, Width: maxSide, Height: maxSide}},
		{"PNG unknown model", nil, "image/png", image.Config{Width: math.MaxInt, Height: math.MaxInt}},
		{"JPEG progressive CMYK", sof(0xC2, 0xFFFF, 0xFFFF, 4), "image/jpeg", image.Config{Width: maxSide, Height: maxSide}},
		{"JPEG unreadable header", []byte{0xFF, 0xD8}, "image/jpeg", image.Config{Width: math.MaxInt, Height: math.MaxInt}},
		{"GIF", gifHeader(0xFFFF, 0xFFFF), "image/gif", image.Config{Width: maxSide, Height: maxSide}},
		{"unknown type", nil, "image/x", image.Config{Width: maxSide, Height: maxSide}},
		{"zero width", nil, "image/png", image.Config{Width: 0, Height: 10}},
		{"negative height", nil, "image/png", image.Config{Width: 10, Height: -1}},
	} {
		if got := estimateDecodeBytes(c.data, c.mime, c.cfg); got <= mediaMaxDecodeBytes {
			t.Errorf("estimate %s: %d, want over %d", c.name, got, int64(mediaMaxDecodeBytes))
		}
	}
	for _, px := range []int64{math.MaxInt64, math.MaxInt64 / 2, -1} {
		if got := jpegDecodeBytes(sof(0xC2, 1, 1, 4), px); got <= mediaMaxDecodeBytes {
			t.Errorf("jpegDecodeBytes(px=%d) = %d", px, got)
		}
		if got := jpegDecodeBytes(nil, px); got <= mediaMaxDecodeBytes {
			t.Errorf("jpegDecodeBytes(nil, px=%d) = %d", px, got)
		}
	}
	if got, want := mulCapped(math.MaxInt32, math.MaxInt32), int64(math.MaxInt32)*math.MaxInt32; got != want {
		t.Errorf("mulCapped in range: %d, want %d", got, want)
	}
	if mulCapped(math.MaxInt64/2+1, 2) != math.MaxInt64 || addCapped(math.MaxInt64, 1) != math.MaxInt64 || mulCapped(-1, 0) != math.MaxInt64 {
		t.Error("mulCapped/addCapped do not saturate")
	}

	// End to end: each format's largest header, read as a file.
	w, root := newTestWorkdir(t)
	var decodes atomic.Int32
	countDecodes(t, func() { decodes.Add(1) })
	for _, c := range []struct {
		name string
		data []byte
	}{
		{"huge.png", pngHeader(maxSide, pngH, 16, 6, 1)},
		{"huge.jpg", sof(0xC2, 0xFFFF, 0xFFFF, 4)},
		{"huge.gif", gifHeader(0xFFFF, 0xFFFF)},
		{"huge.webp", webpExtended(1<<24, 1<<24, 0)},
	} {
		switch {
		case strings.HasSuffix(c.name, ".png"):
			if cfg, err := png.DecodeConfig(bytes.NewReader(c.data)); err != nil || cfg.Width != maxSide {
				t.Fatalf("%s header not read: %+v %v", c.name, cfg, err)
			}
		case strings.HasSuffix(c.name, ".jpg"):
			if cfg, err := jpeg.DecodeConfig(bytes.NewReader(c.data)); err != nil || cfg.Width != 0xFFFF {
				t.Fatalf("%s header not read: %+v %v", c.name, cfg, err)
			}
		case strings.HasSuffix(c.name, ".gif"):
			if cfg, err := gif.DecodeConfig(bytes.NewReader(c.data)); err != nil || cfg.Width != 0xFFFF {
				t.Fatalf("%s header not read: %+v %v", c.name, cfg, err)
			}
		}
		writeBytes(t, root, c.name, c.data)
		res := readMedia(t, w, c.name)
		wantClass(t, res, ClassInvalidInput)
		if !strings.Contains(res.Output, "çok büyük") && !strings.Contains(res.Output, "sınırı aşıyor") {
			t.Errorf("%s: %q", c.name, res.Output)
		}
	}
	if decodes.Load() != 0 {
		t.Fatalf("%d oversized headers reached a decoder", decodes.Load())
	}
}

// offsetGIF is a 40x20 logical screen whose first frame covers only
// (20,5)-(30,15), painted red; frames > 1 adds full-screen frames after it.
func offsetGIF(t *testing.T, frames int) []byte {
	t.Helper()
	pal := color.Palette{color.Transparent, color.NRGBA{R: 255, A: 255}, color.NRGBA{B: 255, A: 255}}
	first := image.NewPaletted(image.Rect(20, 5, 30, 15), pal)
	for i := range first.Pix {
		first.Pix[i] = 1
	}
	anim := &gif.GIF{Image: []*image.Paletted{first}, Delay: []int{10}, Config: image.Config{Width: 40, Height: 20, ColorModel: pal}}
	for i := 1; i < frames; i++ {
		f := image.NewPaletted(image.Rect(0, 0, 40, 20), pal)
		for j := range f.Pix {
			f.Pix[j] = 2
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

// A GIF's first frame may be smaller than the screen and offset on it; it is
// placed on the screen, not stretched over it.
func TestReadMediaFileComposesAnOffsetFirstFrame(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeBytes(t, root, "anim.gif", offsetGIF(t, 3))

	res := readMedia(t, w, "anim.gif")
	data, mime := wantImage(t, res)
	if mime != "image/png" || !strings.Contains(res.Output, "40×20 piksel") {
		t.Fatalf("animated offset GIF = %s, %q", mime, res.Output)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != 40 || b.Dy() != 20 {
		t.Fatalf("first frame is %v, want the 40x20 screen", b)
	}
	if r, g, b, a := img.At(25, 10).RGBA(); r>>8 != 255 || g != 0 || b != 0 || a>>8 != 255 {
		t.Errorf("inside the frame: %d %d %d %d, want red", r>>8, g>>8, b>>8, a>>8)
	}
	for _, p := range []image.Point{{5, 5}, {35, 2}, {25, 18}} {
		if _, _, _, a := img.At(p.X, p.Y).RGBA(); a != 0 {
			t.Errorf("outside the frame at %v: alpha %d, want transparent", p, a>>8)
		}
	}

	// Oversized: the screen is scaled, the frame keeps its place.
	big := offsetGIFScaled(t)
	writeBytes(t, root, "big.gif", big)
	data, _ = wantImage(t, readMedia(t, w, "big.gif"))
	img, _ = png.Decode(bytes.NewReader(data))
	if b := img.Bounds(); b.Dx() != 1568 || b.Dy() != 784 {
		t.Fatalf("scaled screen is %v", b)
	}
	if _, _, _, a := img.At(100, 100).RGBA(); a != 0 {
		t.Error("scaled: left of the frame is not transparent")
	}
	if r, _, _, a := img.At(1176, 392).RGBA(); r>>8 < 200 || a>>8 < 200 {
		t.Error("scaled: the frame is not where it was")
	}
}

// offsetGIFScaled is a still 2000x1000 screen with a red frame on its right
// half's middle, (1000,250)-(2000,750).
func offsetGIFScaled(t *testing.T) []byte {
	t.Helper()
	pal := color.Palette{color.Transparent, color.NRGBA{R: 255, A: 255}}
	f := image.NewPaletted(image.Rect(1000, 250, 2000, 750), pal)
	for i := range f.Pix {
		f.Pix[i] = 1
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, &gif.GIF{Image: []*image.Paletted{f}, Delay: []int{0},
		Config: image.Config{Width: 2000, Height: 1000, ColorModel: pal}}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestGIFScanFindsTheEndOfTheFirstFrame(t *testing.T) {
	data := offsetGIF(t, 3)
	frames, end := gifScan(data)
	if frames != 2 || end <= 13 || end >= len(data) {
		t.Fatalf("gifScan = %d frames, first ends at %d of %d", frames, end, len(data))
	}
	cut := append(append([]byte(nil), data[:end]...), 0x3B)
	g, err := gif.DecodeAll(bytes.NewReader(cut))
	if err != nil || len(g.Image) != 1 || g.Image[0].Bounds() != image.Rect(20, 5, 30, 15) {
		t.Fatalf("cut stream: %v, %d frames", err, len(g.Image))
	}
	if _, end := gifScan(data[:end-1]); end != 0 {
		t.Fatal("an incomplete first frame has an end")
	}
}

// A file that starts with an image signature but is not that image: a
// corrupt-image error that says what to do, and Read still reads text.
// RIFF alone (WAV) is not WebP.
func TestImageSignatureOnANonImage(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeBytes(t, root, "notes.txt", []byte("GIF89a sürüm notları\nikinci satır\n"))
	writeBytes(t, root, "junk.gif", append([]byte("GIF89a"), 0, 0, 1, 2, 3, 0, 0))
	wav := append([]byte("RIFF\x24\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00"), make([]byte, 40)...)
	writeBytes(t, root, "sound.wav", wav)
	writeBytes(t, root, "sound.webp", wav)

	res := readMedia(t, w, "notes.txt")
	wantClass(t, res, ClassInvalidInput)
	for _, want := range []string{"GIF imzasıyla başlıyor ama görsel değil", "metin gibi görünüyor", ToolRead + " kullan"} {
		if !strings.Contains(res.Output, want) {
			t.Errorf("ReadMediaFile on text with a GIF signature lacks %q: %q", want, res.Output)
		}
	}
	if res := read(t, w, "notes.txt"); res.IsError || len(res.Content) != 0 || !strings.Contains(res.Output, "ikinci satır") {
		t.Fatalf("Read on text with a GIF signature = %q", res.Output)
	}

	res = readMedia(t, w, "junk.gif")
	if !strings.Contains(res.Output, "bozuk ya da okunamayan GIF") || !strings.Contains(res.Output, "GIF imzasıyla başlıyor") ||
		!strings.Contains(res.Output, "file <yol>") || strings.Contains(res.Output, "metin gibi") {
		t.Fatalf("ReadMediaFile on a broken GIF = %q", res.Output)
	}
	if r := read(t, w, "junk.gif"); !r.IsError || r.Output != res.Output {
		t.Fatalf("Read on a broken GIF = %q", r.Output)
	}

	for _, name := range []string{"sound.wav", "sound.webp"} {
		res := readMedia(t, w, name)
		wantClass(t, res, ClassInvalidInput)
		if !strings.Contains(res.Output, "görsel değil") || strings.Contains(res.Output, "WebP görsel") {
			t.Errorf("ReadMediaFile %s = %q", name, res.Output)
		}
		if r := read(t, w, name); r.IsError || len(r.Content) != 0 || !strings.Contains(r.Output, "ikili dosya") {
			t.Errorf("Read %s = %q", name, r.Output)
		}
	}
}
