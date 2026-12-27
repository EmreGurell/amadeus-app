package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/harness/filechange"
)

// run executes a tool with JSON built from a Go map, so tests read as the
// model would call them.
func run(t *testing.T, tool Tool, args map[string]any) Result {
	t.Helper()
	input, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return tool.Execute(context.Background(), input)
}

func writeFixture(t *testing.T, root, rel, content string) string {
	t.Helper()
	abs := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return abs
}

func TestReadFileReturnsNumberedContent(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "internal/router/router.go", "package router\n\nfunc Route() {}\n")
	tool := NewReadFile(w)

	res := run(t, tool, map[string]any{"path": "internal/router/router.go"})

	if res.IsError {
		t.Fatalf("Read failed: %s", res.Output)
	}
	// Line numbers are a display gutter (H2.3b); the file text after the tab
	// is verbatim, which is what Edit's old_string is matched against.
	if res.Output != "     1\tpackage router\n     2\t\n     3\tfunc Route() {}" {
		t.Fatalf("Output = %q, want numbered lines and no trailer for a whole file", res.Output)
	}
}

func TestReadFileLineRange(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "a.txt", "bir\niki\nüç\ndört\nbeş\n")
	tool := NewReadFile(w)

	res := run(t, tool, map[string]any{"path": "a.txt", "offset": 2, "limit": 2})

	if res.IsError {
		t.Fatalf("Read failed: %s", res.Output)
	}
	if res.Output != "     2\tiki\n     3\tüç\n[satır 2–3 / toplam 5; devamı için offset=4]" {
		t.Fatalf("Output = %q, want lines 2-3 with their real numbers and a trailer", res.Output)
	}
}

func TestReadFileErrorClasses(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "var.txt", "x")
	if err := os.MkdirAll(filepath.Join(root, "dizin"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The escape target must exist: for a missing path EvalSymlinks fails with
	// not_found before containment is checked, and a fixed "../../../etc/passwd"
	// only exists at the right tmp depth (Linux, not macOS).
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("gizli"), 0o644); err != nil {
		t.Fatal(err)
	}
	escape, err := filepath.Rel(root, outside)
	if err != nil {
		t.Fatal(err)
	}
	tool := NewReadFile(w)

	cases := []struct {
		name  string
		args  map[string]any
		class string
	}{
		{"missing file", map[string]any{"path": "yok.txt"}, ClassNotFound},
		{"escape", map[string]any{"path": escape}, ClassOutsideWorkdir},
		{"directory", map[string]any{"path": "dizin"}, ClassInvalidInput},
		{"no path", map[string]any{}, ClassInvalidInput},
		{"limit too large", map[string]any{"path": "var.txt", "limit": 5000}, ClassInvalidInput},
		{"offset past end", map[string]any{"path": "var.txt", "offset": 99}, ClassInvalidInput},
		{"unknown field", map[string]any{"path": "var.txt", "file_path": "x"}, ClassInvalidInput},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := run(t, tool, tc.args)
			if !res.IsError {
				t.Fatalf("expected failure, got %q", res.Output)
			}
			if !strings.HasPrefix(res.Output, tc.class+":") {
				t.Fatalf("Output = %q, want class %q", res.Output, tc.class)
			}
		})
	}
}

// TestReadFileRejectsSymlinkEscape is the tool-level counterpart of the
// Workdir test: the guarantee has to hold through the tool, not only in the
// helper it calls.
func TestReadFileRejectsSymlinkEscape(t *testing.T) {
	w, root := newTestWorkdir(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "gizli.txt"), []byte("sır"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "disari")); err != nil {
		t.Skipf("symlink desteklenmiyor: %v", err)
	}

	res := run(t, NewReadFile(w), map[string]any{"path": "disari/gizli.txt"})

	if !res.IsError || !strings.HasPrefix(res.Output, ClassOutsideWorkdir+":") {
		t.Fatalf("Output = %q, want %s", res.Output, ClassOutsideWorkdir)
	}
	if strings.Contains(res.Output, "sır") {
		t.Fatal("Read leaked the contents of a file outside the workdir")
	}
}

