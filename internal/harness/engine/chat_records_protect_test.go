package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/harness/tools"
)

// The gateway's chat records' directory (H3.6e fix 1, fix 2) is out of every
// file tool's reach on every turn. Its one opening is the turn's own workdir
// when that is a scratch folder in it: that folder works as any folder, and
// nothing else of the directory (the records, the native conversations,
// another chat's scratch folder) opens, nor can an external access grant be
// asked for it. sessionWorkdir is the path every Build and BuildBridge takes
// (native chat, bridge, rooms, sub-agents, tasks, `amadeus chat`), so the
// sessions below stand for all of them.
func TestChatRecordsRootIsProtectedButForTheTurnsOwnScratchFolder(t *testing.T) {
	state := t.TempDir()
	records := filepath.Join(state, "chat-stream")
	scratch := filepath.Join(records, "workspaces")
	own := filepath.Join(scratch, "chat-1")
	other := filepath.Join(scratch, "chat-2")
	conversations := filepath.Join(records, "native-conversations")
	for _, dir := range []string{filepath.Join(own, "alt"), other, conversations} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	record := filepath.Join(records, "kayit.json")
	files := map[string]string{
		record:                                 `{"id":"KAYIT-3131"}`,
		filepath.Join(conversations, "c.json"): "GECMIS-3232",
		filepath.Join(own, "notlar.txt"):       "KENDI-3333",
		filepath.Join(own, "alt", "derin.txt"): "DERIN-3434",
		filepath.Join(other, "baskasinin.txt"): "OTEKI-3535",
	}
	for path, body := range files {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	d := &Deps{ChatRecordsRoot: records, ChatScratchRoot: scratch}
	// Markers with words: a refusal names its path, whose t.TempDir suffix
	// is random digits.
	secret := []string{"KAYIT-3131", "GECMIS-3232", "OTEKI-3535"}
	refused := func(t *testing.T, b Bridge, tool string, args map[string]any) {
		t.Helper()
		res := dispatchJSONNoT(b.Registry, tool, args)
		leaked := false
		for _, s := range secret {
			leaked = leaked || strings.Contains(res.Output, s)
		}
		if !res.IsError || leaked {
			t.Errorf("%s %v = %q, want refused", tool, args, res.Output)
		}
		// No external access card can be asked for it either.
		input := toolsInput(args)
		if root, _, err := b.workdir.PathAccessTarget(tools.Call{Name: tool, Input: input}); err == nil || root != "" {
			t.Errorf("%s %v: access target %q, %v; want refused", tool, args, root, err)
		}
	}
	closed := func(t *testing.T, b Bridge) {
		t.Helper()
		for _, call := range []struct {
			tool string
			args map[string]any
		}{
			{tools.ToolRead, map[string]any{"path": record}},
			{tools.ToolRead, map[string]any{"path": filepath.Join(conversations, "c.json")}},
			{tools.ToolRead, map[string]any{"path": filepath.Join(other, "baskasinin.txt")}},
			{tools.ToolWrite, map[string]any{"path": record, "content": "{}"}},
			{tools.ToolWrite, map[string]any{"path": filepath.Join(conversations, "yeni.json"), "content": "{}"}},
			{tools.ToolWrite, map[string]any{"path": filepath.Join(other, "yeni.txt"), "content": "x"}},
			{tools.ToolEdit, map[string]any{"path": record, "old_string": "KAYIT", "new_string": "X"}},
			{tools.ToolGlob, map[string]any{"pattern": "*", "path": records}},
			{tools.ToolGlob, map[string]any{"pattern": "*", "path": conversations}},
			{tools.ToolGlob, map[string]any{"pattern": "*", "path": other}},
			{tools.ToolGlob, map[string]any{"pattern": "*", "path": scratch}},
			{tools.ToolGrep, map[string]any{"pattern": "KAYIT", "path": records}},
			{tools.ToolGrep, map[string]any{"pattern": ".", "path": conversations}},
			{tools.ToolGrep, map[string]any{"pattern": ".", "path": other}},
		} {
			refused(t, b, call.tool, call.args)
		}
		for path, body := range files {
			if data, _ := os.ReadFile(path); string(data) != body {
				t.Fatalf("%s changed: %q", path, data)
			}
		}
		for _, path := range []string{filepath.Join(conversations, "yeni.json"), filepath.Join(other, "yeni.txt")} {
			if _, err := os.Lstat(path); err == nil {
				t.Fatalf("%s was written", path)
			}
		}
	}

	for name, workdir := range map[string]string{
		"workdir holding the state dir": state,
		"workdir is the records dir":    records,
		"workdir is the scratch dir":    scratch,
		"workdir elsewhere in the dir":  conversations,
	} {
		t.Run(name, func(t *testing.T) {
			b, err := d.BuildBridge(Request{SessionID: "s-" + name, TurnID: "t", WorkDir: workdir})
			if err != nil {
				t.Fatal(err)
			}
			closed(t, b)
		})
	}

	// The turn's own scratch folder, and a folder in it (a session given a
	// subdirectory of a chat's scratch folder), for each session kind that
	// builds through here; the approval mode does not change what opens.
	for name, req := range map[string]Request{
		"native main chat":  {SessionID: "chat-1", TurnID: "t", WorkDir: own},
		"full_auto":         {SessionID: "chat-1b", TurnID: "t", WorkDir: own, ApprovalMode: "full_auto"},
		"auto_risky":        {SessionID: "chat-1c", TurnID: "t", WorkDir: own, ApprovalMode: "auto_risky"},
		"sub-agent of chat": {SessionID: "sub-1", TurnID: "t", WorkDir: own},
		"folder in its own": {SessionID: "sub-2", TurnID: "t", WorkDir: filepath.Join(own, "alt")},
		"through a symlink": {SessionID: "sub-3", TurnID: "t", WorkDir: linkTo(t, own)},
	} {
		t.Run(name, func(t *testing.T) {
			b, err := d.BuildBridge(req)
			if err != nil {
				t.Fatal(err)
			}
			base := req.WorkDir
			if name == "through a symlink" {
				base = own
			}
			if name == "folder in its own" {
				if res := dispatchJSONNoT(b.Registry, tools.ToolRead, map[string]any{"path": filepath.Join(base, "derin.txt")}); res.IsError || !strings.Contains(res.Output, "3434") {
					t.Fatalf("Read in its folder = %q", res.Output)
				}
				refused(t, b, tools.ToolRead, map[string]any{"path": filepath.Join(own, "notlar.txt")})
			} else {
				if res := dispatchJSONNoT(b.Registry, tools.ToolRead, map[string]any{"path": filepath.Join(base, "notlar.txt")}); res.IsError || !strings.Contains(res.Output, "3333") {
					t.Fatalf("Read in its folder = %q", res.Output)
				}
				if res := dispatchJSONNoT(b.Registry, tools.ToolGlob, map[string]any{"pattern": "**/*.txt"}); res.IsError || !strings.Contains(res.Output, "derin.txt") {
					t.Fatalf("Glob in its folder = %q", res.Output)
				}
				if res := dispatchJSONNoT(b.Registry, tools.ToolGrep, map[string]any{"pattern": "KENDI"}); res.IsError || !strings.Contains(res.Output, "notlar.txt") {
					t.Fatalf("Grep in its folder = %q", res.Output)
				}
			}
			if res := dispatchJSONNoT(b.Registry, tools.ToolWrite, map[string]any{"path": filepath.Join(base, "yeni-"+req.SessionID+".txt"), "content": "yeni"}); res.IsError {
				t.Fatalf("Write in its folder = %q", res.Output)
			}
			if res := dispatchJSONNoT(b.Registry, tools.ToolRead, map[string]any{"path": filepath.Join(base, "yeni-"+req.SessionID+".txt")}); res.IsError {
				t.Fatalf("Read back = %q", res.Output)
			}
			if res := editCall(b.Registry, filepath.Join(base, "yeni-"+req.SessionID+".txt"), "yeni", "eski"); res.IsError {
				t.Fatalf("Edit in its folder = %q", res.Output)
			}
			// Bash's working directory: its own folder, never the rest.
			if _, err := b.workdir.ResolveExecDir(base); err != nil {
				t.Fatalf("exec dir in its folder: %v", err)
			}
			for _, dir := range []string{records, other, conversations} {
				if _, err := b.workdir.ResolveExecDir(dir); err == nil {
					t.Fatalf("exec dir %s allowed", dir)
				}
			}
			closed(t, b)
		})
	}

	// A link inside the own folder to the rest of the directory opens
	// nothing.
	if err := os.Symlink(other, filepath.Join(own, "kacis")); err != nil {
		t.Fatal(err)
	}
	b, err := d.BuildBridge(Request{SessionID: "chat-1", TurnID: "t2", WorkDir: own})
	if err != nil {
		t.Fatal(err)
	}
	refused(t, b, tools.ToolRead, map[string]any{"path": filepath.Join(own, "kacis", "baskasinin.txt")})
	refused(t, b, tools.ToolGlob, map[string]any{"pattern": "*", "path": filepath.Join(own, "kacis")})
}

func toolsInput(args map[string]any) []byte {
	data, _ := json.Marshal(args)
	return data
}

// linkTo is a symbolic link to dir, outside it.
func linkTo(t *testing.T, dir string) string {
	t.Helper()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	return link
}
