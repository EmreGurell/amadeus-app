package cliexec

import (
	"regexp"
	"strings"
)

// H2.9a: Claude Code saves every image an MCP tool returns under its own
// config directory and adds a text block naming that file right after the
// image, in the tool_result it streams. Live shape (claude 2.1.305 and
// 2.1.325, stream-json; one such block per image):
//
//	{"type":"text","text":"[Image: source: <home>/.claude/projects/<project>/<session>/tool-results/mcp-amadeus-blob-1792696578375-91gxg2.png]"}
//
// The block is the CLI's bookkeeping, not the tool's answer, and its
// absolute path names the user's home directory; it must not reach a
// tool_result event and through it the session log, the chat journal and
// the clients.
//
// claudeImageSourceBlock matches exactly that block, which is dropped.
// Should a CLI version change the wording, maskImagePaths still finds any
// "[Image: ...]" reference holding an absolute path and replaces the path,
// so the failure mode is a masked reference, never a leaked path.
var (
	claudeImageSourceBlock = regexp.MustCompile(`^\[Image: source: (?:/|[A-Za-z]:[\\/]|~[\\/])[^\]\n]*[\\/]tool-results[\\/]mcp-[^\\/\]\n]*-blob-[^\\/\]\n]*\]$`)
	// absPathStart finds where an absolute path begins inside a reference:
	// a Unix root, a home shorthand ("~/", "~user/"), a drive letter, a UNC
	// prefix or a file: URL, at the start or after a separator or an
	// opening quote ("source: /...", "(C:\\...", `source: "/a b/c.png"`).
	absPathStart = regexp.MustCompile(`(?i)(?:^|[\s:=(,"'\x60])(file:|/|~[\w.-]*[\\/]|[a-z]:[\\/]|\\\\)`)
	// pathMark is anything else that looks like an absolute path somewhere
	// in a reference; with no absPathStart match the reference cannot be
	// split safely and is masked whole.
	pathMark = regexp.MustCompile(`(?i)file:|[a-z]:[\\/]|~[\w.-]*[\\/]|\\\\|(?:^|[^\w.-])/`)
)

// maskedImagePath replaces an absolute path inside an image reference.
const maskedImagePath = "<yol gizlendi>"

const imageRefOpen = "[Image:"

// isClaudeImageSourceBlock reports whether a tool_result text block is the
// CLI's own image-file reference (see claudeImageSourceBlock).
func isClaudeImageSourceBlock(text string) bool {
	return claudeImageSourceBlock.MatchString(strings.TrimSpace(text))
}

// maskImagePaths replaces the absolute path in every "[Image: ...]"
// reference of s, from where the path starts (its opening quote included)
// to the closing bracket: a path may hold spaces, quotes and brackets.
// A reference that holds something path-like but no clear path start is
// masked whole. References without one ("[Image: original 1206x2622,
// displayed at ...]", "[Image: source: shots/a.png]") stay as they are.
func maskImagePaths(s string) string {
	if !strings.Contains(s, imageRefOpen) {
		return s
	}
	var b strings.Builder
	rest := s
	for {
		i := strings.Index(rest, imageRefOpen)
		if i < 0 {
			b.WriteString(rest)
			return b.String()
		}
		b.WriteString(rest[:i])
		ref := rest[i:]
		end, closed := imageRefEnd(ref, len(imageRefOpen))
		inner := ref[len(imageRefOpen):end]
		after := end
		if closed {
			after++
		}
		b.WriteString(maskImageRef(inner, closed, ref[:after]))
		rest = ref[after:]
	}
}

// imageRefEnd finds the closing bracket of the reference ref opens, scanning
// from from. A path may be quoted and hold "]", so the bracket after the
// last closed quote counts when it comes later than the first bracket;
// either way the reference ends at a newline. Without a bracket the
// reference runs to the end of the line (closed false).
func imageRefEnd(ref string, from int) (end int, closed bool) {
	plain, quoted := -1, -1
	var quote byte
	stop := len(ref)
	for j := from; j < len(ref); j++ {
		c := ref[j]
		if c == '\n' {
			stop = j
			break
		}
		if c == ']' && plain < 0 {
			plain = j
		}
		switch {
		case quote == 0 && (c == '"' || c == '\'' || c == '`'):
			quote = c
		case quote != 0 && c == quote:
			quote = 0
		case quote == 0 && c == ']' && quoted < 0:
			quoted = j
		}
		if plain >= 0 && quoted >= 0 {
			break
		}
	}
	switch {
	case quoted > plain:
		return quoted, true
	case plain >= 0:
		return plain, true
	}
	return stop, false
}

// maskImageRef rewrites one reference (inner is what follows "[Image:",
// original the reference as written).
func maskImageRef(inner string, closed bool, original string) string {
	tail := ""
	if closed {
		tail = "]"
	}
	if loc := absPathStart.FindStringSubmatchIndex(inner); loc != nil {
		start := loc[2]
		if start > 0 && strings.IndexByte("\"'`", inner[start-1]) >= 0 {
			start--
		}
		return imageRefOpen + inner[:start] + maskedImagePath + tail
	}
	if pathMark.MatchString(inner) {
		return imageRefOpen + " " + maskedImagePath + tail
	}
	return original
}
