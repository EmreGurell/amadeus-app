package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"amadeus/internal/gwtemp"
)

// PDF reading contract (H2.9a-3). The page rules are Claude Code's Read
// contract, which models already know: pages is "3" or "1-5" (1-based,
// inclusive), required past pdfPagesWithoutRange pages, at most
// pdfMaxPagesPerCall pages a call.
const (
	pdfPagesWithoutRange = 10
	pdfMaxPagesPerCall   = 20
	// pdfMaxImagePages bounds the pages one call returns as images, in
	// tokens: a 1568-px page is about 2 500 (Anthropic's w*h/750), five about
	// 12 500, the same order as the text budget (readFileMaxChars). Bytes
	// are bounded separately and usually first (pdfImageBudget). A scanned
	// 20-page range is read a few pages at a time.
	pdfMaxImagePages = 5
	// pdfMaxFileBytes bounds the PDF handed to poppler. Poppler reads a PDF
	// through its cross-reference table, so size alone does not bound its
	// memory, but a damaged table makes it scan the whole file to rebuild
	// one, and a multi-gigabyte file is not something a turn should wait on.
	// 100 MiB holds a scanned book; past it the advice is to split the file.
	pdfMaxFileBytes = 100 << 20
	// pdfBlankPageMinChars: a page with fewer non-space characters than this
	// has no usable text layer. A scanned page often carries only a page
	// number or a scanner stamp in its text layer, which is not the page.
	pdfBlankPageMinChars = 16
	// pdfRenderStdoutMaxBytes caps pdftoppm's stdout: with a file root it
	// prints nothing there, so anything sizeable is wrong.
	pdfRenderStdoutMaxBytes = 64 << 10
)

// pdfImageBudget bounds the base64 bytes of all page images one call
// returns: half of what a native provider request carries in images
// (MediaRequestMaxBase64Bytes, 12 MB). Over that bound the request leaves
// out its oldest images in batches of ten (internal/harness media.go), and a
// call's few images are then all of them: five 5 MB pages would reach the
// model in no request at all. Half leaves the other half to the images
// already in the conversation. A rendered page is at most
// mediaMaxBase64Bytes (5 MB), so one page always fits; a typical scanned
// page of a few hundred KB lets all pdfMaxImagePages through. A variable only
// so tests can shrink it.
var pdfImageBudget = MediaRequestMaxBase64Bytes / 2

// pdfTempRoot is where the per-call private directories go; "" means the
// gateway's private temp directory (gwtemp), which the Bash sandbox closes
// (H5.2b). Tests point it at their own directory to check cleanup.
var pdfTempRoot = ""

// pdfCopyName is the file name of the private copy poppler reads.
const pdfCopyName = "document.pdf"

// errPDFTooLarge: the file grew past pdfMaxFileBytes while it was copied.
var errPDFTooLarge = errors.New("PDF çok büyük")

// pdfTestOpened, when set (tests only), runs once Read has opened and
// checked the file, before anything is copied or run.
var pdfTestOpened func()

// pdfPagesArg is Read's pages argument. The schema says string; a bare
// integer (3) is accepted too, a model's natural slip for "3".
type pdfPagesArg string

func (p *pdfPagesArg) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		*p = pdfPagesArg(s)
		return nil
	}
	var n int64
	if err := json.Unmarshal(b, &n); err == nil {
		*p = pdfPagesArg(strconv.FormatInt(n, 10))
		return nil
	}
	return errors.New(`pages bir metin olmalı (ör. "3" ya da "1-5")`)
}

var pdfPagesPattern = regexp.MustCompile(`^\s*(\d+)\s*(?:-\s*(\d+)\s*)?$`)

