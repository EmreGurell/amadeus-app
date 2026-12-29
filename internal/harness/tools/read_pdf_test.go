//go:build !windows

package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Fake poppler (H2.9a-3). poppler is not installed on the development machine
// and must not be installed by the tests, so pdfinfo, pdftotext and pdftoppm
// are shell scripts that follow the real programs' interface, checked against
// poppler's man pages and sources (utils/pdfinfo.cc prints
// "Pages:           N"; pdftotext writes to stdout for "-" and ends each
// page with a form feed; pdftoppm -singlefile writes "<root>.png"; Error.cc
// prints "<Category>: <text>"; SecurityHandler.cc says "Incorrect password").
//
// The tools get a reduced environment (pdfToolEnv), so the fixture PDF
// itself tells a fake what to do, one directive per line:
//
//	PAGES n           pdfinfo reports n pages
//	P<k> <text>       one line of page k's text (repeatable)
//	ENCRYPTED         every tool fails with poppler's password error
//	DAMAGED           every tool fails with a syntax error naming the file
//	SLEEP <tool>      that tool hangs (its sleep runs as a child process)
//	FLOOD             pdftotext prints without end
//
// Every fake logs its argv to calls.log next to itself, and refuses to run
// without "--" before the file.
const fakePopplerPrelude = `#!/bin/sh
here=$(dirname "$0")
me=$(basename "$0")
{ printf '%s' "$me"; for a in "$@"; do printf ' [%s]' "$a"; done; printf '\n'; } >> "$here/calls.log"
file=""; seen=""
for a in "$@"; do
  if [ -n "$seen" ] && [ -z "$file" ]; then file=$a; fi
  [ "$a" = "--" ] && seen=1
done
if [ -z "$file" ]; then echo "fake: no -- before the file" >&2; exit 98; fi
has() { LC_ALL=C grep -a -q -x -- "$1" "$file"; }
if has ENCRYPTED; then echo "Command Line Error: Incorrect password" >&2; exit 1; fi
if has DAMAGED; then
  echo "Syntax Warning: May not be a PDF file (continuing anyway)" >&2
  echo "Syntax Error: Couldn't find trailer dictionary in '$file'" >&2
  exit 1
fi
if has "SLEEP $me"; then sleep 30 & echo $! > "$here/sleep.pid"; wait; exit 0; fi
`

var fakePopplerBodies = map[string]string{
	"pdfinfo": `n=$(LC_ALL=C sed -n 's/^PAGES \([0-9]*\)$/\1/p' "$file")
printf 'Producer:       fake\nPages:           %s\nEncrypted:      no\n' "$n"
`,
	"pdftotext": `f=""; prev=""; last=""
for a in "$@"; do [ "$prev" = "-f" ] && f=$a; prev=$a; last=$a; done
[ "$last" = "-" ] || { echo "fake: text-file is not -" >&2; exit 97; }
if has FLOOD; then yes AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA; exit 0; fi
LC_ALL=C sed -n "s/^P$f //p" "$file"
printf '\f'
`,
	"pdftoppm": `root=""; for a in "$@"; do root=$a; done
echo "$root" >> "$here/roots.log"
cp "$here/page.png" "$root.png"
`,
}

type fakePoppler struct {
	dir string
}

// installFakePoppler puts the named fakes (all three when none is named) in
// a directory that is the only place findPDFTool looks, and resets the path
// cache around the test.
func installFakePoppler(t *testing.T, names ...string) *fakePoppler {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake poppler tools are shell scripts")
	}
	if len(names) == 0 {
		names = []string{"pdfinfo", "pdftotext", "pdftoppm"}
	}
	dir := t.TempDir()
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(fakePopplerPrelude+fakePopplerBodies[name]), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "page.png"), pngBytes(t, testImage(30, 40)), 0o644); err != nil {
		t.Fatal(err)
	}
	// macOS looks a new script over at its first start, which can take seconds:
	// not in a test's few hundred milliseconds. This run is not in the log.
	for _, name := range names {
		_ = exec.Command(filepath.Join(dir, name)).Run()
	}
	_ = os.Remove(filepath.Join(dir, "calls.log"))
	_ = os.Remove(filepath.Join(dir, "roots.log"))
	usePDFToolDir(t, dir)
	return &fakePoppler{dir: dir}
}

// usePDFToolDir makes dir the only place poppler is looked for ("" = none).
// Only the directory list changes; the lookup itself is findPDFTool's.
func usePDFToolDir(t *testing.T, dir string) {
	t.Helper()
	var dirs []string
	if dir != "" {
		dirs = []string{dir}
	}
	restore := SetPDFToolDirsForTest(dirs)
	oldTemp := pdfTempRoot
	pdfTempRoot = t.TempDir()
	t.Cleanup(func() {
		restore()
		pdfTempRoot = oldTemp
	})
}

// pdfCopyArg is the private copy a call's poppler runs were given, read from
// the first logged call; it must lie in a per-call directory under
// pdfTempRoot, never be the file Read was asked for.
func pdfCopyArg(t *testing.T, call string) string {
	t.Helper()
	m := regexp.MustCompile(`\[--\] \[([^\]]*)\]`).FindStringSubmatch(call)
	if m == nil {
		t.Fatalf("no file after -- in %q", call)
	}
	if dir := filepath.Dir(m[1]); filepath.Dir(dir) != pdfTempRoot || !strings.HasPrefix(filepath.Base(dir), "amadeus-pdf-") || filepath.Base(m[1]) != pdfCopyName {
		t.Fatalf("poppler read %q, not the private copy", m[1])
	}
	return m[1]
}

func (f *fakePoppler) calls(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.dir, "calls.log"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimRight(string(data), "\n"), "\n")
}

