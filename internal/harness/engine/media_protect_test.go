package engine

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/harness/checkpoint"
	"amadeus/internal/harness/mediastore"
	"amadeus/internal/harness/tools"
)

func testPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for i := range img.Pix {
		img.Pix[i] = 0x80
	}
	img.Set(1, 1, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// The media store is out of every file tool's reach like the checkpoint
// store, even when the workdir holds the harness state directory: one
// session must not read or list the images another showed its model. Both
// stores configured at once keep both protected.
func TestMediaRootIsProtectedFromFileTools(t *testing.T) {
	work := t.TempDir()
	media, err := mediastore.Open(filepath.Join(work, "harness", "media"))
	if err != nil {
		t.Fatal(err)
	}
	cps, err := checkpoint.Open(filepath.Join(work, "harness", "checkpoints"))
	if err != nil {
		t.Fatal(err)
	}
	digest, err := media.PutMedia(testPNG(t))
	if err != nil {
		t.Fatal(err)
	}
	blob := filepath.Join(media.Dir(), digest[:2], digest)
	// A copy of the blob outside the store reads fine: the refusal below is
	// the protection, not the file.
	if err := os.WriteFile(filepath.Join(work, "copy.png"), testPNG(t), 0o600); err != nil {
		t.Fatal(err)
	}

	d := &Deps{Media: media, Checkpoints: cps}
	b, err := d.BuildBridge(Request{SessionID: "s", TurnID: "t", WorkDir: work})
	if err != nil {
		t.Fatal(err)
	}
	if res := dispatchJSONNoT(b.Registry, tools.ToolReadMediaFile, map[string]any{"path": "copy.png"}); res.IsError {
		t.Fatalf("ReadMediaFile outside the store failed: %q", res.Output)
	}
	rel := filepath.Join("harness", "media", digest[:2], digest)
	for _, p := range []string{rel, filepath.Join(work, rel), blob} {
		for _, call := range []struct {
			tool string
			args map[string]any
		}{
			{tools.ToolReadMediaFile, map[string]any{"path": p}},
			{tools.ToolRead, map[string]any{"path": p}},
			{tools.ToolGrep, map[string]any{"pattern": "PNG", "path": filepath.Dir(p)}},
			{tools.ToolGlob, map[string]any{"pattern": "*", "path": filepath.Dir(p)}},
		} {
			res := dispatchJSONNoT(b.Registry, call.tool, call.args)
			if !res.IsError || !strings.Contains(res.Output, "harness durum dizini") {
				t.Errorf("%s %s = %q, want refused", call.tool, p, res.Output)
			}
		}
	}
	// Searches from the workdir skip the store.
	if res := dispatchJSONNoT(b.Registry, tools.ToolGlob, map[string]any{"pattern": "**/*"}); strings.Contains(res.Output, digest) || strings.Contains(res.Output, "media") {
		t.Errorf("Glob from the workdir reached the store: %q", res.Output)
	}
	if res := dispatchJSONNoT(b.Registry, tools.ToolGrep, map[string]any{"pattern": "IHDR"}); strings.Contains(res.Output, digest) {
		t.Errorf("Grep from the workdir reached the store: %q", res.Output)
	}
	// The checkpoint store stays protected next to it.
	if res := dispatchJSONNoT(b.Registry, tools.ToolGlob, map[string]any{"pattern": "*", "path": cps.Dir()}); !res.IsError {
		t.Errorf("Glob in the checkpoint store = %q, want refused", res.Output)
	}
	// A symlink in the workdir pointing into the store is refused too.
	if err := os.Symlink(filepath.Dir(blob), filepath.Join(work, "link")); err != nil {
		t.Fatal(err)
	}
	if res := dispatchJSONNoT(b.Registry, tools.ToolReadMediaFile, map[string]any{"path": filepath.Join("link", digest)}); !res.IsError {
		t.Errorf("ReadMediaFile through a symlink into the store = %q", res.Output)
	}
}