// parsePDFPages reads "N" or "A-B" (1-based, inclusive). Range checks that
// need the page count are the caller's.
func parsePDFPages(s string) (first, last int, err error) {
	m := pdfPagesPattern.FindStringSubmatch(s)
	if m == nil {
		return 0, 0, fmt.Errorf("pages %q anlaşılamadı; tek sayfa (\"3\") ya da aralık (\"1-5\") ver, sayfalar 1'den başlar", s)
	}
	first, err1 := strconv.Atoi(m[1])
	last = first
	var err2 error
	if m[2] != "" {
		last, err2 = strconv.Atoi(m[2])
	}
	if err1 != nil || err2 != nil {
		return 0, 0, fmt.Errorf("pages %q çok büyük bir sayı içeriyor", s)
	}
	if first < 1 || last < 1 {
		return 0, 0, fmt.Errorf("pages %q geçersiz: sayfalar 1'den başlar", s)
	}
	if last < first {
		return 0, 0, fmt.Errorf("pages %q geçersiz: aralığın sonu başından küçük (\"%d-%d\" mi demek istedin?)", s, last, first)
	}
	if last-first+1 > pdfMaxPagesPerCall {
		return 0, 0, fmt.Errorf("pages %q %d sayfa; bir çağrıda en çok %d sayfa okunur (ör. \"%d-%d\")",
			s, last-first+1, pdfMaxPagesPerCall, first, first+pdfMaxPagesPerCall-1)
	}
	return first, last, nil
}

// pdfRange renders a page range for a summary.
func pdfRange(first, last int) string {
	if first == last {
		return strconv.Itoa(first)
	}
	return fmt.Sprintf("%d-%d", first, last)
}

// looksLikePDF: the header every PDF writer puts first. classifyHead only
// sees a PDF when its binary comment line makes the block invalid UTF-8;
// an all-ASCII PDF would read as text.
func looksLikePDF(head []byte) bool { return bytes.HasPrefix(head, []byte("%PDF-")) }

// pdfReadRequest is one PDF read.
type pdfReadRequest struct {
	display, abs  string
	file          *os.File // abs as Read opened and checked it
	size          int64
	pages         string
	pagingIgnored bool // offset or limit was given
	spill         SpillTarget
}

// pdfPage is one page's outcome.
type pdfPage struct {
	no    int
	text  string
	note  string // replaces or follows text: why the page is not (all) here
	blank bool   // no usable text layer
	image *preparedImage
}

var pdfPagesLine = regexp.MustCompile(`(?m)^Pages:\s+(\d+)\s*$`)