// sleepGone waits briefly for the fake's sleep child to be gone: the kill
// must reach the whole process group, not just the shell.
func (f *fakePoppler) sleepGone(t *testing.T) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.dir, "sleep.pid"))
	if err != nil {
		t.Fatalf("the fake never started its sleep: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("child process %d of the killed tool is still alive", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// pdfFixture is a file poppler's fakes understand: a real PDF header with
// the binary comment line, then directives.
func pdfFixture(lines ...string) string {
	return "%PDF-1.7\n%\xE2\xE3\xCF\xD3\n" + strings.Join(lines, "\n") + "\n"
}

func readPDF(t *testing.T, w *Workdir, args map[string]any) Result {
	t.Helper()
	return run(t, NewReadFile(w), args)
}

func tempDirEmpty(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir(pdfTempRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("temp files left behind: %v", entries)
	}
}

func TestParsePDFPages(t *testing.T) {
	good := []struct {
		in          string
		first, last int
	}{
		{"3", 3, 3}, {"1-5", 1, 5}, {" 10 - 20 ", 10, 20}, {"7-7", 7, 7}, {"1-20", 1, 20},
	}
	for _, tc := range good {
		first, last, err := parsePDFPages(tc.in)
		if err != nil || first != tc.first || last != tc.last {
			t.Errorf("parsePDFPages(%q) = %d, %d, %v; want %d, %d", tc.in, first, last, err, tc.first, tc.last)
		}
	}
	bad := map[string]string{
		"0":                         "1'den başlar",
		"0-3":                       "1'den başlar",
		"5-3":                       "sonu başından küçük",
		"1-21":                      "en çok 20 sayfa",
		"-3":                        "anlaşılamadı",
		"3-":                        "anlaşılamadı",
		"a":                         "anlaşılamadı",
		"1,3":                       "anlaşılamadı",
		"1-5-7":                     "anlaşılamadı",
		"":                          "anlaşılamadı",
		"99999999999999999999999":   "çok büyük",
		"1-99999999999999999999999": "çok büyük",
	}
	for in, want := range bad {
		if _, _, err := parsePDFPages(in); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("parsePDFPages(%q) error = %v, want %q", in, err, want)
		}
	}
}

func TestReadPDFTextPagesWithSeparators(t *testing.T) {
	fake := installFakePoppler(t)
	w, root := newTestWorkdir(t)
	abs := writeFixture(t, root, "docs/spec.pdf", pdfFixture("PAGES 3",
		"P1 Birinci sayfa: giriş bölümü burada başlıyor.",
		"P1 İkinci satır       ",
		"P2 Ikinci sayfanin metni yeterince uzun.",
		"P3 Ucuncu sayfa da metin katmani tasiyor."))
	res := readPDF(t, w, map[string]any{"path": "docs/spec.pdf"})
	if res.IsError || len(res.Content) != 0 {
		t.Fatalf("result = %q (error %v, %d blocks), want plain text", res.Output, res.IsError, len(res.Content))
	}
	for _, want := range []string{
		"docs/spec.pdf: PDF, 3 sayfa; okunan sayfalar: 1-3",
		"--- Sayfa 1 ---\nBirinci sayfa: giriş bölümü burada başlıyor.\nİkinci satır\n",
		"--- Sayfa 2 ---\nIkinci sayfanin",
		"--- Sayfa 3 ---\nUcuncu",
		"ReadMediaFile ile oku",
	} {
		if !strings.Contains(res.Output, want) {
			t.Errorf("Output lacks %q:\n%s", want, res.Output)
		}
	}
	if strings.ContainsAny(res.Output, "\f") || strings.Contains(res.Output, "devamı için") {
		t.Errorf("form feed or a continuation hint in a whole read:\n%s", res.Output)
	}
	calls := fake.calls(t)
	if len(calls) != 4 || !strings.HasPrefix(calls[0], "pdfinfo [--] [") || strings.Contains(strings.Join(calls, "\n"), abs) {
		t.Fatalf("calls = %q", calls)
	}
	doc := pdfCopyArg(t, calls[0])
	if want := "pdftotext [-layout] [-enc] [UTF-8] [-f] [2] [-l] [2] [--] [" + doc + "] [-]"; calls[2] != want {
		t.Fatalf("pdftotext call = %q, want %q", calls[2], want)
	}
	tempDirEmpty(t)
}

func TestReadPDFPageRules(t *testing.T) {
	fake := installFakePoppler(t)
	w, root := newTestWorkdir(t)
	lines := []string{"PAGES 12"}
	for i := 1; i <= 12; i++ {
		lines = append(lines, fmt.Sprintf("P%d Sayfa %d metni, boş sayılmayacak kadar uzun.", i, i))
	}
	writeFixture(t, root, "long.pdf", pdfFixture(lines...))

	res := readPDF(t, w, map[string]any{"path": "long.pdf"})
	wantClass(t, res, ClassInvalidInput)
	for _, want := range []string{"12 sayfa", "pages zorunlu", "en çok 20", `pages: "1-12"`} {
		if !strings.Contains(res.Output, want) {
			t.Errorf("no pages on a 12-page PDF: %q lacks %q", res.Output, want)
		}
	}

	res = readPDF(t, w, map[string]any{"path": "long.pdf", "pages": "13"})
	wantClass(t, res, ClassInvalidInput)
	if !strings.Contains(res.Output, "PDF 12 sayfa") {
		t.Errorf("past the end: %q", res.Output)
	}

	before := len(fake.calls(t))
	res = readPDF(t, w, map[string]any{"path": "long.pdf", "pages": "1-21"})
	wantClass(t, res, ClassInvalidInput)
	if !strings.Contains(res.Output, "en çok 20 sayfa") || len(fake.calls(t)) != before {
		t.Errorf("21 pages: %q, poppler ran %d times", res.Output, len(fake.calls(t))-before)
	}

	res = readPDF(t, w, map[string]any{"path": "long.pdf", "pages": "4-6", "offset": 3})
	if res.IsError {
		t.Fatal(res.Output)
	}
	for _, want := range []string{"okunan sayfalar: 4-6", "--- Sayfa 4 ---\nSayfa 4", "--- Sayfa 6 ---", `[devamı için pages: "7-12"]`, "offset/limit PDF'te yok sayıldı"} {
		if !strings.Contains(res.Output, want) {
			t.Errorf("Output lacks %q:\n%s", want, res.Output)
		}
	}
	if strings.Contains(res.Output, "Sayfa 3 ---") || strings.Contains(res.Output, "Sayfa 7 ---") {
		t.Errorf("pages outside 4-6 were read:\n%s", res.Output)
	}

	// A bare integer is the model's natural slip for "5".
	res = run(t, NewReadFile(w), map[string]any{"path": "long.pdf", "pages": 5})
	if res.IsError || !strings.Contains(res.Output, "okunan sayfalar: 5\n") {
		t.Fatalf("pages: 5 = %q", res.Output)
	}
	res = run(t, NewReadFile(w), map[string]any{"path": "long.pdf", "pages": true})
	wantClass(t, res, ClassInvalidInput)
}

func TestReadPDFBlankPagesComeBackAsImages(t *testing.T) {
	fake := installFakePoppler(t)
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "scan.pdf", pdfFixture("PAGES 3",
		"P1 Bu sayfanın metin katmanı var ve yeterince uzun.",
		"P3 12"))
	res := readPDF(t, w, map[string]any{"path": "scan.pdf"})
	if res.IsError {
		t.Fatal(res.Output)
	}
	for _, want := range []string{
		"--- Sayfa 2 ---\n(metin katmanı yok; sayfa görsel olarak verildi)",
		"--- Sayfa 3 ---\n(metin katmanı yok; sayfa görsel olarak verildi)\nmetin katmanındaki: 12",
		"[görsel olarak verilen sayfalar, bu sırayla: 2, 3]",
	} {
		if !strings.Contains(res.Output, want) {
			t.Errorf("Output lacks %q:\n%s", want, res.Output)
		}
	}
	if len(res.Content) != 5 {
		t.Fatalf("Content has %d blocks, want text + (label, image) x 2", len(res.Content))
	}
	var blocks []imageBlock
	for _, c := range res.Content {
		var b imageBlock
		if err := json.Unmarshal(c, &b); err != nil {
			t.Fatal(err)
		}
		blocks = append(blocks, b)
	}
	if blocks[0].Type != "text" || blocks[0].Text != res.Output {
		t.Fatalf("first block must be Output: %+v", blocks[0])
	}
	if blocks[1].Text != "Sayfa 2:" || blocks[3].Text != "Sayfa 3:" || blocks[2].Type != "image" || blocks[4].Type != "image" {
		t.Fatalf("blocks = %+v", blocks)
	}
	data, err := base64.StdEncoding.DecodeString(blocks[2].Data)
	if err != nil || blocks[2].MimeType != "image/png" {
		t.Fatalf("image block: %v %s", err, blocks[2].MimeType)
	}
	if w, h := decodedSize(t, data); w != 30 || h != 40 {
		t.Fatalf("image is %d×%d", w, h)
	}
	if strings.Contains(res.Output, blocks[2].Data[:32]) {
		t.Fatal("image bytes in Output")
	}
	if got := res.ImageBlocks(); len(got) != 2 {
		t.Fatalf("ImageBlocks = %d", len(got))
	}
	var renders []string
	for _, c := range fake.calls(t) {
		if strings.HasPrefix(c, "pdftoppm ") {
			renders = append(renders, c)
		}
	}
	if len(renders) != 2 || !strings.HasPrefix(renders[0], "pdftoppm [-png] [-scale-to] [1568] [-f] [2] [-l] [2] [-singlefile] [--] [") ||
		!strings.Contains(renders[0], "["+pdfTempRoot+string(filepath.Separator)+"amadeus-pdf-") {
		t.Fatalf("renders = %q", renders)
	}
	tempDirEmpty(t)
}

