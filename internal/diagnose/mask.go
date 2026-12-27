package diagnose

import (
	"net"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"amadeus/internal/redact"
)

// masker takes out of a log line what may say something about the person:
// credentials (package redact), quoted text and JSON, paths, addresses, ids,
// and the person's and the machine's names. What stays is the program's own
// words.
type masker struct {
	names *regexp.Regexp // nil: none known
	short *regexp.Regexp // names masked only as whole words
}

// machineWords are parts of a machine's name that name nobody.
var machineWords = []string{"local", "macbook", "mac", "imac", "mini", "pro", "air", "studio", "lan", "home"}

func newMasker(names []string) masker {
	var parts, short []string
	for _, n := range names {
		for _, w := range strings.FieldsFunc(n, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r) }) {
			switch size := len([]rune(w)); {
			case size < 3 || slices.Contains(machineWords, strings.ToLower(w)):
			case size < 5:
				// A short name also stands inside ordinary words.
				short = append(short, regexp.QuoteMeta(w))
			default:
				parts = append(parts, regexp.QuoteMeta(w))
			}
		}
	}
	any := func(words []string) *regexp.Regexp {
		if len(words) == 0 {
			return nil
		}
		return regexp.MustCompile(`(?i)(?:` + strings.Join(words, "|") + `)`)
	}
	return masker{names: any(parts), short: any(short)}
}

// wholeWords replaces the matches of re that no letter or digit touches. \b
// knows only ASCII: it finds no edge next to the ş of "Şen".
func wholeWords(re *regexp.Regexp, s, with string) string {
	inWord := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
	var b strings.Builder
	end := 0
	for _, at := range re.FindAllStringIndex(s, -1) {
		before, _ := utf8.DecodeLastRuneInString(s[:at[0]])
		after, _ := utf8.DecodeRuneInString(s[at[1]:])
		if inWord(before) || inWord(after) {
			continue
		}
		b.WriteString(s[end:at[0]] + with)
		end = at[1]
	}
	return b.String() + s[end:]
}

var (
	urlRe    = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*)://[^\s"'<>)\]]+`)
	emailRe  = regexp.MustCompile(`[^\s"'<>()=:,;]+@[^\s"'<>(),;]+`)
	quotedRe = regexp.MustCompile("\"(?:\\\\.|[^\"\\\\])*(?:\"|$)|“[^”]*(?:”|$)|«[^»]*(?:»|$)|`[^`]*(?:`|$)|(^|[\\s(=:\\[,])'(?:\\\\.|[^'\\\\])*(?:'|$)")
	jsonRe   = regexp.MustCompile(`\{.*(?:\}|$)`)
	// A path runs to a colon, a bracket or the end: a name may hold spaces, so
	// stopping at one would leave the rest of it. A closed pair of brackets
	// without a colon is taken as part of the name ("Teklif (Ayşe).pdf"). A path
	// that begins inside a word ("a/b") is not one.
	pathRe = regexp.MustCompile(`(^|[^\w./~])((?:~|\.{1,2})?/(?:[^:()\[\]|]|\([^:()]*\)|\[[^:\[\]]*\])*)`)
	winRe  = regexp.MustCompile(`\b[A-Za-z]:\\[^:|]*`)
	ownRe  = regexp.MustCompile(`/((?:apps|internal|cmd|deploy)/[\w./-]+\.(?:go|ts|js|zsh))`)
	idRe   = regexp.MustCompile(`(?i)\b(?:[0-9a-f]{8}-[0-9a-f-]{20,}|[0-9a-f]{12,}|[a-z0-9_-]*[0-9][a-z0-9_-]{23,})\b`)
	ipRe   = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}\b|(?i)[0-9a-f]*(?::[0-9a-f]*){2,8}`)
	hostRe = regexp.MustCompile(`(?i)\b(?:[a-z0-9-]+\.)+(?:com|net|org|io|dev|ai|app|co|tr|local|lan|me|ts\.net|cloud|sh|internal|intranet|corp|home|localdomain|info|biz|edu|gov|eu|de|uk|us|fr|nl|xyz|tech|online|site)\b`)
)

// openHosts are the services everyone's Amadeus talks to.
var openHosts = []string{"anthropic.com", "claude.ai", "openai.com", "chatgpt.com", "github.com", "githubusercontent.com", "googleapis.com", "npmjs.org"}

func openHost(h string) bool {
	h = strings.ToLower(h)
	if h == "localhost" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback() || ip.IsUnspecified()
	}
	for _, o := range openHosts {
		if h == o || strings.HasSuffix(h, "."+o) {
			return true
		}
	}
	return false
}

func (m masker) line(s string) string {
	s = redact.Text(s)
	s = urlRe.ReplaceAllStringFunc(s, func(u string) string {
		scheme, rest, _ := strings.Cut(u, "://")
		hostport, _, _ := strings.Cut(rest, "/")
		if i := strings.LastIndex(hostport, "@"); i >= 0 {
			hostport = hostport[i+1:]
		}
		hostport = strings.TrimRight(strings.SplitN(hostport, "?", 2)[0], ".,;:")
		host := hostport
		if h, _, err := net.SplitHostPort(hostport); err == nil {
			host = h
		}
		if openHost(host) {
			// Without "://", which the path rule would take for a path.
			return scheme + " " + hostport
		}
		return "[adres]"
	})
	s = emailRe.ReplaceAllString(s, "[e-posta]")
	s = quotedRe.ReplaceAllString(s, "${1}[metin]")
	s = jsonRe.ReplaceAllString(s, "[veri]")
	s = pathRe.ReplaceAllStringFunc(s, func(p string) string {
		lead := ""
		if i := strings.IndexAny(p, "~./"); i > 0 {
			lead, p = p[:i], p[i:]
		}
		if own := ownRe.FindStringSubmatch(p); own != nil {
			return lead + own[1]
		}
		return lead + "[yol]"
	})
	s = winRe.ReplaceAllString(s, "[yol]")
	s = ipRe.ReplaceAllStringFunc(s, func(ip string) string {
		bare, tail := ip, ""
		if strings.HasSuffix(ip, ":") && !strings.HasSuffix(ip, "::") {
			bare, tail = ip[:len(ip)-1], ":"
		}
		if openHost(bare) || net.ParseIP(bare) == nil {
			return ip
		}
		return "[adres]" + tail
	})
	s = hostRe.ReplaceAllStringFunc(s, func(h string) string {
		if openHost(h) {
			return h
		}
		return "[adres]"
	})
	s = idRe.ReplaceAllString(s, "[kimlik]")
	if m.names != nil {
		s = m.names.ReplaceAllString(s, "[ad]")
	}
	if m.short != nil {
		s = wholeWords(m.short, s, "[ad]")
	}
	return s
}
