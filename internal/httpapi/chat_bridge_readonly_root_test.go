package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/harness/tools"
)

// A text too large to embed hands the bridge's CLI its directory as a
// read-only root (H3.6a review 3): the directory stat saw, as a real path.

// swapDirForLink replaces a's directory with a link to b's.
func swapDirForLink(t *testing.T, a, b Attachment) {
	t.Helper()
	if err := os.RemoveAll(filepath.Dir(a.Path)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(b.Path), filepath.Dir(a.Path)); err != nil {
		t.Fatal(err)
	}
}

func largeText(marker string) string {
	return marker + strings.Repeat("l", int(maxEmbeddedTextFileBytes))
}

// Normal turn: the root is the attachment's directory resolved, the prompt
// the one the bridge has always written.
func TestBridgeLargeTextRootIsTheRealDirectory(t *testing.T) {
	f := newNativeChatFixture(t)
	a := f.uploadAttachment(t, "ayni.txt", "text/plain", largeText("kendi-5151"), "")
	prompt, roots, err := appendBridgeTextAttachments("bak", []Attachment{a})
	if err != nil {
		t.Fatal(err)
	}
	want := withEmbeddedTextSections("bak", []string{fmt.Sprintf("Ek 1: %s isteme gömülemedi; Read ile oku: %s.", "ayni.txt", a.Path)})
	if prompt != want {
		t.Fatalf("prompt = %q, want %q", prompt, want)
	}
	realDir, err := filepath.EvalSymlinks(filepath.Dir(a.Path))
	if err != nil {
		t.Fatal(err)
	}
	if len(roots) != 1 || roots[0] != realDir {
		t.Fatalf("roots = %v, want [%s]", roots, realDir)
	}
}

// The directory turned into a link to another attachment's after the stat:
// no root, the turn refused without a path.
func TestBridgeLargeTextRootRefusesSwappedDirectory(t *testing.T) {
	f := newNativeChatFixture(t)
	a := f.uploadAttachment(t, "ayni.txt", "text/plain", largeText("kendi-5151"), "")
	b := f.uploadAttachment(t, "ayni.txt", "text/plain", largeText("baska-6161"), "")
	stored, err := statStoredAttachment(a.Path)
	if err != nil {
		t.Fatal(err)
	}
	swapDirForLink(t, a, b)
	if root, err := stored.readOnlyRoot(); err == nil || root != "" {
		t.Fatalf("readOnlyRoot after the swap = %q, %v; want refused", root, err)
	}

	prompt, roots, err := appendBridgeTextAttachments("bak", []Attachment{a})
	if err == nil || err.Error() != "text attachment ayni.txt is not a regular file" || prompt != "" || roots != nil {
		t.Fatalf("bridge: %q %v %v", prompt, roots, err)
	}
	if strings.Contains(err.Error(), f.attachments.Dir()) {
		t.Fatalf("error names a path: %v", err)
	}
}

// A file outside the store's <store>/<id>/<name> layout, or one replaced
// since the stat, gets no root either.
func TestBridgeLargeTextRootRefusesOutsideTheLayout(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "buyuk.txt")
	if err := os.WriteFile(path, []byte(largeText("x")), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, roots, err := appendBridgeTextAttachments("bak", []Attachment{{Name: "buyuk.txt", Kind: attachmentText, Path: path}}); err == nil || roots != nil {
		t.Fatalf("a file outside the layout got roots %v (%v)", roots, err)
	}

	f := newNativeChatFixture(t)
	a := f.uploadAttachment(t, "degisen.txt", "text/plain", largeText("kendi"), "")
	stored, err := statStoredAttachment(a.Path)
	if err != nil {
		t.Fatal(err)
	}
	replacement := filepath.Join(t.TempDir(), "yeni")
	if err := os.WriteFile(replacement, []byte(largeText("baska")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, a.Path); err != nil {
		t.Fatal(err)
	}
	if root, err := stored.readOnlyRoot(); err == nil {
		t.Fatalf("readOnlyRoot after the file changed = %q", root)
	}
}

// The bridge's Read, built from a normal turn's roots, stops reading once
// the attachment's directory is swapped for a link to another attachment's:
// the store's exception opens only a real directory.
func TestBridgeReadStopsAfterAttachmentDirectorySwap(t *testing.T) {
	f := newNativeChatFixture(t)
	a := f.uploadAttachment(t, "ayni.txt", "text/plain", largeText("kendi-5151"), "")
	b := f.uploadAttachment(t, "ayni.txt", "text/plain", largeText("baska-6161"), "")
	_, roots, err := appendBridgeTextAttachments("bak", []Attachment{a})
	if err != nil {
		t.Fatal(err)
	}
	turn := &chatTurn{body: chatStreamRequest{}}
	req := turn.chatBridgeEngineRequest(&chatSession{chatMetadata: chatMetadata{ID: "chat-bridge", WorkDir: f.workDir}}, "brand:claude", "", roots, nil, 0)
	built, err := f.deps.Engine.BuildBridge(req)
	if err != nil {
		t.Fatal(err)
	}
	read := func(path string) tools.Result {
		input, _ := json.Marshal(map[string]any{"path": path})
		return built.Registry.Dispatch(context.Background(), tools.Call{ID: "toolu_1", Name: tools.ToolRead, Input: input})
	}
	if res := read(a.Path); res.IsError || !strings.Contains(res.Output, "kendi-5151") {
		t.Fatalf("Read of the turn's own attachment failed: %v", res.IsError)
	}
	swapDirForLink(t, a, b)
	for _, p := range []string{a.Path, b.Path} {
		if res := read(p); !res.IsError || strings.Contains(res.Output, "baska-6161") {
			t.Errorf("Read %s after the swap = %q, want refused", p, res.Output)
		}
	}
}
