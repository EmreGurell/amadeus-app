package tools

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// Read paging contract (H2.3b). The numbers are part of the tool contract for
// the same reason readFileMaxChars is: the model plans its next call from them.
const (
	readDefaultLines = 2000
	// readLineMaxChars caps one displayed line. A minified bundle is a single
	// line of hundreds of KB; shown whole it would eat the whole budget and
	// still be unreadable.
	readLineMaxChars = 2000
	// readSniffBytes is the first block inspected for the binary decision.
	readSniffBytes = 8192
	// readCountMaxBytes bounds the "how many lines are left" scan. Past this
	// size the total is reported as unknown rather than paying a full pass of
	// the file on every page.
	readCountMaxBytes = 32 << 20
	readBufferBytes   = 64 * 1024
)

// lineReader streams a file line by line without ever holding a whole line in
// memory: bufio.Scanner would either fail on a huge line or buffer it, and a
// 1 GB single-line file must not turn one Read into a 1 GB allocation.
type lineReader struct {
	r *bufio.Reader
}

// skip consumes one line. It reports false only when no byte was left.
func (lr *lineReader) skip() bool {
	got := false
	for {
		chunk, err := lr.r.ReadSlice('\n')
		if len(chunk) > 0 {
			got = true
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		return got
	}
}

// next reads one line. line holds at most readLineMaxChars characters with the
// line ending (\n or \r\n) removed; chars is the full length in characters so a
// cut line can say how much was left out. ok is false when no byte was left.
func (lr *lineReader) next() (line []byte, chars int, truncated bool, ok bool) {
	var (
		keep      []byte
		counter   runeCounter
		last      byte
		totalByte int
	)
	// Four bytes per character is the UTF-8 ceiling, so this prefix always
	// contains readLineMaxChars whole characters when the line has that many.
	const keepBytes = readLineMaxChars * utf8.UTFMax
	for {
		chunk, err := lr.r.ReadSlice('\n')
		if len(chunk) > 0 {
			ok = true
		}
		body := chunk
		if n := len(body); n > 0 && body[n-1] == '\n' {
			body = body[:n-1]
		}
		if len(body) > 0 {
			last = body[len(body)-1]
			totalByte += len(body)
			counter.write(body)
			if room := keepBytes - len(keep); room > 0 {
				if room > len(body) {
					room = len(body)
				}
				keep = append(keep, body[:room]...)
			}
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		break
	}
	if !ok {
		return nil, 0, false, false
	}
	chars = counter.total()
	if last == '\r' && totalByte == len(keep) {
		// CRLF: the carriage return is a line-ending artefact, not content.
		keep = keep[:len(keep)-1]
		chars--
	} else if last == '\r' {
		// The line is longer than what we kept; the \r is the very last byte
		// of it and is dropped from the count only.
		chars--
	}
	if chars > readLineMaxChars {
		truncated = true
		cut := 0
		for i := 0; i < readLineMaxChars && cut < len(keep); i++ {
			_, size := utf8.DecodeRune(keep[cut:])
			cut += size
		}
		keep = keep[:cut]
	}
	return keep, chars, truncated, true
}

// runeCounter counts characters over chunks that may split a multi-byte rune.
type runeCounter struct {
	n    int
	pend []byte
}

func (c *runeCounter) write(b []byte) {
	for len(c.pend) > 0 && len(b) > 0 {
		c.pend = append(c.pend, b[0])
		b = b[1:]
		if utf8.FullRune(c.pend) {
			c.n += utf8.RuneCount(c.pend)
			c.pend = c.pend[:0]
		}
	}
	if len(b) == 0 {
		return
	}
	cut := len(b)
	for k := 1; k <= utf8.UTFMax-1 && k <= len(b); k++ {
		if utf8.RuneStart(b[len(b)-k]) {
			if !utf8.FullRune(b[len(b)-k:]) {
				cut = len(b) - k
			}
			break
		}
	}
	c.n += utf8.RuneCount(b[:cut])
	c.pend = append(c.pend[:0], b[cut:]...)
}

func (c *runeCounter) total() int { return c.n + utf8.RuneCount(c.pend) }

// countRest counts the lines still unread in r.
func countRest(ctx context.Context, r *bufio.Reader) (int, error) {
	buf := make([]byte, readBufferBytes)
	lines := 0
	var last byte
	any := false
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		n, err := r.Read(buf)
		if n > 0 {
			any = true
			lines += bytes.Count(buf[:n], []byte{'\n'})
			last = buf[n-1]
		}
		if err != nil {
			break
		}
	}
	if any && last != '\n' {
		lines++
	}
	return lines, nil
}

// fileKind is the verdict of the first-block inspection.
type fileKind struct {
	binary bool
	label  string // binary only: what we think it is
	bom    int    // UTF-8 BOM bytes to skip in a text file
	media  bool   // image or PDF
	mime   string // binary only: the sniffed type ("" when unknown)
}

// classifyHead decides text vs binary from the first block. full says the
// block was filled completely, i.e. its tail may cut a character in half.
//
// A strong image signature wins before any text test (H2.9a): the type of an
// image comes from its content, never its extension, and a small GIF header
// can happen to be valid UTF-8 without a NUL. A text file that merely begins
// with such a signature fails to read as an image and Read then reads it as
// text after all (readFileLines).
func classifyHead(head []byte, full bool, ext string) fileKind {
	if mime := sniffImageMagic(head); mime != "" {
		return mediaKind(mime, ext)
	}
	return classifyNonImageHead(head, full, ext)
}

// classifyNonImageHead is classifyHead without the image signatures: the
// pre-H2.9a text-vs-binary decision.
func classifyNonImageHead(head []byte, full bool, ext string) fileKind {
	switch {
	case bytes.HasPrefix(head, []byte{0xEF, 0xBB, 0xBF}):
		// A UTF-8 BOM is text; the rest of the block is still validated below.
		rest := head[3:]
		if !validUTF8Head(rest, full) || bytes.IndexByte(rest, 0) >= 0 {
			return binaryKind(head, ext)
		}
		return fileKind{bom: 3}
	case bytes.HasPrefix(head, []byte{0xFF, 0xFE}):
		return fileKind{binary: true, label: "UTF-16LE metin (BOM'lu; ikili sayılır)"}
	case bytes.HasPrefix(head, []byte{0xFE, 0xFF}):
		return fileKind{binary: true, label: "UTF-16BE metin (BOM'lu; ikili sayılır)"}
	case bytes.IndexByte(head, 0) >= 0:
		return binaryKind(head, ext)
	case !validUTF8Head(head, full):
		// Real PDFs have no NUL in the first block but a %âãÏÓ comment that
		// is invalid UTF-8, so content sniffing must run here too. Anything
		// the sniffer cannot place (it calls Latin-1 text "text/plain") keeps
		// the generic label.
		if mime := http.DetectContentType(head); !strings.HasPrefix(mime, "text/") && mime != "application/octet-stream" {
			return binaryKind(head, ext)
		}
		if mime, ok := mediaByExt[ext]; ok {
			return mediaKind(mime, ext)
		}
		return fileKind{binary: true, label: "UTF-8 olmayan kodlamada metin ya da ikili veri; metin başka bir kodlamadaysa " +
			"Bash ile `iconv -f <kodlama> -t UTF-8 <yol>` kullanılabilir"}
	}
	return fileKind{}
}

// mediaByExt names images the stdlib sniffer does not know. .svg is text and
// is deliberately absent.
var mediaByExt = map[string]string{
	".heic": "image/heic",
	".heif": "image/heif",
	".avif": "image/avif",
	".tiff": "image/tiff",
	".tif":  "image/tiff",
}

func mediaKind(mime, ext string) fileKind {
	label := mime
	if ext != "" {
		label += " (" + ext + ")"
	}
	return fileKind{
		binary: true,
		label:  label,
		media:  strings.HasPrefix(mime, "image/") || mime == "application/pdf",
		mime:   mime,
	}
}

func binaryKind(head []byte, ext string) fileKind {
	mime := http.DetectContentType(head)
	if strings.HasPrefix(mime, "text/") {
		// The sniffer only looks at the leading bytes (a BOM makes it say
		// text/plain); a file we already decided is binary must not be
		// labelled as text.
		mime = "ikili veri"
	}
	if m, ok := mediaByExt[ext]; ok && mime != "application/pdf" && !strings.HasPrefix(mime, "image/") {
		mime = m
	}
	return mediaKind(mime, ext)
}

func validUTF8Head(b []byte, full bool) bool {
	if full {
		// The block boundary may split the last character; do not call that
		// invalid.
		for k := 1; k <= utf8.UTFMax-1 && k <= len(b); k++ {
			if utf8.RuneStart(b[len(b)-k]) {
				if !utf8.FullRune(b[len(b)-k:]) {
					b = b[:len(b)-k]
				}
				break
			}
		}
	}
	return utf8.Valid(b)
}

// humanSize renders a byte count for a binary summary.
func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d bayt", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB (%d bayt)", float64(n)/float64(div), "KMGTPE"[exp], n)
}

