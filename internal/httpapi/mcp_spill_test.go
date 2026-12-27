package httpapi

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"amadeus/internal/harness/tools"
)

// rpcText runs one tools/call over /v1/mcp and returns the tool's text.
func rpcText(t *testing.T, body []byte) (string, bool) {
	t.Helper()
	var out struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("JSON-RPC yanıtı çözümlenemedi (%s): %v", body, err)
	}
	if len(out.Result.Content) == 0 {
		t.Fatalf("araç sonucu boş: %s", body)
	}
	return out.Result.Content[0].Text, out.Result.IsError
}

// TestMCPBashSpillIsReadableThroughTheBridge: the bridge (Claude Code /
// Codex calling mcp__amadeus__Bash) gets the same spill as the native loop -
// the long output lands in the session's spill file, the marker names it,
// and mcp__amadeus__Read pages through it. Another bridge session cannot.
func TestMCPBashSpillIsReadableThroughTheBridge(t *testing.T) {
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))
	root, err := tools.OpenSpillRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f.deps.Engine.Spill = root

	call := `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"Bash","arguments":{"command":"awk 'BEGIN { for (i = 1; i <= 9000; i++) printf \"satir %06d\\n\", i }'","description":"uzun çıktı üret"}}}`
	done := make(chan []byte)
	go func() {
		done <- f.rpc(t, "kopru-1", f.workDir, call).Body.Bytes()
	}()
	p := waitForBrokerPending(t, f)
	if p.Tool != tools.ToolBash || strings.Contains(p.Summary, "uzun çıktı üret") {
		t.Fatalf("onay isteği = %+v; özet açıklamayı değil komutu göstermeli", p)
	}
	if err := f.broker.Decide(p.ID, "once"); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	text, isError := rpcText(t, <-done)
	if isError || !strings.HasPrefix(text, "satir 000001\n") || !strings.HasSuffix(text, "satir 009000") {
		t.Fatalf("Bash sonucu = %.200q", text)
	}
	m := regexp.MustCompile(`tam çıktı: (\S+) — Read ile`).FindStringSubmatch(text)
	if m == nil {
		t.Fatalf("işaret dosya yolu vermiyor: %.300q", text[strings.Index(text, "[..."):])
	}
	path := m[1]
	if !strings.HasPrefix(path, root.Dir()+string(filepath.Separator)) {
		t.Fatalf("spill dosyası %s kökün altında değil (%s)", path, root.Dir())
	}
	if data, err := os.ReadFile(path); err != nil || strings.Count(string(data), "\n") != 9000 {
		t.Fatalf("spill dosyası tam değil: %d satır, %v", strings.Count(string(data), "\n"), err)
	}

	read, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 8, "method": "tools/call",
		"params": map[string]any{"name": "Read", "arguments": map[string]any{"path": path, "offset": 4500, "limit": 2}}})
	got, isError := rpcText(t, f.rpc(t, "kopru-1", f.workDir, string(read)).Body.Bytes())
	if isError || !strings.Contains(got, "satir 004500") || !strings.Contains(got, "satir 004501") || strings.Contains(got, "satir 004502") {
		t.Fatalf("köprüden Read = %q", got)
	}

	// A different bridge session on the same workdir cannot read it: the
	// path is outside its roots, so the gate's path access refuses it before
	// Read runs (denied), the same as any other path outside the session.
	got, isError = rpcText(t, f.rpc(t, "kopru-2", f.workDir, string(read)).Body.Bytes())
	if !isError || strings.Contains(got, "satir 0045") ||
		!(strings.HasPrefix(got, tools.ClassDenied) || strings.HasPrefix(got, tools.ClassOutsideWorkdir)) {
		t.Fatalf("başka oturum spill dosyasını okudu: %q", got)
	}
}