func TestWriteFileCreatesParentDirectories(t *testing.T) {
	w, root := newTestWorkdir(t)
	tool := NewWriteFile(w)

	res := run(t, tool, map[string]any{"path": "a/b/c.txt", "content": "merhaba\n"})

	if res.IsError {
		t.Fatalf("Write failed: %s", res.Output)
	}
	got, err := os.ReadFile(filepath.Join(root, "a", "b", "c.txt"))
	if err != nil {
		t.Fatalf("file not written: %v", err)
	}
	if string(got) != "merhaba\n" {
		t.Fatalf("content = %q", got)
	}
}

func TestFileChangeResultsStayOutOfToolOutput(t *testing.T) {
	t.Run("Write", func(t *testing.T) {
		w, root := newTestWorkdir(t)
		writeFixture(t, root, "notes.md", "old\n")

		res := run(t, NewWriteFile(w), map[string]any{"path": "notes.md", "content": "new\n"})

		assertStructuredFileChange(t, res)
	})
	t.Run("Edit", func(t *testing.T) {
		w, root := newTestWorkdir(t)
		writeFixture(t, root, "notes.md", "old\n")

		res := run(t, NewEditFile(w), map[string]any{
			"path": "notes.md", "old_string": "old", "new_string": "new",
		})

		assertStructuredFileChange(t, res)
	})
}

func assertStructuredFileChange(t *testing.T, res Result) {
	t.Helper()
	if res.IsError {
		t.Fatalf("file tool failed: %s", res.Output)
	}
	if strings.Contains(res.Output, "[amadeus-file-change:") {
		t.Fatalf("internal file marker leaked into Output: %q", res.Output)
	}
	if len(res.FileChanges) != 1 || res.FileChanges[0].Path != "notes.md" {
		t.Fatalf("FileChanges = %+v, want structured change for notes.md", res.FileChanges)
	}
	if res.FileChanges[0].Insertions == 0 && res.FileChanges[0].Deletions == 0 {
		t.Fatalf("FileChanges = %+v, want a non-empty card", res.FileChanges)
	}
}

func TestWriteFileOverwritesOversizedFileWithoutChangeCard(t *testing.T) {
	w, root := newTestWorkdir(t)
	path := writeFixture(t, root, "large.txt", strings.Repeat("x", filechange.MaxDiffBytes+1))

	res := run(t, NewWriteFile(w), map[string]any{"path": "large.txt", "content": "replacement\n"})
	if res.IsError {
		t.Fatalf("Write failed: %s", res.Output)
	}
	if len(res.FileChanges) != 0 {
		t.Fatalf("FileChanges = %+v, want no card for oversized previous file", res.FileChanges)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "replacement\n" {
		t.Fatalf("content = %q, want replacement", got)
	}
}

// TestWriteFileDistinguishesEmptyFromMissingContent: writing an empty file is
// legitimate; forgetting the field is not. A plain string field would collapse
// the two.
func TestWriteFileDistinguishesEmptyFromMissingContent(t *testing.T) {
	w, _ := newTestWorkdir(t)
	tool := NewWriteFile(w)

	if res := run(t, tool, map[string]any{"path": "bos.txt", "content": ""}); res.IsError {
		t.Fatalf("empty content rejected: %s", res.Output)
	}
	res := run(t, tool, map[string]any{"path": "eksik.txt"})
	if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") {
		t.Fatalf("missing content = %q, want invalid_input", res.Output)
	}
}

func TestWriteFileRejectsEscape(t *testing.T) {
	w, root := newTestWorkdir(t)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "disari")); err != nil {
		t.Skipf("symlink desteklenmiyor: %v", err)
	}

	res := run(t, NewWriteFile(w), map[string]any{"path": "disari/yeni.txt", "content": "x"})

	if !res.IsError || !strings.HasPrefix(res.Output, ClassOutsideWorkdir+":") {
		t.Fatalf("Output = %q, want %s", res.Output, ClassOutsideWorkdir)
	}
	if _, err := os.Stat(filepath.Join(outside, "yeni.txt")); err == nil {
		t.Fatal("Write wrote through an escaping symlink")
	}
}