// readPDFFile reads req's pages as text, and pages without a text layer as
// images (at most pdfMaxImagePages, within pdfImageBudget). textFallback
// reports that the file was not established as a PDF - poppler could not
// open it, or poppler is not installed - so a text file that merely begins
// with "%PDF-" can still be read as text by the caller.
//
// Poppler never opens req.abs. The path was checked (Workdir.Resolve: roots,
// secret paths, symlinks) and opened by Read; by the time poppler would open
// it again, the file could have been replaced or the path turned into a
// symlink to a file the check would refuse. So the already open file is
// copied, through its descriptor and within pdfMaxFileBytes, into the call's
// private directory, and the three programs read that copy. The copy costs
// up to pdfMaxFileBytes (100 MiB) of disk per read in progress
// (pdfMaxConcurrentReads of them) and the time of one sequential read and
// write of the file: well under a second for 100 MiB on an SSD, nothing next
// to poppler's own work on a file that size.
//
// Like an image read, a PDF read is NOT a read record (H2.5a): the model saw
// extracted text, not the file's bytes, so an Edit or Write of the same path
// must still Read it as text first - which for a real PDF it cannot.
//
// Approval: Read stays read-only with no card. Read already opened this file
// before H2.9a-3; poppler only parses a copy of it and writes nothing but the
// call's private directory.
func readPDFFile(ctx context.Context, req pdfReadRequest) (res Result, textFallback bool) {
	if pdfTestOpened != nil {
		pdfTestOpened()
	}
	first, last := 0, 0
	if req.pages != "" {
		var err error
		if first, last, err = parsePDFPages(req.pages); err != nil {
			return Fail(ClassInvalidInput, "%s: %v", req.display, err), false
		}
	}
	if req.size > pdfMaxFileBytes {
		return pdfTooLarge(req.display, req.size), false
	}
	// Both tools are looked up before anything runs, so a missing poppler is
	// one clear message rather than a failure halfway through.
	for _, name := range []string{"pdfinfo", "pdftotext"} {
		if _, err := findPDFTool(name); err != nil {
			return Fail(ClassCommandFailed, "%s: %s", req.display, popplerInstallAdvice), true
		}
	}

	release, err := acquirePDFSlot(ctx)
	if err != nil {
		return Fail(ClassTimeout, "PDF okuma iptal edildi: %v", err), false
	}
	defer release()
	tempRoot := pdfTempRoot
	if tempRoot == "" {
		var err error
		if tempRoot, err = gwtemp.Dir(); err != nil {
			return pdfFailure(req.display, "PDF için geçici dizin oluşturulamadı", err), false
		}
	}
	scratch, err := os.MkdirTemp(tempRoot, "amadeus-pdf-") // 0700
	if err != nil {
		return pdfFailure(req.display, "PDF için geçici dizin oluşturulamadı", err), false
	}
	defer os.RemoveAll(scratch)

	callCtx, cancel := context.WithTimeout(ctx, pdfCallTimeout)
	defer cancel()
	doc := ""
	fail := func(err error, what string) Result {
		switch {
		case errors.Is(err, errPDFToolMissing):
			return Fail(ClassCommandFailed, "%s: %s", req.display, popplerInstallAdvice)
		case ctx.Err() != nil:
			return Fail(ClassTimeout, "PDF okuma iptal edildi: %v", ctx.Err())
		case callCtx.Err() != nil:
			return Fail(ClassTimeout, "%s: PDF okuma %s sınırını aştı; daha az sayfa iste (pages)", req.display, pdfCallTimeout)
		case errors.Is(err, errPDFTimeout):
			return Fail(ClassTimeout, "%s: %s süre sınırını aştı", req.display, what)
		}
		return pdfFailure(req.display, what+" çalıştırılamadı", err, doc, scratch, req.abs)
	}

	doc, err = copyPDFForPoppler(callCtx, req.file, scratch)
	switch {
	case errors.Is(err, errPDFTooLarge):
		return pdfTooLarge(req.display, pdfMaxFileBytes+1), false
	case err != nil && (ctx.Err() != nil || callCtx.Err() != nil):
		return fail(err, "kopyalama"), false
	case err != nil:
		return pdfFailure(req.display, "PDF'in geçici kopyası alınamadı", err, scratch, req.abs), false
	}
	masks := []string{doc, scratch, req.abs, req.display}

	info, err := runPDFTool(callCtx, "pdfinfo", scratch, pdfInfoTimeout, pdfInfoMaxBytes, "--", doc)
	if err != nil {
		return fail(err, "pdfinfo"), false
	}
	if res, bad := pdfOpenFailure(req, info, masks); bad {
		return res, !pdfIsEncrypted(info.stderr)
	}
	m := pdfPagesLine.FindSubmatch(info.stdout)
	total := 0
	if m != nil {
		total, _ = strconv.Atoi(string(m[1]))
	}
	if total <= 0 {
		return Fail(ClassInvalidInput, "%s: PDF'in sayfa sayısı okunamadı; dosya bozuk olabilir", req.display), true
	}

	if req.pages == "" {
		if total > pdfPagesWithoutRange {
			return Fail(ClassInvalidInput, "%s: PDF %d sayfa; %d sayfadan uzun PDF'te pages zorunlu, bir çağrıda en çok %d sayfa (ör. pages: \"1-%d\")",
				req.display, total, pdfPagesWithoutRange, pdfMaxPagesPerCall, min(total, pdfMaxPagesPerCall)), false
		}
		first, last = 1, total
	} else if last > total {
		return Fail(ClassInvalidInput, "%s: pages %q PDF'in dışında; PDF %d sayfa", req.display, req.pages, total), false
	}

	pages := make([]pdfPage, 0, last-first+1)
	for no := first; no <= last; no++ {
		p := pdfPage{no: no}
		out, err := runPDFTool(callCtx, "pdftotext", scratch, pdfTextPageTimeout, pdfTextMaxBytes,
			"-layout", "-enc", "UTF-8", "-f", strconv.Itoa(no), "-l", strconv.Itoa(no), "--", doc, "-")
		switch {
		case errors.Is(err, errPDFTimeout) && callCtx.Err() == nil:
			p.note = fmt.Sprintf("sayfa metni %s içinde çıkarılamadı", pdfTextPageTimeout)
		case err != nil:
			return fail(err, "pdftotext"), false
		case out.exitError:
			if res, bad := pdfOpenFailure(req, out, masks); bad {
				return res, false
			}
			p.note = "sayfa metni çıkarılamadı: " + pdfStderrSummary(out.stderr, masks...)
		default:
			p.text = cleanPDFText(out.stdout)
			p.blank = pdfTextIsBlank(p.text)
			if out.overflow {
				p.note = fmt.Sprintf("sayfa çıktısı %s sınırında kesildi", formatSize(pdfTextMaxBytes))
			}
		}
		pages = append(pages, p)
	}

	skipped, err := renderBlankPDFPages(callCtx, req, scratch, doc, masks, pages)
	if err != nil {
		return fail(err, "pdftoppm"), false
	}
	return pdfResult(ctx, req, pages, first, last, total, skipped), false
}

