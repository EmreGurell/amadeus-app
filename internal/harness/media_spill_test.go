package harness

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/png"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/harness/tools"
)

// H2.9a: the one spill file a native image result can reach is the
// compaction transcript (CompactHooks.SaveTranscript writes it into the
// session's spill directory). It is rendered from the conversation, which
// holds the tool result's text and image references (H2.9a-2), so it must
// carry the summary and one "[görsel: ...]" line and never the image bytes.
func TestCompactTranscriptNeverCarriesImageBytes(t *testing.T) {
	dir := t.TempDir()
	img := image.NewNRGBA(image.Rect(0, 0, 32, 32))
	rand.New(rand.NewSource(11)).Read(img.Pix)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "board.png"), buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	b64 := base64.StdEncoding.EncodeToString(buf.Bytes())

	// 1. A native turn reads the image.
	wd, err := tools.NewWorkdir(dir)
	if err != nil {
		t.Fatal(err)
	}
	imgReg := tools.NewRegistry()
	imgReg.Register(tools.NewReadMediaFile(wd))
	first, err := newLoop(t, withImages{&scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("m1", tools.ToolReadMediaFile, `{"path":"board.png"}`)}},
		{StopReason: StopEndTurn, Content: "gördüm"},
	}}}, imgReg, WithMediaStore(newMemMedia()), WithImageInput(true)).Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "tahtaya bak"}, nil)
	if err != nil {
		t.Fatal(err)
	}

	// 2. A later turn compacts that conversation; the transcript goes to a
	// real spill file.
	spill := tools.SpillTarget{Dir: t.TempDir()}
	var path string
	reg, _ := bigRegistry(10, false)
	l := newLoop(t, &ctxProvider{window: 8000}, reg, WithMaxTokens(1000), WithCompactHooks(CompactHooks{
		SaveTranscript: func(_ string, text []byte) (string, error) {
			p, err := tools.WriteSpillFile(spill, "compact-transcript", text)
			path = p
			return p, err
		},
	}))
	stored := append(append([]Message(nil), first.Messages...), storedConversation(12, 50, 1500)...)
	if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "devam", Messages: stored}, nil); err != nil {
		t.Fatal(err)
	}
	if path == "" {
		t.Fatal("no compaction transcript was written")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Messages) < 3 || len(first.Messages[2].Media) != 1 {
		t.Fatalf("image result has no reference: %+v", first.Messages)
	}
	if !bytes.Contains(data, []byte("PNG görsel, 32×32 piksel")) || !bytes.Contains(data, []byte("[görsel: board.png 32x32]")) {
		t.Fatalf("transcript lacks the image result's text: %.600s", data)
	}
	// The image bytes, and the source-path marker a bridge CLI adds for a
	// saved image (internal/cliexec).
	for _, needle := range []string{b64[:24], b64[len(b64)/2 : len(b64)/2+24], "iVBORw0KGgo", "[Image: source:", "tool-results"} {
		if strings.Contains(string(data), needle) {
			t.Fatalf("transcript carries image bytes or a CLI image path (%q)", needle)
		}
	}
}
