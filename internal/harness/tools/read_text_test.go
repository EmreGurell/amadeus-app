package tools

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func numberedLines(n int) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "satır %d\n", i)
	}
	return b.String()
}

var readTrailerRe = regexp.MustCompile(`\n\[satır (\d+)–(\d+) / toplam (\d+); (devamı için offset=(\d+)|dosya sonu)\]$`)

func TestReadNumbersLinesWithRealNumbersUnderOffset(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "a.txt", numberedLines(30))

	res := run(t, NewReadFile(w), map[string]any{"path": "a.txt", "offset": 10, "limit": 2})

	want := "    10\tsatır 10\n    11\tsatır 11\n[satır 10–11 / toplam 30; devamı için offset=12]"
	if res.Output != want {
		t.Fatalf("Output = %q, want %q", res.Output, want)
	}
}

func TestReadPagesCoverFileExactlyOnce(t *testing.T) {
	w, root := newTestWorkdir(t)
	const total = 5321
	content := numberedLines(total)
	writeFixture(t, root, "big.txt", content)
	tool := NewReadFile(w)

	var rebuilt strings.Builder
	offset, pages, next := 1, 0, 1
	for {
		args := map[string]any{"path": "big.txt"}
		if offset > 1 {
			args["offset"] = offset
		}
		res := run(t, tool, args)
		if res.IsError {
			t.Fatalf("page %d: %s", pages, res.Output)
		}
		pages++
		body, trailer := res.Output, ""
		if m := readTrailerRe.FindStringSubmatchIndex(res.Output); m != nil {
			body, trailer = res.Output[:m[0]], res.Output[m[0]+1:]
		}
		for _, line := range strings.Split(body, "\n") {
			num, text, ok := strings.Cut(line, "\t")
			if !ok || strings.TrimSpace(num) != strconv.Itoa(next) {
				t.Fatalf("page %d: line %q, want number %d", pages, line, next)
			}
			rebuilt.WriteString(text + "\n")
			next++
		}
		if pages == 1 && !strings.Contains(trailer, "[satır 1–2000 / toplam 5321; devamı için offset=2001]") {
			t.Fatalf("first trailer = %q", trailer)
		}
		m := readTrailerRe.FindStringSubmatch("\n" + trailer)
		if m == nil {
			t.Fatalf("page %d has no trailer: %q", pages, trailer)
		}
		if m[5] == "" {
			break
		}
		offset, _ = strconv.Atoi(m[5])
		if offset != next {
			t.Fatalf("trailer offset %d, next unseen line is %d", offset, next)
		}
	}
	if rebuilt.String() != content {
		t.Fatal("pages joined do not equal the file")
	}
	if pages != 3 {
		t.Fatalf("pages = %d, want 3", pages)
	}
}

func TestReadWholeFileHasNoTrailer(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "with-nl.txt", "a\nb\n")
	writeFixture(t, root, "no-nl.txt", "a\nb")
	for _, name := range []string{"with-nl.txt", "no-nl.txt"} {
		res := run(t, NewReadFile(w), map[string]any{"path": name})
		if res.Output != "     1\ta\n     2\tb" {
			t.Errorf("%s: Output = %q", name, res.Output)
		}
	}
}

func TestReadEmptyFile(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "e.txt", "")
	res := run(t, NewReadFile(w), map[string]any{"path": "e.txt"})
	if res.IsError || res.Output != "(e.txt boş)" {
		t.Fatalf("Output = %q", res.Output)
	}
	res = run(t, NewReadFile(w), map[string]any{"path": "e.txt", "offset": 3})
	if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") {
		t.Fatalf("offset past empty file: %q", res.Output)
	}
}

func TestReadOffsetPastEndNamesLineCount(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "a.txt", "a\nb\n")
	res := run(t, NewReadFile(w), map[string]any{"path": "a.txt", "offset": 3})
	if !res.IsError || res.Output != "invalid_input: offset 3, dosyada 2 satır var" {
		t.Fatalf("Output = %q", res.Output)
	}
}