func TestReadPDFImagePageLimit(t *testing.T) {
	installFakePoppler(t)
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "scan.pdf", pdfFixture("PAGES 8"))
	res := readPDF(t, w, map[string]any{"path": "scan.pdf"})
	if res.IsError {
		t.Fatal(res.Output)
	}
	if n := len(res.ImageBlocks()); n != pdfMaxImagePages {
		t.Fatalf("%d images, want %d", n, pdfMaxImagePages)
	}
	for _, want := range []string{
		"[görsel olarak verilen sayfalar, bu sırayla: 1, 2, 3, 4, 5]",
		"[not: şu sayfalar görsel olarak okunmadı (bir çağrıda en çok 5 sayfa, toplam 6.0 MB görsel döner): 6, 7, 8; pages ile tek tek iste (ör. pages: \"6\")]",
		"--- Sayfa 7 ---\n(metin katmanı yok; bu çağrının görsel sınırı doldu (en çok 5 sayfa, toplam 6.0 MB), sayfa görsel olarak okunmadı)",
	} {
		if !strings.Contains(res.Output, want) {
			t.Errorf("Output lacks %q:\n%s", want, res.Output)
		}
	}
	// Nothing had text, so the figure hint would be noise.
	if strings.Contains(res.Output, "ipucu") {
		t.Errorf("hint on an all-scanned read:\n%s", res.Output)
	}
	tempDirEmpty(t)
}

func TestReadPDFWithoutPdftoppmStillReadsText(t *testing.T) {
	installFakePoppler(t, "pdfinfo", "pdftotext")
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "mixed.pdf", pdfFixture("PAGES 2", "P1 Metin katmanı olan birinci sayfa burada."))
	res := readPDF(t, w, map[string]any{"path": "mixed.pdf"})
	if res.IsError || len(res.Content) != 0 {
		t.Fatalf("result = %q", res.Output)
	}
	if !strings.Contains(res.Output, "--- Sayfa 2 ---\n(metin katmanı yok; poppler'ın pdftoppm aracı bulunamadığı için görsel olarak okunamadı)") {
		t.Fatalf("Output:\n%s", res.Output)
	}
}