func TestEditFileReplacesExactlyOnce(t *testing.T) {
	w, root := newTestWorkdir(t)
	abs := writeFixture(t, root, "r.go", "package router\n\nconst x = 1\n")

	res := run(t, NewEditFile(w), map[string]any{
		"path": "r.go", "old_string": "const x = 1", "new_string": "const x = 2",
	})

	if res.IsError {
		t.Fatalf("Edit failed: %s", res.Output)
	}
	got, _ := os.ReadFile(abs)
	if string(got) != "package router\n\nconst x = 2\n" {
		t.Fatalf("content = %q", got)
	}
}

func TestEditFileCanEditOversizedFileWithoutChangeCard(t *testing.T) {
	w, root := newTestWorkdir(t)
	content := strings.Repeat("x", filechange.MaxDiffBytes+1) + "target"
	path := writeFixture(t, root, "large.txt", content)

	res := run(t, NewEditFile(w), map[string]any{
		"path": "large.txt", "old_string": "target", "new_string": "updated",
	})
	if res.IsError {
		t.Fatalf("Edit failed: %s", res.Output)
	}
	if len(res.FileChanges) != 0 {
		t.Fatalf("FileChanges = %+v, want no card for oversized file", res.FileChanges)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(got), "updated") {
		t.Fatalf("file suffix = %q, want updated", string(got[len(got)-7:]))
	}
}

// TestEditFileFailsLoudlyOnAmbiguity is the reason exact-match editing was
// chosen: if the model's picture of the file is stale, the edit must not land
// somewhere plausible.
func TestEditFileFailsLoudlyOnAmbiguity(t *testing.T) {
	w, root := newTestWorkdir(t)
	abs := writeFixture(t, root, "r.go", "x := 1\ny := 2\nx := 1\n")
	tool := NewEditFile(w)

	res := run(t, tool, map[string]any{"path": "r.go", "old_string": "x := 1", "new_string": "x := 9"})
	if !res.IsError || !strings.HasPrefix(res.Output, ClassMultipleMatches+":") {
		t.Fatalf("Output = %q, want %s", res.Output, ClassMultipleMatches)
	}
	if got, _ := os.ReadFile(abs); string(got) != "x := 1\ny := 2\nx := 1\n" {
		t.Fatalf("file was modified despite the ambiguity: %q", got)
	}

	res = run(t, tool, map[string]any{"path": "r.go", "old_string": "yok", "new_string": "z"})
	if !res.IsError || !strings.HasPrefix(res.Output, ClassNoMatch+":") {
		t.Fatalf("Output = %q, want %s", res.Output, ClassNoMatch)
	}
}

func TestEditFileReplaceAll(t *testing.T) {
	w, root := newTestWorkdir(t)
	abs := writeFixture(t, root, "r.go", "a\na\na\n")

	res := run(t, NewEditFile(w), map[string]any{
		"path": "r.go", "old_string": "a", "new_string": "b", "replace_all": true,
	})

	if res.IsError {
		t.Fatalf("Edit failed: %s", res.Output)
	}
	if got, _ := os.ReadFile(abs); string(got) != "b\nb\nb\n" {
		t.Fatalf("content = %q", got)
	}
	if !strings.Contains(res.Output, "3") {
		t.Fatalf("Output = %q, want the replacement count", res.Output)
	}
}

func TestEditFilePreservesFileMode(t *testing.T) {
	w, root := newTestWorkdir(t)
	abs := writeFixture(t, root, "script.sh", "echo eski\n")
	if err := os.Chmod(abs, 0o755); err != nil {
		t.Fatal(err)
	}

	if res := run(t, NewEditFile(w), map[string]any{
		"path": "script.sh", "old_string": "eski", "new_string": "yeni",
	}); res.IsError {
		t.Fatalf("Edit failed: %s", res.Output)
	}

	info, err := os.Stat(abs)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("mode = %v, want 0755 (an edit must not strip the executable bit)", info.Mode().Perm())
	}
}