func TestReadRangeReachingEndSaysSo(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "a.txt", "a\nb\nc\n")
	res := run(t, NewReadFile(w), map[string]any{"path": "a.txt", "offset": 2})
	if res.Output != "     2\tb\n     3\tc\n[satır 2–3 / toplam 3; dosya sonu]" {
		t.Fatalf("Output = %q", res.Output)
	}
}

func TestReadCharacterBudgetStopsOnLineBoundary(t *testing.T) {
	w, root := newTestWorkdir(t)
	// 1500-char lines: ~66 fit the 100k budget, far below the 2000-line cap.
	line := strings.Repeat("x", 1500)
	var b strings.Builder
	for i := 0; i < 200; i++ {
		b.WriteString(line + "\n")
	}
	writeFixture(t, root, "wide.txt", b.String())
	tool := NewReadFile(w)

	res := run(t, tool, map[string]any{"path": "wide.txt"})

	m := readTrailerRe.FindStringSubmatch(res.Output)
	if m == nil || m[5] == "" {
		t.Fatalf("want a continuation trailer, tail = %q", res.Output[len(res.Output)-80:])
	}
	last, _ := strconv.Atoi(m[2])
	next, _ := strconv.Atoi(m[5])
	if next != last+1 || last >= 200 || m[3] != "200" {
		t.Fatalf("trailer %v inconsistent", m)
	}
	if len(res.Output) > readFileMaxChars+200 {
		t.Fatalf("output %d chars exceeds budget", len(res.Output))
	}
	body := res.Output[:strings.LastIndex(res.Output, "\n[satır")]
	for _, l := range strings.Split(body, "\n") {
		if !strings.HasSuffix(l, line) {
			t.Fatalf("a line was cut mid-way: %.40q", l)
		}
	}
	// The continuation starts exactly at the first line that did not fit.
	res2 := run(t, tool, map[string]any{"path": "wide.txt", "offset": next})
	if !strings.HasPrefix(res2.Output, fmt.Sprintf("%6d\t", next)) {
		t.Fatalf("second page begins %.20q, want line %d", res2.Output, next)
	}
}

func TestReadTruncatesVeryLongLine(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "min.js", "kısa\n"+strings.Repeat("ş", 5000)+"\nson\n")
	res := run(t, NewReadFile(w), map[string]any{"path": "min.js"})
	lines := strings.Split(res.Output, "\n")
	if len(lines) != 3 {
		t.Fatalf("lines = %d, want 3 (numbering intact): %q", len(lines), res.Output)
	}
	want := "     2\t" + strings.Repeat("ş", 2000) + "[… satır 2 kısaltıldı: toplam 5000 karakter]"
	if lines[1] != want {
		t.Fatalf("line 2 = %.80q… (len %d)", lines[1], len(lines[1]))
	}
	if lines[2] != "     3\tson" {
		t.Fatalf("line 3 = %q", lines[2])
	}
}

func TestReadCRLFShowsNoCarriageReturn(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "w.txt", "a\r\nb\r\n")
	res := run(t, NewReadFile(w), map[string]any{"path": "w.txt"})
	if res.Output != "     1\ta\n     2\tb" {
		t.Fatalf("Output = %q", res.Output)
	}
}

func TestReadUTF8BOMIsText(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "bom.txt", "\xEF\xBB\xBFmerhaba\nüç\n")
	res := run(t, NewReadFile(w), map[string]any{"path": "bom.txt"})
	if res.Output != "     1\tmerhaba\n     2\tüç" {
		t.Fatalf("Output = %q", res.Output)
	}
}

