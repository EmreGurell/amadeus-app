package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

// H2.6: the repeat guard sits in the registry, so both engines get it from
// the same Build. The bridge registry (what the MCP server dispatches
// through) and the native one each warn on the third identical Read.
func TestRepeatGuardOnBridgeAndNativeRegistries(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("aynı içerik\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bridge, err := d.BuildBridge(Request{SessionID: "s1", WorkDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	native, err := d.Build(Request{SessionID: "s2", AgentID: "hera", WorkDir: dir, SkipInstructionFiles: true})
	if err != nil {
		t.Fatal(err)
	}
	for name, reg := range map[string]*tools.Registry{"bridge": bridge.Registry, "native": native.Registry} {
		var outs []string
		for i := 0; i < 3; i++ {
			outs = append(outs, dispatchJSON(t, reg, tools.ToolRead, map[string]any{"path": "a.txt"}).Output)
		}
		if strings.Contains(outs[1], "[uyarı:") {
			t.Errorf("%s: ikinci okumada uyarı: %q", name, outs[1])
		}
		if !strings.HasSuffix(outs[2], "[uyarı: bu çağrıyı aynı argümanlarla 3. kez yaptın ve sonuç aynı; tekrar etmek yerine farklı bir yol dene]") {
			t.Errorf("%s: üçüncü okumada uyarı yok: %q", name, outs[2])
		}
		if !strings.Contains(outs[2], "aynı içerik") {
			t.Errorf("%s: uyarı sonucu bozdu: %q", name, outs[2])
		}
	}
	// A new Build is a new registry and starts counting from zero: the
	// guard's life is the registry's (one user turn on native, one CLI turn
	// or one raw MCP session on the bridge).
	again, err := d.BuildBridge(Request{SessionID: "s1", WorkDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if out := dispatchJSON(t, again.Registry, tools.ToolRead, map[string]any{"path": "a.txt"}).Output; strings.Contains(out, "[uyarı:") {
		t.Errorf("yeni registry eski sayımı taşıdı: %q", out)
	}
}