func TestReadPDFTextGoesThroughTheOutputBudget(t *testing.T) {
	installFakePoppler(t)
	w, root := newTestWorkdir(t)
	spillRoot, err := OpenSpillRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	target, err := spillRoot.Session("s1")
	if err != nil {
		t.Fatal(err)
	}
	w.ConfigureSpill(target)

	lines := []string{"PAGES 10"}
	line := strings.Repeat("uzun bir tablo satırı ", 20) // ~440 bytes
	for p := 1; p <= 10; p++ {
		for i := 0; i < 40; i++ {
			lines = append(lines, fmt.Sprintf("P%d %d/%d %s", p, p, i, line))
		}
	}
	lines = append(lines, "P3 "+strings.Repeat("x", readLineMaxChars+50))
	writeFixture(t, root, "big.pdf", pdfFixture(lines...))
	res := readPDF(t, w, map[string]any{"path": "big.pdf"})
	if res.IsError {
		t.Fatal(res.Output)
	}
	if len(res.Output) > readFileMaxChars+1000 {
		t.Fatalf("Output is %d bytes, over the budget", len(res.Output))
	}
	if !strings.HasPrefix(res.Output, "big.pdf: PDF, 10 sayfa") || !strings.Contains(res.Output, "--- Sayfa 10 ---") {
		t.Fatalf("head or tail lost:\n%.300s", res.Output)
	}
	i := strings.Index(res.Output, "satır (")
	j := strings.Index(res.Output, "tam çıktı: ")
	if i < 0 || j < 0 {
		t.Fatalf("no head/tail marker naming the spill file:\n%s", res.Output[:2000])
	}
	path := res.Output[j+len("tam çıktı: "):]
	path = path[:strings.Index(path, " — ")]
	full, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(full), "--- Sayfa 5 ---\n5/0 ") || !strings.Contains(string(full), "[… satır kısaltıldı: toplam 2050 karakter]") {
		t.Fatal("the spill file does not hold the whole text with long lines cut")
	}
}

func TestReadPDFWithoutPopplerSaysHowToInstall(t *testing.T) {
	usePDFToolDir(t, "")
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "a.pdf", pdfFixture("PAGES 1"))
	res := readPDF(t, w, map[string]any{"path": "a.pdf"})
	wantClass(t, res, ClassCommandFailed)
	for _, want := range []string{"a.pdf: PDF okumak için poppler gerekli", "brew install poppler", "apt install poppler-utils"} {
		if !strings.Contains(res.Output, want) {
			t.Errorf("%q lacks %q", res.Output, want)
		}
	}
	// With pages the caller asked for a PDF: the advice, even for text.
	writeFixture(t, root, "notes.txt", "%PDF-1.4 başlığı hakkında notlar\n")
	res = readPDF(t, w, map[string]any{"path": "notes.txt", "pages": "1"})
	wantClass(t, res, ClassCommandFailed)
}

// Without poppler a text file that only begins with "%PDF-" reads as text,
// as before H2.9a-3; a binary PDF still gets the install advice (above).
func TestReadTextThatStartsLikeAPDFWithoutPoppler(t *testing.T) {
	usePDFToolDir(t, "")
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "notes.pdf", "%PDF-1.4 başlığı hakkında notlar\nikinci satır\n")
	res := readPDF(t, w, map[string]any{"path": "notes.pdf"})
	if res.IsError || res.Output != "     1\t%PDF-1.4 başlığı hakkında notlar\n     2\tikinci satır" {
		t.Fatalf("Output = %q", res.Output)
	}
	writeFixture(t, root, "nul.pdf", "%PDF-1.4\n\x00\x01 ikili\n")
	res = readPDF(t, w, map[string]any{"path": "nul.pdf"})
	wantClass(t, res, ClassCommandFailed)
	if !strings.Contains(res.Output, "poppler gerekli") {
		t.Fatalf("binary PDF without poppler: %q", res.Output)
	}
}