func TestReadBinaryFilesGetOneLineSummary(t *testing.T) {
	w, root := newTestWorkdir(t)
	// A supported image (PNG, JPEG, GIF, WebP) is shown, not summarised: see
	// media_test.go. Unsupported images get conversion advice (H2.9a). A PDF
	// is read through poppler since H2.9a-3 (read_pdf_test.go), so the old
	// "not yet" wording must not come back anywhere.
	utf16 := "\xFF\xFEm\x00e\x00r\x00h\x00a\x00b\x00a\x00"
	const convert, pdf = "sips -s format png", "PDF okuma henüz yok"
	cases := []struct {
		name, content string
		contains      []string
		media         string // the advice a media file gets, "" for none
	}{
		{"a.heic", "\x00\x00\x00\x18ftypheic\x00\x00\x00\x00mif1heic", []string{"image/heic", ".heic", "HEIC görseli desteklenmiyor"}, convert},
		{"a.heif", "\x00\x00\x00\x18ftypmif1\xff\xfe", []string{"image/heif"}, convert},
		{"a.avif", "\x00\x00\x00\x1cftypavif\xff\xfe", []string{"image/avif"}, convert},
		{"a.tiff", "II*\x00\x08\x00\x00\x00\xff\xfe\xfd", []string{"image/tiff"}, convert},
		// Content decides, not the extension.
		{"heic.png", "\x00\x00\x00\x18ftypheic\x00\x00\x00\x00mif1heic", []string{"image/heic", "HEIC"}, convert},
		{"b.bmp", "BM\x3a\x00\x00\x00\x00\x00\x00\x00\x36\x00\x00\x00", []string{"image/bmp", "BMP görseli desteklenmiyor"}, convert},
		{"bomnul.txt", "\xEF\xBB\xBFab\x00cd", []string{"ikili veri"}, ""},
		{"n.dat", "abc\x00def", []string{"application/octet-stream", ".dat"}, ""},
		{"bad.txt", "merhaba \xff\xfe\xfd dünya", []string{"UTF-8 olmayan", "iconv -f <kodlama> -t UTF-8 <yol>"}, ""},
		{"u16.txt", utf16, []string{"UTF-16LE metin"}, ""},
	}
	for _, tc := range cases {
		writeFixture(t, root, tc.name, tc.content)
		res := run(t, NewReadFile(w), map[string]any{"path": tc.name})
		if res.IsError {
			t.Errorf("%s: binary is information, not an error: %s", tc.name, res.Output)
		}
		if strings.Contains(res.Output, "\n") || !strings.HasPrefix(res.Output, "("+tc.name+" ikili dosya: ") ||
			!strings.Contains(res.Output, "içerik gösterilmedi") {
			t.Errorf("%s: Output = %q, want one-line summary", tc.name, res.Output)
		}
		for _, want := range tc.contains {
			if !strings.Contains(res.Output, want) {
				t.Errorf("%s: Output = %q, missing %q", tc.name, res.Output, want)
			}
		}
		for _, advice := range []string{convert, pdf} {
			if got := strings.Contains(res.Output, advice); got != (advice == tc.media) {
				t.Errorf("%s: advice %q present = %v (%q)", tc.name, advice, got, res.Output)
			}
		}
		if strings.Contains(res.Output, "henüz görüntülenemiyor") {
			t.Errorf("%s: the old 'cannot be viewed yet' wording is back: %q", tc.name, res.Output)
		}
		if strings.Contains(res.Output, "text/plain") {
			t.Errorf("%s: a binary file must not be labelled text: %q", tc.name, res.Output)
		}
		if got := strings.Contains(res.Output, "iconv"); got != (tc.name == "bad.txt") {
			t.Errorf("%s: iconv hint = %v (%q)", tc.name, got, res.Output)
		}
		if strings.Contains(res.Output, "ReadMediaFile") {
			t.Errorf("%s: names a tool that does not exist", tc.name)
		}
	}
}