func pdfTooLarge(display string, size int64) Result {
	return Fail(ClassInvalidInput, "%s: PDF çok büyük (%s; en çok %s okunur); önce böl, ör. `pdfseparate -f <ilk> -l <son> <yol> <çıktı>-%%d.pdf`",
		display, humanSize(size), humanSize(pdfMaxFileBytes))
}

// copyPDFForPoppler copies the open file src, from its first byte and at
// most pdfMaxFileBytes of it, to a new file in scratch and returns its path.
// It reads through the descriptor (ReadAt), never the path, so what poppler
// parses is what Read checked. A file that grew past the limit since it was
// checked is errPDFTooLarge.
func copyPDFForPoppler(ctx context.Context, src *os.File, scratch string) (string, error) {
	dst := filepath.Join(scratch, pdfCopyName)
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	n, err := io.Copy(out, ctxReader{ctx, io.NewSectionReader(src, 0, pdfMaxFileBytes+1)})
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	if n > pdfMaxFileBytes {
		return "", errPDFTooLarge
	}
	return dst, nil
}

// ctxReader stops a copy once ctx ends.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// pdfOpenFailure maps a poppler run that could not open the document.
func pdfOpenFailure(req pdfReadRequest, run pdfRunResult, masks []string) (Result, bool) {
	if !run.exitError {
		return Result{}, false
	}
	if pdfIsEncrypted(run.stderr) {
		return Fail(ClassInvalidInput, "%s: PDF parola ile şifreli; parolalı PDF okunamıyor (parolasız bir kopyası gerekir)", req.display), true
	}
	detail := pdfStderrSummary(run.stderr, masks...)
	if detail == "" {
		detail = "ayrıntı yok"
	}
	return Fail(ClassInvalidInput, "%s: PDF açılamadı; bozuk ya da PDF değil (poppler: %s)", req.display, detail), true
}

// renderBlankPDFPages renders pages without a text layer as images, in page
// order, while they fit: at most pdfMaxImagePages of them and at most
// pdfImageBudget base64 bytes in all. The first page that does not fit ends
// the rendering, so the pages given are always the first blank ones and the
// rest (skipped) are asked for with pages; a page that alone is over the
// budget is left out with a note and does not end it. Failures of one page
// are noted on the page; only cancellation and the call's own deadline end
// the call.
func renderBlankPDFPages(ctx context.Context, req pdfReadRequest, scratch, doc string, masks []string, pages []pdfPage) (skipped []int, err error) {
	rendered, used, full := 0, 0, false
	for i := range pages {
		p := &pages[i]
		if !p.blank {
			continue
		}
		if full || rendered >= pdfMaxImagePages {
			skipped = append(skipped, p.no)
			continue
		}
		if _, ferr := findPDFTool("pdftoppm"); ferr != nil {
			p.note = "poppler'ın pdftoppm aracı bulunamadığı için görsel olarak okunamadı"
			continue
		}
		img, note, rerr := renderPDFPage(ctx, scratch, doc, masks, p.no)
		if rerr != nil {
			return skipped, rerr
		}
		if img == nil {
			p.note = note
			continue
		}
		size := base64.StdEncoding.EncodedLen(len(img.data))
		switch {
		case size > pdfImageBudget:
			// Cannot happen while the budget is above mediaMaxBase64Bytes,
			// but the rule must not rest on that.
			p.note = fmt.Sprintf("sayfa görseli (%s) tek başına bir çağrının görsel sınırını (%s) aşıyor, görsel olarak okunmadı",
				decimalMB(size), decimalMB(pdfImageBudget))
			continue
		case used+size > pdfImageBudget:
			full = true
			skipped = append(skipped, p.no)
			continue
		}
		p.image = img
		used += size
		rendered++
	}
	return skipped, nil
}