// Poppler is looked for only in the trusted directory list, never through
// PATH, and only a regular executable file counts. The real lookup runs;
// only the list is the test's.
func TestFindPDFToolSearchesOnlyTrustedDirs(t *testing.T) {
	usePDFToolDir(t, "")
	planted := t.TempDir()
	if err := os.WriteFile(filepath.Join(planted, "pdfinfo"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", planted)
	if p, err := findPDFTool("pdfinfo"); err != errPDFToolMissing {
		t.Fatalf("a pdfinfo on PATH was used: %q, %v", p, err)
	}

	notExec, isDir, good := t.TempDir(), t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(notExec, "pdfinfo"), []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(isDir, "pdfinfo"), 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(good, "Cellar-pdfinfo")
	if err := os.WriteFile(target, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Homebrew's bin entries are symlinks into its Cellar.
	fake := filepath.Join(good, "pdfinfo")
	if err := os.Symlink(target, fake); err != nil {
		t.Fatal(err)
	}
	relative := filepath.Base(planted)
	restore := SetPDFToolDirsForTest([]string{relative, filepath.Join(good, "missing"), notExec, isDir, good})
	defer restore()
	if p, err := findPDFTool("pdfinfo"); err != nil || p != fake {
		t.Fatalf("findPDFTool = %q, %v; want %q", p, err, fake)
	}
	// Found once, kept for the process.
	pdfToolDirs = nil
	if p, err := findPDFTool("pdfinfo"); err != nil || p != fake {
		t.Fatalf("cached findPDFTool = %q, %v", p, err)
	}
	// A cached tool that disappeared is reported missing and forgotten.
	os.Remove(fake)
	if _, err := runPDFTool(context.Background(), "pdfinfo", t.TempDir(), time.Second, 1024, "--", "/x"); err != errPDFToolMissing {
		t.Fatalf("vanished tool: %v", err)
	}
	if _, err := findPDFTool("pdfinfo"); err != errPDFToolMissing {
		t.Fatalf("vanished tool still cached: %v", err)
	}

	for goos, want := range map[string]string{"darwin": "/opt/homebrew/bin", "linux": "/usr/bin"} {
		dirs := defaultPDFToolDirs(goos)
		if !containsString(dirs, want) {
			t.Errorf("%s dirs = %q", goos, dirs)
		}
		for _, d := range dirs {
			if !filepath.IsAbs(d) {
				t.Errorf("%s: relative dir %q", goos, d)
			}
		}
	}
}

func TestReadPDFEncryptedAndDamaged(t *testing.T) {
	installFakePoppler(t)
	w, root := newTestWorkdir(t)
	abs := writeFixture(t, root, "locked.pdf", pdfFixture("ENCRYPTED"))
	res := readPDF(t, w, map[string]any{"path": "locked.pdf"})
	wantClass(t, res, ClassInvalidInput)
	if !strings.Contains(res.Output, "parola ile şifreli") || strings.Contains(res.Output, abs) {
		t.Fatalf("encrypted: %q", res.Output)
	}

	abs = writeFixture(t, root, "broken.pdf", pdfFixture("DAMAGED"))
	res = readPDF(t, w, map[string]any{"path": "broken.pdf"})
	wantClass(t, res, ClassInvalidInput)
	if !strings.Contains(res.Output, "PDF açılamadı; bozuk ya da PDF değil (poppler: Syntax Error: Couldn't find trailer dictionary in '<pdf>')") {
		t.Fatalf("damaged: %q", res.Output)
	}
	if strings.Contains(res.Output, abs) || strings.Contains(res.Output, root) {
		t.Fatalf("damaged: the absolute path leaked: %q", res.Output)
	}
}

// A text file that only begins with "%PDF-" is still read as text when
// poppler cannot open it; with pages the caller asked for a PDF and gets
// poppler's error.
func TestReadTextThatStartsLikeAPDF(t *testing.T) {
	installFakePoppler(t)
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "notes.txt", "%PDF-1.4 başlığı hakkında notlar\nDAMAGED\n")
	res := readPDF(t, w, map[string]any{"path": "notes.txt"})
	if res.IsError || res.Output != "     1\t%PDF-1.4 başlığı hakkında notlar\n     2\tDAMAGED" {
		t.Fatalf("Output = %q", res.Output)
	}
	res = readPDF(t, w, map[string]any{"path": "notes.txt", "pages": "1"})
	wantClass(t, res, ClassInvalidInput)
	if !strings.Contains(res.Output, "PDF açılamadı") {
		t.Fatalf("with pages: %q", res.Output)
	}
}

func TestReadPDFTimeoutKillsTheProcessGroup(t *testing.T) {
	fake := installFakePoppler(t)
	old := pdfTextPageTimeout
	pdfTextPageTimeout = 300 * time.Millisecond
	t.Cleanup(func() { pdfTextPageTimeout = old })
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "slow.pdf", pdfFixture("PAGES 1", "SLEEP pdftotext"))
	start := time.Now()
	res := readPDF(t, w, map[string]any{"path": "slow.pdf"})
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("took %v", took)
	}
	if res.IsError || !strings.Contains(res.Output, "(sayfa metni 300ms içinde çıkarılamadı)") {
		t.Fatalf("Output = %q", res.Output)
	}
	fake.sleepGone(t)
}

func TestReadPDFRenderTimeoutLeavesNoTempFiles(t *testing.T) {
	fake := installFakePoppler(t)
	old := pdfRenderPageTimeout
	pdfRenderPageTimeout = 300 * time.Millisecond
	t.Cleanup(func() { pdfRenderPageTimeout = old })
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "slow.pdf", pdfFixture("PAGES 1", "SLEEP pdftoppm"))
	res := readPDF(t, w, map[string]any{"path": "slow.pdf"})
	if res.IsError || !strings.Contains(res.Output, "(metin katmanı yok; sayfa 300ms içinde görsele çevrilemedi)") || len(res.Content) != 0 {
		t.Fatalf("Output = %q", res.Output)
	}
	fake.sleepGone(t)
	tempDirEmpty(t)
}

func TestReadPDFCancelKillsTheProcessGroup(t *testing.T) {
	fake := installFakePoppler(t)
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "slow.pdf", pdfFixture("PAGES 1", "SLEEP pdfinfo"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { // once the tool runs its child: a busy machine starts it late
		for ctx.Err() == nil {
			if data, _ := os.ReadFile(filepath.Join(fake.dir, "sleep.pid")); strings.HasSuffix(string(data), "\n") {
				cancel()
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	input, _ := json.Marshal(map[string]any{"path": "slow.pdf"})
	start := time.Now()
	res := NewReadFile(w).Execute(ctx, input)
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("took %v", took)
	}
	wantClass(t, res, ClassTimeout)
	if !strings.Contains(res.Output, "iptal") {
		t.Fatalf("Output = %q", res.Output)
	}
	fake.sleepGone(t)
	tempDirEmpty(t)
}

func TestReadPDFCallDeadline(t *testing.T) {
	fake := installFakePoppler(t)
	old := pdfCallTimeout
	pdfCallTimeout = 300 * time.Millisecond
	t.Cleanup(func() { pdfCallTimeout = old })
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "slow.pdf", pdfFixture("PAGES 1", "SLEEP pdftotext"))
	res := readPDF(t, w, map[string]any{"path": "slow.pdf"})
	wantClass(t, res, ClassTimeout)
	if !strings.Contains(res.Output, "sınırını aştı; daha az sayfa iste") {
		t.Fatalf("Output = %q", res.Output)
	}
	fake.sleepGone(t)
}

func TestReadPDFFloodIsCut(t *testing.T) {
	installFakePoppler(t)
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "flood.pdf", pdfFixture("PAGES 1", "FLOOD"))
	start := time.Now()
	res := readPDF(t, w, map[string]any{"path": "flood.pdf"})
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("took %v", took)
	}
	if res.IsError || !strings.Contains(res.Output, "(sayfa çıktısı 2 MiB sınırında kesildi)") || len(res.Output) > readFileMaxChars+1000 {
		t.Fatalf("Output (%d bytes) tail = %q", len(res.Output), res.Output[max(0, len(res.Output)-400):])
	}
}

