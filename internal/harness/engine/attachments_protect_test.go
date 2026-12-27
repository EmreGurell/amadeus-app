package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/harness/tools"
)

// writeAttachment lays out one attachment the way the gateway's store does:
// <store>/<id>/<name> next to its .metadata.json.
func writeAttachment(t *testing.T, store, id, name, content string) string {
	t.Helper()
	dir := filepath.Join(store, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".metadata.json"), []byte(`{"owner":"dev-a"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// The chat attachment store (H3.6a) is out of every file tool's reach. A
// bridge turn is handed its own attachments' directories as read-only roots
// (ReadOnlyRoots): those stay readable, another chat's attachment and the
// store root do not, and nothing in the store is writable. A turn without
// such roots (the native main chat) reads nothing of the store even when its
// workdir holds it.
func TestAttachmentsRootIsProtectedButForTheTurnsOwn(t *testing.T) {
	project := t.TempDir()
	store := filepath.Join(project, "attachments")
	own := writeAttachment(t, store, "own-id", "notes.txt", "kendi içeriği 1111")
	other := writeAttachment(t, store, "other-id", "secret.txt", "başkasının içeriği 2222")
	d := &Deps{AttachmentsRoot: store}

	t.Run("bridge turn with its own attachment", func(t *testing.T) {
		b, err := d.BuildBridge(Request{SessionID: "s", TurnID: "t", WorkDir: t.TempDir(), ReadOnlyRoots: []string{own}})
		if err != nil {
			t.Fatal(err)
		}
		if res := dispatchJSONNoT(b.Registry, tools.ToolRead, map[string]any{"path": filepath.Join(own, "notes.txt")}); res.IsError || !strings.Contains(res.Output, "1111") {
			t.Fatalf("Read of the turn's own attachment = %q", res.Output)
		}
		if res := dispatchJSONNoT(b.Registry, tools.ToolGrep, map[string]any{"pattern": "içeriği", "path": own}); res.IsError || !strings.Contains(res.Output, "notes.txt") {
			t.Fatalf("Grep in the turn's own attachment = %q", res.Output)
		}
		for _, call := range []struct {
			tool string
			args map[string]any
		}{
			{tools.ToolRead, map[string]any{"path": filepath.Join(other, "secret.txt")}},
			{tools.ToolRead, map[string]any{"path": filepath.Join(other, ".metadata.json")}},
			{tools.ToolGlob, map[string]any{"pattern": "*", "path": store}},
			{tools.ToolGrep, map[string]any{"pattern": "içeriği", "path": store}},
			{tools.ToolGlob, map[string]any{"pattern": "*", "path": other}},
		} {
			res := dispatchJSONNoT(b.Registry, call.tool, call.args)
			// The refusal names the path asked for, and t.TempDir's random
			// suffix is digits: the marker is the content's words, not its
			// number alone.
			if !res.IsError || !strings.Contains(res.Output, "harness durum dizini") || strings.Contains(res.Output, "içeriği 2222") {
				t.Errorf("%s %v = %q, want refused", call.tool, call.args, res.Output)
			}
		}
		if res := dispatchJSONNoT(b.Registry, tools.ToolWrite, map[string]any{"path": filepath.Join(own, "notes.txt"), "content": "x"}); !res.IsError {
			t.Errorf("Write into the turn's own attachment = %q", res.Output)
		}
	})

	t.Run("workdir holding the store, no attachment roots", func(t *testing.T) {
		b, err := d.BuildBridge(Request{SessionID: "s2", TurnID: "t", WorkDir: project})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(project, "readme.txt"), []byte("proje"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{filepath.Join("attachments", "own-id", "notes.txt"), filepath.Join(own, "notes.txt"), filepath.Join(other, ".metadata.json")} {
			if res := dispatchJSONNoT(b.Registry, tools.ToolRead, map[string]any{"path": p}); !res.IsError || !strings.Contains(res.Output, "harness durum dizini") {
				t.Errorf("Read %s = %q, want refused", p, res.Output)
			}
		}
		glob := dispatchJSONNoT(b.Registry, tools.ToolGlob, map[string]any{"pattern": "**/*"})
		if !strings.Contains(glob.Output, "readme.txt") || strings.Contains(glob.Output, "own-id") || strings.Contains(glob.Output, "metadata") {
			t.Errorf("Glob from the workdir = %q", glob.Output)
		}
		if grep := dispatchJSONNoT(b.Registry, tools.ToolGrep, map[string]any{"pattern": "içeriği"}); strings.Contains(grep.Output, "içeriği 1111") || strings.Contains(grep.Output, "notes.txt") {
			t.Errorf("Grep from the workdir reached the store: %q", grep.Output)
		}
	})

	t.Run("no store configured keeps the old behavior", func(t *testing.T) {
		b, err := (&Deps{}).BuildBridge(Request{SessionID: "s3", TurnID: "t", WorkDir: project})
		if err != nil {
			t.Fatal(err)
		}
		if res := dispatchJSONNoT(b.Registry, tools.ToolRead, map[string]any{"path": filepath.Join("attachments", "own-id", "notes.txt")}); res.IsError {
			t.Errorf("Read without a configured store = %q", res.Output)
		}
	})
}
