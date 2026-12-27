package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

// spillSession builds a workdir for one session with its spill directory
// attached the way engine.BuildBridge does: a read-only root plus the spill
// target.
func spillSession(t *testing.T, root *SpillRoot, sessionID string) (*Workdir, SpillTarget) {
	t.Helper()
	target, err := root.Session(sessionID)
	if err != nil {
		t.Fatal(err)
	}
	wd, err := NewWorkdirWithReadOnlyRoots(t.TempDir(), []string{target.Dir})
	if err != nil {
		t.Fatal(err)
	}
	wd.ConfigureSpill(target)
	return wd, target
}

func execSpillTool(t *testing.T, tool Tool, args map[string]any) Result {
	t.Helper()
	input, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return tool.Execute(context.Background(), input)
}

func dispatchSpillCall(t *testing.T, r *Registry, name string, args map[string]any) Result {
	t.Helper()
	input, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return r.Dispatch(context.Background(), Call{ID: "call-1", Name: name, Input: input})
}

var spillPathInMarker = regexp.MustCompile(`tam çıktı: (\S+) — Read ile`)

// bigOutputCommand prints n numbered lines of 25 bytes (24 runes) each.
func bigOutputCommand(n int) (string, string) {
	var want strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&want, "satır %06d abcdefghij\n", i)
	}
	return fmt.Sprintf(`awk 'BEGIN { for (i = 1; i <= %d; i++) printf "satır %%06d abcdefghij\n", i }'`, n), want.String()
}