func TestReadPDFTooLarge(t *testing.T) {
	fake := installFakePoppler(t)
	w, root := newTestWorkdir(t)
	abs := writeFixture(t, root, "huge.pdf", pdfFixture("PAGES 1"))
	if err := os.Truncate(abs, pdfMaxFileBytes+1); err != nil {
		t.Fatal(err)
	}
	res := readPDF(t, w, map[string]any{"path": "huge.pdf"})
	wantClass(t, res, ClassInvalidInput)
	if !strings.Contains(res.Output, "PDF çok büyük") || !strings.Contains(res.Output, "pdfseparate") || len(fake.calls(t)) != 0 {
		t.Fatalf("Output = %q, calls %q", res.Output, fake.calls(t))
	}
}

// The file name never becomes an option or shell syntax: no shell runs, the
// path handed over is absolute, and "--" ends poppler's options before it.
func TestReadPDFHostileFileNames(t *testing.T) {
	fake := installFakePoppler(t)
	w, root := newTestWorkdir(t)
	for _, name := range []string{"-upw secret.pdf", "a b;$(touch pwned)`touch pwned2`'\".pdf"} {
		abs := writeFixture(t, root, name, pdfFixture("PAGES 1", "P1 Bu sayfa yeterince uzun bir metin taşıyor."))
		res := readPDF(t, w, map[string]any{"path": name})
		if res.IsError || !strings.Contains(res.Output, "Bu sayfa yeterince uzun") {
			t.Fatalf("%q: %q", name, res.Output)
		}
		calls := fake.calls(t)
		last := calls[len(calls)-1]
		if doc := pdfCopyArg(t, last); !strings.HasSuffix(last, "[--] ["+doc+"] [-]") || strings.Contains(last, abs) || strings.Contains(last, "-upw") {
			t.Fatalf("%q: last call = %q", name, last)
		}
	}
	for _, f := range []string{"pwned", "pwned2"} {
		if _, err := os.Stat(filepath.Join(root, f)); err == nil {
			t.Fatalf("a shell ran the file name (%s exists)", f)
		}
		if _, err := os.Stat(filepath.Join(fake.dir, f)); err == nil {
			t.Fatalf("a shell ran the file name (%s exists)", f)
		}
	}
}

// The PDF path goes through the same resolution as any Read: secret paths,
// paths outside the workdir and escaping symlinks are refused the same way,
// before poppler runs.
func TestReadPDFPathResolutionIsRead(t *testing.T) {
	fake := installFakePoppler(t)
	w, root := newTestWorkdir(t)
	outside := t.TempDir()
	pdf := pdfFixture("PAGES 1", "P1 Bu sayfa yeterince uzun bir metin taşıyor.")
	writeFixture(t, outside, "out.pdf", pdf)
	writeFixture(t, outside, "out.txt", "metin\n")
	writeFixture(t, root, ".secrets/k.pdf", pdf)
	writeFixture(t, root, ".secrets/k.txt", "metin\n")
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Skipf("symlink: %v", err)
	}
	pairs := [][2]string{
		{".secrets/k.pdf", ".secrets/k.txt"},
		{filepath.Join(outside, "out.pdf"), filepath.Join(outside, "out.txt")},
		{"link/out.pdf", "link/out.txt"},
	}
	for _, p := range pairs {
		pdfRes := readPDF(t, w, map[string]any{"path": p[0], "pages": "1"})
		txtRes := readPDF(t, w, map[string]any{"path": p[1]})
		if !pdfRes.IsError || !txtRes.IsError {
			t.Fatalf("%s: PDF %q / text %q, want both refused", p[0], pdfRes.Output, txtRes.Output)
		}
		pdfClass, _, _ := strings.Cut(pdfRes.Output, ":")
		txtClass, _, _ := strings.Cut(txtRes.Output, ":")
		if pdfClass != txtClass {
			t.Fatalf("%s: PDF refused as %q, text as %q", p[0], pdfClass, txtClass)
		}
	}
	if calls := fake.calls(t); len(calls) != 0 {
		t.Fatalf("poppler ran on a refused path: %q", calls)
	}
}

func TestPagesOnlyForPDF(t *testing.T) {
	fake := installFakePoppler(t)
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "a.txt", "bir\niki\n")
	writeBytes(t, root, "shot.png", pngBytes(t, testImage(4, 4)))
	for _, name := range []string{"a.txt", "shot.png"} {
		res := readPDF(t, w, map[string]any{"path": name, "pages": "1"})
		wantClass(t, res, ClassInvalidInput)
		if !strings.Contains(res.Output, "bir PDF değil; pages yalnız PDF'te geçerli") {
			t.Fatalf("%s: %q", name, res.Output)
		}
	}
	if len(fake.calls(t)) != 0 {
		t.Fatal("poppler ran for a non-PDF")
	}
	// Without pages a text file reads exactly as before.
	if res := readPDF(t, w, map[string]any{"path": "a.txt"}); res.Output != "     1\tbir\n     2\tiki" {
		t.Fatalf("text read changed: %q", res.Output)
	}
}

