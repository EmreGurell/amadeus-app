package vaultsearch

import (
	"strings"
	"unicode/utf8"
)

const (
	maxChunkRunes    = 1000
	maxChunksPerNote = 40
	maxSnippetRunes  = 240
)

// splitNote cuts a note body into pieces of at most maxChunkRunes, on blank
// lines and headings where it can and anywhere where a paragraph is longer.
func splitNote(body string) []string {
	var chunks []string
	var current strings.Builder
	flush := func() {
		if text := strings.TrimSpace(current.String()); text != "" {
			chunks = append(chunks, text)
		}
		current.Reset()
	}
	for _, paragraph := range paragraphs(body) {
		if utf8.RuneCountInString(paragraph) > maxChunkRunes {
			flush()
			chunks = append(chunks, hardSplit(paragraph)...)
			continue
		}
		if current.Len() > 0 && utf8.RuneCountInString(current.String())+utf8.RuneCountInString(paragraph)+2 > maxChunkRunes {
			flush()
		}
		if current.Len() > 0 {
			current.WriteString("\n\n")
		}
		current.WriteString(paragraph)
	}
	flush()
	if len(chunks) > maxChunksPerNote {
		chunks = chunks[:maxChunksPerNote]
	}
	return chunks
}

// paragraphs splits on blank lines and starts a new one at every heading.
func paragraphs(body string) []string {
	var out []string
	var current []string
	flush := func() {
		if len(current) > 0 {
			out = append(out, strings.TrimSpace(strings.Join(current, "\n")))
			current = nil
		}
	}
	for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "":
			flush()
		case strings.HasPrefix(trimmed, "#"):
			flush()
			current = append(current, line)
		default:
			current = append(current, line)
		}
	}
	flush()
	kept := out[:0]
	for _, paragraph := range out {
		if paragraph != "" {
			kept = append(kept, paragraph)
		}
	}
	return kept
}

func hardSplit(text string) []string {
	runes := []rune(text)
	var out []string
	for start := 0; start < len(runes); start += maxChunkRunes {
		end := min(start+maxChunkRunes, len(runes))
		if piece := strings.TrimSpace(string(runes[start:end])); piece != "" {
			out = append(out, piece)
		}
	}
	return out
}

// snippetOf is the first maxSnippetRunes of text with whitespace collapsed.
func snippetOf(text string) string {
	collapsed := strings.Join(strings.Fields(text), " ")
	runes := []rune(collapsed)
	if len(runes) <= maxSnippetRunes {
		return collapsed
	}
	return string(runes[:maxSnippetRunes])
}
