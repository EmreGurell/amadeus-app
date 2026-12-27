package redact

import (
	"regexp"
	"strings"
)

// MediaMark replaces image (or any binary) data found in provider text.
const MediaMark = "[görsel verisi çıkarıldı]"

const (
	// ErrorBodyLimit bounds how much of a refusal's body an adapter reads.
	// Well above ErrorTextLimit, so MediaData sees a quoted image whole
	// instead of a piece too short to be told from text.
	ErrorBodyLimit = 64 << 10
	// ErrorTextLimit bounds how much of it reaches an error message.
	ErrorTextLimit = 2048
)

const (
	// longChunk is a piece that is base64 data wherever it follows data.
	longChunk = 40
	// shortChunk is the least a piece after a space needs to count as more
	// of the data, if it also looks like it.
	shortChunk = 16
	// signedRun is the least a run starting like an image needs, the
	// signature included: less than the base64 of the smallest valid image.
	signedRun = 24
	// blockLine and blockLines: that many consecutive lines at least that
	// long are wrapped data.
	blockLine  = 60
	blockLines = 3
	// bareRun is the least a single run with nothing else telling needs.
	bareRun = 1024
	// pathSegment is the longest part between two slashes a path is taken to
	// have; base64 of that length practically always has a longer one.
	pathSegment = 48
)

// imageSignatures are how the base64 of a PNG, JPEG, GIF and WebP starts.
var imageSignatures = []string{"iVBORw0KGgo", "/9j/", "R0lGOD", "UklGR"}

// dataURIRe matches the head of a data URI carrying base64. The slash of the
// media type may be JSON-escaped.
var dataURIRe = regexp.MustCompile(`(?i)data:[a-z0-9.+-]+(?:\\*/|\\+u002f)[a-z0-9.+-]+(?:;[a-z0-9.+=-]*)*;base64,`)

// MediaData replaces image data in s with MediaMark. A provider that refuses
// a request may quote the request back, images included, in its error body;
// that text goes to the client, the request log, the receipt and the gateway
// log, none of which may hold an image's bytes. Callers classify an error on
// the raw text and apply this to what they pass on, next to the credential
// masking (Text), and before they shorten it.
//
// What goes: a data URI with its payload, also when line breaks or spaces
// split it or the end is cut off; without the "data:" head, a run that starts
// like an image (signedRun, see signed), wrapped lines (blockLines of blockLine) and a
// single run of bareRun that is not a path. Both real and JSON-escaped line
// breaks and slashes are understood. It runs in time linear in len(s).
func MediaData(s string) string {
	return bareData(dataURIs(s))
}

// ErrorText is a refusal's body fit for an error message: trimmed, without
// image data, then cut to ErrorTextLimit. In that order: cut first, a piece
// of an image could be left that is too short to be recognised.
func ErrorText(body string) string {
	s := MediaData(strings.TrimSpace(body))
	if len(s) > ErrorTextLimit {
		s = strings.ToValidUTF8(s[:ErrorTextLimit], "")
	}
	return s
}

// dataURIs replaces every data URI, head and payload.
func dataURIs(s string) string {
	var out strings.Builder
	done := 0
	for _, head := range dataURIRe.FindAllStringIndex(s, -1) {
		if head[0] < done {
			continue
		}
		out.WriteString(s[done:head[0]])
		out.WriteString(MediaMark)
		done = payloadEnd(s, readChunk(s, head[1]))
	}
	if done == 0 {
		return s
	}
	out.WriteString(s[done:])
	return out.String()
}

// bareData replaces the data that has no "data:" head.
func bareData(s string) string {
	var out strings.Builder
	done := 0
	drop := func(from, to int) {
		out.WriteString(s[done:from])
		out.WriteString(MediaMark)
		done = to
	}
	for i := 0; i < len(s); {
		c := readChunk(s, i)
		if len(c.text) == 0 {
			i += skip(s, i)
			continue
		}
		i = c.end
		if signed(s, c) {
			i = payloadEnd(s, c)
			drop(c.start, i)
			continue
		}
		if len(c.text) >= blockLine {
			last, lines, hex := c, 1, isHex(c.text)
			for {
				at, broken := skipSeparators(s, last.end)
				next := readChunk(s, at)
				if !broken || len(next.text) < blockLine {
					break
				}
				last, lines, hex = next, lines+1, hex && isHex(next.text)
			}
			if lines >= blockLines {
				// A list of digests is lines of hex; image data is not.
				if hex {
					i = last.end
					continue
				}
				i = payloadEnd(s, last)
				drop(c.start, i)
				continue
			}
		}
		if len(c.text) >= bareRun && !pathLike(c.text) {
			drop(c.start, c.end)
		}
	}
	if done == 0 {
		return s
	}
	out.WriteString(s[done:])
	return out.String()
}

// chunk is an unbroken run of base64 in s[start:end]; text is the run with
// its escapes undone.
type chunk struct {
	start, end int
	text       []byte
}

func readChunk(s string, at int) chunk {
	c := chunk{start: at, end: at}
	for c.end < len(s) {
		b, n := base64At(s, c.end)
		if n == 0 {
			break
		}
		c.text = append(c.text, b)
		c.end += n
	}
	return c
}