// readPDFOptions is what Read passes on for a PDF (read_pdf.go): the pages
// argument and where an over-budget text spills.
type readPDFOptions struct {
	pages string
	spill SpillTarget
}

// readFileLines implements the Read tool's body once the path is resolved.
//
// When files is enabled and the page is text, the file's version is recorded
// for read-before-edit (filestate.go). The digest is taken in the same pass
// that feeds the page, then the rest of the file is drained through the same
// tap, so a partial read still describes the whole file as it was streamed.
func readFileLines(ctx context.Context, display, abs string, size int64, offset, limit int, files FileScope, pdf readPDFOptions) Result {
	f, err := os.Open(abs)
	if err != nil {
		return Fail(ClassNotFound, "%s: %v", display, err)
	}
	defer f.Close()

	head := make([]byte, readSniffBytes)
	n, rerr := io.ReadFull(f, head)
	if rerr != nil && rerr != io.EOF && rerr != io.ErrUnexpectedEOF {
		return Fail(ClassNotFound, "%s: %v", display, rerr)
	}
	head = head[:n]
	ext := strings.ToLower(filepath.Ext(abs))
	kind := classifyHead(head, n == readSniffBytes, ext)
	isPDF := looksLikePDF(head) || kind.mime == "application/pdf"
	if pdf.pages != "" && !isPDF {
		return Fail(ClassInvalidInput, "%s bir PDF değil; pages yalnız PDF'te geçerli (metin dosyasında offset/limit kullan)", display)
	}
	if isPDF {
		res, textFallback := readPDFFile(ctx, pdfReadRequest{
			display: display, abs: abs, file: f, size: size, pages: pdf.pages,
			pagingIgnored: offset > 0 || limit > 0, spill: pdf.spill,
		})
		// A text file that only begins with "%PDF-" (poppler cannot open
		// it, or is not installed) is read as text, as before H2.9a-3. A
		// real PDF is never NUL-free valid UTF-8 in its first block once it
		// has a binary comment line or a compressed stream, so a damaged one
		// keeps its error and, without poppler, gets the install advice.
		if !textFallback || pdf.pages != "" || ctx.Err() != nil {
			return res
		}
		if kind = classifyNonImageHead(head, n == readSniffBytes, ext); kind.binary {
			return res
		}
	}
	if kind.binary && supportedImageMIME(kind.mime) {
		// H2.9a: Read shows a supported image itself, exactly as
		// ReadMediaFile would, rather than telling the model about a
		// second tool. Paging has no meaning for pixels.
		note := ""
		if offset > 0 || limit > 0 {
			note = "offset/limit görsel dosyada yok sayıldı"
		}
		res := readImageFile(ctx, display, abs, note)
		if !res.IsError || ctx.Err() != nil {
			return res
		}
		// Not an image after all. Text that only begins with an image
		// signature ("GIF89a ...", whose next bytes then read as a giant
		// canvas or garbage) is read as text, as before H2.9a; a real image
		// is never NUL-free valid UTF-8, so a broken one keeps its error.
		if kind = classifyNonImageHead(head, n == readSniffBytes, ext); kind.binary {
			return res
		}
	}
	if kind.binary {
		msg := fmt.Sprintf("(%s ikili dosya: %s, %s; içerik gösterilmedi", display, kind.label, humanSize(size))
		if kind.media {
			msg += "; " + unsupportedMediaAdvice(kind.mime)
		}
		return Ok(msg + ")")
	}

	// The rest of the file follows the sniffed block, so no Seek: the block's
	// text part is replayed and the tap (when recording) sees every byte once.
	var (
		rest io.Reader = f
		tap  *hashTap
		info os.FileInfo
	)
	if files.Enabled() {
		// Taken before reading: if the file changes under us the record keeps
		// the older mtime, which can only make a later check stricter.
		if fi, err := f.Stat(); err == nil {
			info = fi
			if fi.Size() <= FileStateHashMaxBytes {
				tap = newHashTap(f)
				tap.prime(head)
				rest = tap
			}
		}
	}
	lr := &lineReader{r: bufio.NewReaderSize(io.MultiReader(bytes.NewReader(head[kind.bom:]), rest), readBufferBytes)}
	res := readPage(ctx, display, lr, size, offset, limit)
	if res.IsError || info == nil {
		return res
	}

	snap := fileSnapshot{size: info.Size(), modTime: info.ModTime()}
	if tap != nil {
		if err := tap.drain(ctx); err != nil {
			return res // cancelled or unreadable: record nothing, the file stays unread
		}
		if tap.n <= FileStateHashMaxBytes {
			snap = fileSnapshot{size: tap.n, modTime: info.ModTime(), hashed: true}
			copy(snap.sum[:], tap.h.Sum(nil))
		} else {
			snap.size = tap.n // grew past the limit while reading
		}
	}
	files.record(abs, info, snap)
	return res
}

