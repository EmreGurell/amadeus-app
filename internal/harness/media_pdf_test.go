//go:build !windows

package harness_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/harness"
	"amadeus/internal/harness/history"
	"amadeus/internal/harness/mediastore"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

// H2.9a-3: a scanned PDF page Read renders goes the H2.9a-2 way on a native
// turn: into the media store, a reference on the tool message, the bytes
// nowhere else. Fake poppler as in internal/mcpserver/pdf_test.go (the full
// fakes are in internal/harness/tools/read_pdf_test.go), found in a trusted
// tool directory.
func TestNativeLoopStoresARenderedPDFPage(t *testing.T) {
	bin := t.TempDir()
	scripts := map[string]string{
		"pdfinfo":   "#!/bin/sh\nprintf 'Pages:           2\\n'\n",
		"pdftotext": "#!/bin/sh\nf=\"\"; prev=\"\"\nfor a in \"$@\"; do [ \"$prev\" = \"-f\" ] && f=$a; prev=$a; done\n[ \"$f\" = 1 ] && echo 'Native turda okunan birinci sayfanın metni.'\nprintf '\\f'\n",
		"pdftoppm":  "#!/bin/sh\nroot=\"\"; for a in \"$@\"; do root=$a; done\ncp \"$(dirname \"$0\")/page.png\" \"$root.png\"\n",
	}
	for name, body := range scripts {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	pic := noisePNG(t, 11, 24)
	if err := os.WriteFile(filepath.Join(bin, "page.png"), pic, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tools.SetPDFToolDirsForTest([]string{bin}))
	needles := imageNeedles(pic)
	digest := mediastore.Digest(pic)

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "scan.pdf"), []byte("%PDF-1.7\n%\xE2\xE3\xCF\xD3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wd, err := tools.NewWorkdir(dir)
	if err != nil {
		t.Fatal(err)
	}
	reg := tools.NewRegistry()
	reg.Register(tools.NewReadFile(wd))
	media, err := mediastore.Open(filepath.Join(t.TempDir(), "media"))
	if err != nil {
		t.Fatal(err)
	}
	hist, err := history.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hist.Close() })
	p := &captureProvider{steps: []captureStep{
		{result: harness.ProviderResult{StopReason: harness.StopToolUse, ToolCalls: []harness.ToolCall{call("r1", tools.ToolRead, `{"path":"scan.pdf"}`)}}},
		{result: harness.ProviderResult{StopReason: harness.StopEndTurn, Content: "okudum"}},
	}}
	l, err := harness.New(imageCapable{p}, reg, harness.WithHistory(hist), harness.WithModel("m"),
		harness.WithMediaStore(media), harness.WithImageInput(true))
	if err != nil {
		t.Fatal(err)
	}
	var events []router.StreamEvent
	res, err := l.Run(context.Background(), harness.RunRequest{SessionID: "s-pdf", Prompt: "pdf'e bak"}, func(ev router.StreamEvent) { events = append(events, ev) })
	if err != nil {
		t.Fatal(err)
	}

	var tool *harness.Message
	for i := range res.Messages {
		if res.Messages[i].Role == harness.RoleTool {
			tool = &res.Messages[i]
		}
	}
	if tool == nil || len(tool.Media) != 1 || tool.Media[0].SHA256 != digest || tool.Media[0].Name != "scan.pdf" ||
		tool.Media[0].Width != 24 || tool.Media[0].Height != 24 || tool.Media[0].MIME != "image/png" {
		t.Fatalf("tool message = %+v", tool)
	}
	if !strings.Contains(tool.Content, "--- Sayfa 1 ---\nNative turda okunan") || !strings.Contains(tool.Content, "[görsel olarak verilen sayfalar, bu sırayla: 2]") ||
		strings.Contains(tool.Content, "[not:") {
		t.Fatalf("tool text = %q", tool.Content)
	}

	noBytes := func(what string, data []byte) {
		t.Helper()
		for _, n := range needles {
			if bytes.Contains(data, []byte(n)) {
				t.Errorf("%s carries image bytes (%q)", what, n)
			}
		}
	}
	for _, ev := range events {
		raw, _ := json.Marshal(ev)
		noBytes("stream event "+ev.Type, raw)
	}
	reqs := p.requests()
	for _, r := range reqs {
		raw, _ := json.Marshal(r)
		noBytes("provider request", raw)
	}
	last := reqs[len(reqs)-1]
	for _, m := range last.Messages {
		if len(m.Media) == 0 {
			continue
		}
		parts, missing := harness.ResolveMedia(last.Media, m)
		if missing != "" || len(parts) != 1 || !bytes.Equal(parts[0].Data, pic) {
			t.Fatalf("resolved %d parts, missing %q", len(parts), missing)
		}
	}
	conv, _ := harness.MarshalMessages(res.Messages)
	noBytes("conversation", conv)
	hmsgs, err := hist.Session(context.Background(), "s-pdf", 0)
	if err != nil || len(hmsgs) == 0 {
		t.Fatalf("history: %d, %v", len(hmsgs), err)
	}
	raw, _ := json.Marshal(hmsgs)
	noBytes("history", raw)
	var blob []byte
	filepath.WalkDir(media.Dir(), func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && filepath.Base(path) == digest {
			blob, _ = os.ReadFile(path)
		}
		return nil
	})
	if !bytes.Equal(blob, pic) {
		t.Fatal("the store lacks the page image")
	}
}