// H2.5a: extracted text is not the file; Edit and Write still need a text
// Read, which a PDF never gets.
func TestPDFReadIsNotAReadRecord(t *testing.T) {
	installFakePoppler(t)
	w, root := newTracked(t)
	writeFixture(t, root, "spec.pdf", pdfFixture("PAGES 2", "P1 Bu sayfa yeterince uzun bir metin taşıyor."))
	res := read(t, w, "spec.pdf")
	if res.IsError || len(res.ImageBlocks()) != 1 {
		t.Fatalf("read = %q", res.Output)
	}
	wantClass(t, write(t, w, "spec.pdf", "x"), ClassNotRead)
	wantClass(t, edit(t, w, "spec.pdf", "PAGES", "SAYFA"), ClassNotRead)
}

func TestReadMediaFileSendsPDFsToRead(t *testing.T) {
	fake := installFakePoppler(t)
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "spec.pdf", pdfFixture("PAGES 1"))
	res := readMedia(t, w, "spec.pdf")
	wantClass(t, res, ClassInvalidInput)
	if !strings.Contains(res.Output, "PDF için Read kullan") || len(fake.calls(t)) != 0 {
		t.Fatalf("%q", res.Output)
	}
}

func TestReadSchemaHasPages(t *testing.T) {
	w, _ := newTestWorkdir(t)
	tool := NewReadFile(w)
	var schema struct {
		Properties map[string]struct {
			Type string `json:"type"`
		} `json:"properties"`
		Required []string `json:"required"`
	}
	if err := json.Unmarshal(tool.Schema().Parameters, &schema); err != nil {
		t.Fatal(err)
	}
	if schema.Properties["pages"].Type != "string" || len(schema.Required) != 1 || len(schema.Properties) != 4 {
		t.Fatalf("schema = %s", tool.Schema().Parameters)
	}
	if !IsReadOnly(tool) || !IsParallelSafe(tool) {
		t.Fatal("Read must stay read-only (no approval card, allowed in plan mode) and parallel-safe")
	}
}