// payloadEnd is where the data that begins with first ends: past every piece
// that separators split off it.
func payloadEnd(s string, first chunk) int {
	end, total := first.end, len(first.text)
	last := first.text
	for {
		// Padding closes base64.
		if len(last) > 0 && last[len(last)-1] == '=' {
			return end
		}
		at, broken := skipSeparators(s, end)
		if at == end {
			return end
		}
		next := readChunk(s, at)
		n := len(next.text)
		switch {
		case n == 0:
			return end
		case n >= longChunk:
		case n >= shortChunk && dataLike(next.text):
		// The short last line of wrapped data: alone on its line, and
		// either looking like data or completing a group of four.
		case broken && alone(s, next.end) &&
			(next.text[n-1] == '=' || dataLike(next.text) || (total+n)%4 == 0):
		default:
			return end
		}
		end, total, last = next.end, total+n, next.text
	}
}

// base64At reads one base64 character at s[i] in any spelling a provider may
// echo it: as it is, or as a JSON escape of '/', '+' or '=' ("\/", "/",
// "+", "="), also escaped twice. n is 0 when there is none.
func base64At(s string, i int) (b byte, n int) {
	if i >= len(s) {
		return 0, 0
	}
	switch c := s[i]; {
	case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '+', c == '/', c == '=':
		return c, 1
	case c != '\\':
		return 0, 0
	}
	slashes := backslashes(s, i)
	rest := s[i+slashes:]
	if strings.HasPrefix(rest, "/") {
		return '/', slashes + 1
	}
	if len(rest) >= 5 && rest[0] == 'u' {
		switch strings.ToLower(rest[1:5]) {
		case "002f":
			return '/', slashes + 5
		case "002b":
			return '+', slashes + 5
		case "003d":
			return '=', slashes + 5
		}
	}
	return 0, 0
}

// separatorAt reads one space or line break at s[i], real or JSON-escaped. n
// is 0 when there is none.
func separatorAt(s string, i int) (n int, lineBreak bool) {
	if i >= len(s) {
		return 0, false
	}
	switch s[i] {
	case ' ', '\t':
		return 1, false
	case '\n', '\r':
		return 1, true
	case '\\':
	default:
		return 0, false
	}
	slashes := backslashes(s, i)
	rest := s[i+slashes:]
	switch {
	case rest == "":
		return 0, false
	case rest[0] == 'n', rest[0] == 'r':
		return slashes + 1, true
	case rest[0] == 't':
		return slashes + 1, false
	case len(rest) >= 5 && rest[0] == 'u':
		switch strings.ToLower(rest[1:5]) {
		case "000a", "000d":
			return slashes + 5, true
		}
	}
	return 0, false
}

// skipSeparators passes the separators at s[i:], and says whether a line
// break was among them.
func skipSeparators(s string, i int) (end int, broken bool) {
	for {
		n, lineBreak := separatorAt(s, i)
		if n == 0 {
			return i, broken
		}
		i += n
		broken = broken || lineBreak
	}
}

// skip is how far to move on from a position no chunk starts at. An escape is
// passed whole, so that the "n" of "\n" does not start the next chunk, and so
// is a run of backslashes, which keeps the scan linear.
func skip(s string, i int) int {
	if n, _ := separatorAt(s, i); n > 0 {
		return n
	}
	if s[i] == '\\' {
		return backslashes(s, i)
	}
	return 1
}

func backslashes(s string, i int) int {
	n := 0
	for i+n < len(s) && s[i+n] == '\\' {
		n++
	}
	return n
}

// alone reports that nothing but a closing quote or bracket, a line break or
// the end follows s[:i] on its line.
func alone(s string, i int) bool {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	if i >= len(s) || strings.IndexByte("\"'}])<,\n\r", s[i]) >= 0 {
		return true
	}
	if s[i] != '\\' {
		return false
	}
	if _, lineBreak := separatorAt(s, i); lineBreak {
		return true
	}
	return strings.HasPrefix(s[i+backslashes(s, i):], `"`)
}

// dataLike tells base64 from a word: a digit or a sign in it, or capitals
// inside it.
func dataLike(text []byte) bool {
	capitals := 0
	for i, c := range text {
		switch {
		case c >= '0' && c <= '9', c == '+', c == '/', c == '=':
			return true
		case i > 0 && c >= 'A' && c <= 'Z':
			capitals++
		}
	}
	return capitals >= 2
}

// signed reports a run of at least signedRun from an image signature on. The
// signature begins a word: it follows a "name=" in the run, whatever the name
// is, or it starts the run, and then the run must not go on from an identifier
// or a path ("x-", "./"), which matters most for the short JPEG one, also a
// directory name.
func signed(s string, c chunk) bool {
	if len(c.text) < signedRun {
		return false
	}
	joined := c.start > 0 && strings.IndexByte("._-~", s[c.start-1]) >= 0
	text := string(c.text)
	for _, sig := range imageSignatures {
		i := 0
		if joined || !strings.HasPrefix(text, sig) {
			if i = strings.Index(text, "="+sig) + 1; i == 0 {
				continue
			}
		}
		if len(text)-i >= signedRun {
			return true
		}
	}
	return false
}

// pathLike reports a run made of short parts between slashes.
func pathLike(text []byte) bool {
	segment, slashes := 0, 0
	for _, c := range text {
		switch c {
		case '+', '=':
			return false
		case '/':
			segment, slashes = 0, slashes+1
		default:
			if segment++; segment > pathSegment {
				return false
			}
		}
	}
	return slashes > 0
}

func isHex(text []byte) bool {
	for _, c := range text {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}