// H2.9a-3: a scanned PDF whose page images together would pass the native
// request's image budget (12 MB of base64) returns only as many as fit the
// call's share, and those really reach the next provider request. Five
// 2.47 MB pages would be 12.3 MB: over the budget, the request would drop
// its oldest images in a batch of ten, i.e. all five.
func TestNativeLoopSendsEveryPDFPageImageItReturns(t *testing.T) {
	bin := t.TempDir()
	scripts := map[string]string{
		"pdfinfo":   "#!/bin/sh\nprintf 'Pages:           5\\n'\n",
		"pdftotext": "#!/bin/sh\nprintf '\\f'\n",
		"pdftoppm":  "#!/bin/sh\nroot=\"\"; for a in \"$@\"; do root=$a; done\ncp \"$(dirname \"$0\")/page.png\" \"$root.png\"\n",
	}
	for name, body := range scripts {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	pic := noisePNG(t, 13, 680) // incompressible: ~1.85 MB, 2.47 MB as base64
	if n := base64.StdEncoding.EncodedLen(len(pic)); n*5 <= tools.MediaRequestMaxBase64Bytes || n > tools.MediaRequestMaxBase64Bytes/2 {
		t.Fatalf("page image is %d base64 bytes; the test needs five to pass the budget and one to fit half", n)
	}
	if err := os.WriteFile(filepath.Join(bin, "page.png"), pic, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tools.SetPDFToolDirsForTest([]string{bin}))

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "scan.pdf"), []byte("%PDF-1.7\n%\xE2\xE3\xCF\xD3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wd, err := tools.NewWorkdir(dir)
	if err != nil {
		t.Fatal(err)
	}
	reg := tools.NewRegistry()
	reg.Register(tools.NewReadFile(wd))
	media, err := mediastore.Open(filepath.Join(t.TempDir(), "media"))
	if err != nil {
		t.Fatal(err)
	}
	p := &captureProvider{steps: []captureStep{
		{result: harness.ProviderResult{StopReason: harness.StopToolUse, ToolCalls: []harness.ToolCall{call("r1", tools.ToolRead, `{"path":"scan.pdf"}`)}}},
		{result: harness.ProviderResult{StopReason: harness.StopEndTurn, Content: "okudum"}},
	}}
	l, err := harness.New(imageCapable{p}, reg, harness.WithModel("m"), harness.WithMediaStore(media), harness.WithImageInput(true))
	if err != nil {
		t.Fatal(err)
	}
	res, err := l.Run(context.Background(), harness.RunRequest{SessionID: "s-scan", Prompt: "taranmış pdf'e bak"}, func(router.StreamEvent) {})
	if err != nil {
		t.Fatal(err)
	}
	var tool *harness.Message
	for i := range res.Messages {
		if res.Messages[i].Role == harness.RoleTool {
			tool = &res.Messages[i]
		}
	}
	if tool == nil || len(tool.Media) != 2 {
		t.Fatalf("tool message media = %d, want the 2 pages that fit 6 MB", len(tool.Media))
	}
	if !strings.Contains(tool.Content, "[görsel olarak verilen sayfalar, bu sırayla: 1, 2]") ||
		!strings.Contains(tool.Content, "görsel olarak okunmadı (bir çağrıda en çok 5 sayfa, toplam 6.0 MB görsel döner): 3, 4, 5; pages ile tek tek iste") {
		t.Fatalf("tool text = %q", tool.Content)
	}

	reqs := p.requests()
	last := reqs[len(reqs)-1]
	sent := 0
	for _, m := range last.Messages {
		if m.Role != harness.RoleTool {
			continue
		}
		parts, missing := harness.ResolveMedia(last.Media, m)
		if missing != "" {
			t.Fatalf("missing media: %q", missing)
		}
		for _, part := range parts {
			if !bytes.Equal(part.Data, pic) {
				t.Fatal("a sent page is not the rendered image")
			}
		}
		sent += len(parts)
	}
	if sent != len(tool.Media) {
		t.Fatalf("the next request carries %d of the %d page images the call returned", sent, len(tool.Media))
	}
}
