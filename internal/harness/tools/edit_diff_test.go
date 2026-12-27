package tools

import (
	"fmt"
	"strings"
	"testing"
)

func numbered(lines ...string) string {
	var b strings.Builder
	for i, l := range lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(l)
	}
	return b.String()
}

func TestEditResultShowsChangedRegion(t *testing.T) {
	w, root := newTestWorkdir(t)
	var f strings.Builder
	for i := 1; i <= 20; i++ {
		fmt.Fprintf(&f, "satir %d\n", i)
	}
	writeFixture(t, root, "a.txt", f.String())

	res := run(t, NewEditFile(w), map[string]any{"path": "a.txt", "old_string": "satir 10\n", "new_string": "on\nonbir\n"})
	wantOK(t, res)
	want := numbered(
		"a.txt güncellendi (1 değişiklik)",
		"     7\tsatir 7",
		"     8\tsatir 8",
		"     9\tsatir 9",
		"    10\ton",
		"    11\tonbir",
		"    12\tsatir 11",
		"    13\tsatir 12",
		"    14\tsatir 13",
	)
	if res.Output != want {
		t.Fatalf("Output =\n%s\nwant\n%s", res.Output, want)
	}
	if first := strings.SplitN(res.Output, "\n", 2)[0]; first != "a.txt güncellendi (1 değişiklik)" {
		t.Fatalf("summary line = %q", first)
	}
}

func TestEditResultAtFileStartAndEnd(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "a.txt", "bir\niki\nuc\ndort\nbes\nalti\nyedi\n")
	res := run(t, NewEditFile(w), map[string]any{"path": "a.txt", "old_string": "bir", "new_string": "BIR"})
	want := numbered("a.txt güncellendi (1 değişiklik)",
		"     1\tBIR", "     2\tiki", "     3\tuc", "     4\tdort")
	if res.Output != want {
		t.Fatalf("start:\n%s", res.Output)
	}
	res = run(t, NewEditFile(w), map[string]any{"path": "a.txt", "old_string": "yedi", "new_string": "YEDI"})
	want = numbered("a.txt güncellendi (1 değişiklik)",
		"     4\tdort", "     5\tbes", "     6\talti", "     7\tYEDI")
	if res.Output != want {
		t.Fatalf("end (final newline, no phantom line):\n%s", res.Output)
	}
}

func TestEditResultForDeletionAndEmptyFile(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "a.txt", "bir\niki\nuc\n")
	res := run(t, NewEditFile(w), map[string]any{"path": "a.txt", "old_string": "uc\n", "new_string": ""})
	want := numbered("a.txt güncellendi (1 değişiklik)", "     1\tbir", "     2\tiki")
	if res.Output != want {
		t.Fatalf("deletion at the end:\n%s", res.Output)
	}
	res = run(t, NewEditFile(w), map[string]any{"path": "a.txt", "old_string": "iki\n", "new_string": ""})
	want = numbered("a.txt güncellendi (1 değişiklik)", "     1\tbir")
	if res.Output != want {
		t.Fatalf("deletion:\n%s", res.Output)
	}
	res = run(t, NewEditFile(w), map[string]any{"path": "a.txt", "old_string": "bir\n", "new_string": ""})
	if res.Output != "a.txt güncellendi (1 değişiklik)\n(dosya artık boş)" {
		t.Fatalf("emptied file:\n%s", res.Output)
	}
}

func TestEditResultReplaceAllShowsFirstPlacesAndCountsRest(t *testing.T) {
	w, root := newTestWorkdir(t)
	var f strings.Builder
	for i := 1; i <= 100; i++ {
		fmt.Fprintf(&f, "satir %d\nfoo\n", i)
		for j := 0; j < 10; j++ {
			f.WriteString("dolgu\n")
		}
	}
	writeFixture(t, root, "a.txt", f.String())
	res := run(t, NewEditFile(w), map[string]any{"path": "a.txt", "old_string": "foo", "new_string": "BAR", "replace_all": true})
	wantOK(t, res)
	if !strings.HasPrefix(res.Output, "a.txt güncellendi (100 değişiklik)\n") {
		t.Fatalf("Output = %q", res.Output)
	}
	if n := strings.Count(res.Output, "BAR"); n < 2 || n > editDiffMaxRegions {
		t.Fatalf("%d places shown:\n%s", n, res.Output)
	}
	lines := strings.Split(res.Output, "\n")
	if len(lines) > editDiffMaxLines+3 || len(res.Output) > editDiffMaxChars+200 {
		t.Fatalf("snippet over the cap: %d lines, %d chars", len(lines), len(res.Output))
	}
	last := lines[len(lines)-1]
	shown := strings.Count(res.Output, "BAR")
	if last != fmt.Sprintf("[… ve %d yer daha]", 100-shown) {
		t.Fatalf("last line = %q (shown %d)", last, shown)
	}
	// The first place carries its real line number in the new file.
	if !strings.Contains(res.Output, "     2\tBAR") {
		t.Fatalf("first place not numbered 2:\n%s", res.Output)
	}
}