func TestBashSpillsLargeOutputAndReadPagesIt(t *testing.T) {
	root, err := OpenSpillRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wd, target := spillSession(t, root, "oturum-a")
	reg := NewCoreRegistry(wd)

	command, full := bigOutputCommand(8500) // 212 500 bytes
	res := dispatchSpillCall(t, reg, ToolBash, map[string]any{"command": command})
	if res.IsError {
		t.Fatalf("bash failed: %.300s", res.Output)
	}
	// The marker names the spill file, so its length depends on where the
	// temp dir is (macOS TMPDIR is long); 300 bytes is the rest of it.
	if max := bashMaxChars + 300 + len(target.Dir); len(res.Output) > max {
		t.Fatalf("output = %d bytes, want ≤ %d (budget + marker)", len(res.Output), max)
	}
	if !strings.HasPrefix(res.Output, "satır 000001 abcdefghij\n") || !strings.HasSuffix(res.Output, "satır 008500 abcdefghij") {
		t.Fatalf("head/tail missing: %.80q ... %.80q", res.Output, res.Output[len(res.Output)-80:])
	}
	m := spillPathInMarker.FindStringSubmatch(res.Output)
	if m == nil {
		t.Fatalf("marker names no spill file: %s", res.Output[strings.Index(res.Output, "[..."):][:200])
	}
	path := m[1]
	if filepath.Dir(path) != target.Dir {
		t.Fatalf("spill file %s is not in the session dir %s", path, target.Dir)
	}
	if !strings.HasPrefix(filepath.Base(path), "bash-call-1-") {
		t.Fatalf("spill file name %q does not carry the tool and call id", filepath.Base(path))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != full {
		t.Fatalf("spill file differs from the command output (%d vs %d bytes)", len(data), len(full))
	}
	if runtime.GOOS != "windows" {
		info, _ := os.Stat(path)
		dirInfo, _ := os.Stat(target.Dir)
		if info.Mode().Perm() != 0o600 || dirInfo.Mode().Perm() != 0o700 {
			t.Fatalf("modes file %v dir %v, want 0600 / 0700", info.Mode().Perm(), dirInfo.Mode().Perm())
		}
	}
	lines, _, first := parseMarker(t, res.Output)
	if lines < 7000 || first < 2 {
		t.Fatalf("marker counts look wrong: %d lines from %d", lines, first)
	}

	// The same session's Read pages through the middle of the file.
	read := dispatchSpillCall(t, reg, ToolRead, map[string]any{"path": path, "offset": 4000, "limit": 3})
	if read.IsError {
		t.Fatalf("Read on the spill file failed: %s", read.Output)
	}
	if !strings.Contains(read.Output, "satır 004000 abcdefghij") || !strings.Contains(read.Output, "satır 004002 abcdefghij") || strings.Contains(read.Output, "satır 004003") {
		t.Fatalf("Read offset/limit = %q", read.Output)
	}
	// The first omitted line the marker names is exactly where Read resumes.
	resume := dispatchSpillCall(t, reg, ToolRead, map[string]any{"path": path, "offset": first, "limit": 1})
	if want := fmt.Sprintf("satır %06d", first); !strings.Contains(resume.Output, want) {
		t.Fatalf("Read at the marker's line = %q, want %s", resume.Output, want)
	}

	// No tool can write into the spill directory.
	for name, args := range map[string]map[string]any{
		ToolWrite: {"path": filepath.Join(target.Dir, "x.txt"), "content": "x"},
		ToolEdit:  {"path": path, "old_string": "satır 000001", "new_string": "değişti"},
		ToolBash:  {"command": "echo x > y.txt", "workdir": target.Dir},
	} {
		res := dispatchSpillCall(t, reg, name, args)
		if !res.IsError {
			t.Fatalf("%s into the spill dir succeeded: %s", name, res.Output)
		}
	}
	if data2, _ := os.ReadFile(path); string(data2) != full {
		t.Fatal("spill file changed")
	}

	// Another session cannot read it.
	other, _ := spillSession(t, root, "oturum-b")
	if res := dispatchSpillCall(t, NewCoreRegistry(other), ToolRead, map[string]any{"path": path}); !res.IsError || !strings.HasPrefix(res.Output, ClassOutsideWorkdir) {
		t.Fatalf("another session read the spill file: %.200s", res.Output)
	}
}

func TestBashWithoutSpillRootMarksWithoutPath(t *testing.T) {
	w, root := newTestWorkdir(t)
	command, _ := bigOutputCommand(3000)
	res := execSpillTool(t, NewBash(w), map[string]any{"command": command})
	if res.IsError || !strings.Contains(res.Output, "karakter) atlandı") {
		t.Fatalf("Output = %.200s", res.Output)
	}
	if strings.Contains(res.Output, "tam çıktı") {
		t.Fatal("marker names a file although spill is off")
	}
	entries, _ := os.ReadDir(root)
	if len(entries) != 0 {
		t.Fatalf("spill-less run left files in the workdir: %v", entries)
	}
}

func TestBashSmallOutputCreatesNoSpillFile(t *testing.T) {
	root, _ := OpenSpillRoot(t.TempDir())
	wd, target := spillSession(t, root, "kucuk")
	res := execSpillTool(t, NewBash(wd), map[string]any{"command": "echo merhaba"})
	if res.Output != "merhaba" {
		t.Fatalf("Output = %q", res.Output)
	}
	if entries, _ := os.ReadDir(target.Dir); len(entries) != 0 {
		t.Fatalf("small output created a spill file: %v", entries)
	}
}

func TestBashSpillFileCap(t *testing.T) {
	root, _ := OpenSpillRoot(t.TempDir())
	root.SetMaxFileBytes(100_000)
	wd, _ := spillSession(t, root, "cap")
	command, full := bigOutputCommand(10_000) // 250 000 bytes
	res := execSpillTool(t, NewBash(wd), map[string]any{"command": command})
	if res.IsError {
		t.Fatalf("bash failed: %.200s", res.Output)
	}
	if !strings.Contains(res.Output, "dosya 100000 bayt sınırında kesildi") {
		t.Fatalf("marker does not say the file was capped: %s", res.Output[strings.Index(res.Output, "[..."):][:300])
	}
	if !strings.HasSuffix(res.Output, "satır 010000 abcdefghij") {
		t.Fatal("the tail must still be the command's real end")
	}
	path := spillPathInMarker.FindStringSubmatch(res.Output)[1]
	data, _ := os.ReadFile(path)
	if !strings.HasPrefix(string(data), full[:100_000]) || len(data) <= 100_000 || !strings.Contains(string(data[100_000:]), "sınırında kesildi") {
		t.Fatalf("capped file: %d bytes, tail %q", len(data), data[min(len(data), 100_000):])
	}
}

// TestBashOutputMemoryIsBounded: 200 MB of output must not be held in
// memory. The old bytes.Buffer grew to the full size.
func TestBashOutputMemoryIsBounded(t *testing.T) {
	if testing.Short() {
		t.Skip("200 MB çıktı")
	}
	root, _ := OpenSpillRoot(t.TempDir())
	root.SetMaxFileBytes(1 << 20) // keep the disk side small too
	wd, _ := spillSession(t, root, "bellek")

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	res := execSpillTool(t, NewBash(wd), map[string]any{"command": "yes satir | head -c 200000000", "timeout_ms": 120000})
	runtime.ReadMemStats(&after)
	if res.IsError {
		t.Fatalf("bash failed: %.200s", res.Output)
	}
	lines, _, _ := parseMarker(t, res.Output)
	if lines < 30_000_000 {
		t.Fatalf("marker counts %d omitted lines, want ~33M", lines)
	}
	// TotalAlloc counts every allocation during the run, so it bounds the
	// peak from above.
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 64<<20 {
		t.Fatalf("allocated %d MiB for 200 MB of output, want it bounded", alloc>>20)
	}
}

func TestBashExitCodeIsCommandFailed(t *testing.T) {
	w, _ := newTestWorkdir(t)
	res := execSpillTool(t, NewBash(w), map[string]any{"command": "echo 'FAIL: TestX'; exit 1"})
	if !res.IsError || !strings.HasPrefix(res.Output, ClassCommandFailed+": komut 1 koduyla çıktı (") {
		t.Fatalf("Output = %q, want command_failed", res.Output)
	}
	if strings.Contains(res.Output, ClassInvalidInput) || !strings.HasSuffix(res.Output, "\nFAIL: TestX") {
		t.Fatalf("Output = %q", res.Output)
	}

	ok := execSpillTool(t, NewBash(w), map[string]any{"command": "echo tamam; exit 0"})
	if ok.IsError || ok.Output != "tamam" {
		t.Fatalf("exit 0 Output = %q", ok.Output)
	}
	empty := execSpillTool(t, NewBash(w), map[string]any{"command": "true"})
	if empty.IsError || !strings.HasPrefix(empty.Output, "(çıktı yok, komut başarıyla bitti - ") {
		t.Fatalf("empty Output = %q", empty.Output)
	}
}

func TestBashUnstartableCommandIsCommandFailed(t *testing.T) {
	w, root := newTestWorkdir(t)
	// The workdir disappears after the session started: the shell cannot
	// even chdir, so the command never starts.
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	res := execSpillTool(t, NewBash(w), map[string]any{"command": "echo x"})
	if !res.IsError || !strings.HasPrefix(res.Output, ClassCommandFailed+": komut çalıştırılamadı") {
		t.Fatalf("Output = %q", res.Output)
	}
}

// expiringContext is a parent context whose deadline "passes" when the test
// says so: Done closes and Err reports DeadlineExceeded, which Bash's own
// timeout context inherits. The test thereby decides when the timeout hits -
// after the command has provably printed everything - instead of racing a
// wall clock.
type expiringContext struct {
	context.Context
	done chan struct{}
}

func (c *expiringContext) Done() <-chan struct{} { return c.done }

func (c *expiringContext) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func TestBashTimeoutKeepsTailAndSpill(t *testing.T) {
	root, _ := OpenSpillRoot(t.TempDir())
	wd, _ := spillSession(t, root, "zaman")
	command, _ := bigOutputCommand(5000)
	ready := filepath.Join(wd.Root(), "hazir")
	// Print everything, then signal, then wait far longer than any test
	// would: only the expiring parent context can end this command.
	script := command + "; echo SON_SATIR; : > hazir; sleep 600"

	ctx := &expiringContext{Context: context.Background(), done: make(chan struct{})}
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			if _, err := os.Stat(ready); err == nil {
				close(ctx.done)
				return
			}
			select {
			case <-stop:
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
	}()
	input, _ := json.Marshal(map[string]any{"command": script, "timeout_ms": 600000})
	res := NewBash(wd).Execute(ctx, input)
	if !res.IsError || !strings.HasPrefix(res.Output, ClassTimeout+": komut 10m0s içinde bitmedi\nsatır 000001") {
		t.Fatalf("Output = %.120q", res.Output)
	}
	if !strings.HasSuffix(res.Output, "SON_SATIR") || spillPathInMarker.FindStringSubmatch(res.Output) == nil {
		t.Fatalf("timeout output lacks the tail or the spill path: %q", res.Output[len(res.Output)-200:])
	}
}

func TestBashDescriptionValidation(t *testing.T) {
	w, _ := newTestWorkdir(t)
	ok := execSpillTool(t, NewBash(w), map[string]any{"command": "echo x", "description": "bir şey yazdır"})
	if ok.IsError || ok.Output != "x" {
		t.Fatalf("Output = %q", ok.Output)
	}
	for _, desc := range []string{
		strings.Repeat("ç", 201), "iki\nsatır", "cr\rdesc",
		"sekme\tvar", "nul\x00", "zil\a", "sil\x7f", "c1\u0085nel", "c1\u009bcsi",
		"satır ayırıcı", "paragraf ayırıcı",
		"renk \x1b[31mkırmızı\x1b[0m", "başlık \x1b]0;sahte\x07",
	} {
		res := execSpillTool(t, NewBash(w), map[string]any{"command": "echo x", "description": desc})
		if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput) {
			t.Fatalf("description %q -> %q, want invalid_input", desc, res.Output)
		}
	}
	if res := execSpillTool(t, NewBash(w), map[string]any{"command": "echo x", "description": strings.Repeat("ç", 200)}); res.IsError {
		t.Fatalf("200-char description refused: %s", res.Output)
	}
}

