package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGrepFindsMatchesWithFileAndLine(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "internal/router/router.go", "package router\n\nfunc Route() {}\nfunc RouteStream() {}\n")
	writeFixture(t, root, "internal/agents/agents.go", "package agents\n")

	res := run(t, NewGrep(w), map[string]any{"pattern": "func Route", "output_mode": "content"})

	if res.IsError {
		t.Fatalf("grep failed: %s", res.Output)
	}
	if !strings.Contains(res.Output, "internal/router/router.go:3:") {
		t.Fatalf("Output = %q, want file:line prefix for the first match", res.Output)
	}
	if !strings.Contains(res.Output, "internal/router/router.go:4:") {
		t.Fatalf("Output = %q, want the second match too", res.Output)
	}
	if strings.Contains(res.Output, "agents.go") {
		t.Fatalf("Output = %q, matched a file with no match in it", res.Output)
	}
}

func TestGrepGlobFilter(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "a.go", "harness\n")
	writeFixture(t, root, "b.md", "harness\n")

	res := run(t, NewGrep(w), map[string]any{"pattern": "harness", "glob": "**/*.go"})

	if !strings.Contains(res.Output, "a.go") {
		t.Fatalf("Output = %q, want the .go match", res.Output)
	}
	if strings.Contains(res.Output, "b.md") {
		t.Fatalf("Output = %q, want the .md file filtered out", res.Output)
	}
}

func TestGrepInvalidRegexpReportsCompilerMessage(t *testing.T) {
	w, _ := newTestWorkdir(t)

	res := run(t, NewGrep(w), map[string]any{"pattern": "func ("})

	if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") {
		t.Fatalf("Output = %q, want invalid_input", res.Output)
	}
	// The model has to be able to fix its own pattern, so the compiler's
	// message is passed through rather than swallowed.
	if !strings.Contains(res.Output, "func (") {
		t.Fatalf("Output = %q, want it to quote the offending pattern", res.Output)
	}
}

func TestGrepNoMatchesIsNotAnError(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "a.go", "package a\n")

	res := run(t, NewGrep(w), map[string]any{"pattern": "kesinlikle-yok"})

	if res.IsError {
		t.Fatalf("empty result reported as error: %s", res.Output)
	}
	if !strings.Contains(res.Output, "eşleşme yok") {
		t.Fatalf("Output = %q, want a clear no-match message", res.Output)
	}
}

// TestGrepSkipsBinaryFiles: reading a binary into the model's context is worse
// than missing a match inside it.
func TestGrepSkipsBinaryFiles(t *testing.T) {
	w, root := newTestWorkdir(t)
	if err := os.WriteFile(filepath.Join(root, "app.bin"), []byte("harness\x00\x01\x02harness"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, root, "a.go", "harness\n")

	res := run(t, NewGrep(w), map[string]any{"pattern": "harness"})

	if strings.Contains(res.Output, "app.bin") {
		t.Fatalf("Output = %q, want the binary skipped", res.Output)
	}
	if !strings.Contains(res.Output, "a.go") {
		t.Fatalf("Output = %q, want the text match kept", res.Output)
	}
}

func TestGrepRespectsMaxResults(t *testing.T) {
	w, root := newTestWorkdir(t)
	var b strings.Builder
	for i := 0; i < 50; i++ {
		b.WriteString("eslesme\n")
	}
	writeFixture(t, root, "cok.txt", b.String())

	res := run(t, NewGrep(w), map[string]any{"pattern": "eslesme", "max_results": 5, "output_mode": "content"})

	if res.IsError {
		t.Fatalf("grep failed: %s", res.Output)
	}
	lines := strings.Split(strings.TrimSpace(res.Output), "\n")
	hits := 0
	for _, l := range lines {
		if strings.Contains(l, "cok.txt:") {
			hits++
		}
	}
	if hits != 5 {
		t.Fatalf("got %d hits, want exactly 5", hits)
	}
	if !strings.Contains(res.Output, "sınırına ulaşıldı") {
		t.Fatalf("Output = %q, want a note that the limit was hit", res.Output)
	}
}

func TestGrepValidatesMaxResults(t *testing.T) {
	w, _ := newTestWorkdir(t)

	res := run(t, NewGrep(w), map[string]any{"pattern": "x", "max_results": 9000})

	if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") {
		t.Fatalf("Output = %q, want invalid_input", res.Output)
	}
}

func TestGrepRejectsPathOutsideWorkdir(t *testing.T) {
	w, root := newTestWorkdir(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "gizli.txt"), []byte("sır"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "disari")); err != nil {
		t.Skipf("symlink desteklenmiyor: %v", err)
	}

	res := run(t, NewGrep(w), map[string]any{"pattern": "sır", "path": "disari"})

	if !res.IsError || !strings.HasPrefix(res.Output, ClassOutsideWorkdir+":") {
		t.Fatalf("Output = %q, want %s", res.Output, ClassOutsideWorkdir)
	}
}

func TestGrepSkipsNoiseDirectories(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "node_modules/pkg/i.js", "harness\n")
	writeFixture(t, root, "src/i.js", "harness\n")

	res := run(t, NewGrep(w), map[string]any{"pattern": "harness"})

	if strings.Contains(res.Output, "node_modules") {
		t.Fatalf("Output = %q, want node_modules skipped", res.Output)
	}
	if !strings.Contains(res.Output, "src/i.js") {
		t.Fatalf("Output = %q, want the real source hit", res.Output)
	}
}

// TestGrepHonorsContextCancellation: grep is the one file tool that can still
// be walking a large tree after a turn is cancelled.
func TestGrepHonorsContextCancellation(t *testing.T) {
	w, root := newTestWorkdir(t)
	for i := 0; i < 50; i++ {
		writeFixture(t, root, filepath.Join("d", string(rune('a'+i%26))+".txt"), "harness\n")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	input, _ := json.Marshal(map[string]any{"pattern": "harness"})
	res := NewGrep(w).Execute(ctx, input)

	if !res.IsError || !strings.HasPrefix(res.Output, ClassTimeout+":") {
		t.Fatalf("Output = %q, want %s on a cancelled context", res.Output, ClassTimeout)
	}
}

func TestGrepTruncatesVeryLongLines(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "bundle.js", "harness"+strings.Repeat("x", 5000)+"\n")

	res := run(t, NewGrep(w), map[string]any{"pattern": "harness", "output_mode": "content"})

	if res.IsError {
		t.Fatalf("grep failed: %s", res.Output)
	}
	if len(res.Output) > grepMaxLineLength+500 {
		t.Fatalf("output length = %d, want a truncated line", len(res.Output))
	}
	if !strings.Contains(res.Output, "kırpıldı") {
		t.Fatalf("Output = %q, want a truncation marker", res.Output)
	}
}
