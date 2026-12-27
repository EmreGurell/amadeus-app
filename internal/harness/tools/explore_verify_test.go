package tools

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

type exploreFixture struct {
	root string
	wd   *Workdir
}

func newExploreFixture(t *testing.T) exploreFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wd, err := NewWorkdir(root)
	if err != nil {
		t.Fatal(err)
	}
	return exploreFixture{root: root, wd: wd}
}

func (f exploreFixture) write(t *testing.T, rel, content string) {
	t.Helper()
	p := filepath.Join(f.root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

const exploreSample = "package a\n\nfunc One() {}\n\nfunc Two() {\n\treturn\n}\n"

func TestVerifyExploreFindingsCorrectLine(t *testing.T) {
	f := newExploreFixture(t)
	f.write(t, "a.go", exploreSample)
	got, stats := verifyExploreFindings(f.wd, []exploreRawFinding{{Path: "a.go", Line: 3, Quote: "func One() {}", Note: "n"}})
	if stats.Verified != 1 || len(got) != 1 || !got[0].Verified || got[0].Line != 3 || got[0].Path != "a.go" {
		t.Fatalf("%+v %+v", got, stats)
	}
}

func TestVerifyExploreFindingsCorrectsALineThatDrifted(t *testing.T) {
	f := newExploreFixture(t)
	f.write(t, "a.go", exploreSample)
	got, stats := verifyExploreFindings(f.wd, []exploreRawFinding{{Path: "a.go", Line: 7, Quote: "func Two() {"}})
	if stats.Verified != 1 || got[0].Line != 5 {
		t.Fatalf("satır düzeltilmedi: %+v %+v", got, stats)
	}
}

func TestVerifyExploreFindingsLineTooFarStaysUnverified(t *testing.T) {
	f := newExploreFixture(t)
	f.write(t, "a.go", strings.Repeat("x\n", 30)+"needle\n")
	got, stats := verifyExploreFindings(f.wd, []exploreRawFinding{{Path: "a.go", Line: 2, Quote: "needle"}})
	if stats.Unverified != 1 || got[0].Verified || got[0].Line != 2 {
		t.Fatalf("%+v %+v", got, stats)
	}
}

func TestVerifyExploreFindingsMadeUpQuoteAndMissingFile(t *testing.T) {
	f := newExploreFixture(t)
	f.write(t, "a.go", exploreSample)
	got, stats := verifyExploreFindings(f.wd, []exploreRawFinding{
		{Path: "a.go", Line: 3, Quote: "func Three() {}"},
		{Path: "yok.go", Line: 1, Quote: "x"},
		{Path: "dir/yok.go", Line: 1, Quote: "x"},
	})
	if stats.Unverified != 3 || stats.Verified != 0 || stats.Dropped != 0 || len(got) != 3 {
		t.Fatalf("%+v %+v", got, stats)
	}
	for _, g := range got {
		if g.Verified {
			t.Fatalf("doğrulanmamalıydı: %+v", g)
		}
	}
}

func TestVerifyExploreFindingsEmptyQuoteIsNotVerified(t *testing.T) {
	f := newExploreFixture(t)
	f.write(t, "a.go", exploreSample)
	got, stats := verifyExploreFindings(f.wd, []exploreRawFinding{
		{Path: "a.go", Line: 3, Quote: ""},
		{Path: "a.go", Line: 3, Quote: "  \t "},
	})
	if stats.Verified != 0 || stats.Unverified != 2 || got[0].Verified || got[1].Verified {
		t.Fatalf("%+v %+v", got, stats)
	}
}

func TestVerifyExploreFindingsDropsPathsOutsideTheRoot(t *testing.T) {
	f := newExploreFixture(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "o.txt"), []byte("secret text\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.write(t, "a.go", exploreSample)
	if err := os.Symlink(outside, filepath.Join(f.root, "link")); err != nil {
		t.Skip("symlink yok:", err)
	}
	if err := os.Symlink(filepath.Join(outside, "o.txt"), filepath.Join(f.root, "file-link")); err != nil {
		t.Skip("symlink yok:", err)
	}
	raw := []exploreRawFinding{
		{Path: "../" + filepath.Base(outside) + "/o.txt", Line: 1, Quote: "secret text"},
		{Path: filepath.Join(outside, "o.txt"), Line: 1, Quote: "secret text"},
		{Path: "link/o.txt", Line: 1, Quote: "secret text"},
		{Path: "link/yok.txt", Line: 1, Quote: "x"},
		{Path: "file-link", Line: 1, Quote: "secret text"},
		{Path: "", Line: 1, Quote: "x"},
		{Path: "/etc/passwd", Line: 1, Quote: "root"},
		{Path: "a.go", Line: 3, Quote: "func One() {}"},
	}
	got, stats := verifyExploreFindings(f.wd, raw)
	if stats.Dropped != 7 || stats.Verified != 1 || len(got) != 1 || got[0].Path != "a.go" {
		t.Fatalf("%+v %+v", got, stats)
	}
}

func TestVerifyExploreFindingsDropsSecretFiles(t *testing.T) {
	f := newExploreFixture(t)
	f.write(t, ".env", "TOKEN=abc\n")
	f.write(t, "certs/server.pem", "-----BEGIN-----\n")
	f.write(t, ".ssh/config", "Host x\n")
	f.write(t, ".env.example", "TOKEN=\n")
	got, stats := verifyExploreFindings(f.wd, []exploreRawFinding{
		{Path: ".env", Line: 1, Quote: "TOKEN=abc"},
		{Path: "certs/server.pem", Line: 1, Quote: "BEGIN"},
		{Path: ".ssh/config", Line: 1, Quote: "Host x"},
		{Path: ".env.example", Line: 1, Quote: "TOKEN="},
	})
	if stats.Dropped != 3 || len(got) != 1 || got[0].Path != ".env.example" {
		t.Fatalf("%+v %+v", got, stats)
	}
}

func TestVerifyExploreFindingsHugeFileIsNotRead(t *testing.T) {
	f := newExploreFixture(t)
	big := filepath.Join(f.root, "big.txt")
	fh, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	if err := fh.Truncate(exploreMaxFileBytes + 1); err != nil {
		t.Fatal(err)
	}
	_ = fh.Close()
	got, stats := verifyExploreFindings(f.wd, []exploreRawFinding{{Path: "big.txt", Line: 1, Quote: "x"}})
	if stats.Unverified != 1 || got[0].Verified {
		t.Fatalf("%+v %+v", got, stats)
	}
}

func TestVerifyExploreFindingsTotalWorkIsBounded(t *testing.T) {
	f := newExploreFixture(t)
	f.write(t, "a.go", exploreSample)
	budget := int64(3)
	if _, ok := exploreCheckQuote(f.root, filepath.Join(f.root, "a.go"), 3, "func One() {}", &budget); ok {
		t.Fatal("bütçe yetmezken dosya okundu")
	}
}

// A binary (a NUL byte near the start) is not verified, even when the quote is
// literally in it.
func TestVerifyExploreFindingsBinaryFileIsNotVerified(t *testing.T) {
	f := newExploreFixture(t)
	f.write(t, "blob.bin", "needle here\x00\x01\x02 more\n")
	f.write(t, "a.go", exploreSample)
	got, stats := verifyExploreFindings(f.wd, []exploreRawFinding{
		{Path: "blob.bin", Line: 1, Quote: "needle here"},
		{Path: "a.go", Line: 3, Quote: "func One() {}"},
	})
	if stats.Unverified != 1 || stats.Verified != 1 || got[0].Verified || !got[1].Verified {
		t.Fatalf("ikili dosya doğrulandı: %+v %+v", got, stats)
	}
}

// A FIFO is no regular file: it is neither opened for a blocking read nor
// verified.
func TestVerifyExploreFindingsNamedPipeIsNotReadOrWaitedOn(t *testing.T) {
	f := newExploreFixture(t)
	if err := syscall.Mkfifo(filepath.Join(f.root, "pipe"), 0o644); err != nil {
		t.Skip("mkfifo yok:", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		got, stats := verifyExploreFindings(f.wd, []exploreRawFinding{{Path: "pipe", Line: 1, Quote: "x"}})
		if stats.Verified != 0 || len(got) == 1 && got[0].Verified {
			t.Errorf("boru doğrulandı: %+v %+v", got, stats)
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("doğrulama adlandırılmış boruda takıldı")
	}
}

// The check opens the file once, through the root: a path that is a symlink
// leaving the root (what a swap between the lookup and the open would leave) is
// refused at the open, whatever the lookup said before.
func TestVerifyExploreFindingsRefusesASymlinkSwappedInAfterTheLookup(t *testing.T) {
	f := newExploreFixture(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "o.txt"), []byte("secret text\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.write(t, "a.go", "needle\n")
	resolved := filepath.Join(f.root, "a.go")
	budget := int64(exploreMaxVerifyBytes)
	if _, ok := exploreCheckQuote(f.root, resolved, 1, "needle", &budget); !ok {
		t.Fatal("ön koşul: dosya doğrulanmalıydı")
	}
	// The lookup returned `resolved`; now it is a link to a file outside.
	if err := os.Remove(resolved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "o.txt"), resolved); err != nil {
		t.Skip("symlink yok:", err)
	}
	if line, ok := exploreCheckQuote(f.root, resolved, 1, "secret text", &budget); ok {
		t.Fatalf("kök dışına kaçan bağ okundu (satır %d)", line)
	}
}

func TestVerifyExploreFindingsWhitespaceInsensitive(t *testing.T) {
	f := newExploreFixture(t)
	f.write(t, "a.go", "if   x  ==  1 {\n")
	got, _ := verifyExploreFindings(f.wd, []exploreRawFinding{{Path: "a.go", Line: 1, Quote: "if x == 1 {"}})
	if !got[0].Verified {
		t.Fatalf("%+v", got)
	}
}