func TestEditFileRejectsNoOpAndEmptyOldString(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "r.go", "x")
	tool := NewEditFile(w)

	for _, tc := range []map[string]any{
		{"path": "r.go", "old_string": "x", "new_string": "x"},
		{"path": "r.go", "old_string": "", "new_string": "y"},
	} {
		res := run(t, tool, tc)
		if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") {
			t.Fatalf("args %v -> %q, want invalid_input", tc, res.Output)
		}
	}
}

func TestGlobMatchesAnyDepth(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "internal/router/router.go", "")
	writeFixture(t, root, "internal/router/router_test.go", "")
	writeFixture(t, root, "internal/agents/agents_test.go", "")
	writeFixture(t, root, "README.md", "")
	tool := NewGlob(w)

	res := run(t, tool, map[string]any{"pattern": "**/*_test.go"})

	if res.IsError {
		t.Fatalf("glob failed: %s", res.Output)
	}
	for _, want := range []string{"internal/router/router_test.go", "internal/agents/agents_test.go"} {
		if !strings.Contains(res.Output, want) {
			t.Fatalf("Output = %q, want it to contain %q", res.Output, want)
		}
	}
	if strings.Contains(res.Output, "README.md") {
		t.Fatalf("Output = %q, matched a file the pattern excludes", res.Output)
	}
}

// TestGlobBareePatternMatchesBasename: a model writing glob("*.go") means
// "the .go files", not "the .go files in the root directory only".
func TestGlobBarePatternMatchesBasename(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "internal/deep/x.go", "")
	writeFixture(t, root, "y.txt", "")

	res := run(t, NewGlob(w), map[string]any{"pattern": "*.go"})

	if res.IsError {
		t.Fatalf("glob failed: %s", res.Output)
	}
	if !strings.Contains(res.Output, "internal/deep/x.go") {
		t.Fatalf("Output = %q, want the nested .go file", res.Output)
	}
}

func TestGlobSkipsNoiseDirectories(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "node_modules/pkg/index.js", "")
	writeFixture(t, root, ".git/config", "")
	writeFixture(t, root, "src/index.js", "")

	res := run(t, NewGlob(w), map[string]any{"pattern": "**/*.js"})

	if strings.Contains(res.Output, "node_modules") {
		t.Fatalf("Output = %q, want node_modules skipped", res.Output)
	}
	if !strings.Contains(res.Output, "src/index.js") {
		t.Fatalf("Output = %q, want the real source file", res.Output)
	}
}

func TestGlobReportsNoMatchesClearly(t *testing.T) {
	w, _ := newTestWorkdir(t)

	res := run(t, NewGlob(w), map[string]any{"pattern": "**/*.rs"})

	if res.IsError {
		t.Fatalf("an empty result is not an error: %s", res.Output)
	}
	if !strings.Contains(res.Output, "yok") {
		t.Fatalf("Output = %q, want it to say there were no matches", res.Output)
	}
}

func TestMatchGlobSegments(t *testing.T) {
	cases := []struct {
		pattern, name string
		want          bool
	}{
		{"**/*_test.go", "a/b/c_test.go", true},
		{"**/*_test.go", "c_test.go", true},
		{"internal/**/*.go", "internal/router/router.go", true},
		{"internal/**/*.go", "apps/router.go", false},
		{"internal/*.go", "internal/router/router.go", false},
		{"**", "anything/at/all.txt", true},
		{"*.go", "deep/nested/file.go", true},
		{"a/b.txt", "a/b.txt", true},
		{"a/b.txt", "a/c.txt", false},
	}
	for _, tc := range cases {
		if got := matchGlob(tc.pattern, tc.name); got != tc.want {
			t.Fatalf("matchGlob(%q, %q) = %v, want %v", tc.pattern, tc.name, got, tc.want)
		}
	}
}