func TestBashWorkdir(t *testing.T) {
	w, root := newTestWorkdir(t)
	if err := os.MkdirAll(filepath.Join(root, "alt", "derin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "dosya.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "kacis")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "alt"), filepath.Join(root, "icbag")); err != nil {
		t.Fatal(err)
	}

	for _, dir := range []string{"alt/derin", filepath.Join(root, "alt", "derin")} {
		res := execSpillTool(t, NewBash(w), map[string]any{"command": "pwd -P", "workdir": dir})
		if res.IsError || res.Output != filepath.Join(root, "alt", "derin") {
			t.Fatalf("workdir %q: Output = %q", dir, res.Output)
		}
	}
	if res := execSpillTool(t, NewBash(w), map[string]any{"command": "pwd -P", "workdir": "icbag"}); res.IsError || res.Output != filepath.Join(root, "alt") {
		t.Fatalf("symlink inside the root: %q", res.Output)
	}

	cases := []struct {
		workdir, class string
	}{
		{"..", ClassOutsideWorkdir},
		{outside, ClassOutsideWorkdir},
		{"kacis", ClassOutsideWorkdir},
		{"yok", ClassNotFound},
		{"dosya.txt", ClassInvalidInput},
		{"alt\nderin", ClassInvalidInput},
	}
	for _, tc := range cases {
		res := execSpillTool(t, NewBash(w), map[string]any{"command": "pwd", "workdir": tc.workdir})
		if !res.IsError || !strings.HasPrefix(res.Output, tc.class+":") {
			t.Fatalf("workdir %q -> %q, want %s", tc.workdir, res.Output, tc.class)
		}
	}
}

func TestBashSchemaIsStatic(t *testing.T) {
	first, _ := json.Marshal(NewBash(nil).Schema())
	second, _ := json.Marshal(NewBash(nil).Schema())
	if string(first) != string(second) {
		t.Fatal("schema bytes differ between instances")
	}
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	}
	if err := json.Unmarshal(NewBash(nil).Schema().Parameters, &schema); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"command", "description", "workdir", "timeout_ms"} {
		if _, ok := schema.Properties[field]; !ok {
			t.Fatalf("schema lacks %s", field)
		}
	}
	if len(schema.Required) != 1 || schema.Required[0] != "command" {
		t.Fatalf("required = %v", schema.Required)
	}
}
