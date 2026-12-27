package tools

import (
	"bytes"
	"encoding/json"
	"image"
	"testing"
)

// H2.9a-2: the native loop takes a result's images through ImageBlocks.
func TestImageBlocksDecodesImagesInOrder(t *testing.T) {
	pic := pngBytes(t, image.NewNRGBA(image.Rect(0, 0, 12, 7)))
	webp := webpLossless(30, 40)
	png := imageResult("s", pic, "image/png")
	w := imageResult("s", webp, "image/webp")
	r := Result{Output: "s", Content: []json.RawMessage{
		png.Content[0], png.Content[1],
		json.RawMessage(`{"type":"image","data":"!!!","mimeType":"image/png"}`), // not base64: skipped
		w.Content[1],
		json.RawMessage(`{"type":"image","data":"AAEC","mimeType":"image/x-unknown"}`),
	}}
	blocks := r.ImageBlocks()
	if len(blocks) != 3 {
		t.Fatalf("%d blocks", len(blocks))
	}
	if b := blocks[0]; b.MIME != "image/png" || !bytes.Equal(b.Data, pic) || b.Width != 12 || b.Height != 7 {
		t.Fatalf("png block = %+v", b)
	}
	if b := blocks[1]; b.MIME != "image/webp" || b.Width != 30 || b.Height != 40 {
		t.Fatalf("webp block = %+v", b)
	}
	if b := blocks[2]; b.Width != 0 || b.Height != 0 || len(b.Data) != 3 {
		t.Fatalf("unknown format block = %+v", b)
	}
	if Ok("x").ImageBlocks() != nil {
		t.Fatal("plain result has blocks")
	}
}