// The environment poppler gets holds none of the gateway's secrets, and its
// home and temp directory are the call's private directory.
func TestPDFToolEnvIsMinimal(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-test-secret")
	t.Setenv("HOME", "/home/x")
	gatewayTmp := filepath.Join(t.TempDir(), "gateway-tmp")
	if err := os.Mkdir(gatewayTmp, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", gatewayTmp)
	env := pdfToolEnv("/opt/homebrew/bin/pdftotext", "/tmp/amadeus-pdf-1")
	joined := strings.Join(env, "\n")
	if strings.Contains(joined, "sk-test-secret") || !strings.Contains(joined, "PATH=/opt/homebrew/bin") ||
		strings.Contains(joined, "/home/x") || strings.Contains(joined, gatewayTmp) ||
		!strings.Contains(joined, "HOME=/tmp/amadeus-pdf-1") || !strings.Contains(joined, "TMPDIR=/tmp/amadeus-pdf-1") {
		t.Fatalf("env = %q", env)
	}

	// And the process of a real read really gets it.
	dir := t.TempDir()
	body := "#!/bin/sh\n/usr/bin/env > \"$(dirname \"$0\")/env.log\"\nprintf 'Pages:           1\\n'\n"
	if err := os.WriteFile(filepath.Join(dir, "pdfinfo"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pdftotext"), []byte("#!/bin/sh\necho 'Yeterince uzun bir sayfa metni burada duruyor.'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	usePDFToolDir(t, dir)
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "a.pdf", pdfFixture("PAGES 1"))
	if res := readPDF(t, w, map[string]any{"path": "a.pdf"}); res.IsError {
		t.Fatal(res.Output)
	}
	out, err := os.ReadFile(filepath.Join(dir, "env.log"))
	if err != nil {
		t.Fatal(err)
	}
	got := string(out)
	home := regexp.MustCompile(`(?m)^HOME=(.*)$`).FindStringSubmatch(got)
	if strings.Contains(got, "sk-test-secret") || !strings.Contains(got, "LC_ALL=C") || home == nil ||
		filepath.Dir(home[1]) != pdfTempRoot || !strings.Contains(got, "TMPDIR="+home[1]+"\n") {
		t.Fatalf("the process environment = %q", got)
	}
	tempDirEmpty(t) // the private home went with the call
}

// Poppler never opens the path Read checked: it reads a private copy taken
// through the descriptor Read opened. A path turned into a symlink to a file
// the check refuses, between the check and poppler, changes nothing.
func TestReadPDFPopplerReadsTheCheckedFile(t *testing.T) {
	fake := installFakePoppler(t)
	w, root := newTestWorkdir(t)
	outside := t.TempDir()
	secret := writeFixture(t, outside, "secret.pdf", pdfFixture("PAGES 1", "P1 GIZLI dosyanin metni, okunmamasi gereken."))
	abs := writeFixture(t, root, "doc.pdf", pdfFixture("PAGES 1", "P1 Denetlenen dosyanin metni yeterince uzun."))
	pdfTestOpened = func() {
		if err := os.Remove(abs); err != nil {
			t.Error(err)
		}
		if err := os.Symlink(secret, abs); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { pdfTestOpened = nil })
	res := readPDF(t, w, map[string]any{"path": "doc.pdf"})
	if res.IsError || !strings.Contains(res.Output, "Denetlenen dosyanin metni") || strings.Contains(res.Output, "GIZLI") {
		t.Fatalf("Output = %q", res.Output)
	}
	for _, c := range fake.calls(t) {
		pdfCopyArg(t, c)
	}
	tempDirEmpty(t)
}

// A file that grew past the limit after the size check is refused by the
// copy, before poppler runs.
func TestReadPDFCopyKeepsTheSizeLimit(t *testing.T) {
	fake := installFakePoppler(t)
	w, root := newTestWorkdir(t)
	abs := writeFixture(t, root, "grows.pdf", pdfFixture("PAGES 1", "P1 Bu sayfa yeterince uzun bir metin taşıyor."))
	pdfTestOpened = func() {
		if err := os.Truncate(abs, pdfMaxFileBytes+1); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { pdfTestOpened = nil })
	res := readPDF(t, w, map[string]any{"path": "grows.pdf"})
	wantClass(t, res, ClassInvalidInput)
	if !strings.Contains(res.Output, "PDF çok büyük") || len(fake.calls(t)) != 0 {
		t.Fatalf("Output = %q, calls %q", res.Output, fake.calls(t))
	}
	tempDirEmpty(t)
}

// The page images of one call stay within pdfImageBudget: pages are given in
// order while they fit, the rest are named in the summary; a page alone over
// the budget is left out with a note.
func TestReadPDFImageBudget(t *testing.T) {
	fake := installFakePoppler(t)
	png, err := os.ReadFile(filepath.Join(fake.dir, "page.png"))
	if err != nil {
		t.Fatal(err)
	}
	one := base64.StdEncoding.EncodedLen(len(png))
	old := pdfImageBudget
	t.Cleanup(func() { pdfImageBudget = old })
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "scan.pdf", pdfFixture("PAGES 4"))

	pdfImageBudget = one*2 + one/2
	res := readPDF(t, w, map[string]any{"path": "scan.pdf"})
	if res.IsError || len(res.ImageBlocks()) != 2 {
		t.Fatalf("%d images: %q", len(res.ImageBlocks()), res.Output)
	}
	for _, want := range []string{
		"[görsel olarak verilen sayfalar, bu sırayla: 1, 2]",
		"görsel olarak okunmadı (bir çağrıda en çok 5 sayfa, toplam " + decimalMB(pdfImageBudget) + " görsel döner): 3, 4; pages ile tek tek iste (ör. pages: \"3\")]",
		"--- Sayfa 3 ---\n(metin katmanı yok; bu çağrının görsel sınırı doldu",
	} {
		if !strings.Contains(res.Output, want) {
			t.Errorf("Output lacks %q:\n%s", want, res.Output)
		}
	}
	total := 0
	for _, b := range res.ImageBlocks() {
		total += base64.StdEncoding.EncodedLen(len(b.Data))
	}
	if total > pdfImageBudget {
		t.Fatalf("images carry %d base64 bytes, budget %d", total, pdfImageBudget)
	}

	pdfImageBudget = one - 1
	res = readPDF(t, w, map[string]any{"path": "scan.pdf", "pages": "1-2"})
	if res.IsError || len(res.ImageBlocks()) != 0 || strings.Contains(res.Output, "[not:") ||
		strings.Count(res.Output, "tek başına bir çağrının görsel sınırını") != 2 {
		t.Fatalf("over-budget pages: %q", res.Output)
	}
	tempDirEmpty(t)
}

// Operating-system failures around poppler come back short and without
// paths; the detail goes to the log with paths masked.
func TestReadPDFSystemErrorsHidePaths(t *testing.T) {
	var logged strings.Builder
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	dir := t.TempDir()
	// Executable but not a program: exec fails with the program's path.
	if err := os.WriteFile(filepath.Join(dir, "pdfinfo"), []byte("\x00\x01\x02 not a program"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pdftotext"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	usePDFToolDir(t, dir)
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "a.pdf", pdfFixture("PAGES 1"))
	res := readPDF(t, w, map[string]any{"path": "a.pdf"})
	wantClass(t, res, ClassCommandFailed)
	if res.Output != "command_failed: a.pdf: pdfinfo çalıştırılamadı" {
		t.Fatalf("start failure: %q", res.Output)
	}
	if strings.Contains(logged.String(), dir) || strings.Contains(logged.String(), pdfTempRoot) || !strings.Contains(logged.String(), "exec format error") {
		t.Fatalf("log = %q", logged.String())
	}

	logged.Reset()
	missing := filepath.Join(t.TempDir(), "no-such-temp-root")
	pdfTempRoot = missing
	res = readPDF(t, w, map[string]any{"path": "a.pdf"})
	wantClass(t, res, ClassCommandFailed)
	if res.Output != "command_failed: a.pdf: PDF için geçici dizin oluşturulamadı" {
		t.Fatalf("temp dir failure: %q", res.Output)
	}
	if strings.Contains(logged.String(), missing) || !strings.Contains(logged.String(), "no such file or directory") {
		t.Fatalf("log = %q", logged.String())
	}
}

// At most pdfMaxConcurrentReads PDF reads run at once; a waiting call that is
// canceled returns at once without running poppler.
func TestReadPDFConcurrencyLimit(t *testing.T) {
	fake := installFakePoppler(t)
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "a.pdf", pdfFixture("PAGES 1", "P1 Bu sayfa yeterince uzun bir metin taşıyor."))
	for i := 0; i < pdfMaxConcurrentReads; i++ {
		pdfReadSlots <- struct{}{}
	}
	held := pdfMaxConcurrentReads
	t.Cleanup(func() {
		for ; held > 0; held-- {
			<-pdfReadSlots
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	input, _ := json.Marshal(map[string]any{"path": "a.pdf"})
	start := time.Now()
	res := NewReadFile(w).Execute(ctx, input)
	if took := time.Since(start); took < 150*time.Millisecond || took > 3*time.Second {
		t.Fatalf("took %v: the call did not wait for a slot, or did not return on cancel", took)
	}
	wantClass(t, res, ClassTimeout)
	if len(fake.calls(t)) != 0 {
		t.Fatalf("poppler ran without a slot: %q", fake.calls(t))
	}
	<-pdfReadSlots
	held--
	if res := readPDF(t, w, map[string]any{"path": "a.pdf"}); res.IsError {
		t.Fatalf("with a free slot: %q", res.Output)
	}
}