func TestReadNotFoundSuggestions(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "x/foo.go", "package x\n")
	writeFixture(t, root, "x/foo_test.go", "package x\n")
	writeFixture(t, root, "x/other.md", "o\n")
	writeFixture(t, root, "x/.env", "SECRET=1\n")
	writeFixture(t, root, "y/readme.md", "r\n")
	tool := NewReadFile(w)

	// A case-only slip is not reproducible here: on a case-insensitive
	// filesystem (macOS default) Foo.go simply resolves to foo.go. It is
	// covered by TestSimilarityRank; this is a one-character typo instead.
	res := run(t, tool, map[string]any{"path": "x/fooo.go"})
	if !res.IsError || res.Output != "not_found: x/fooo.go bulunamadı (benzer: x/foo.go)" {
		t.Fatalf("Output = %q", res.Output)
	}
	res = run(t, tool, map[string]any{"path": "x/foo.rs"})
	if res.Output != "not_found: x/foo.rs bulunamadı (benzer: x/foo.go, x/foo_test.go)" {
		t.Fatalf("extension difference: %q", res.Output)
	}
	res = run(t, tool, map[string]any{"path": "x/zzzz.txt"})
	if res.Output != "not_found: x/zzzz.txt bulunamadı" {
		t.Fatalf("no suggestion expected: %q", res.Output)
	}
	// A secret file is never offered, even when it is the closest name.
	res = run(t, tool, map[string]any{"path": "x/.ENV"})
	if strings.Contains(res.Output, ".env") && strings.Contains(res.Output, "benzer") {
		t.Fatalf("secret file suggested: %q", res.Output)
	}
	// Missing directory: plain error, no listing attempt leaks anything.
	res = run(t, tool, map[string]any{"path": "nope/foo.go"})
	if res.Output != "not_found: nope/foo.go bulunamadı" {
		t.Fatalf("missing dir: %q", res.Output)
	}
	// Directory outside the workdir is not listed.
	res = run(t, tool, map[string]any{"path": filepath.Join(t.TempDir(), "x.txt")})
	if strings.Contains(res.Output, "benzer") {
		t.Fatalf("suggested outside the workdir: %q", res.Output)
	}
}

func TestReadSuggestionsSkipUnreadableCandidates(t *testing.T) {
	w, root := newTestWorkdir(t)
	outside := t.TempDir()
	writeFixture(t, outside, "sir.txt", "gizli")
	writeFixture(t, root, "d/real.txt", "x")
	if err := os.Symlink(filepath.Join(outside, "sir.txt"), filepath.Join(root, "d", "Sir.txt")); err != nil {
		t.Skipf("symlink: %v", err)
	}
	res := run(t, NewReadFile(w), map[string]any{"path": "d/sir.txt"})
	if strings.Contains(res.Output, "Sir.txt") {
		t.Fatalf("suggested a symlink that escapes the workdir: %q", res.Output)
	}
}

// A 1 GiB sparse file whose first lines are text: reading ten lines must not
// touch the rest. The zeros past the first block are never inspected.
func TestReadHugeFileStreamsOnlyWhatItNeeds(t *testing.T) {
	w, root := newTestWorkdir(t)
	p := filepath.Join(root, "huge.log")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for i := 1; i <= 30; i++ {
		fmt.Fprintf(&b, "%s %d\n", strings.Repeat("g", 500), i)
	}
	if _, err := f.WriteString(b.String()); err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(1 << 30); err != nil {
		t.Skipf("sparse file unsupported: %v", err)
	}
	f.Close()
	tool := NewReadFile(w)

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	start := time.Now()
	res := run(t, tool, map[string]any{"path": "huge.log", "limit": 10})
	elapsed := time.Since(start)
	runtime.ReadMemStats(&after)

	if res.IsError {
		t.Fatalf("Read failed: %s", res.Output)
	}
	if elapsed > 2*time.Second {
		t.Errorf("took %v, want a quick prefix read", elapsed)
	}
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 8<<20 {
		t.Errorf("allocated %d bytes for 10 lines of a 1 GiB file", alloc)
	}
	if !strings.Contains(res.Output, "[satır 1–10; toplam bilinmiyor (dosya 1.0 GiB") ||
		!strings.HasSuffix(res.Output, "devamı için offset=11]") {
		t.Fatalf("trailer = %q", res.Output[strings.LastIndex(res.Output, "\n"):])
	}
}

