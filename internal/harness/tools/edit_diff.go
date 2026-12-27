package tools

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// Edit's result carries the new text of the changed region, so the model can
// keep going without a Read to see what it just did (an extra turn and the
// tokens of a whole file). Bounded on purpose: the result is context the model
// pays for on every later turn.
const (
	// editDiffContext is the unchanged lines shown on each side of a change.
	editDiffContext = 3
	// editDiffMaxLines / editDiffMaxChars cap the whole snippet. A replace_all
	// over hundreds of places, or a new_string of a thousand lines, shows its
	// start and says what was left out.
	editDiffMaxLines = 40
	editDiffMaxChars = 2000
	// editDiffMaxRegions is how many replace_all places are located for
	// display; the rest are only counted ("ve N yer daha").
	editDiffMaxRegions = 8
	// editDiffLineChars cuts one displayed line (a minified file is one line).
	editDiffLineChars = 200
)

// editSpan is the byte range the new text occupies in the updated content.
type editSpan struct{ start, end int }

// editSpans locates where the first replacements landed in the updated
// content. content is the file before the edit; every replacement turned
// oldStr into newStr, left to right, so the i-th one sits delta bytes per
// earlier replacement away from where it was.
func editSpans(content, oldStr, newStr string, replaceAll bool) []editSpan {
	limit := 1
	if replaceAll {
		limit = editDiffMaxRegions
	}
	delta := len(newStr) - len(oldStr)
	var spans []editSpan
	from := 0
	for len(spans) < limit {
		i := strings.Index(content[from:], oldStr)
		if i < 0 {
			break
		}
		at := from + i
		start := at + len(spans)*delta
		spans = append(spans, editSpan{start, start + len(newStr)})
		from = at + len(oldStr)
	}
	return spans
}

type diffRange struct {
	firstNo, lastNo int // line numbers shown (1-based), context included
	begin, end      int // byte range of those lines in the updated content, no trailing \n
	// changeNos is the first changed line of every replacement this range
	// covers. A replacement counts as shown once that line is printed, so a
	// range cut short by the budget does not claim the ones below the cut.
	changeNos []int
}

// renderEditDiff shows the changed regions of updated in Read's numbered
// format. replaced is the total number of replacements; spans locate the first
// of them.
func renderEditDiff(updated string, spans []editSpan, replaced int) string {
	if updated == "" {
		return "(dosya artık boş)"
	}
	var ranges []diffRange
	for _, sp := range spans {
		r := diffRangeFor(updated, sp)
		if n := len(ranges); n > 0 && r.firstNo <= ranges[n-1].lastNo+1 {
			prev := &ranges[n-1]
			if r.lastNo > prev.lastNo {
				prev.lastNo, prev.end = r.lastNo, r.end
			}
			prev.changeNos = append(prev.changeNos, r.changeNos...)
			continue
		}
		ranges = append(ranges, r)
	}

	var (
		out       strings.Builder
		lines     int
		shown     int
		truncated bool
	)
render:
	for i, r := range ranges {
		no := r.firstNo
		for pos := r.begin; ; no++ {
			nl := strings.IndexByte(updated[pos:r.end], '\n')
			lineEnd := r.end
			if nl >= 0 {
				lineEnd = pos + nl
			}
			rendered := fmt.Sprintf("%6d\t%s", no, diffLine(updated[pos:lineEnd]))
			// The gap marker between two places is a line of the budget too.
			gap := i > 0 && pos == r.begin
			need := 1
			if gap {
				need = 2
			}
			if lines+need > editDiffMaxLines || (lines > 0 && out.Len()+1+len(rendered) > editDiffMaxChars) {
				truncated = true
				break render
			}
			if gap {
				out.WriteString("\n[…]")
				lines++
			}
			if out.Len() > 0 {
				out.WriteByte('\n')
			}
			out.WriteString(rendered)
			lines++
			for _, c := range r.changeNos {
				if c == no {
					shown++
				}
			}
			if nl < 0 {
				break
			}
			pos = lineEnd + 1
		}
	}
	if rest := replaced - shown; rest > 0 {
		if truncated {
			out.WriteString("\n[… gösterim sınırına ulaşıldı; değişikliğin tamamı için Read kullan]")
		}
		if replaced > 1 {
			fmt.Fprintf(&out, "\n[… ve %d yer daha]", rest)
		}
	} else if truncated {
		out.WriteString("\n[… gösterim sınırına ulaşıldı; devamı için Read kullan]")
	}
	return out.String()
}

// diffRangeFor widens one changed span to whole lines plus context.
func diffRangeFor(updated string, sp editSpan) diffRange {
	if sp.start >= len(updated) && sp.start > 0 {
		// A deletion at the very end: show the last line, not a phantom one.
		sp.start = len(updated) - 1
		sp.end = sp.start
	}
	firstNo := strings.Count(updated[:sp.start], "\n") + 1
	begin := strings.LastIndexByte(updated[:sp.start], '\n') + 1

	// The last byte the new text occupies; an empty replacement (a deletion)
	// still shows the line where the text used to be.
	last := sp.start
	if sp.end > sp.start {
		last = sp.end - 1
	}
	lastNo := firstNo + strings.Count(updated[sp.start:last], "\n")
	end := len(updated)
	if nl := strings.IndexByte(updated[last:], '\n'); nl >= 0 {
		end = last + nl
	}

	r := diffRange{changeNos: []int{firstNo}}
	r.firstNo, r.begin = firstNo, begin
	for k := 0; k < editDiffContext && r.begin > 0; k++ {
		r.begin = strings.LastIndexByte(updated[:r.begin-1], '\n') + 1
		r.firstNo--
	}
	r.lastNo, r.end = lastNo, end
	for k := 0; k < editDiffContext && r.end < len(updated)-1; k++ {
		// r.end sits on a \n that is followed by another line (a final \n has
		// nothing after it to show).
		next := strings.IndexByte(updated[r.end+1:], '\n')
		if next < 0 {
			r.end = len(updated)
		} else {
			r.end = r.end + 1 + next
		}
		r.lastNo++
	}
	return r
}

// diffLine prepares one line for display like Read does: no \r of a CRLF
// file, control characters neutralised, a very long line cut with a note.
func diffLine(line string) string {
	line = strings.TrimSuffix(line, "\r")
	line = neutraliseControls(strings.ToValidUTF8(line, "�"))
	if len(line) <= editDiffLineChars {
		return line
	}
	chars := utf8.RuneCountInString(line)
	if chars <= editDiffLineChars {
		return line
	}
	cut := 0
	for i := 0; i < editDiffLineChars; i++ {
		_, size := utf8.DecodeRuneInString(line[cut:])
		cut += size
	}
	return line[:cut] + fmt.Sprintf("[… kısaltıldı: toplam %d karakter]", chars)
}
