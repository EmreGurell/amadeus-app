//go:build !windows

package mcpserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
)

// Minimal fake poppler for the bridge (the full fakes and the reasons for
// their shapes are in internal/harness/tools/read_pdf_test.go): two pages,
// page 1 with text, page 2 without, so a call returns text plus one image.
// The scripts are found in a trusted tool directory, as the real ones would be.
var bridgeFakePoppler = map[string]string{
	"pdfinfo":   "#!/bin/sh\nprintf 'Pages:           2\\n'\n",
	"pdftotext": "#!/bin/sh\nf=\"\"; prev=\"\"\nfor a in \"$@\"; do [ \"$prev\" = \"-f\" ] && f=$a; prev=$a; done\n[ \"$f\" = 1 ] && echo 'Köprüden okunan birinci sayfanın metni.'\nprintf '\\f'\n",
	"pdftoppm":  "#!/bin/sh\nroot=\"\"; for a in \"$@\"; do root=$a; done\ncp \"$(dirname \"$0\")/page.png\" \"$root.png\"\n",
}

// H2.9a-3: Read's pages field is in tools/list, and a PDF answers tools/call
// with its text block and the image block of the page without text, with no
// approval asked; the same works in plan mode.
func TestReadPDFOverTheBridge(t *testing.T) {
	s, _, _ := newTestServer(t)
	resp := call(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	found := false
	for _, item := range resp["result"].(map[string]any)["tools"].([]any) {
		tool := item.(map[string]any)
		if tool["name"] != "Read" {
			continue
		}
		found = true
		pages, _ := tool["inputSchema"].(map[string]any)["properties"].(map[string]any)["pages"].(map[string]any)
		if pages["type"] != "string" {
			t.Fatalf("Read inputSchema lacks pages: %v", tool["inputSchema"])
		}
	}
	if !found {
		t.Fatal("Read not listed")
	}

	bin := t.TempDir()
	for name, body := range bridgeFakePoppler {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	page := writeTestPNG(t, filepath.Join(bin, "page.png"))
	t.Cleanup(tools.SetPDFToolDirsForTest([]string{bin}))

	var asked int
	gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		asked++
		return approval.DecisionDeny, nil
	}))
	s, _, root := newTestServer(t, WithGate(gate))
	if err := os.WriteFile(filepath.Join(root, "spec.pdf"), []byte("%PDF-1.7\n%\xE2\xE3\xCF\xD3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	params, _ := json.Marshal(map[string]any{"name": "Read", "arguments": map[string]any{"path": "spec.pdf", "pages": "1-2"}})
	result := call(t, s, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":`+string(params)+`}`)["result"].(map[string]any)
	if result["isError"] != false {
		t.Fatalf("isError: %v", result)
	}
	content := result["content"].([]any)
	if len(content) != 3 {
		t.Fatalf("content = %v, want text, page label, image", content)
	}
	text := content[0].(map[string]any)["text"].(string)
	for _, want := range []string{"--- Sayfa 1 ---\nKöprüden okunan birinci sayfanın metni.", "--- Sayfa 2 ---\n(metin katmanı yok; sayfa görsel olarak verildi)"} {
		if !strings.Contains(text, want) {
			t.Fatalf("text block lacks %q:\n%s", want, text)
		}
	}
	if label := content[1].(map[string]any); label["type"] != "text" || label["text"] != "Sayfa 2:" {
		t.Fatalf("label block = %v", label)
	}
	img := content[2].(map[string]any)
	data, err := base64.StdEncoding.DecodeString(img["data"].(string))
	if img["type"] != "image" || img["mimeType"] != "image/png" || err != nil || !bytes.Equal(data, page) {
		t.Fatalf("image block = %v keys, err %v", keys(img), err)
	}
	if asked != 0 {
		t.Fatalf("a PDF read asked for approval %d times", asked)
	}

	ps, _, proot := planFileServer(t, &PlanLock{}, nil)
	if err := os.WriteFile(filepath.Join(proot, "spec.pdf"), []byte("%PDF-1.7\n%\xE2\xE3\xCF\xD3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if text, isError := toolCall(t, ps, "Read", map[string]any{"path": "spec.pdf", "pages": "1"}); isError || !strings.Contains(text, "Köprüden okunan") {
		t.Fatalf("Read of a PDF in plan mode = %q (isError %v)", text, isError)
	}
}
