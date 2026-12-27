package tools

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

var markerCounts = regexp.MustCompile(`\[\.\.\. ([0-9 ]+) satır \(([0-9 ]+) karakter\) atlandı, ([0-9 ]+)\. satırdan başlayarak`)

// parseMarker returns the marker's line count, character count and first
// omitted line.
func parseMarker(t *testing.T, out string) (int, int, int) {
	t.Helper()
	m := markerCounts.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no marker in %q", out)
	}
	atoi := func(s string) int {
		n, err := strconv.Atoi(strings.ReplaceAll(s, " ", ""))
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	return atoi(m[1]), atoi(m[2]), atoi(m[3])
}

func paddedLines(n int) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "satır %05d\n", i)
	}
	return b.String()
}

func TestHeadTailUnderBudgetIsUnchanged(t *testing.T) {
	for _, s := range []string{"", "kısa", paddedLines(10), strings.Repeat("ğ", 100)} {
		if got := HeadTail(s, 1000, "/x"); got != s {
			t.Fatalf("HeadTail(%q) = %q, want unchanged", s, got)
		}
	}
	exact := strings.Repeat("a", 500)
	if got := HeadTail(exact, 500, ""); got != exact {
		t.Fatal("text exactly at budget must be unchanged")
	}
}

func TestHeadTailKeepsHeadAndTailOnLineBoundaries(t *testing.T) {
	s := paddedLines(1000) // 12 bytes per line
	out := HeadTail(s, 1200, "/tmp/spill/bash-1.log")

	lines := strings.Split(out, "\n")
	if lines[0] != "satır 00001" {
		t.Fatalf("first line = %q, want the first input line", lines[0])
	}
	if last := lines[len(lines)-1]; last != "satır 01000" {
		t.Fatalf("last line = %q, want the last input line", last)
	}
	markers := 0
	for _, line := range lines {
		if strings.HasPrefix(line, "[... ") {
			markers++
			continue
		}
		if !regexp.MustCompile(`^satır \d{5}$`).MatchString(line) {
			t.Fatalf("line %q is not a whole input line", line)
		}
	}
	if markers != 1 {
		t.Fatalf("markers = %d, want exactly one", markers)
	}
	if !strings.Contains(out, "tam çıktı: /tmp/spill/bash-1.log — Read ile offset/limit vererek oku]") {
		t.Fatalf("marker does not name the spill file: %q", out)
	}
	// Head is ~40 % of the budget, tail ~60 %.
	headPart, tailPart, _ := strings.Cut(out, "\n[... ")
	_, tailPart, _ = strings.Cut(tailPart, "]\n")
	if len(headPart) > 480 || len(tailPart) > 720 || len(tailPart) <= len(headPart) {
		t.Fatalf("head %d bytes, tail %d bytes: want ≤480 / ≤720 and the tail larger", len(headPart), len(tailPart))
	}

	omittedLines, omittedChars, first := parseMarker(t, out)
	headLines := strings.Count(headPart, "\n") + 1
	tailLines := strings.Count(tailPart, "\n") + 1
	if headLines+omittedLines+tailLines != 1000 {
		t.Fatalf("head %d + omitted %d + tail %d lines != 1000", headLines, omittedLines, tailLines)
	}
	if first != headLines+1 {
		t.Fatalf("first omitted line = %d, want %d", first, headLines+1)
	}
	if want := utf8.RuneCountInString(s) - utf8.RuneCountInString(headPart+"\n") - utf8.RuneCountInString(tailPart+"\n"); omittedChars != want {
		t.Fatalf("omitted chars = %d, want %d", omittedChars, want)
	}
}

func TestHeadTailSingleHugeLineCutsOnRuneBoundary(t *testing.T) {
	// One line, all two-byte runes, odd budget: every byte cut would split a
	// rune unless the helper backs off.
	s := strings.Repeat("ş", 50_000)
	out := HeadTail(s, 1001, "")
	if !utf8.ValidString(out) {
		t.Fatal("output is not valid UTF-8")
	}
	head, rest, ok := strings.Cut(out, "\n[... ")
	if !ok {
		t.Fatalf("no marker: %q", out[:80])
	}
	_, tail, _ := strings.Cut(rest, "]\n")
	if head == "" || tail == "" || strings.Trim(head, "ş") != "" || strings.Trim(tail, "ş") != "" {
		t.Fatalf("head/tail should be non-empty runs of ş: %d / %d bytes", len(head), len(tail))
	}
	lines, chars, first := parseMarker(t, out)
	if lines != 1 || first != 1 {
		t.Fatalf("lines = %d first = %d, want 1 / 1 (part of the only line)", lines, first)
	}
	if want := 50_000 - utf8.RuneCountInString(head) - utf8.RuneCountInString(tail); chars != want {
		t.Fatalf("chars = %d, want %d", chars, want)
	}
	if strings.Contains(out, "tam çıktı") {
		t.Fatal("no spill path given, marker must not name one")
	}
}

func TestHeadTailMixedUTF8Lines(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 400; i++ {
		fmt.Fprintf(&b, "%03d çğıöşü 😀 İstanbul\n", i)
	}
	s := b.String()
	out := HeadTail(s, 2000, "")
	if !utf8.ValidString(out) {
		t.Fatal("invalid UTF-8")
	}
	head, rest, _ := strings.Cut(out, "\n[... ")
	_, tail, _ := strings.Cut(rest, "]\n")
	if !strings.HasPrefix(s, head+"\n") || !strings.HasSuffix(s, tail+"\n") {
		t.Fatal("head/tail are not a prefix/suffix of the input at line boundaries")
	}
	lines, chars, _ := parseMarker(t, out)
	if want := 400 - strings.Count(head, "\n") - 1 - strings.Count(tail, "\n") - 1; lines != want {
		t.Fatalf("lines = %d, want %d", lines, want)
	}
	if want := utf8.RuneCountInString(s) - utf8.RuneCountInString(head+"\n") - utf8.RuneCountInString(tail+"\n"); chars != want {
		t.Fatalf("chars = %d, want %d", chars, want)
	}
}

func TestOutputCaptureStreamingMatchesWholeWrite(t *testing.T) {
	s := paddedLines(5000)
	whole := HeadTail(s, 3000, "")
	c := newOutputCapture(3000, SpillTarget{}, "")
	for i := 0; i < len(s); i += 7 {
		_, _ = c.Write([]byte(s[i:min(i+7, len(s))]))
	}
	if got := c.Finish(); got != whole {
		t.Fatalf("streamed render differs from whole render:\n%s\n---\n%s", got, whole)
	}
}

func TestGroupDigits(t *testing.T) {
	for in, want := range map[int64]string{0: "0", 12: "12", 999: "999", 1000: "1 000", 612340: "612 340", 4812: "4 812", 1234567: "1 234 567"} {
		if got := groupDigits(in); got != want {
			t.Errorf("groupDigits(%d) = %q, want %q", in, got, want)
		}
	}
}