// decimalMB renders a base64 byte count the way the provider limits are
// written (decimal megabytes).
func decimalMB(n int) string { return fmt.Sprintf("%.1f MB", float64(n)/1e6) }

// renderPDFPage renders one page to PNG with its long edge at
// mediaMaxLongEdge (pdftoppm -scale-to scales the long side, so the
// resolution follows the page size instead of a fixed DPI) and passes it
// through the image pipeline. note says why a page has no image; err is
// cancellation or the call's deadline only.
func renderPDFPage(ctx context.Context, scratch, doc string, masks []string, no int) (*preparedImage, string, error) {
	root := filepath.Join(scratch, "page")
	out := root + ".png" // -singlefile: "<root>.png", no page digits (pdftoppm.cc)
	defer os.Remove(out)
	run, err := runPDFTool(ctx, "pdftoppm", scratch, pdfRenderPageTimeout, pdfRenderStdoutMaxBytes,
		"-png", "-scale-to", strconv.Itoa(mediaMaxLongEdge), "-f", strconv.Itoa(no), "-l", strconv.Itoa(no), "-singlefile", "--", doc, root)
	switch {
	case errors.Is(err, errPDFTimeout) && ctx.Err() == nil:
		return nil, fmt.Sprintf("sayfa %s içinde görsele çevrilemedi", pdfRenderPageTimeout), nil
	case errors.Is(err, errPDFToolMissing):
		return nil, "poppler'ın pdftoppm aracı bulunamadığı için görsel olarak okunamadı", nil
	case err != nil && ctx.Err() == nil:
		// Started but not runnable (or the pipes did not close): the page
		// goes without, the reason only to the log (it names paths).
		logPDFFailure("pdftoppm", err, masks...)
		return nil, "sayfa görsele çevrilemedi (pdftoppm çalıştırılamadı)", nil
	case err != nil:
		return nil, "", err
	case run.exitError || run.overflow:
		detail := pdfStderrSummary(run.stderr, masks...)
		if detail == "" {
			detail = "ayrıntı yok"
		}
		return nil, "sayfa görsele çevrilemedi (poppler: " + detail + ")", nil
	}
	f, err := os.Open(out)
	if err != nil {
		return nil, "sayfa görsele çevrilemedi (pdftoppm çıktı üretmedi)", nil
	}
	data, err := io.ReadAll(io.LimitReader(f, mediaMaxFileBytes+1))
	f.Close()
	if err != nil || len(data) > mediaMaxFileBytes {
		return nil, "sayfa görseli okunamadı ya da çok büyük", nil
	}
	release, err := acquireMediaSlot(ctx)
	if err != nil {
		return nil, "", err
	}
	img, perr := prepareImage(ctx, data, "image/png")
	release()
	if perr != nil {
		if errors.Is(perr, context.Canceled) || errors.Is(perr, context.DeadlineExceeded) {
			return nil, "", perr
		}
		return nil, "sayfa görseli hazırlanamadı: " + perr.Error(), nil
	}
	return &img, "", nil
}

// cleanPDFText makes pdftotext's output safe and compact for the model:
// valid UTF-8, no form feed or other control characters, no trailing blanks
// that -layout pads lines with, and every line within readLineMaxChars.
func cleanPDFText(raw []byte) string {
	s := strings.ToValidUTF8(string(raw), "�")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\f", "\n")
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		line = strings.TrimRightFunc(line, unicode.IsSpace)
		if n := utf8.RuneCountInString(line); n > readLineMaxChars {
			line = string([]rune(line)[:readLineMaxChars]) + fmt.Sprintf("[… satır kısaltıldı: toplam %d karakter]", n)
		}
		lines[i] = neutraliseControls(line)
	}
	return strings.Trim(strings.Join(lines, "\n"), "\n")
}

func pdfTextIsBlank(s string) bool {
	n := 0
	for _, r := range s {
		if !unicode.IsSpace(r) {
			n++
			if n >= pdfBlankPageMinChars {
				return false
			}
		}
	}
	return true
}