// CRLF files: Read hides the \r, so the model writes a multi-line old_string
// with bare \n. Edit retries with CRLF line endings when the exact match fails.
func TestEditFileCRLFTolerance(t *testing.T) {
	cases := []struct {
		name       string
		content    string
		args       map[string]any
		want       string // resulting file bytes
		wantErr    string // result class prefix, "" for success
		wantOutput string // substring of a successful Output
	}{
		{
			name:    "single line behaves as before",
			content: "alpha\r\nbeta\r\n",
			args:    map[string]any{"old_string": "beta", "new_string": "gamma"},
			want:    "alpha\r\ngamma\r\n",
		},
		{
			name:    "multi line matches and stays CRLF",
			content: "alpha\r\nbeta\r\ngamma\r\n",
			args:    map[string]any{"old_string": "alpha\nbeta", "new_string": "one\ntwo\nthree"},
			want:    "one\r\ntwo\r\nthree\r\ngamma\r\n",
		},
		{
			name:       "replace_all",
			content:    "a\r\nb\r\nx\r\na\r\nb\r\n",
			args:       map[string]any{"old_string": "a\nb", "new_string": "c\nd", "replace_all": true},
			want:       "c\r\nd\r\nx\r\nc\r\nd\r\n",
			wantOutput: "2 değişiklik",
		},
		{
			name:    "multiple matches still an error",
			content: "a\r\nb\r\nx\r\na\r\nb\r\n",
			args:    map[string]any{"old_string": "a\nb", "new_string": "c\nd"},
			want:    "a\r\nb\r\nx\r\na\r\nb\r\n",
			wantErr: "multiple_matches",
		},
		{
			name:    "new_string that already has CRLF is not doubled",
			content: "alpha\r\nbeta\r\n",
			args:    map[string]any{"old_string": "alpha\nbeta", "new_string": "x\r\ny\nz"},
			want:    "x\r\ny\r\nz\r\n",
		},
		{
			name:    "old_string with CRLF already matches exactly",
			content: "alpha\r\nbeta\r\n",
			args:    map[string]any{"old_string": "alpha\r\nbeta", "new_string": "q\nr"},
			want:    "q\nr\r\n", // exact path: today's behaviour, new_string untouched
		},
		{
			name:    "LF file is byte for byte as before",
			content: "alpha\nbeta\n",
			args:    map[string]any{"old_string": "alpha\nbeta", "new_string": "x\ny"},
			want:    "x\ny\n",
		},
		{
			name:    "LF file with no match is no_match",
			content: "alpha\nbeta\n",
			args:    map[string]any{"old_string": "alpha\nzeta", "new_string": "x\ny"},
			want:    "alpha\nbeta\n",
			wantErr: "no_match",
		},
		{
			name:    "mixed file: matches only in the CRLF region",
			content: "a\nb\nc\r\nd\r\n",
			args:    map[string]any{"old_string": "c\nd", "new_string": "e\nf"},
			want:    "a\nb\ne\r\nf\r\n",
		},
		{
			name:    "mixed file: LF region does not match",
			content: "a\nb\nc\r\nd\r\n",
			args:    map[string]any{"old_string": "b\nc\nd", "new_string": "x\ny"},
			want:    "a\nb\nc\r\nd\r\n",
			wantErr: "no_match",
		},
		{
			name:    "multi line text absent from a CRLF file is no_match",
			content: "alpha\r\nbeta\r\n",
			args:    map[string]any{"old_string": "alpha\nzeta", "new_string": "x\ny"},
			want:    "alpha\r\nbeta\r\n",
			wantErr: "no_match",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w, root := newTestWorkdir(t)
			abs := writeFixture(t, root, "f.txt", tc.content)
			tc.args["path"] = "f.txt"
			res := run(t, NewEditFile(w), tc.args)
			if tc.wantErr != "" {
				if !res.IsError || !strings.HasPrefix(res.Output, tc.wantErr) {
					t.Fatalf("Output = %q, want error %s", res.Output, tc.wantErr)
				}
			} else if res.IsError {
				t.Fatalf("Edit failed: %s", res.Output)
			}
			if tc.wantOutput != "" && !strings.Contains(res.Output, tc.wantOutput) {
				t.Fatalf("Output = %q, want %q", res.Output, tc.wantOutput)
			}
			got, _ := os.ReadFile(abs)
			if string(got) != tc.want {
				t.Fatalf("file = %q, want %q", got, tc.want)
			}
		})
	}
}