func TestEditResultReplaceAllNearbyPlacesMerge(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "a.txt", "x\nfoo\nfoo\ny\n")
	res := run(t, NewEditFile(w), map[string]any{"path": "a.txt", "old_string": "foo", "new_string": "bar", "replace_all": true})
	want := numbered("a.txt güncellendi (2 değişiklik)", "     1\tx", "     2\tbar", "     3\tbar", "     4\ty")
	if res.Output != want {
		t.Fatalf("Output =\n%s", res.Output)
	}
}

func TestEditResultCutsLongLines(t *testing.T) {
	w, root := newTestWorkdir(t)
	long := strings.Repeat("ğ", 5000)
	writeFixture(t, root, "min.js", "a\n"+long+" HEDEF\nb\n")
	res := run(t, NewEditFile(w), map[string]any{"path": "min.js", "old_string": "HEDEF", "new_string": "OK"})
	wantOK(t, res)
	if len(res.Output) > 1000 {
		t.Fatalf("a 5000 character line was not cut: %d bytes", len(res.Output))
	}
	if !strings.Contains(res.Output, "[… kısaltıldı: toplam 5003 karakter]") {
		t.Fatalf("Output = %q", res.Output)
	}
}

func TestEditResultBoundsAHugeReplacement(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "a.txt", "bas\nHEDEF\nson\n")
	var nw strings.Builder
	for i := 0; i < 500; i++ {
		fmt.Fprintf(&nw, "yeni satir %d\n", i)
	}
	res := run(t, NewEditFile(w), map[string]any{"path": "a.txt", "old_string": "HEDEF\n", "new_string": nw.String()})
	wantOK(t, res)
	lines := strings.Split(res.Output, "\n")
	if len(lines) > editDiffMaxLines+3 {
		t.Fatalf("%d lines", len(lines))
	}
	if last := lines[len(lines)-1]; !strings.HasPrefix(last, "[… gösterim sınırına ulaşıldı") {
		t.Fatalf("last line = %q", last)
	}
}

func TestEditResultOfCRLFFileHidesCarriageReturns(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "a.txt", "alpha\r\nbeta\r\ngamma\r\n")
	res := run(t, NewEditFile(w), map[string]any{"path": "a.txt", "old_string": "alpha\nbeta", "new_string": "one\ntwo"})
	wantOK(t, res)
	if strings.Contains(res.Output, "\r") {
		t.Fatalf("carriage return leaked: %q", res.Output)
	}
	want := numbered("a.txt güncellendi (1 değişiklik)", "     1\tone", "     2\ttwo", "     3\tgamma")
	if res.Output != want {
		t.Fatalf("Output =\n%s", res.Output)
	}
}

func TestEditResultNeutralisesControlCharacters(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "a.txt", "a\nb\n")
	res := run(t, NewEditFile(w), map[string]any{"path": "a.txt", "old_string": "b", "new_string": "\x1b[31mkirmizi"})
	if strings.Contains(res.Output, "\x1b") {
		t.Fatalf("escape sequence reached the model: %q", res.Output)
	}
}

// TestEditDiffCountsOnlyShownPlaces: places that merge into one shown range
// but fall below the display cut are not "shown"; the trailer must count them.
func TestEditDiffCountsOnlyShownPlaces(t *testing.T) {
	const places = 500
	newStr := strings.Repeat("satır\n", 30) + "son"
	old := strings.Repeat("X\n", places)
	updated := strings.ReplaceAll(old, "X", newStr)
	out := renderEditDiff(updated, editSpans(old, "X", newStr, true), places)
	// Each place is 31 lines; the 40-line budget shows the first whole and
	// the first lines of the second. The other 498 are below the cut.
	want := fmt.Sprintf("[… ve %d yer daha]", places-2)
	if !strings.HasSuffix(out, want) {
		tail := out[max(0, len(out)-160):]
		t.Fatalf("trailer = %q, want suffix %q", tail, want)
	}
}