// pdfResult renders the pages into Read's text, through Read's output budget
// (head and tail kept, the whole text spilled to a file the model can page
// with Read), and adds the rendered pages as image blocks.
func pdfResult(ctx context.Context, req pdfReadRequest, pages []pdfPage, first, last, total int, skipped []int) Result {
	var (
		b          strings.Builder
		imagePages []int
		anyText    bool
	)
	fmt.Fprintf(&b, "%s: PDF, %d sayfa; okunan sayfalar: %s", req.display, total, pdfRange(first, last))
	if req.pagingIgnored {
		b.WriteString("; offset/limit PDF'te yok sayıldı (sayfa seçmek için pages kullan)")
	}
	b.WriteByte('\n')
	for _, p := range pages {
		fmt.Fprintf(&b, "\n--- Sayfa %d ---\n", p.no)
		switch {
		case p.image != nil:
			imagePages = append(imagePages, p.no)
			b.WriteString("(metin katmanı yok; sayfa görsel olarak verildi)")
		case p.blank && p.note == "" && containsInt(skipped, p.no):
			fmt.Fprintf(&b, "(metin katmanı yok; bu çağrının görsel sınırı doldu (en çok %d sayfa, toplam %s), sayfa görsel olarak okunmadı)",
				pdfMaxImagePages, decimalMB(pdfImageBudget))
		case p.blank && p.note != "":
			b.WriteString("(metin katmanı yok; " + p.note + ")")
		case p.blank:
			b.WriteString("(metin katmanı yok)")
		default:
			anyText = anyText || p.text != ""
			b.WriteString(p.text)
			if p.note != "" {
				b.WriteString("\n(" + p.note + ")")
			}
		}
		if p.blank && strings.TrimSpace(p.text) != "" {
			// The few characters a scanned page's layer has (a page number)
			// are still shown; they may be all the model needs.
			b.WriteString("\nmetin katmanındaki: " + strings.Join(strings.Fields(p.text), " "))
		}
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	if len(imagePages) > 0 {
		fmt.Fprintf(&b, "[görsel olarak verilen sayfalar, bu sırayla: %s]\n", joinInts(imagePages))
	}
	if len(skipped) > 0 {
		fmt.Fprintf(&b, "[not: şu sayfalar görsel olarak okunmadı (bir çağrıda en çok %d sayfa, toplam %s görsel döner): %s; pages ile tek tek iste (ör. pages: \"%d\")]\n",
			pdfMaxImagePages, decimalMB(pdfImageBudget), joinInts(skipped), skipped[0])
	}
	if last < total {
		fmt.Fprintf(&b, "[devamı için pages: \"%s\"]\n", pdfRange(last+1, min(total, last+pdfMaxPagesPerCall)))
	}
	if anyText {
		b.WriteString("[ipucu: metni olan bir sayfadaki şekil ya da tablonun görüntüsü gerekiyorsa Bash ile " +
			"`pdftoppm -png -scale-to 1568 -f <sayfa> -l <sayfa> -singlefile <yol> <çıktı>` çalıştırıp <çıktı>.png dosyasını " + ToolReadMediaFile + " ile oku]\n")
	}

	capture := newOutputCapture(readFileMaxChars, req.spill, SpillFileStem(ToolRead, ToolCallID(ctx)))
	_, _ = capture.Write([]byte(b.String()))
	text := capture.Finish()
	if len(imagePages) == 0 {
		return Ok(text)
	}

	res := Result{Output: text}
	res.Content = append(res.Content, mcpTextBlock(text))
	for _, p := range pages {
		if p.image == nil {
			continue
		}
		res.Content = append(res.Content, mcpTextBlock(fmt.Sprintf("Sayfa %d:", p.no)), mcpImageBlock(p.image.data, p.image.mime))
	}
	return res
}

func mcpTextBlock(text string) json.RawMessage {
	b, _ := json.Marshal(struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}{"text", text})
	return b
}

func containsInt(xs []int, x int) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func joinInts(xs []int) string {
	parts := make([]string, len(xs))
	for i, x := range xs {
		parts[i] = strconv.Itoa(x)
	}
	return strings.Join(parts, ", ")
}