// readPage renders one page of numbered lines from lr.
func readPage(ctx context.Context, display string, lr *lineReader, size int64, offset, limit int) Result {
	start := offset
	if start < 1 {
		start = 1
	}
	if limit <= 0 {
		limit = readDefaultLines
	}
	for ln := 1; ln < start; ln++ {
		if err := ctx.Err(); err != nil {
			return Fail(ClassTimeout, "okuma iptal edildi: %v", err)
		}
		if !lr.skip() {
			return Fail(ClassInvalidInput, "offset %d, dosyada %d satır var", offset, ln-1)
		}
	}

	var (
		b       strings.Builder
		last    = start - 1
		pending bool // a line was read but did not fit the character budget
		eof     bool
	)
	for last-start+1 < limit {
		line, chars, truncated, ok := lr.next()
		if !ok {
			eof = true
			break
		}
		no := last + 1
		text := neutraliseControls(strings.ToValidUTF8(string(line), "�"))
		rendered := fmt.Sprintf("%6d\t%s", no, text)
		if truncated {
			rendered += fmt.Sprintf("[… satır %d kısaltıldı: toplam %d karakter]", no, chars)
		}
		if b.Len() > 0 && b.Len()+1+len(rendered) > readFileMaxChars {
			pending = true
			break
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(rendered)
		last = no
	}
	if last < start {
		if start > 1 {
			return Fail(ClassInvalidInput, "offset %d, dosyada %d satır var", offset, last)
		}
		// An empty result is ambiguous to a model ("did it fail?"), so say so.
		return Ok(fmt.Sprintf("(%s boş)", display))
	}
	if !pending && !eof {
		_, perr := lr.r.Peek(1)
		eof = perr != nil
	}
	if eof && start == 1 {
		return Ok(b.String())
	}

	var trailer string
	switch {
	case eof:
		trailer = fmt.Sprintf("[satır %d–%d / toplam %d; dosya sonu]", start, last, last)
	case size <= readCountMaxBytes:
		rest, err := countRest(ctx, lr.r)
		if err != nil {
			return Fail(ClassTimeout, "okuma iptal edildi: %v", err)
		}
		if pending {
			rest++
		}
		trailer = fmt.Sprintf("[satır %d–%d / toplam %d; devamı için offset=%d]", start, last, last+rest, last+1)
	default:
		trailer = fmt.Sprintf("[satır %d–%d; toplam bilinmiyor (dosya %s, sayım pahalı); devamı için offset=%d]",
			start, last, humanSize(size), last+1)
	}
	return Ok(b.String() + "\n" + trailer)
}

// neutraliseControls replaces C0 control characters other than tab, and DEL,
// with U+FFFD. Only the first block is checked for binary content, so a file
// that turns binary later would otherwise put NULs and terminal escapes into
// the model's context. Display only: the file is untouched, and since one
// character becomes one character, line counts and truncation are unaffected.
func neutraliseControls(s string) string {
	clean := true
	for i := 0; i < len(s); i++ {
		if c := s[i]; (c < 0x20 && c != '\t') || c == 0x7f {
			clean = false
			break
		}
	}
	if clean {
		return s
	}
	return strings.Map(func(r rune) rune {
		if (r < 0x20 && r != '\t') || r == 0x7f {
			return '\uFFFD'
		}
		return r
	}, s)
}