// One 64 MiB line with no newline: the reader must not buffer it.
func TestReadSingleEnormousLineStaysSmall(t *testing.T) {
	w, root := newTestWorkdir(t)
	f, err := os.Create(filepath.Join(root, "one.js"))
	if err != nil {
		t.Fatal(err)
	}
	chunk := []byte(strings.Repeat("x", 1<<20))
	for i := 0; i < 64; i++ {
		if _, err := f.Write(chunk); err != nil {
			t.Fatal(err)
		}
	}
	f.Close()

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	res := run(t, NewReadFile(w), map[string]any{"path": "one.js"})
	runtime.ReadMemStats(&after)

	if res.IsError || !strings.Contains(res.Output, "[… satır 1 kısaltıldı: toplam 67108864 karakter]") {
		t.Fatalf("Output tail = %q", res.Output[max(0, len(res.Output)-90):])
	}
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 8<<20 {
		t.Errorf("allocated %d bytes for one huge line", alloc)
	}
}

func TestReadStillRejectsDirectoryAndSecret(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "d/f.txt", "x")
	res := run(t, NewReadFile(w), map[string]any{"path": "d"})
	if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") {
		t.Fatalf("dir: %q", res.Output)
	}
	writeFixture(t, root, ".ssh/id_rsa", "key")
	res = run(t, NewReadFile(w), map[string]any{"path": ".ssh/id_rsa"})
	if !res.IsError || res.Code != CodeApprovalDenied {
		t.Fatalf("secret: %+v", res)
	}
}

func TestWithinOneEditAndRank(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{{"abc", "abc", true}, {"abc", "abd", true}, {"abc", "ab", true}, {"abc", "abcd", true}, {"abc", "xbd", false}, {"abc", "a", false}, {"abcd", "acbd", false}} {
		if got := withinOneEdit(tc.a, tc.b); got != tc.want {
			t.Errorf("withinOneEdit(%q,%q)=%v", tc.a, tc.b, got)
		}
	}
}

func TestEditDescriptionMentionsLineNumberPrefix(t *testing.T) {
	w, _ := newTestWorkdir(t)
	if d := NewEditFile(w).Schema().Description; !strings.Contains(d, "satır numarası önekini içermez") {
		t.Fatalf("Edit description = %q", d)
	}
}

func TestSimilarityRank(t *testing.T) {
	for _, tc := range []struct {
		want, have string
		rank       int
	}{
		{"Foo.go", "foo.go", 0},
		{"foo.go", "fooo.go", 1},
		{"foo.rs", "foo.go", 2},
		{"Foo.go", "foo_test.go", 2},
		{"foo.go", "bar.go", -1},
		{"a.go", "b.go", -1},
	} {
		if got := similarityRank(tc.want, tc.have); got != tc.rank {
			t.Errorf("similarityRank(%q,%q) = %d, want %d", tc.want, tc.have, got, tc.rank)
		}
	}
}

// The first block is text, a later block is binary: control bytes must not
// reach the context, tabs stay, and the line count is unchanged.
func TestReadLaterBinaryContentIsNeutralised(t *testing.T) {
	w, root := newTestWorkdir(t)
	var b strings.Builder
	for b.Len() < readSniffBytes+100 {
		b.WriteString("temiz satir\n")
	}
	b.WriteString("a\x00b\x1b[31mc\x7fd\te\n")
	b.WriteString("son\n")
	writeFixture(t, root, "mixed.txt", b.String())
	lines := strings.Count(b.String(), "\n")

	res := run(t, NewReadFile(w), map[string]any{"path": "mixed.txt"})
	if res.IsError {
		t.Fatal(res.Output)
	}
	for _, bad := range []string{"\x00", "\x1b", "\x7f"} {
		if strings.Contains(res.Output, bad) {
			t.Fatalf("control byte %q leaked into Output", bad)
		}
	}
	want := fmt.Sprintf("%6d\ta\uFFFDb\uFFFD[31mc\uFFFDd\te", lines-1)
	if !strings.Contains(res.Output, want) {
		t.Fatalf("Output missing %q", want)
	}
	if !strings.Contains(res.Output, fmt.Sprintf("%6d\tson", lines)) {
		t.Fatalf("line numbering broke")
	}
}
